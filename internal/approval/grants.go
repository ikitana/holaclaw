package approval

import (
	"context"
	"fmt"

	"holaclaw/internal/event"
	"holaclaw/internal/tool"
)

const grantColumns = `id, agent, tool, pattern, scope, session_id, task_id, user_id, created_by, created_at`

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
	_, err := s.exec(ctx, `INSERT INTO grants (`+grantColumns+`) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		string(g.ID), g.Agent, g.Tool, g.Pattern, string(g.Scope),
		string(g.SessionID), string(g.TaskID), string(g.UserID), string(g.CreatedBy), ms(g.CreatedAt))
	if err != nil {
		return tool.Grant{}, fmt.Errorf("approval: add grant: %w", err)
	}
	return g, nil
}

// ListGrants returns every grant of one agent, newest first.
func (s *Service) ListGrants(ctx context.Context, agent string) ([]tool.Grant, error) {
	return s.queryGrants(ctx, `agent = ?`, agent)
}

// PersonalGrants returns the session and always grants of one person, or of
// everyone when userID is empty, newest first: what FlushGrants would delete.
func (s *Service) PersonalGrants(ctx context.Context, userID event.ID) ([]tool.Grant, error) {
	where, args := sqlFragment(`scope IN ('session','always')`), []any(nil)
	if userID != "" {
		where, args = where+` AND user_id = ?`, []any{string(userID)}
	}
	return s.queryGrants(ctx, where, args...)
}

// queryGrants returns the grants that match where, newest first.
func (s *Service) queryGrants(ctx context.Context, where sqlFragment, args ...any) ([]tool.Grant, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT `+grantColumns+` FROM grants WHERE `+string(where)+` ORDER BY created_at DESC, id DESC`, args...)
	if err != nil {
		return nil, fmt.Errorf("approval: list grants: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var out []tool.Grant
	for rows.Next() {
		g, err := scanGrant(rows)
		if err != nil {
			return nil, fmt.Errorf("approval: list grants: %w", err)
		}
		out = append(out, g)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("approval: list grants: %w", err)
	}
	return out, nil
}

// RevokeGrant deletes one grant. Revoking an unknown grant is not an error.
func (s *Service) RevokeGrant(ctx context.Context, id event.ID) error {
	if _, err := s.exec(ctx, `DELETE FROM grants WHERE id = ?`, string(id)); err != nil {
		return fmt.Errorf("approval: revoke grant: %w", err)
	}
	return nil
}

// FlushGrants deletes the session and always grants of one person, or of
// everyone when userID is empty, and reports how many went. Task grants stay:
// they belong to their task and go with it.
func (s *Service) FlushGrants(ctx context.Context, userID event.ID) (int, error) {
	q, args := `DELETE FROM grants WHERE scope IN ('session','always')`, []any(nil)
	if userID != "" {
		q, args = q+` AND user_id = ?`, []any{string(userID)}
	}
	res, err := s.exec(ctx, q, args...)
	if err != nil {
		return 0, fmt.Errorf("approval: flush grants: %w", err)
	}
	n, _ := res.RowsAffected()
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
	rows, err := s.db.QueryContext(ctx, `SELECT `+grantColumns+` FROM grants
		WHERE agent = ?1 AND tool = ?2 AND (
			(scope = 'always' AND ?3 != '' AND user_id = ?3) OR
			(scope = 'session' AND ?3 != '' AND user_id = ?3 AND ?4 != '' AND session_id = ?4) OR
			(scope = 'task' AND ?5 != '' AND task_id = ?5))
		ORDER BY created_at DESC, id DESC`,
		agent, toolName, userID, sessionID, taskID)
	if err != nil {
		return tool.Grant{}, false
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		g, err := scanGrant(rows)
		if err != nil {
			return tool.Grant{}, false
		}
		if g.Pattern != "" && !tool.MatchCommand(g.Pattern, pattern) {
			continue
		}
		return g, true
	}
	return tool.Grant{}, false
}

func scanGrant(sc interface{ Scan(...any) error }) (tool.Grant, error) {
	var g tool.Grant
	var id, scope, session, task, user, by string
	var created int64
	if err := sc.Scan(&id, &g.Agent, &g.Tool, &g.Pattern, &scope, &session, &task, &user, &by, &created); err != nil {
		return tool.Grant{}, err
	}
	g.ID, g.Scope = event.ID(id), tool.GrantScope(scope)
	g.SessionID, g.TaskID, g.UserID, g.CreatedBy = event.ID(session), event.ID(task), event.ID(user), event.ID(by)
	g.CreatedAt = fromMS(created)
	return g, nil
}
