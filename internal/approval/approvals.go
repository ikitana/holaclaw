package approval

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"holaclaw/internal/event"
	"holaclaw/internal/tool"
)

// approvalColumns are the columns insert writes and scanApproval reads.
const approvalColumns = `id, kind, status, trace_id, session_id, agent, tool, call_id, step_kind, summary, args,
	guard_score, guard_label, choice, resolved_by, created_at, expires_at, resolved_at`

// selectColumns adds the requesters, comma-separated: ids are ULIDs.
const selectColumns = approvalColumns + `, COALESCE((SELECT group_concat(identity_id, ',')
	FROM approval_requesters WHERE approval_id = approvals.id), '')`

// requestedAttrs is the attrs object of approval.requested. It never carries
// the raw arguments: only a capped excerpt, because arguments are model output
// and events are exported. The guard's verdict is there when it gave one.
type requestedAttrs struct {
	ID         event.ID          `json:"id"`
	Kind       tool.ApprovalKind `json:"kind"`
	ParentTool string            `json:"parent_tool,omitempty"` // step only
	StepKind   string            `json:"step_kind,omitempty"`
	CallID     string            `json:"call_id,omitempty"`
	Answers    []string          `json:"answers"`
	Tool       string            `json:"tool,omitempty"`
	Summary    string            `json:"summary,omitempty"`
	SessionID  event.ID          `json:"session_id,omitempty"`
	Args       string            `json:"args_excerpt,omitempty"`
	GuardScore *float64          `json:"guard_score,omitempty"`
	GuardLabel tool.GuardLabel   `json:"guard_label,omitempty"`
	ExpiresAt  time.Time         `json:"expires_at"`
}

// resolvedAttrs is the attrs object of approval.resolved.
type resolvedAttrs struct {
	ID         event.ID            `json:"id"`
	Kind       tool.ApprovalKind   `json:"kind"`
	ParentTool string              `json:"parent_tool,omitempty"` // step only
	StepKind   string              `json:"step_kind,omitempty"`
	CallID     string              `json:"call_id,omitempty"`
	Tool       string              `json:"tool,omitempty"`
	Status     tool.ApprovalStatus `json:"status"`
	Choice     tool.GrantScope     `json:"choice,omitempty"`
	ResolvedBy event.ID            `json:"resolved_by,omitempty"`
	SessionID  event.ID            `json:"session_id,omitempty"`
}

// insert writes a pending approval, filling the identity and lifetime fields,
// capping the stored arguments, and emitting the request event.
func (s *Service) insert(ctx context.Context, a tool.Approval) (tool.Approval, error) {
	if a.ID == "" {
		a.ID = event.NewID()
	}
	a.Status = tool.ApprovalPending
	a.ResolvedAt, a.ResolvedBy, a.Choice = nil, "", ""
	if a.CreatedAt.IsZero() {
		a.CreatedAt = s.now()
	}
	if a.ExpiresAt.IsZero() {
		a.ExpiresAt = a.CreatedAt.Add(s.timeout)
	}
	if a.Kind == "" {
		a.Kind = tool.ApprovalTool
	}
	a.Answers = a.Kind.Answers()
	a.Args = tool.Cap(a.Args, tool.MaxApprovalArgs)
	a.Requesters = requesters(a.Requesters)

	err := s.tx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `INSERT INTO approvals (`+approvalColumns+`)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, '', '', ?, ?, NULL)`,
			string(a.ID), string(a.Kind), string(a.Status), string(a.TraceID), string(a.SessionID),
			a.Agent, a.Tool, a.CallID, a.StepKind, a.Summary, a.Args, a.GuardScore, a.GuardLabel,
			ms(a.CreatedAt), ms(a.ExpiresAt)); err != nil {
			return err
		}
		for _, id := range a.Requesters {
			if _, err := tx.ExecContext(ctx, `INSERT INTO approval_requesters (approval_id, identity_id)
				VALUES (?, ?)`, string(a.ID), string(id)); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return tool.Approval{}, fmt.Errorf("approval: insert: %w", err)
	}

	s.events.Emit(ctx, event.New(event.ApprovalRequested, a.TraceID, a.SessionID, "", requestedAttrs{
		ID: a.ID, Kind: a.Kind, ParentTool: parentTool(a), StepKind: a.StepKind, CallID: a.CallID,
		Answers: a.Answers, Tool: a.Tool, Summary: a.Summary,
		SessionID: a.SessionID, Args: a.Args,
		GuardScore: a.GuardScore, GuardLabel: a.GuardLabel, ExpiresAt: a.ExpiresAt.UTC(),
	}))
	return a, nil
}

