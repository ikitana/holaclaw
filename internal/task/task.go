// Package task owns detached agent runs (docs/tasks.md): the task rows,
// the scheduler that claims a due task and submits its prompt to a task-kind
// session, and the missed-run policy. A run is nothing special — it is one
// message in a session whose kind is `task`, which is what puts it on the task
// lane, keeps it out of recall (docs/sessions.md) and makes the policy gate treat `ask` as
// `deny` unless the task carries a grant (docs/security.md).
//
// Tasks are created, listed, paused, resumed and deleted by an agent, through
// the `task.*` tools, each user their own; the API reads them, and lets an
// admin pause, resume or delete anyone's. The model may pick nothing that
// points at a person or a capability: agent, delivery and user come from the
// trusted Call, and a task carries no grants at all (docs/security.md,
// origin-derived targets).
package task

import (
	"context"
	"database/sql"
	"errors"
	"log/slog"
	"time"

	"holaclaw/internal/event"
	"holaclaw/internal/store"
	"holaclaw/internal/tool"
)

// ErrInvalid wraps every rejected input, so a refusal can be told from an
// internal failure.
var ErrInvalid = errors.New("task: invalid")

// Why a task can't be paused or resumed as it is.
var (
	// ErrOneShot is pausing a task that runs once.
	ErrOneShot = errors.New("task: not recurring")
	// ErrNotActive is pausing a recurring task that is not active.
	ErrNotActive = errors.New("task: not active")
	// ErrNotPaused is resuming a task that is not paused.
	ErrNotPaused = errors.New("task: not paused")
)

// Limits on what one task may be.
const (
	MaxPrompt = 8000
	// MaxAhead is how far in the future a one-shot task may be scheduled.
	MaxAhead = 365 * 24 * time.Hour
	// MaxPerUser is how many active and paused tasks one user may have
	// through the `task.create` tool.
	MaxPerUser = 20
	// MinToolInterval is the shortest recurrence a task may ask for.
	MinToolInterval = 5 * time.Minute
)

// ScheduleKind is when a task runs.
type ScheduleKind string

const (
	ScheduleCron ScheduleKind = "cron"
	ScheduleAt   ScheduleKind = "at"
	ScheduleNow  ScheduleKind = "now"
)

// OneShot reports whether a schedule runs exactly once.
func (k ScheduleKind) OneShot() bool { return k == ScheduleAt || k == ScheduleNow }

// Schedule is the persisted schedule of a task.
type Schedule struct {
	Kind ScheduleKind
	Cron string
	At   time.Time
}

// TargetKind is where the result of a run goes.
type TargetKind string

const (
	// TargetSession appends the reply to the chat session the task came from
	// and pushes it through that session's channel.
	TargetSession TargetKind = "session"
	// TargetChannel is reserved: nothing creates it, because a target that is
	// not derived from a session row is a target the creator chose freely
	// (docs/security.md).
	TargetChannel TargetKind = "channel"
	// TargetStore keeps the result in the task session only.
	TargetStore TargetKind = "store"
)

// Target is the delivery target. Origin is copied from the session row at
// creation and never taken from the request.
type Target struct {
	Kind      TargetKind   `json:"kind"`
	SessionID event.ID     `json:"session_id,omitempty"`
	Origin    event.Origin `json:"origin,omitzero"`
}

// MissedPolicy says what happens to occurrences the daemon slept through.
type MissedPolicy string

const (
	// MissedSkip forgets them and arms the next future occurrence.
	MissedSkip MissedPolicy = "skip"
	// MissedRunOnce runs one catch-up run, never a burst.
	MissedRunOnce MissedPolicy = "run_once"
)

// Status of a task row. A row stays until its creator or an admin deletes it.
type Status string

const (
	StatusActive Status = "active"
	// StatusPaused is a recurring task that doesn't run until it is resumed.
	StatusPaused Status = "paused"
	StatusDone   Status = "done"
	StatusFailed Status = "failed"
	// StatusCancelled is a task whose creator was deleted. It never runs again.
	StatusCancelled Status = "cancelled"
)

// Task is one persisted detached run definition.
type Task struct {
	ID          event.ID
	Agent       string
	Name        string
	Prompt      string
	Schedule    Schedule
	Target      Target
	Grants      []string // tool names, mirrored from the grants table
	Missed      MissedPolicy
	MaxSteps    int
	Status      Status
	NextRun     *time.Time
	LastRun     *time.Time
	LastTraceID event.ID
	ParentTrace event.ID
	CreatedBy   event.ID
	CreatedAt   time.Time
}

// GrantStore is the slice of approval.Service the task service needs: task
// grants are reported with the task, kept while it is paused, and revoked when
// it is cancelled or deleted.
type GrantStore interface {
	ListGrants(ctx context.Context, agent string) ([]tool.Grant, error)
	RevokeGrant(ctx context.Context, id event.ID) error
}

// Deps is the wiring. DB and Store are required; without Submit the scheduler
// can claim a task but not run it, so the daemon always sets it.
type Deps struct {
	// DB is the shared handle from store.SQLite.DB().
	DB *sql.DB
	// Store owns sessions and messages.
	Store store.Store
	// Submit is session.Manager.Submit: a task run is a message submitted to
	// a task-kind session, and its result one submitted to the chat session
	// the task reports to.
	Submit func(ctx context.Context, sess store.Session, msg event.Message) (bool, error)
	// Grants holds the scoped grant set of a task (approval.Service).
	Grants GrantStore
	// Busy reports whether a session is mid-turn; a task whose previous run is
	// still going skips this occurrence.
	Busy func(sessionID event.ID) bool
	// Agents reports whether an agent name is configured. Nil accepts any
	// non-empty name.
	Agents func(name string) bool
	Events event.Sink
	// Now is the clock; Location is the zone cron expressions are read in.
	Now      func() time.Time
	Location *time.Location
	Logger   *slog.Logger
	// After is the sleep hook of the scheduler loop (tests drive it).
	After func(d time.Duration) <-chan time.Time
}

// Service implements api.TaskBackend and owns the scheduler goroutine.
type Service struct {
	d    Deps
	log  *slog.Logger
	wake chan struct{}
}

// New builds the service. Run starts the scheduler; Recover applies the
// missed-run policy and must run before it.
func New(d Deps) (*Service, error) {
	if d.DB == nil {
		return nil, errors.New("task: no database")
	}
	if d.Store == nil {
		return nil, errors.New("task: no store")
	}
	if d.Events == nil {
		d.Events = event.Discard
	}
	if d.Now == nil {
		d.Now = time.Now
	}
	if d.Location == nil {
		d.Location = time.Local
	}
	if d.Logger == nil {
		d.Logger = slog.Default()
	}
	if d.After == nil {
		d.After = time.After
	}
	return &Service{d: d, log: d.Logger, wake: make(chan struct{}, 1)}, nil
}

func (s *Service) now() time.Time { return s.d.Now().UTC() }

// Wake re-arms the scheduler: the earliest next_run may have moved.
func (s *Service) Wake() {
	select {
	case s.wake <- struct{}{}:
	default:
	}
}

func (s *Service) emit(ctx context.Context, t event.Type, traceID, sessionID event.ID, attrs any) {
	s.d.Events.Emit(ctx, event.New(t, traceID, sessionID, "", attrs))
}
