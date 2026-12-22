package approval

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"holaclaw/internal/approval/approvaldb"
	"holaclaw/internal/event"
	"holaclaw/internal/tool"
)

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
		q := approvaldb.New(tx)
		if err := q.InsertApproval(ctx, approvaldb.InsertApprovalParams{
			ID:         string(a.ID),
			Kind:       string(a.Kind),
			Status:     string(a.Status),
			TraceID:    string(a.TraceID),
			SessionID:  string(a.SessionID),
			Agent:      a.Agent,
			Tool:       a.Tool,
			CallID:     a.CallID,
			StepKind:   a.StepKind,
			Summary:    a.Summary,
			Args:       a.Args,
			GuardScore: a.GuardScore,
			GuardLabel: string(a.GuardLabel),
			CreatedAt:  ms(a.CreatedAt),
			ExpiresAt:  ms(a.ExpiresAt),
		}); err != nil {
			return err
		}
		for _, id := range a.Requesters {
			if err := q.InsertApprovalRequester(ctx, approvaldb.InsertApprovalRequesterParams{
				ApprovalID: string(a.ID), IdentityID: string(id),
			}); err != nil {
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
	var n int64
	err := s.write(func(q *approvaldb.Queries) (err error) {
		n, err = q.CloseApproval(ctx, approvaldb.CloseApprovalParams{
			Status: string(status), ResolvedBy: string(by), ResolvedAt: msRef(now), ID: string(a.ID),
		})
		return err
	})
	if err == nil {
		if n == 0 {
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
	var n int64
	err := s.write(func(q *approvaldb.Queries) (err error) {
		n, err = q.ResolveApproval(ctx, approvaldb.ResolveApprovalParams{
			Status: string(status), Choice: string(choice), ResolvedBy: string(by),
			ResolvedAt: msRef(now), ID: string(id),
		})
		return err
	})
	if err != nil {
		return tool.Approval{}, fmt.Errorf("approval: resolve: %w", err)
	}
	if n == 0 {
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
	r, err := s.q().GetApproval(ctx, string(id))
	if errors.Is(err, sql.ErrNoRows) {
		return tool.Approval{}, ErrNotFound
	}
	if err != nil {
		return tool.Approval{}, fmt.Errorf("approval: get: %w", err)
	}
	return fromRow(r.Approval, r.Requesters), nil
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

// requester is the optional requester of a statement that takes one.
func (f Filter) requester() *string {
	if f.Requester == "" {
		return nil
	}
	r := string(f.Requester)
	return &r
}

// List returns the approvals f selects, the newest Limit of them, oldest
// first.
func (s *Service) List(ctx context.Context, f Filter) ([]tool.Approval, error) {
	// A negative LIMIT keeps every row.
	limit := int64(-1)
	if f.Limit > 0 {
		limit = int64(f.Limit)
	}
	q, by := s.q(), string(f.Requester)
	var out []tool.Approval
	var err error
	switch {
	case f.Status == "" || f.Status == Pending:
		var rows []approvaldb.ListPendingApprovalsRow
		rows, err = q.ListPendingApprovals(ctx, approvaldb.ListPendingApprovalsParams{Requester: f.requester(), MaxRows: limit})
		for _, r := range rows {
			out = append(out, fromRow(r.Approval, r.Requesters))
		}
	case f.Status == Resolved && by == "":
		var rows []approvaldb.ListResolvedApprovalsRow
		rows, err = q.ListResolvedApprovals(ctx, limit)
		for _, r := range rows {
			out = append(out, fromRow(r.Approval, r.Requesters))
		}
	case f.Status == Resolved:
		var rows []approvaldb.ListResolvedApprovalsByRequesterRow
		rows, err = q.ListResolvedApprovalsByRequester(ctx, approvaldb.ListResolvedApprovalsByRequesterParams{Requester: by, MaxRows: limit})
		for _, r := range rows {
			out = append(out, fromRow(r.Approval, r.Requesters))
		}
	case f.Status == All && by == "":
		var rows []approvaldb.ListAllApprovalsRow
		rows, err = q.ListAllApprovals(ctx, limit)
		for _, r := range rows {
			out = append(out, fromRow(r.Approval, r.Requesters))
		}
	case f.Status == All:
		var rows []approvaldb.ListAllApprovalsByRequesterRow
		rows, err = q.ListAllApprovalsByRequester(ctx, approvaldb.ListAllApprovalsByRequesterParams{Requester: by, MaxRows: limit})
		for _, r := range rows {
			out = append(out, fromRow(r.Approval, r.Requesters))
		}
	default:
		err = fmt.Errorf("unknown status %q", f.Status)
	}
	if err != nil {
		return nil, fmt.Errorf("approval: list: %w", err)
	}
	slices.Reverse(out)
	return out, nil
}

// Count is how many approvals f selects, Limit aside.
func (s *Service) Count(ctx context.Context, f Filter) (int, error) {
	q, by := s.q(), string(f.Requester)
	var n int64
	var err error
	switch {
	case f.Status == "" || f.Status == Pending:
		n, err = q.CountPendingApprovals(ctx, f.requester())
	case f.Status == Resolved && by == "":
		n, err = q.CountResolvedApprovals(ctx)
	case f.Status == Resolved:
		n, err = q.CountResolvedApprovalsByRequester(ctx, by)
	case f.Status == All && by == "":
		n, err = q.CountAllApprovals(ctx)
	case f.Status == All:
		n, err = q.CountAllApprovalsByRequester(ctx, by)
	default:
		err = fmt.Errorf("unknown status %q", f.Status)
	}
	if err != nil {
		return 0, fmt.Errorf("approval: count: %w", err)
	}
	return int(n), nil
}

// ExpireStale is called at startup. Every pending approval lost its waiter when
// the process died, so it can never be answered: timeout = deny.
func (s *Service) ExpireStale(ctx context.Context) (int, error) {
	var n int64
	err := s.write(func(q *approvaldb.Queries) (err error) {
		n, err = q.ExpirePendingApprovals(ctx, msRef(s.now()))
		return err
	})
	if err != nil {
		return 0, fmt.Errorf("approval: expire stale: %w", err)
	}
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

// fromRow maps a generated row and its requesters, comma-separated, to an
// Approval.
func fromRow(r approvaldb.Approval, reqs string) tool.Approval {
	a := tool.Approval{
		ID:         event.ID(r.ID),
		Kind:       tool.ApprovalKind(r.Kind),
		Status:     tool.ApprovalStatus(r.Status),
		TraceID:    event.ID(r.TraceID),
		SessionID:  event.ID(r.SessionID),
		Agent:      r.Agent,
		Tool:       r.Tool,
		CallID:     r.CallID,
		StepKind:   r.StepKind,
		Summary:    r.Summary,
		Args:       r.Args,
		GuardScore: r.GuardScore,
		GuardLabel: tool.GuardLabel(r.GuardLabel),
		Choice:     tool.GrantScope(r.Choice),
		ResolvedBy: event.ID(r.ResolvedBy),
		CreatedAt:  fromMS(r.CreatedAt),
		ExpiresAt:  fromMS(r.ExpiresAt),
		ResolvedAt: msPtr(r.ResolvedAt),
	}
	a.Answers = a.Kind.Answers()
	if reqs != "" {
		for _, id := range strings.Split(reqs, ",") {
			a.Requesters = append(a.Requesters, event.ID(id))
		}
		slices.Sort(a.Requesters)
	}
	return a
}

// parentTool is the tool whose call a step belongs to, empty for a tool
// approval.
func parentTool(a tool.Approval) string {
	if a.Kind == tool.ApprovalStep {
		return a.Tool
	}
	return ""
}