// Request implements tool.Approver: it records a pending approval and blocks
// until a human resolves it, it expires (timeout = deny) or ctx ends. Only the
// calling session suspends — the wait is on a per-approval channel and no lock
// is held meanwhile.
func (s *Service) Request(ctx context.Context, a tool.Approval) (tool.Approval, error) {
	if a.ID == "" {
		a.ID = event.NewID()
	}
	// Registering the waiter before the row exists closes the window where a
	// very fast Resolve would find nobody to wake.
	ch := make(chan tool.Approval, 1)
	s.mu.Lock()
	s.waiters[a.ID] = ch
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		delete(s.waiters, a.ID)
		s.mu.Unlock()
	}()

	a, err := s.insert(ctx, a)
	if err != nil {
		return tool.Approval{}, err
	}
	// Nobody may answer it (a session whose user is gone):
	// waiting out the timeout would only hold the turn. It stays on record.
	if len(a.Requesters) == 0 {
		return s.close(context.WithoutCancel(ctx), a, tool.ApprovalDenied, NoRequester), nil
	}

	// Measured against the injected clock so a test can shorten the wait.
	timer := time.NewTimer(a.ExpiresAt.Sub(s.now()))
	defer timer.Stop()
	select {
	case out := <-ch:
		return out, nil
	case <-timer.C:
		return s.close(context.WithoutCancel(ctx), a, tool.ApprovalExpired, "system:expired"), nil
	case <-ctx.Done():
		out := s.close(context.WithoutCancel(ctx), a, tool.ApprovalDenied, "system:cancelled")
		return out, ctx.Err()
	}
}

// close ends a pending approval without a human: expiry or a cancelled run. A
// decision that landed in the meantime wins, so the stored row is returned.
func (s *Service) close(ctx context.Context, a tool.Approval, status tool.ApprovalStatus, by event.ID) tool.Approval {
	now := s.now()
	res, err := s.exec(ctx, `UPDATE approvals SET status = ?, resolved_by = ?, resolved_at = ?
		WHERE id = ? AND status = 'pending'`, string(status), string(by), ms(now), string(a.ID))
	if err == nil {
		if n, _ := res.RowsAffected(); n == 0 {
			if stored, err := s.Get(ctx, a.ID); err == nil {
				return stored
			}
			return a
		}
	}
	a.Status, a.ResolvedBy, a.ResolvedAt = status, by, &now
	s.emitResolved(ctx, a)
	return a
}

