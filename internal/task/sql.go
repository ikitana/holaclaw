package task

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"holaclaw/internal/event"
	"holaclaw/internal/store"
	"holaclaw/internal/task/taskdb"
)

// The statements are in queries/*.sql. sqlc checks them against the
// migrations and generates taskdb from them (`just gen`).

func ms(t time.Time) int64     { return t.UnixMilli() }
func fromMS(v int64) time.Time { return time.UnixMilli(v).UTC() }

// msRef is ms for a nullable column.
func msRef(t time.Time) *int64 {
	v := ms(t)
	return &v
}

func nullMS(t *time.Time) *int64 {
	if t == nil {
		return nil
	}
	return msRef(*t)
}

func msPtr(v *int64) *time.Time {
	if v == nil {
		return nil
	}
	t := fromMS(*v)
	return &t
}

func (s *Service) q() *taskdb.Queries { return taskdb.New(s.d.DB) }

// insert writes a new task row.
func (s *Service) insert(ctx context.Context, t Task) error {
	target, err := json.Marshal(t.Target)
	if err != nil {
		return fmt.Errorf("task: encode delivery: %w", err)
	}
	var at *int64
	if t.Schedule.Kind == ScheduleAt {
		at = msRef(t.Schedule.At)
	}
	err = s.q().InsertTask(ctx, taskdb.InsertTaskParams{
		ID:           string(t.ID),
		Agent:        t.Agent,
		Name:         t.Name,
		Prompt:       t.Prompt,
		ScheduleKind: string(t.Schedule.Kind),
		Cron:         t.Schedule.Cron,
		At:           at,
		DeliveryKind: string(t.Target.Kind),
		Delivery:     string(target),
		Missed:       string(t.Missed),
		MaxSteps:     int64(t.MaxSteps),
		Status:       string(t.Status),
		NextRun:      nullMS(t.NextRun),
		LastRun:      nullMS(t.LastRun),
		LastTraceID:  string(t.LastTraceID),
		ParentTrace:  string(t.ParentTrace),
		CreatedBy:    string(t.CreatedBy),
		CreatedAt:    ms(t.CreatedAt),
	})
	if err != nil {
		return fmt.Errorf("task: insert: %w", err)
	}
	return nil
}

// fromRow maps a generated row to a Task.
func fromRow(r taskdb.Task) (Task, error) {
	t := Task{
		ID:          event.ID(r.ID),
		Agent:       r.Agent,
		Name:        r.Name,
		Prompt:      r.Prompt,
		Schedule:    Schedule{Kind: ScheduleKind(r.ScheduleKind), Cron: r.Cron},
		Missed:      MissedPolicy(r.Missed),
		MaxSteps:    int(r.MaxSteps),
		Status:      Status(r.Status),
		NextRun:     msPtr(r.NextRun),
		LastRun:     msPtr(r.LastRun),
		LastTraceID: event.ID(r.LastTraceID),
		ParentTrace: event.ID(r.ParentTrace),
		CreatedBy:   event.ID(r.CreatedBy),
		CreatedAt:   fromMS(r.CreatedAt),
	}
	if r.At != nil {
		t.Schedule.At = fromMS(*r.At)
	}
	if err := json.Unmarshal([]byte(r.Delivery), &t.Target); err != nil {
		return Task{}, fmt.Errorf("task: decode delivery: %w", err)
	}
	t.Target.Kind = TargetKind(r.DeliveryKind)
	return t, nil
}

// fromRows maps the result of a list query.
func fromRows(rows []taskdb.Task, err error) ([]Task, error) {
	if err != nil {
		return nil, fmt.Errorf("task: query: %w", err)
	}
	var out []Task
	for _, r := range rows {
		t, err := fromRow(r)
		if err != nil {
			return nil, fmt.Errorf("task: query: %w", err)
		}
		out = append(out, t)
	}
	return out, nil
}

// get loads one task. An unknown id is store.ErrNotFound, so the API answers
// 404 without a special case.
func (s *Service) get(ctx context.Context, id event.ID) (Task, error) {
	r, err := s.q().GetTask(ctx, string(id))
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return Task{}, store.ErrNotFound
	case err != nil:
		return Task{}, fmt.Errorf("task: get: %w", err)
	}
	t, err := fromRow(r)
	if err != nil {
		return Task{}, fmt.Errorf("task: get: %w", err)
	}
	return t, nil
}

// due lists the active tasks whose next_run has arrived, earliest first.
func (s *Service) due(ctx context.Context, now time.Time) ([]Task, error) {
	return fromRows(s.q().ListDueTasks(ctx, msRef(now)))
}

// earliest is the next armed run, if any.
func (s *Service) earliest(ctx context.Context) (time.Time, bool) {
	v, err := s.q().EarliestNextRun(ctx)
	if err != nil || v == nil {
		return time.Time{}, false
	}
	return fromMS(*v), true
}

// claim moves next_run forward under the value the scheduler read. Exactly one
// caller can win: a second scheduler, or a second wake-up, finds the row
// changed and gets rows = 0. So does a creator disabled since due read it.
func (s *Service) claim(ctx context.Context, t Task, following *time.Time, now time.Time) (bool, error) {
	if t.NextRun == nil {
		return false, nil
	}
	n, err := s.q().ClaimTask(ctx, taskdb.ClaimTaskParams{
		Following:   nullMS(following),
		Now:         msRef(now),
		ID:          string(t.ID),
		ReadNextRun: nullMS(t.NextRun),
	})
	if err != nil {
		return false, fmt.Errorf("task: claim: %w", err)
	}
	return n == 1, nil
}

// setNextRun re-arms a task (missed-run policy).
func (s *Service) setNextRun(ctx context.Context, id event.ID, next *time.Time) error {
	err := s.q().SetTaskNextRun(ctx, taskdb.SetTaskNextRunParams{NextRun: nullMS(next), ID: string(id)})
	if err != nil {
		return fmt.Errorf("task: set next run: %w", err)
	}
	return nil
}

// setStatus ends a task. A finished task is never armed.
func (s *Service) setStatus(ctx context.Context, id event.ID, st Status) error {
	err := s.q().SetTaskStatus(ctx, taskdb.SetTaskStatusParams{Status: string(st), ID: string(id)})
	if err != nil {
		return fmt.Errorf("task: set status: %w", err)
	}
	return nil
}

func (s *Service) setLastTrace(ctx context.Context, id, traceID event.ID) error {
	err := s.q().SetTaskLastTrace(ctx, taskdb.SetTaskLastTraceParams{LastTraceID: string(traceID), ID: string(id)})
	if err != nil {
		return fmt.Errorf("task: set trace: %w", err)
	}
	return nil
}

// countActive is the per-user cap of the `task.create` tool.
func (s *Service) countActive(ctx context.Context, identityID event.ID) (int, error) {
	n, err := s.q().CountActiveTasksByCreator(ctx, string(identityID))
	if err != nil {
		return 0, fmt.Errorf("task: count tasks: %w", err)
	}
	return int(n), nil
}
