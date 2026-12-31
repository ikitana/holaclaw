package api

import (
	"context"
	"errors"
	"io"
	"net/http"
	"testing"

	"holaclaw/internal/api/gen"
	"holaclaw/internal/store"
)

// fakeTasks is a TaskBackend over a map: an active task is paused, a paused
// one resumed, and any task is deleted. The task "once" runs only once.
type fakeTasks struct {
	status map[string]gen.TaskStatus
	err    error
}

func (f *fakeTasks) ListTasks(context.Context) ([]gen.Task, error) {
	out := make([]gen.Task, 0, len(f.status))
	for id, st := range f.status {
		out = append(out, gen.Task{Id: id, Status: st})
	}
	return out, f.err
}

func (f *fakeTasks) GetTask(_ context.Context, id string) (gen.Task, error) {
	st, ok := f.status[id]
	if !ok {
		return gen.Task{}, store.ErrNotFound
	}
	return gen.Task{Id: id, Status: st}, f.err
}

func (f *fakeTasks) PauseTask(_ context.Context, id string) error {
	st, ok := f.status[id]
	switch {
	case f.err != nil:
		return f.err
	case !ok:
		return store.ErrNotFound
	case id == "once":
		return ErrTaskOneShot
	case st != "active":
		return ErrTaskNotActive
	}
	f.status[id] = "paused"
	return nil
}

func (f *fakeTasks) ResumeTask(_ context.Context, id string) error {
	st, ok := f.status[id]
	switch {
	case f.err != nil:
		return f.err
	case !ok:
		return store.ErrNotFound
	case st != "paused":
		return ErrTaskNotPaused
	}
	f.status[id] = "active"
	return nil
}

func (f *fakeTasks) DeleteTask(_ context.Context, id string) error {
	if f.err != nil {
		return f.err
	}
	if _, ok := f.status[id]; !ok {
		return store.ErrNotFound
	}
	delete(f.status, id)
	return nil
}

// noContent checks a 204 with an empty body.
func noContent(t *testing.T, resp *http.Response) {
	t.Helper()
	raw, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusNoContent || len(raw) != 0 {
		t.Fatalf("status = %d, body %q; want 204 and no body", resp.StatusCode, raw)
	}
}

func (h *harness) taskIDs() []string {
	h.t.Helper()
	out := decode[struct {
		Tasks []gen.Task `json:"tasks"`
	}](h.t, h.do(http.MethodGet, "/tasks", h.adminToken, nil), http.StatusOK)
	ids := make([]string, 0, len(out.Tasks))
	for _, t := range out.Tasks {
		ids = append(ids, t.Id)
	}
	return ids
}

func TestPauseAndResumeTask(t *testing.T) {
	h := newHarness(t)
	tasks := &fakeTasks{status: map[string]gen.TaskStatus{"t1": "active", "t2": "failed", "once": "active"}}
	h.b.Tasks = tasks
	status := func(id string) gen.TaskStatus {
		t.Helper()
		return decode[gen.Task](t, h.do(http.MethodGet, "/tasks/"+id, h.adminToken, nil), http.StatusOK).Status
	}

	errorBody(t, h.do(http.MethodPost, "/tasks/t1/pause", h.ownerToken, nil), http.StatusForbidden, CodeForbidden)
	if tasks.status["t1"] != "active" {
		t.Fatal("a client token paused a task")
	}
	noContent(t, h.do(http.MethodPost, "/tasks/t1/pause", h.adminToken, nil))
	if got := status("t1"); got != "paused" {
		t.Fatalf("status after pause = %s", got)
	}
	// Refused: paused already, ended, runs only once, unknown.
	errorBody(t, h.do(http.MethodPost, "/tasks/t1/pause", h.adminToken, nil), http.StatusConflict, CodeConflict)
	errorBody(t, h.do(http.MethodPost, "/tasks/t2/pause", h.adminToken, nil), http.StatusConflict, CodeConflict)
	errorBody(t, h.do(http.MethodPost, "/tasks/once/pause", h.adminToken, nil), http.StatusConflict, CodeConflict)
	errorBody(t, h.do(http.MethodPost, "/tasks/nope/pause", h.adminToken, nil), http.StatusNotFound, CodeNotFound)

	errorBody(t, h.do(http.MethodPost, "/tasks/t1/resume", h.ownerToken, nil), http.StatusForbidden, CodeForbidden)
	if tasks.status["t1"] != "paused" {
		t.Fatal("a client token resumed a task")
	}
	noContent(t, h.do(http.MethodPost, "/tasks/t1/resume", h.adminToken, nil))
	if got := status("t1"); got != "active" {
		t.Fatalf("status after resume = %s", got)
	}
	errorBody(t, h.do(http.MethodPost, "/tasks/t1/resume", h.adminToken, nil), http.StatusConflict, CodeConflict)
	errorBody(t, h.do(http.MethodPost, "/tasks/nope/resume", h.adminToken, nil), http.StatusNotFound, CodeNotFound)

	tasks.err = errors.New("the database is gone")
	errorBody(t, h.do(http.MethodPost, "/tasks/t1/pause", h.adminToken, nil), http.StatusInternalServerError, CodeInternal)
	errorBody(t, h.do(http.MethodPost, "/tasks/t1/resume", h.adminToken, nil), http.StatusInternalServerError, CodeInternal)
}

func TestDeleteTask(t *testing.T) {
	h := newHarness(t)
	tasks := &fakeTasks{status: map[string]gen.TaskStatus{"t1": "active", "t2": "done"}}
	h.b.Tasks = tasks

	errorBody(t, h.do(http.MethodDelete, "/tasks/t1", h.ownerToken, nil), http.StatusForbidden, CodeForbidden)
	if len(h.taskIDs()) != 2 {
		t.Fatal("a client token deleted a task")
	}
	// Any status is deleted, and a deleted task is gone from the list.
	noContent(t, h.do(http.MethodDelete, "/tasks/t1", h.adminToken, nil))
	if ids := h.taskIDs(); len(ids) != 1 || ids[0] != "t2" {
		t.Fatalf("tasks after the delete = %v", ids)
	}
	errorBody(t, h.do(http.MethodGet, "/tasks/t1", h.adminToken, nil), http.StatusNotFound, CodeNotFound)
	errorBody(t, h.do(http.MethodDelete, "/tasks/t1", h.adminToken, nil), http.StatusNotFound, CodeNotFound)
	noContent(t, h.do(http.MethodDelete, "/tasks/t2", h.adminToken, nil))

	tasks.err = errors.New("the database is gone")
	errorBody(t, h.do(http.MethodDelete, "/tasks/t2", h.adminToken, nil), http.StatusInternalServerError, CodeInternal)
}

// Without a task backend the writes answer as the reads do.
func TestTaskWritesWithoutABackend(t *testing.T) {
	h := newHarness(t)
	errorBody(t, h.do(http.MethodPost, "/tasks/t1/pause", h.adminToken, nil), http.StatusNotImplemented, CodeNotImplemented)
	errorBody(t, h.do(http.MethodPost, "/tasks/t1/resume", h.adminToken, nil), http.StatusNotImplemented, CodeNotImplemented)
	errorBody(t, h.do(http.MethodDelete, "/tasks/t1", h.adminToken, nil), http.StatusNotImplemented, CodeNotImplemented)
}