// Resolve records the decision of by, who must be one of the approval's
// requesters (ErrNotRequester otherwise, whatever their role). The UPDATE is
// the serialisation point: a second call on the same approval returns
// ErrNotPending and changes nothing. Approving with scope session or always
// also persists the grant that will answer by's next identical call without
// asking. The scope must be one of the approval's Answers (ErrAnswerNotOffered
// otherwise): a step takes only once, so it never becomes a grant.
func (s *Service) Resolve(ctx context.Context, id event.ID, approve bool, choice tool.GrantScope, by event.ID) (tool.Approval, error) {
	status := tool.ApprovalDenied
	if approve {
		status = tool.ApprovalApproved
		if choice == "" {
			choice = tool.GrantOnce
		}
		if choice != tool.GrantOnce {
			a, err := s.Get(ctx, id)
			switch {
			case err != nil:
				return tool.Approval{}, err
			case !slices.Contains(a.Requesters, by):
				return tool.Approval{}, ErrNotRequester
			case a.Status != tool.ApprovalPending:
				return tool.Approval{}, ErrNotPending
			case !slices.Contains(a.Answers, string(choice)):
				return tool.Approval{}, ErrAnswerNotOffered
			}
		}
	} else {
		choice = ""
	}
	now := s.now()
	res, err := s.exec(ctx, `UPDATE approvals SET status = ?, choice = ?, resolved_by = ?, resolved_at = ?
		WHERE id = ? AND status = 'pending' AND EXISTS (SELECT 1 FROM approval_requesters
			WHERE approval_id = approvals.id AND identity_id = ?)`,
		string(status), string(choice), string(by), ms(now), string(id), string(by))
	if err != nil {
		return tool.Approval{}, fmt.Errorf("approval: resolve: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		a, err := s.Get(ctx, id)
		if err != nil {
			return tool.Approval{}, err
		}
		if !slices.Contains(a.Requesters, by) {
			return tool.Approval{}, ErrNotRequester
		}
		return tool.Approval{}, ErrNotPending
	}
	a, err := s.Get(ctx, id)
	if err != nil {
		return tool.Approval{}, err
	}

	if approve && (choice == tool.GrantSession || choice == tool.GrantAlways) {
		pattern := ""
		if s.grantPattern != nil {
			pattern = s.grantPattern(a)
		}
		g := tool.Grant{
			Agent: a.Agent, Tool: a.Tool, Pattern: pattern,
			Scope: choice, UserID: by, CreatedBy: by, CreatedAt: now,
		}
		if choice == tool.GrantSession {
			g.SessionID = a.SessionID
		}
		if _, err := s.AddGrant(ctx, g); err != nil {
			return tool.Approval{}, err
		}
	}

	// Trace first, then wake the blocked caller: the trace must show the
	// resolution before anything the resumed turn does.
	s.emitResolved(ctx, a)
	s.mu.Lock()
	ch, waiting := s.waiters[id]
	s.mu.Unlock()
	if waiting {
		select {
		case ch <- a:
		default:
		}
	}
	return a, nil
}

func (s *Service) emitResolved(ctx context.Context, a tool.Approval) {
	s.events.Emit(ctx, event.New(event.ApprovalResolved, a.TraceID, a.SessionID, "", resolvedAttrs{
		ID: a.ID, Kind: a.Kind, ParentTool: parentTool(a), StepKind: a.StepKind, CallID: a.CallID,
		Tool: a.Tool, Status: a.Status,
		Choice: a.Choice, ResolvedBy: a.ResolvedBy, SessionID: a.SessionID,
	}))
}

// Get returns one approval by id.
func (s *Service) Get(ctx context.Context, id event.ID) (tool.Approval, error) {
	row := s.db.QueryRowContext(ctx, `SELECT `+selectColumns+` FROM approvals WHERE id = ?`, string(id))
	a, err := scanApproval(row)
	if errors.Is(err, sql.ErrNoRows) {
		return tool.Approval{}, ErrNotFound
	}
	if err != nil {
		return tool.Approval{}, fmt.Errorf("approval: get: %w", err)
	}
	return a, nil
}

// Status is which approvals List returns.
type Status string

const (
	Pending  Status = "pending"  // still waiting for an answer
	Resolved Status = "resolved" // approved, denied or expired
	All      Status = "all"
)

// Filter narrows List.
type Filter struct {
	// Requester keeps the approvals one person asked for; empty keeps all.
	Requester event.ID
	// Status defaults to Pending.
	Status Status
	// Limit keeps the newest Limit approvals; 0 keeps them all.
	Limit int
}

// where is the WHERE clause f selects, over the approvals table.
func (f Filter) where() (sqlFragment, []any, error) {
	q := sqlFragment(`1 = 1`)
	var args []any
	switch f.Status {
	case "", Pending:
		q += ` AND status = 'pending'`
	case Resolved:
		q += ` AND status != 'pending'`
	case All:
	default:
		return "", nil, fmt.Errorf("unknown status %q", f.Status)
	}
	if f.Requester != "" {
		q += ` AND id IN (SELECT approval_id FROM approval_requesters WHERE identity_id = ?)`
		args = append(args, string(f.Requester))
	}
	return q, args, nil
}

// List returns the approvals f selects, the newest Limit of them, oldest
// first.
func (s *Service) List(ctx context.Context, f Filter) ([]tool.Approval, error) {
	where, args, err := f.where()
	if err != nil {
		return nil, fmt.Errorf("approval: list: %w", err)
	}
	q := `SELECT ` + selectColumns + ` FROM approvals WHERE ` + string(where) + ` ORDER BY created_at DESC, id DESC`
	if f.Limit > 0 {
		q += ` LIMIT ?`
		args = append(args, f.Limit)
	}
	rows, err := s.db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, fmt.Errorf("approval: list: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var out []tool.Approval
	for rows.Next() {
		a, err := scanApproval(rows)
		if err != nil {
			return nil, fmt.Errorf("approval: list: %w", err)
		}
		out = append(out, a)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("approval: list: %w", err)
	}
	slices.Reverse(out)
	return out, nil
}

// Count is how many approvals f selects, Limit aside.
func (s *Service) Count(ctx context.Context, f Filter) (int, error) {
	where, args, err := f.where()
	if err != nil {
		return 0, fmt.Errorf("approval: count: %w", err)
	}
	var n int
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM approvals WHERE `+string(where), args...).Scan(&n); err != nil {
		return 0, fmt.Errorf("approval: count: %w", err)
	}
	return n, nil
}

// ExpireStale is called at startup. Every pending approval lost its waiter when
// the process died, so it can never be answered: timeout = deny.
func (s *Service) ExpireStale(ctx context.Context) (int, error) {
	res, err := s.exec(ctx, `UPDATE approvals SET status = 'expired', resolved_by = 'system:restart',
		resolved_at = ? WHERE status = 'pending'`, ms(s.now()))
	if err != nil {
		return 0, fmt.Errorf("approval: expire stale: %w", err)
	}
	n, _ := res.RowsAffected()
	return int(n), nil
}

// requesters drops empty and repeated ids, keeping the order.
func requesters(ids []event.ID) []event.ID {
	var out []event.ID
	for _, id := range ids {
		if id != "" && !slices.Contains(out, id) {
			out = append(out, id)
		}
	}
	return out
}

func scanApproval(sc interface{ Scan(...any) error }) (tool.Approval, error) {
	var a tool.Approval
	var id, kind, status, trace, session, choice, by, reqs string
	var created, expires int64
	var resolved sql.NullInt64
	var score sql.NullFloat64
	if err := sc.Scan(&id, &kind, &status, &trace, &session, &a.Agent, &a.Tool, &a.CallID, &a.StepKind, &a.Summary, &a.Args,
		&score, &a.GuardLabel, &choice, &by, &created, &expires, &resolved, &reqs); err != nil {
		return tool.Approval{}, err
	}
	if score.Valid {
		a.GuardScore = &score.Float64
	}
	if reqs != "" {
		for _, r := range strings.Split(reqs, ",") {
			a.Requesters = append(a.Requesters, event.ID(r))
		}
		slices.Sort(a.Requesters)
	}
	a.ID, a.Status = event.ID(id), tool.ApprovalStatus(status)
	a.Kind = tool.ApprovalKind(kind)
	a.Answers = a.Kind.Answers()
	a.TraceID, a.SessionID = event.ID(trace), event.ID(session)
	a.Choice, a.ResolvedBy = tool.GrantScope(choice), event.ID(by)
	a.CreatedAt, a.ExpiresAt, a.ResolvedAt = fromMS(created), fromMS(expires), nullMS(resolved)
	return a, nil
}

// parentTool is the tool whose call a step belongs to, empty for a tool
// approval.
func parentTool(a tool.Approval) string {
	if a.Kind == tool.ApprovalStep {
		return a.Tool
	}
	return ""
}
