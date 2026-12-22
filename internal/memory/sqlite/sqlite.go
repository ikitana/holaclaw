// Package sqlite is the v1 memory backend (docs/memory.md): notes and
// recall in the shared SQLite database, FTS5 plus brute-force cosine over
// vectors kept in the same file, no CGO.
//
// Two rules are enforced here rather than by callers: provenance is written
// from trusted state only (Write refuses an item without agent and
// partition), and every read is partition-scoped by default-deny — an item is
// visible from its own partition, and additionally from any partition when it
// is a note marked shared. There is no option, method or query that lifts it.
package sqlite

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"holaclaw/internal/event"
	"holaclaw/internal/memory"
	"holaclaw/internal/memory/sqlite/memdb"
	"holaclaw/internal/provider"
	"holaclaw/internal/tokens"
)

// Defaults for Options.
const (
	DefaultNoteBudgetTokens = 2000
	DefaultInjectionCap     = 5
	DefaultHalfLife         = 30 * 24 * time.Hour
)

// embedQueueSize bounds the off-path embedding queue. A full queue drops the
// enqueue, never the item: the item simply stays pending until Reindex.
const embedQueueSize = 256

// reindexBatch is how many texts one Reindex embedding call carries.
const reindexBatch = 32

// ErrProvenance is returned when a write or query arrives without the
// mandatory provenance fields.
var ErrProvenance = memory.ErrProvenance

// ProvenanceError names the missing field. It matches ErrProvenance under
// errors.Is.
type ProvenanceError struct{ Field string }

func (e *ProvenanceError) Error() string { return "memory: missing " + e.Field }
func (e *ProvenanceError) Is(target error) bool {
	return target == ErrProvenance
}

// ErrTaskPartition refuses recall ingestion for a task run: task sessions are
// excluded from recall (docs/memory.md).
var ErrTaskPartition = memory.ErrTaskPartition

// Options configures the backend. An absent Embedder or EmbedModel means
// FTS-only retrieval; everything else falls back to the documented default.
type Options struct {
	// Embedder and EmbedModel are optional; both must be set for vectors.
	Embedder   provider.Embedder
	EmbedModel provider.Model
	// Events, optional, receives memory.embedded for every embeddings call
	// that was answered, so what embedding costs reaches the traces.
	Events event.Sink
	// NoteBudgetTokens caps the notes of one agent across all partitions.
	NoteBudgetTokens int
	// InjectionCap is the default Query.Limit.
	InjectionCap int
	// HalfLife is the recency decay half-life; notes decay slower.
	HalfLife time.Duration
	// Now overrides the clock (tests).
	Now func() time.Time
}

// Store is the SQLite memory backend. Safe for concurrent use.
type Store struct {
	db   *sql.DB
	opts Options

	writeMu sync.Mutex // one writer per process, as in the main store

	queue    chan event.ID
	inflight sync.WaitGroup
	startOne sync.Once

	mu         sync.Mutex
	embedErr   string
	lastDims   int
	queueDrops int
}

var (
	_ memory.Store           = (*Store)(nil)
	_ memory.PartitionLister = (*Store)(nil)
)

// New builds a store over an already-migrated database handle.
func New(db *sql.DB, opts Options) *Store {
	if opts.NoteBudgetTokens <= 0 {
		opts.NoteBudgetTokens = DefaultNoteBudgetTokens
	}
	if opts.InjectionCap <= 0 {
		opts.InjectionCap = DefaultInjectionCap
	}
	if opts.HalfLife <= 0 {
		opts.HalfLife = DefaultHalfLife
	}
	if opts.Now == nil {
		opts.Now = time.Now
	}
	return &Store{db: db, opts: opts, queue: make(chan event.ID, embedQueueSize)}
}

// Start launches the bounded embedding worker. It is optional: without it
// embeddings are computed by Flush or Reindex. Calling it twice is a no-op.
func (s *Store) Start(ctx context.Context) {
	if !s.embeds() {
		return
	}
	s.startOne.Do(func() {
		go func() {
			for {
				select {
				case <-ctx.Done():
					return
				case id := <-s.queue:
					s.embedItem(ctx, id)
					s.inflight.Done()
				}
			}
		}()
	})
}

