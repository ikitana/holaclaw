package task

import (
	"context"
	"errors"
	"strings"
	"time"

	"holaclaw/internal/api/gen"
	"holaclaw/internal/event"
	"holaclaw/internal/store"
	"holaclaw/internal/tool"
)

// ListTasks returns every task, newest first.
func (s *Service) ListTasks(ctx context.Context) ([]gen.Task, error) {
	rows, err := s.query(ctx, `ORDER BY created_at DESC, id DESC`)
	if err != nil {
		return nil, err
	}
	out := make([]gen.Task, 0, len(rows))
	for _, t := range rows {
		if err := s.loadGrants(ctx, &t); err != nil {
			return nil, err
		}
		out = append(out, toWire(t))
	}
	return out, nil
}

// GetTask returns one task.
func (s *Service) GetTask(ctx context.Context, id string) (gen.Task, error) {
	t, err := s.get(ctx, event.ID(id))
	if err != nil {
		return gen.Task{}, err
	}
	if err := s.loadGrants(ctx, &t); err != nil {
		return gen.Task{}, err
	}
	return toWire(t), nil
}

// DeleteTask cancels a task and revokes its grants. The row stays: the trace
// of its past runs refers to it (docs/traceability.md). It doesn't check who
// asks: CancelFromTool does.
func (s *Service) DeleteTask(ctx context.Context, id string) error {
	t, err := s.get(ctx, event.ID(id))
	if err != nil {
		return err
	}
	if err := s.setStatus(ctx, t.ID, StatusCancelled); err != nil {
		return err
	}
	if err := s.revokeGrants(ctx, t); err != nil {
		return err
	}
	s.Wake()
	return nil
}

// loadGrants mirrors the task's grant set onto the row for the wire type.
func (s *Service) loadGrants(ctx context.Context, t *Task) error {
	if s.d.Grants == nil {
		return nil
	}
	all, err := s.d.Grants.ListGrants(ctx, t.Agent)
	if err != nil {
		return err
	}
	t.Grants = nil
	for _, g := range all {
		if g.Scope == tool.GrantTask && g.TaskID == t.ID {
			t.Grants = append(t.Grants, g.Tool)
		}
	}
	return nil
}

func (s *Service) revokeGrants(ctx context.Context, t Task) error {
	if s.d.Grants == nil {
		return nil
	}
	all, err := s.d.Grants.ListGrants(ctx, t.Agent)
	if err != nil {
		return err
	}
	for _, g := range all {
		if g.Scope == tool.GrantTask && g.TaskID == t.ID {
			if err := s.d.Grants.RevokeGrant(ctx, g.ID); err != nil {
				return err
			}
		}
	}
	return nil
}

// toWire renders a task as the API type.
func toWire(t Task) gen.Task {
	schedule := map[string]any{"kind": string(t.Schedule.Kind)}
	switch t.Schedule.Kind {
	case ScheduleCron:
		schedule["cron"] = t.Schedule.Cron
	case ScheduleAt:
		schedule["at"] = t.Schedule.At.UTC()
	}
	delivery := map[string]any{"kind": string(t.Target.Kind)}
	if t.Target.SessionID != "" {
		delivery["session_id"] = string(t.Target.SessionID)
	}
	out := gen.Task{
		Id: string(t.ID), Agent: t.Agent, Prompt: t.Prompt, Schedule: schedule,
		Delivery: &delivery, Status: gen.TaskStatus(t.Status), CreatedAt: t.CreatedAt.UTC(),
		NextRun: utcPtr(t.NextRun), LastRun: utcPtr(t.LastRun),
	}
	if t.Name != "" {
		out.Name = &t.Name
	}
	if t.Missed != "" {
		m := string(t.Missed)
		out.Missed = &m
	}
	if t.LastTraceID != "" {
		id := string(t.LastTraceID)
		out.LastTraceId = &id
	}
	if len(t.Grants) > 0 {
		g := t.Grants
		out.Grants = &g
	}
	return out
}

func utcPtr(t *time.Time) *time.Time {
	if t == nil {
		return nil
	}
	u := t.UTC()
	return &u
}

// CancelByUser cancels every active task a user created and revokes their
// grants. The daemon calls it when the user is deleted: a task must not keep
// firing, with live grants, on behalf of someone who no longer exists.
func (s *Service) CancelByUser(ctx context.Context, identityID event.ID) (int, error) {
	rows, err := s.d.DB.QueryContext(ctx, `SELECT id FROM tasks WHERE created_by = ? AND status = 'active'`, string(identityID))
	if err != nil {
		return 0, err
	}
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			_ = rows.Close()
			return 0, err
		}
		ids = append(ids, id)
	}
	if err := rows.Close(); err != nil {
		return 0, err
	}
	for _, id := range ids {
		if err := s.DeleteTask(ctx, id); err != nil {
			return 0, err
		}
	}
	return len(ids), nil
}

// MaxSteps returns the step limit of a task (0 = the agent's default), for
// the daemon to apply to the task's runs.
func (s *Service) MaxSteps(ctx context.Context, id event.ID) int {
	t, err := s.get(ctx, id)
	if err != nil {
		return 0
	}
	return t.MaxSteps
}

// ListFromTool returns the active tasks the calling user created, oldest
// first, for a running agent: the ids `task.cancel` takes. Nobody sees another
// user's tasks, and a call without a user sees none.
func (s *Service) ListFromTool(ctx context.Context, c tool.Call) ([]Task, error) {
	switch {
	case c.Role == "guest":
		return nil, invalid("guests cannot list tasks")
	case c.RunKind == tool.RunTask:
		return nil, invalid("a task cannot list tasks")
	case c.UserID == "":
		return nil, nil
	}
	return s.query(ctx, `WHERE status = 'active' AND created_by = ? ORDER BY created_at, id`, string(c.UserID))
}

// CancelFromTool cancels a task on behalf of a running agent. A user cancels
// only the tasks they created, and another user's task is reported as
// unknown, so a task id tells the model nothing about other people.
//
// The signature is the one internal/tool/tools declares in Tasks.
func (s *Service) CancelFromTool(ctx context.Context, c tool.Call, id string) error {
	switch {
	case c.Role == "guest":
		return invalid("guests cannot cancel tasks")
	case c.RunKind == tool.RunTask:
		return invalid("a task cannot cancel a task")
	}
	id = strings.TrimSpace(id)
	if id == "" {
		return invalid("id is required")
	}
	t, err := s.get(ctx, event.ID(id))
	switch {
	case errors.Is(err, store.ErrNotFound) || err == nil && (c.UserID == "" || t.CreatedBy != c.UserID):
		return invalid("unknown task %s", id)
	case err != nil:
		return err
	case t.Status != StatusActive:
		return invalid("task %s is already %s", id, t.Status)
	}
	return s.DeleteTask(ctx, id)
}
