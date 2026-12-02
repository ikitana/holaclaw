package daemon

import (
	"context"

	"holaclaw/internal/api/gen"
	"holaclaw/internal/event"
	"holaclaw/internal/store"
	"holaclaw/internal/task"
)

// setupTasks builds the task service: scheduler, API backend and the target
// of the task tools.
func (d *Daemon) setupTasks(ctx context.Context) error {
	a := d.App
	svc, err := task.New(task.Deps{
		DB: a.Store.DB(), Store: a.Store, Submit: d.Sessions.Submit, Busy: d.Sessions.Busy,
		Grants: d.Approvals, Events: a.Events, Logger: d.log,
		Agents: func(name string) bool { _, ok := a.Config.Agents[name]; return ok },
	})
	if err != nil {
		return err
	}
	if err := svc.Recover(ctx); err != nil {
		return err
	}
	d.tasks = svc
	a.Tasks = svc
	d.Backend.Tasks = taskBackend{svc}
	return nil
}

// finishTask closes a task run and hands its result to where the task was
// created. The target comes from the task row, never from the model.
func (d *Daemon) finishTask(ctx context.Context, sess store.Session, traceID event.ID, reply event.Message) error {
	return d.tasks.OnRunFinished(ctx, sess, traceID, reply, nil)
}

// taskBackend is the read-only view of the tasks the API serves.
type taskBackend struct{ s *task.Service }

func (t taskBackend) ListTasks(ctx context.Context) ([]gen.Task, error) { return t.s.ListTasks(ctx) }

func (t taskBackend) GetTask(ctx context.Context, id string) (gen.Task, error) {
	return t.s.GetTask(ctx, id)
}
