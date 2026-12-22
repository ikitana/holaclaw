// Package approval persists the approvals framework of docs/security.md: the
// grants that turn an Ask into an Allow, and the human decisions a suspended
// tool call, or one step of a running call, waits on.
//
// A Service is a tool.Approver and a tool.GrantMatcher, so the policy gate
// depends on the interfaces in package tool and never on this package.
package approval

import (
	"context"
	"database/sql"
	"errors"
	"sync"
	"time"

	"holaclaw/internal/approval/approvaldb"
	"holaclaw/internal/event"
	"holaclaw/internal/tool"
)

// DefaultTimeout is how long a tool approval stays pending. It holds a turn
// open, so it is short.
const DefaultTimeout = 5 * time.Minute

// NoRequester resolves an approval that nobody may answer: it is denied when
// it is raised instead of holding its turn until it expires.
const NoRequester event.ID = "system:no-requester"

var (
	// ErrNotFound reports an unknown approval id.
	ErrNotFound = errors.New("approval: not found")
	// ErrNotPending reports a second resolution of the same approval: the
	// first decision stands.
	ErrNotPending = errors.New("approval: already resolved")
	// ErrNotRequester reports an answer from someone who did not ask: only a
	// requester answers an approval, owners and admins included.
	ErrNotRequester = errors.New("approval: not a requester")
	// ErrAnswerNotOffered reports an answer the approval does not take: session
	// or always on a step (tool.ApprovalKind.Answers).
	ErrAnswerNotOffered = errors.New("approval: answer not offered")
)

// Service stores grants and approvals in the shared database and wakes the
// caller blocked on one. Safe for concurrent use.
type Service struct {
	db     *sql.DB
	events event.Sink

	now          func() time.Time
	timeout      time.Duration
	grantPattern func(tool.Approval) string

	writeMu sync.Mutex // serialises this process's writers, like store.SQLite

	mu      sync.Mutex // guards waiters; never held while waiting
	waiters map[event.ID]chan tool.Approval
}

// Option configures New.
type Option func(*Service)

// WithNow replaces the clock (tests).
func WithNow(fn func() time.Time) Option { return func(s *Service) { s.now = fn } }

// WithTimeout sets how long a tool approval stays pending (default
// DefaultTimeout). Timeout is a deny.
func WithTimeout(d time.Duration) Option { return func(s *Service) { s.timeout = d } }

// WithGrantPattern sets how an approved "session" or "always" choice narrows
// into a grant pattern: for an exec tool the exact command, "" (any argument)
// for everything else. Without it, approvals grant the whole tool.
func WithGrantPattern(fn func(tool.Approval) string) Option {
	return func(s *Service) { s.grantPattern = fn }
}

// New builds a Service over the shared handle from store.SQLite.DB().
func New(db *sql.DB, sink event.Sink, opts ...Option) *Service {
	if sink == nil {
		sink = event.Discard
	}
	s := &Service{
		db: db, events: sink, now: time.Now, timeout: DefaultTimeout,
		waiters: map[event.ID]chan tool.Approval{},
	}
	for _, o := range opts {
		o(s)
	}
	return s
}

var (
	_ tool.Approver     = (*Service)(nil)
	_ tool.GrantMatcher = (*Service)(nil)
)

// The statements are in queries/*.sql. sqlc checks them against the
// migrations and generates approvaldb from them (`just gen`).

func (s *Service) q() *approvaldb.Queries { return approvaldb.New(s.db) }

// write runs fn, one write statement, under writeMu.
func (s *Service) write(fn func(*approvaldb.Queries) error) error {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	return fn(s.q())
}

// tx runs fn in one write transaction.
func (s *Service) tx(ctx context.Context, fn func(*sql.Tx) error) error {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	if err := fn(tx); err != nil {
		_ = tx.Rollback()
		return err
	}
	return tx.Commit()
}

func ms(t time.Time) int64     { return t.UnixMilli() }
func fromMS(v int64) time.Time { return time.UnixMilli(v).UTC() }

// msRef is ms for a nullable column.
func msRef(t time.Time) *int64 {
	v := ms(t)
	return &v
}

func msPtr(v *int64) *time.Time {
	if v == nil {
		return nil
	}
	t := fromMS(*v)
	return &t
}
