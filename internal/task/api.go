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

// PauseTask pauses an active recurring task: it doesn't run until ResumeTask,
// and keeps its grants. A task that runs once is ErrOneShot, and one that is
// not active ErrNotActive. A run already going is not aborted. It doesn't check
// who asks: PauseFromTool does.
func (s *Service) PauseTask(ctx context.Context, id string) error {
	t, err := s.get(ctx, event.ID(id))
	if err != nil {
		return err
	}
	if t.Schedule.Kind.OneShot() {
		return ErrOneShot
	}
	paused, err := s.move(ctx, t.ID, StatusPaused, nil, StatusActive)
	switch {
	case err != nil:
		return err
	case !paused:
		return ErrNotActive
	}
	s.Wake()
	return nil
}

// ResumeTask arms a paused task for its next occurrence from now. The ones
// that passed during the pause are neither run nor reported as missed. A task
// that is not paused is ErrNotPaused. It doesn't check who asks: ResumeFromTool
// does.
func (s *Service) ResumeTask(ctx context.Context, id string) error {
	t, err := s.get(ctx, event.ID(id))
	if err != nil {
		return err
	}
	if t.Status != StatusPaused {
		return ErrNotPaused
	}
	_, next, err := s.validateSchedule(t.Schedule, s.now())
	if err != nil {
		return err
	}
	resumed, err := s.move(ctx, t.ID, StatusActive, &next, StatusPaused)
	switch {
	case err != nil:
		return err
	case !resumed:
		return ErrNotPaused
	}
	s.Wake()
	return nil
}

// DeleteTask removes a task in any status, and revokes its grants: an active
// one never runs again. Its session and the events of its past runs stay, so
// their traces stay readable. A run already going finishes and delivers
// nothing (OnRunFinished). It doesn't check who asks: DeleteFromTool does.
func (s *Service) DeleteTask(ctx context.Context, id string) error {
	t, err := s.get(ctx, event.ID(id))
	if err != nil {
		return err
	}
	// Grants first: if the delete fails, the task is still there to delete
	// again, and no grant outlives its row.
	if err := s.revokeGrants(ctx, t); err != nil {
		return err
	}
	if err := s.remove(ctx, t.ID); err != nil {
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

// CancelByUser cancels every active or paused task a user created and revokes
// their grants. The daemon calls it when the user is deleted: a task must not
// keep firing, or be resumed, with live grants, on behalf of someone who no
// longer exists.
func (s *Service) CancelByUser(ctx context.Context, identityID event.ID) (int, error) {
	list, err := s.query(ctx, `WHERE status IN ('active', 'paused') AND created_by = ?`, string(identityID))
	if err != nil {
		return 0, err
	}
	n := 0
	for _, t := range list {
		cancelled, err := s.move(ctx, t.ID, StatusCancelled, nil, StatusActive, StatusPaused)
		if err != nil {
			return n, err
		}
		if !cancelled {
			// It ended on its own, or was deleted, since the query.
			continue
		}
		if err := s.revokeGrants(ctx, t); err != nil {
			return n, err
		}
		n++
	}
	s.Wake()
	return n, nil
}

// MaxSteps returns the step limit of a task (0 = the agent's default, as for
// a task deleted since its run began), for the daemon to apply to the task's
// runs.
func (s *Service) MaxSteps(ctx context.Context, id event.ID) int {
	t, err := s.get(ctx, id)
	if err != nil {
		return 0
	}
	return t.MaxSteps
}

// ListFromTool returns the active and paused tasks the calling user created,
// oldest first, for a running agent: it is where the model finds the ids the
// other tools take. Nobody sees another user's tasks, and a call without a user
// sees none.
func (s *Service) ListFromTool(ctx context.Context, c tool.Call) ([]Task, error) {
	switch {
	case c.Role == "guest":
		return nil, invalid("guests cannot list tasks")
	case c.RunKind == tool.RunTask:
		return nil, invalid("a task cannot list tasks")
	case c.UserID == "":
		return nil, nil
	}
	return s.query(ctx, `WHERE status IN ('active', 'paused') AND created_by = ? ORDER BY created_at, id`, string(c.UserID))
}

// PauseFromTool pauses a task on behalf of a running agent, as PauseTask does.
// A user pauses only the tasks they created (ownTask).
//
// The signature is the one internal/tool/tools declares in Tasks.
func (s *Service) PauseFromTool(ctx context.Context, c tool.Call, id string) error {
	t, err := s.ownTask(ctx, c, id, "pause")
	if err != nil {
		return err
	}
	err = s.PauseTask(ctx, string(t.ID))
	switch {
	case errors.Is(err, ErrOneShot):
		return invalid("task %s runs one time and cannot be paused. To stop it, use task.delete", t.ID)
	case errors.Is(err, ErrNotActive):
		return invalid("task %s is not active: its status is %s", t.ID, t.Status)
	}
	return err
}

// ResumeFromTool resumes a task on behalf of a running agent, as ResumeTask
// does. A user resumes only the tasks they created (ownTask).
//
// The signature is the one internal/tool/tools declares in Tasks.
func (s *Service) ResumeFromTool(ctx context.Context, c tool.Call, id string) error {
	t, err := s.ownTask(ctx, c, id, "resume")
	if err != nil {
		return err
	}
	err = s.ResumeTask(ctx, string(t.ID))
	if errors.Is(err, ErrNotPaused) {
		return invalid("task %s is not paused: its status is %s", t.ID, t.Status)
	}
	return err
}

// DeleteFromTool deletes a task on behalf of a running agent, as DeleteTask
// does: in any status, and the traces of its runs stay. A user deletes only
// the tasks they created (ownTask).
//
// The signature is the one internal/tool/tools declares in Tasks.
func (s *Service) DeleteFromTool(ctx context.Context, c tool.Call, id string) error {
	t, err := s.ownTask(ctx, c, id, "delete")
	if err != nil {
		return err
	}
	return s.DeleteTask(ctx, string(t.ID))
}

// ownTask returns the task a running agent may pause, resume or delete (verb):
// one the calling user created. Another user's task is reported as unknown, so a
// task id tells the model nothing about other people.
func (s *Service) ownTask(ctx context.Context, c tool.Call, id, verb string) (Task, error) {
	switch {
	case c.Role == "guest":
		return Task{}, invalid("guests cannot %s tasks", verb)
	case c.RunKind == tool.RunTask:
		return Task{}, invalid("a task cannot %s a task", verb)
	}
	id = strings.TrimSpace(id)
	if id == "" {
		return Task{}, invalid("id is required")
	}
	t, err := s.get(ctx, event.ID(id))
	switch {
	case errors.Is(err, store.ErrNotFound) || err == nil && (c.UserID == "" || t.CreatedBy != c.UserID):
		return Task{}, invalid("unknown task %s", id)
	case err != nil:
		return Task{}, err
	}
	return t, nil
}