// Flush embeds everything enqueued so far and waits for the worker to finish
// what it already took. Tests use it instead of sleeping.
func (s *Store) Flush(ctx context.Context) error {
	if !s.embeds() {
		return nil
	}
	for {
		select {
		case id := <-s.queue:
			s.embedItem(ctx, id)
			s.inflight.Done()
			continue
		default:
		}
		break
	}
	done := make(chan struct{})
	go func() { s.inflight.Wait(); close(done) }()
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (s *Store) embeds() bool { return s.opts.Embedder != nil && s.opts.EmbedModel.ID != "" }

func (s *Store) now() time.Time { return s.opts.Now().UTC() }

// The statements are in queries/*.sql. sqlc checks them against the
// migrations and generates memdb from them (`just gen`).
func (s *Store) q() *memdb.Queries { return memdb.New(s.db) }

// Write stores an item and enqueues its embedding. Provenance comes from the
// caller's trusted state; nothing here is model-settable.
func (s *Store) Write(ctx context.Context, it memory.Item) (event.ID, error) {
	if err := checkProv(it.Prov); err != nil {
		return "", err
	}
	if strings.TrimSpace(it.Text) == "" {
		return "", errors.New("memory: empty text")
	}
	switch it.Layer {
	case memory.LayerNote, memory.LayerRecall:
	case "":
		it.Layer = memory.LayerNote
	default:
		return "", fmt.Errorf("memory: unknown layer %q", it.Layer)
	}
	vis := it.Visibility
	if it.Layer == memory.LayerRecall {
		vis = memory.VisOrigin // recall never crosses a partition
	} else if vis != memory.VisShared {
		vis = memory.VisOrigin
	}
	when := it.Prov.Time
	if when.IsZero() {
		when = s.now()
	}
	nTokens := tokens.Estimate(it.Text)
	hash := textHash(it.Text)

	s.writeMu.Lock()
	defer s.writeMu.Unlock()

	if it.Layer == memory.LayerRecall {
		existing, err := s.q().GetRecallIDByHash(ctx, memdb.GetRecallIDByHashParams{
			Agent: it.Prov.Agent, Partition: it.Prov.Partition, SourceHash: hash,
		})
		switch {
		case err == nil:
			return event.ID(existing), nil // already ingested
		case errors.Is(err, sql.ErrNoRows):
		default:
			return "", err
		}
	} else if err := s.checkBudget(ctx, it.Prov.Agent, nTokens); err != nil {
		return "", err
	}

	id := event.NewIDAt(when)
	err := s.q().InsertItem(ctx, memdb.InsertItemParams{
		ID:         string(id),
		Agent:      it.Prov.Agent,
		Layer:      string(it.Layer),
		Text:       it.Text,
		About:      it.About,
		Visibility: string(vis),
		Partition:  it.Prov.Partition,
		UserID:     string(it.Prov.UserID),
		Role:       it.Prov.Role,
		SessionID:  string(it.Prov.SessionID),
		TraceID:    string(it.Prov.TraceID),
		CreatedAt:  when.UnixMilli(),
		Tokens:     int64(nTokens),
		SourceHash: hash,
		Tainted:    boolInt(it.Tainted),
	})
	if err != nil {
		return "", fmt.Errorf("memory: write: %w", err)
	}
	s.enqueue(id)
	return id, nil
}

// checkBudget fails with memory.ErrBudget when one more note would push the
// agent over its budget, so the caller consolidates instead of growing the
// prompt.
func (s *Store) checkBudget(ctx context.Context, agent string, add int) error {
	sum, err := s.q().SumNoteTokens(ctx, agent)
	if err != nil {
		return err
	}
	if used := int(sum); used+add > s.opts.NoteBudgetTokens {
		return fmt.Errorf("%w (%d + %d > %d tokens)", memory.ErrBudget, used, add, s.opts.NoteBudgetTokens)
	}
	return nil
}

// IngestRecall writes one recall entry, deduplicated by the hash of its text.
// The daemon calls it at session end and at compaction. Task sessions are
// excluded by the caller; the guard here is the second line of defence.
// tainted marks a summary of untrusted content: the flag travels with the
// entry so injecting it wraps it as untrusted again (docs/security.md).
func (s *Store) IngestRecall(ctx context.Context, prov memory.Provenance, summary string, tainted bool) (event.ID, error) {
	if err := checkProv(prov); err != nil {
		return "", err
	}
	if strings.HasPrefix(prov.Partition, "task/") {
		return "", ErrTaskPartition
	}
	return s.Write(ctx, memory.Item{
		Layer:      memory.LayerRecall,
		Text:       summary,
		Visibility: memory.VisOrigin,
		Tainted:    tainted,
		Prov:       prov,
	})
}

// Get returns one item, subject to the same partition rule as Search.
func (s *Store) Get(ctx context.Context, agent, partition string, id event.ID) (memory.Item, error) {
	if err := checkScope(agent, partition); err != nil {
		return memory.Item{}, err
	}
	r, err := s.q().GetVisibleItem(ctx, memdb.GetVisibleItemParams{ID: string(id), Agent: agent, Partition: partition})
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return memory.Item{}, memory.ErrNotFound
	case err != nil:
		return memory.Item{}, err
	}
	return fromRow(r), nil
}

// Forget deletes one item with its vector (cascade) and its FTS row
// (trigger). An item outside the caller's partition is simply not found.
func (s *Store) Forget(ctx context.Context, agent, partition string, id event.ID) error {
	if err := checkScope(agent, partition); err != nil {
		return err
	}
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	n, err := s.q().DeleteVisibleItem(ctx, memdb.DeleteVisibleItemParams{ID: string(id), Agent: agent, Partition: partition})
	if err != nil {
		return fmt.Errorf("memory: forget: %w", err)
	}
	if n == 0 {
		return memory.ErrNotFound
	}
	return nil
}

