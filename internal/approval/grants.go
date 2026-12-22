package approval

import (
	"context"
	"fmt"

	"holaclaw/internal/approval/approvaldb"
	"holaclaw/internal/event"
	"holaclaw/internal/tool"
)

// AddGrant persists g, filling ID and CreatedAt when empty. A session or
// always grant covers one person, so it needs a UserID.
func (s *Service) AddGrant(ctx context.Context, g tool.Grant) (tool.Grant, error) {
	if g.Agent == "" || g.Tool == "" {
		return tool.Grant{}, fmt.Errorf("approval: grant needs an agent and a tool")
	}
	switch g.Scope {
	case tool.GrantSession, tool.GrantAlways:
		if g.UserID == "" {
			return tool.Grant{}, fmt.Errorf("approval: a %s grant needs the person it covers", g.Scope)
		}
	case tool.GrantTask:
	default:
		return tool.Grant{}, fmt.Errorf("approval: grant scope %q is not persistable", g.Scope)
	}
	if g.ID == "" {
		g.ID = event.NewID()
	}
	if g.CreatedAt.IsZero() {
		g.CreatedAt = s.now()
	}
	err := s.write(func(q *approvaldb.Queries) error {
		return q.InsertGrant(ctx, approvaldb.InsertGrantParams{
			ID:        string(g.ID),
			Agent:     g.Agent,
			Tool:      g.Tool,
			Pattern:   g.Pattern,
			Scope:     string(g.Scope),
			SessionID: string(g.SessionID),
			TaskID:    string(g.TaskID),
			UserID:    string(g.UserID),
			CreatedBy: string(g.CreatedBy),
			CreatedAt: ms(g.CreatedAt),
		})
	})
	if err != nil {
		return tool.Grant{}, fmt.Errorf("approval: add grant: %w", err)
	}
	return g, nil
}

// ListGrants returns every grant of one agent, newest first.
func (s *Service) ListGrants(ctx context.Context, agent string) ([]tool.Grant, error) {
	return grantsFromRows(s.q().ListGrantsByAgent(ctx, agent))
}

// PersonalGrants returns the session and always grants of one person, or of
// everyone when userID is empty, newest first: what FlushGrants would delete.
func (s *Service) PersonalGrants(ctx context.Context, userID event.ID) ([]tool.Grant, error) {
	if userID == "" {
		return grantsFromRows(s.q().ListPersonalGrants(ctx))
	}
	return grantsFromRows(s.q().ListPersonalGrantsByUser(ctx, string(userID)))
}

// grantsFromRows maps the result of a list query.
func grantsFromRows(rows []approvaldb.Grant, err error) ([]tool.Grant, error) {
	if err != nil {
		return nil, fmt.Errorf("approval: list grants: %w", err)
	}
	var out []tool.Grant
	for _, r := range rows {
		out = append(out, grantFromRow(r))
	}
	return out, nil
}

// RevokeGrant deletes one grant. Revoking an unknown grant is not an error.
func (s *Service) RevokeGrant(ctx context.Context, id event.ID) error {
	err := s.write(func(q *approvaldb.Queries) error { return q.DeleteGrant(ctx, string(id)) })
	if err != nil {
		return fmt.Errorf("approval: revoke grant: %w", err)
	}
	return nil
}

// FlushGrants deletes the session and always grants of one person, or of
// everyone when userID is empty, and reports how many went. Task grants stay:
// they belong to their task and go with it.
func (s *Service) FlushGrants(ctx context.Context, userID event.ID) (int, error) {
	var n int64
	err := s.write(func(q *approvaldb.Queries) (err error) {
		if userID == "" {
			n, err = q.DeletePersonalGrants(ctx)
		} else {
			n, err = q.DeletePersonalGrantsByUser(ctx, string(userID))
		}
		return err
	})
	if err != nil {
		return 0, fmt.Errorf("approval: flush grants: %w", err)
	}
	return int(n), nil
}

// MatchGrant reports whether a persisted grant covers this call. A grant
// matches when the tool name is equal, the scope reaches this call (always:
// any session of the agent, for userID; session: the same session, for
// userID; task: the same task) and the pattern covers the call's command. The
// scope and the person are filtered in the query, so a newer grant of someone
// else never hides an older one that matches. A query failure reports no
// match: grants only ever relax a decision, so failing closed means asking the
// human.
func (s *Service) MatchGrant(ctx context.Context, agent, toolName, sessionID, taskID, userID, pattern string) (tool.Grant, bool) {
	rows, err := s.q().ListMatchingGrants(ctx, approvaldb.ListMatchingGrantsParams{
		Agent: agent, Tool: toolName, UserID: userID, SessionID: sessionID, TaskID: taskID,
	})
	if err != nil {
		return tool.Grant{}, false
	}
	for _, r := range rows {
		g := grantFromRow(r)
		if g.Pattern != "" && !tool.MatchCommand(g.Pattern, pattern) {
			continue
		}
		return g, true
	}
	return tool.Grant{}, false
}

// grantFromRow maps a generated row to a Grant.
func grantFromRow(r approvaldb.Grant) tool.Grant {
	return tool.Grant{
		ID:        event.ID(r.ID),
		Agent:     r.Agent,
		Tool:      r.Tool,
		Pattern:   r.Pattern,
		Scope:     tool.GrantScope(r.Scope),
		SessionID: event.ID(r.SessionID),
		TaskID:    event.ID(r.TaskID),
		UserID:    event.ID(r.UserID),
		CreatedBy: event.ID(r.CreatedBy),
		CreatedAt: fromMS(r.CreatedAt),
	}
}
