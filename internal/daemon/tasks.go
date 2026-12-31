package daemon

import (
	"context"
	"errors"

	"holaclaw/internal/api"
	"holaclaw/internal/api/gen"
	"holaclaw/internal/event"
	"holaclaw/internal/store"
	"holaclaw/internal/task"
	"holaclaw/internal/tool"
	"holaclaw/internal/tool/tools"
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
	a.Tasks = toolTasks{svc}
	d.Backend.Tasks = taskBackend{svc}
	return nil
}

// finishTask closes a task run and hands its result to where the task was
// created. The target comes from the task row, never from the model.
func (d *Daemon) finishTask(ctx context.Context, sess store.Session, traceID event.ID, reply event.Message) error {
	return d.tasks.OnRunFinished(ctx, sess, traceID, reply, nil)
}

// toolTasks is the task service as the task tools see it: the service's own
// methods, with the list reduced to what `task.list` shows.
type toolTasks struct{ *task.Service }

func (t toolTasks) ListFromTool(ctx context.Context, c tool.Call) ([]tools.TaskInfo, error) {
	list, err := t.Service.ListFromTool(ctx, c)
	if err != nil {
		return nil, err
	}
	out := make([]tools.TaskInfo, 0, len(list))
	for _, tk := range list {
		i := tools.TaskInfo{ID: string(tk.ID), Name: tk.Name, Prompt: tk.Prompt, Cron: tk.Schedule.Cron,
			Paused: tk.Status == task.StatusPaused}
		if tk.NextRun != nil {
			i.Next = *tk.NextRun
		}
		out = append(out, i)
	}
	return out, nil
}

// taskBackend is the task service as the API sees it.
type taskBackend struct{ s *task.Service }

func (t taskBackend) ListTasks(ctx context.Context) ([]gen.Task, error) { return t.s.ListTasks(ctx) }

func (t taskBackend) GetTask(ctx context.Context, id string) (gen.Task, error) {
	return t.s.GetTask(ctx, id)
}

func (t taskBackend) PauseTask(ctx context.Context, id string) error {
	err := t.s.PauseTask(ctx, id)
	switch {
	case errors.Is(err, task.ErrOneShot):
		return api.ErrTaskOneShot
	case errors.Is(err, task.ErrNotActive):
		return api.ErrTaskNotActive
	}
	return err
}

func (t taskBackend) ResumeTask(ctx context.Context, id string) error {
	err := t.s.ResumeTask(ctx, id)
	if errors.Is(err, task.ErrNotPaused) {
		return api.ErrTaskNotPaused
	}
	return err
}

func (t taskBackend) DeleteTask(ctx context.Context, id string) error {
	return t.s.DeleteTask(ctx, id)
}