// Status reports index health for one agent, including a configured embedder
// that is down: retrieval degrades to FTS, but never silently.
func (s *Store) Status(ctx context.Context, agent string) (memory.Status, error) {
	st := memory.Status{NoteBudget: s.opts.NoteBudgetTokens}
	rows, err := s.q().CountItemsByLayer(ctx, agent)
	if err != nil {
		return st, err
	}
	for _, r := range rows {
		if memory.Layer(r.Layer) == memory.LayerNote {
			st.Notes, st.NoteTokens = int(r.Items), int(r.Tokens)
		} else {
			st.Recall = int(r.Items)
		}
	}
	if s.embeds() {
		st.EmbedModel = s.opts.EmbedModel.ID
		n, err := s.q().CountPendingItems(ctx, memdb.CountPendingItemsParams{Model: s.opts.EmbedModel.ID, Agent: agent})
		if err != nil {
			return st, err
		}
		st.PendingEmbeddings = int(n)
	}
	s.mu.Lock()
	st.EmbedError, st.EmbedDims = s.embedErr, s.lastDims
	s.mu.Unlock()
	if st.EmbedDims == 0 && s.embeds() {
		// Fall back to what is stored for the current model.
		if dims, err := s.q().GetVectorDims(ctx, s.opts.EmbedModel.ID); err == nil {
			st.EmbedDims = int(dims)
		}
	}
	return st, nil
}

// itemRow is the column list every item query selects. sqlc names one row
// type per query; they are the same struct, so each converts to this one.
type itemRow = memdb.GetVisibleItemRow

// fromRow maps a generated row to an Item.
func fromRow(r itemRow) memory.Item {
	return memory.Item{
		ID:         event.ID(r.ID),
		Layer:      memory.Layer(r.Layer),
		Text:       r.Text,
		About:      r.About,
		Visibility: memory.Visibility(r.Visibility),
		Tainted:    r.Tainted != 0,
		Prov: memory.Provenance{
			Agent: r.Agent, Partition: r.Partition, UserID: event.ID(r.UserID), Role: r.Role,
			SessionID: event.ID(r.SessionID), TraceID: event.ID(r.TraceID),
			Time: time.UnixMilli(r.CreatedAt).UTC(),
		},
	}
}

func boolInt(b bool) int64 {
	if b {
		return 1
	}
	return 0
}

func checkProv(p memory.Provenance) error {
	return checkScope(p.Agent, p.Partition)
}

func checkScope(agent, partition string) error {
	if strings.TrimSpace(agent) == "" {
		return &ProvenanceError{Field: "agent"}
	}
	if strings.TrimSpace(partition) == "" {
		return &ProvenanceError{Field: "partition"}
	}
	return nil
}

func textHash(s string) string {
	sum := sha256.Sum256([]byte(strings.TrimSpace(s)))
	return hex.EncodeToString(sum[:])
}

// ForgetSession removes everything derived from one session: deleting a
// conversation must not leave a searchable summary of it behind
// (docs/traceability.md). Curated notes are kept: they were saved on purpose and
// are managed with memory.forget.
func (s *Store) ForgetSession(ctx context.Context, sessionID event.ID) (int64, error) {
	if sessionID == "" {
		return 0, nil
	}
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	n, err := s.q().DeleteSessionRecall(ctx, string(sessionID))
	if err != nil {
		return 0, fmt.Errorf("memory: forget session: %w", err)
	}
	return n, nil
}

// ForgetPartition removes a person's own memory: every recall row and every
// origin note of the partition, in every agent. Shared notes stay: they were
// written for everyone the agent serves, and their provenance keeps the
// writer. Deleting an identity uses it (docs/identity.md §2).
func (s *Store) ForgetPartition(ctx context.Context, partition string) (int64, error) {
	if strings.TrimSpace(partition) == "" {
		return 0, &ProvenanceError{Field: "partition"}
	}
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	n, err := s.q().DeletePartitionItems(ctx, partition)
	if err != nil {
		return 0, fmt.Errorf("memory: forget partition: %w", err)
	}
	return n, nil
}

// Partitions enumerates the memory spaces one agent holds, newest written
// first. It is the only read here that is not partition-scoped, and it is
// allowed to be because it carries no text: a name and two counts say what
// exists, never what is in it. The agent is still mandatory — partitions of
// two agents are never mixed.
func (s *Store) Partitions(ctx context.Context, agent string) ([]memory.Partition, error) {
	if strings.TrimSpace(agent) == "" {
		return nil, &ProvenanceError{Field: "agent"}
	}
	rows, err := s.q().ListPartitions(ctx, agent)
	if err != nil {
		return nil, fmt.Errorf("memory: partitions: %w", err)
	}
	// Never nil: an agent nobody has written for has no partitions, which is
	// an empty list and not an absent one.
	out := []memory.Partition{}
	for _, r := range rows {
		out = append(out, memory.Partition{
			Name: r.Partition, Notes: int(r.Notes), Recall: int(r.Recall),
			LastWritten: time.UnixMilli(r.LastWritten).UTC(),
		})
	}
	return out, nil
}
