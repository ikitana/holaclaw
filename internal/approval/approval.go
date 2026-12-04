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

	"holaclaw/internal/event"
	"holaclaw/internal/tool"
)

// DefaultTimeout is how long a tool approval stays pending. It holds a turn
// open, so it is short.
const DefaultTimeout = 5 * time.Minute

// sqlFragment is a piece of SQL a query is built from. Being its own type
// keeps it to constants: a literal converts, a string variable built from
// input does not. Values always go in as arguments.
type sqlFragment string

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

func (s *Service) exec(ctx context.Context, q string, args ...any) (sql.Result, error) {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	return s.db.ExecContext(ctx, q, args...)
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
func nullMS(v sql.NullInt64) *time.Time {
	if !v.Valid {
		return nil
	}
	t := fromMS(v.Int64)
	return &t
}
