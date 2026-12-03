package task

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"holaclaw/internal/event"
	"holaclaw/internal/store"
	"holaclaw/internal/tool"
)

func TestListGetDeleteTask(t *testing.T) {
	f := newFixture(t)
	ctx := t.Context()
	sess := f.chatSession(t, "u1")
	id, _, err := f.svc.CreateFromTool(ctx, toolCall(f, sess), "nightly  build", "check the build", "0 9 * * *", time.Time{})
	if err != nil {
		t.Fatalf("CreateFromTool: %v", err)
	}
	created := f.get(t, event.ID(id))
	f.grant(t, created, "files.write")
	f.grant(t, created, "memory.save")
	list, err := f.svc.ListTasks(ctx)
	if err != nil || len(list) != 1 {
		t.Fatalf("ListTasks = %d tasks, %v", len(list), err)
	}
	if list[0].Grants == nil || len(*list[0].Grants) != 2 {
		t.Fatalf("grants are not reported: %+v", list[0].Grants)
	}
	if list[0].Name == nil || *list[0].Name != "nightly build" {
		t.Fatalf("name = %v, want the collapsed label", list[0].Name)
	}
	one, err := f.svc.GetTask(ctx, id)
	if err != nil || one.Id != id {
		t.Fatalf("GetTask = %+v, %v", one, err)
	}
	if _, err := f.svc.GetTask(ctx, "missing"); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("GetTask(missing) = %v, want ErrNotFound", err)
	}

	// Delete cancels the row and revokes its grants; the row survives.
	if err := f.svc.DeleteTask(ctx, id); err != nil {
		t.Fatalf("DeleteTask: %v", err)
	}
	got := f.get(t, event.ID(id))
	if got.Status != StatusCancelled || got.NextRun != nil {
		t.Fatalf("after delete: status %s, next_run %v", got.Status, got.NextRun)
	}
	gs, err := f.grants.ListGrants(ctx, "main")
	if err != nil {
		t.Fatalf("ListGrants: %v", err)
	}
	for _, g := range gs {
		if g.TaskID == got.ID {
			t.Fatalf("grant %s survived the delete", g.Tool)
		}
	}
	if err := f.svc.DeleteTask(ctx, "missing"); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("DeleteTask(missing) = %v, want ErrNotFound", err)
	}
}

// --- the tool path ------------------------------------------------------------

func toolCall(f *fixture, sess store.Session) tool.Call {
	return tool.Call{
		Name: "task.create", TraceID: "trace-1", SessionID: sess.ID, Agent: "main",
		UserID: "u1", Role: "user", Origin: sess.Origin, RunKind: tool.RunInteractive,
	}
}

func TestCreateFromToolIsOriginDerived(t *testing.T) {
	f := newFixture(t)
	sess := f.chatSession(t, "u1")
	id, next, err := f.svc.CreateFromTool(t.Context(), toolCall(f, sess), "digest", "summarise the day", "0 9 * * *", time.Time{})
	if err != nil {
		t.Fatalf("CreateFromTool: %v", err)
	}
	got := f.get(t, event.ID(id))
	switch {
	case got.Agent != "main":
		t.Fatalf("agent = %q, want the calling agent", got.Agent)
	case got.Target.Kind != TargetSession || got.Target.SessionID != sess.ID:
		t.Fatalf("target = %+v, want the calling session", got.Target)
	case got.Target.Origin != sess.Origin:
		t.Fatalf("origin = %+v, want the session row's", got.Target.Origin)
	case len(got.Grants) != 0:
		t.Fatalf("a task created by the model carries grants: %v", got.Grants)
	case got.ParentTrace != "trace-1":
		t.Fatalf("parent trace = %q", got.ParentTrace)
	case got.CreatedBy != "u1":
		t.Fatalf("created by = %q", got.CreatedBy)
	case got.Missed != MissedSkip:
		t.Fatalf("missed = %q", got.Missed)
	}
	if want := baseTime.Add(time.Hour); !next.Equal(want) {
		t.Fatalf("next = %s, want %s", next, want)
	}
	// No grant row exists for it, so an `ask` inside its runs stays a deny.
	gs, err := f.grants.ListGrants(t.Context(), "main")
	if err != nil || len(gs) != 0 {
		t.Fatalf("grants = %v, %v", gs, err)
	}
	if !f.events.has(event.TaskScheduled) {
		t.Fatal("no task.scheduled event")
	}
}

func TestCreateFromToolSchedules(t *testing.T) {
	f := newFixture(t)
	sess := f.chatSession(t, "u1")
	cases := []struct {
		name string
		cron string
		at   time.Time
		want time.Time
	}{
		{"cron", "0 9 * * *", time.Time{}, baseTime.Add(time.Hour)},
		{"at", "", baseTime.Add(2 * time.Hour), baseTime.Add(2 * time.Hour)},
		{"now", "", time.Time{}, baseTime},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			id, next, err := f.svc.CreateFromTool(t.Context(), toolCall(f, sess), "n", "do it", tc.cron, tc.at)
			if err != nil {
				t.Fatalf("CreateFromTool: %v", err)
			}
			got := f.get(t, event.ID(id))
			if got.Status != StatusActive || got.NextRun == nil || !got.NextRun.Equal(tc.want) || !next.Equal(tc.want) {
				t.Fatalf("task is not armed for %s: status %s, next_run %v, reply %s", tc.want, got.Status, got.NextRun, next)
			}
		})
	}
}

func TestCreateFromToolRefusals(t *testing.T) {
	f := newFixture(t)
	sess := f.chatSession(t, "u1")
	taskSess, _, err := f.store.EnsureSession(t.Context(), store.Session{
		Key: "main/task/x", Agent: "main", Kind: store.SessionTask, CreatedAt: baseTime,
	})
	if err != nil {
		t.Fatalf("EnsureSession: %v", err)
	}
	cases := []struct {
		name string
		mut  func(*tool.Call)
		cron string
		at   time.Time
		want string
	}{
		{"guest", func(c *tool.Call) { c.Role = "guest" }, "", time.Time{}, "guests cannot"},
		{"a task cannot create a task", func(c *tool.Call) { c.RunKind = tool.RunTask }, "", time.Time{}, "cannot schedule another task"},
		{"no session", func(c *tool.Call) { c.SessionID = "" }, "", time.Time{}, "no session"},
		{"unknown session", func(c *tool.Call) { c.SessionID = "gone" }, "", time.Time{}, "unknown session"},
		{"a task session", func(c *tool.Call) { c.SessionID = taskSess.ID }, "", time.Time{}, "not a chat session"},
		{"unknown agent", func(c *tool.Call) { c.Agent = "ghost" }, "", time.Time{}, "unknown agent"},
		{"both schedules", nil, "0 9 * * *", baseTime.Add(time.Hour), "not both"},
		{"every minute is too often", nil, "* * * * *", time.Time{}, "at most every 5 minutes"},
		{"every two minutes is too often", nil, "*/2 * * * *", time.Time{}, "at most every 5 minutes"},
		{"bad cron", nil, "nope", time.Time{}, "cron:"},
		{"impossible cron", nil, "0 0 30 2 *", time.Time{}, "never matches"},
		{"at in the past", nil, "", baseTime.Add(-time.Minute), "must be in the future"},
		{"at too far away", nil, "", baseTime.Add(2 * 365 * 24 * time.Hour), "more than a year"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c := toolCall(f, sess)
			if tc.mut != nil {
				tc.mut(&c)
			}
			_, _, err := f.svc.CreateFromTool(t.Context(), c, "n", "do it", tc.cron, tc.at)
			mustContain(t, err, tc.want)
			if !errors.Is(err, ErrInvalid) {
				t.Fatalf("error %v does not wrap ErrInvalid", err)
			}
		})
	}
	t.Run("empty prompt", func(t *testing.T) {
		_, _, err := f.svc.CreateFromTool(t.Context(), toolCall(f, sess), "n", " ", "", time.Time{})
		mustContain(t, err, "prompt is required")
	})
	t.Run("long prompt", func(t *testing.T) {
		_, _, err := f.svc.CreateFromTool(t.Context(), toolCall(f, sess), "n", strings.Repeat("p", MaxPrompt+1), "", time.Time{})
		mustContain(t, err, "the cap is")
	})
	t.Run("long name", func(t *testing.T) {
		_, _, err := f.svc.CreateFromTool(t.Context(), toolCall(f, sess), strings.Repeat("n", MaxName+1), "do it", "", time.Time{})
		mustContain(t, err, "name is longer")
	})
	t.Run("every five minutes is fine", func(t *testing.T) {
		if _, _, err := f.svc.CreateFromTool(t.Context(), toolCall(f, sess), "n", "do it", "*/5 * * * *", time.Time{}); err != nil {
			t.Fatalf("CreateFromTool: %v", err)
		}
	})
}

func TestCreateFromToolPerUserCap(t *testing.T) {
	f := newFixture(t)
	sess := f.chatSession(t, "u1")
	for i := 0; i < MaxPerUser; i++ {
		if _, _, err := f.svc.CreateFromTool(t.Context(), toolCall(f, sess), "n", "do it", "0 9 * * *", time.Time{}); err != nil {
			t.Fatalf("task %d: %v", i, err)
		}
	}
	_, _, err := f.svc.CreateFromTool(t.Context(), toolCall(f, sess), "n", "do it", "0 9 * * *", time.Time{})
	mustContain(t, err, "the cap is 20")

	// The cap counts active tasks of that user only: cancelling one frees a
	// slot, and another user is unaffected.
	list, err := f.svc.ListTasks(t.Context())
	if err != nil {
		t.Fatalf("ListTasks: %v", err)
	}
	if err := f.svc.DeleteTask(t.Context(), list[0].Id); err != nil {
		t.Fatalf("DeleteTask: %v", err)
	}
	if _, _, err := f.svc.CreateFromTool(t.Context(), toolCall(f, sess), "n", "do it", "0 9 * * *", time.Time{}); err != nil {
		t.Fatalf("after freeing a slot: %v", err)
	}
	other := toolCall(f, sess)
	other.UserID = f.user(t, "u2")
	if _, _, err := f.svc.CreateFromTool(t.Context(), other, "n", "do it", "0 9 * * *", time.Time{}); err != nil {
		t.Fatalf("second user: %v", err)
	}
}

func TestListFromTool(t *testing.T) {
	f := newFixture(t)
	ctx := t.Context()
	sess := f.chatSession(t, "u1")
	f.user(t, "u2")
	first := f.newTask(t, func(d *draft) { d.name = "digest" })
	f.clock.Add(time.Second)
	second := f.newTask(t, func(d *draft) {
		d.schedule = Schedule{Kind: ScheduleAt, At: f.clock.Now().Add(time.Hour)}
	})
	cancelled := f.newTask(t, nil)
	if err := f.svc.DeleteTask(ctx, string(cancelled.ID)); err != nil {
		t.Fatalf("DeleteTask: %v", err)
	}
	f.newTask(t, func(d *draft) { d.createdBy = "u2" })
	f.newTask(t, func(d *draft) { d.createdBy = "" })

	// The caller's active tasks, oldest first: not a cancelled one, not
	// another user's, not one nobody created.
	got, err := f.svc.ListFromTool(ctx, toolCall(f, sess))
	if err != nil {
		t.Fatalf("ListFromTool: %v", err)
	}
	if len(got) != 2 || got[0].ID != first.ID || got[1].ID != second.ID {
		t.Fatalf("listed %+v, want %s then %s", got, first.ID, second.ID)
	}
	if got[0].Name != "digest" || got[0].Schedule.Cron != "0 9 * * *" || got[0].NextRun == nil {
		t.Fatalf("first = %+v", got[0])
	}

	c := toolCall(f, sess)
	c.UserID = ""
	if got, err := f.svc.ListFromTool(ctx, c); err != nil || len(got) != 0 {
		t.Fatalf("a call without a user listed %+v, %v", got, err)
	}

	refused := map[string]func(*tool.Call){
		"guests cannot list": func(c *tool.Call) { c.Role = "guest" },
		"a task cannot list": func(c *tool.Call) { c.RunKind = tool.RunTask },
	}
	for want, mut := range refused {
		c := toolCall(f, sess)
		mut(&c)
		_, err := f.svc.ListFromTool(ctx, c)
		mustContain(t, err, want)
		if !errors.Is(err, ErrInvalid) {
			t.Fatalf("error %v does not wrap ErrInvalid", err)
		}
	}

	// A store failure is an error, not an empty list.
	_ = f.store.Close()
	if _, err := f.svc.ListFromTool(ctx, toolCall(f, sess)); err == nil || errors.Is(err, ErrInvalid) {
		t.Fatalf("ListFromTool on a closed store: %v", err)
	}
}

func TestCancelFromTool(t *testing.T) {
	f := newFixture(t)
	ctx := t.Context()
	sess := f.chatSession(t, "u1")
	f.user(t, "u2")
	mine := f.newTask(t, nil)
	f.grant(t, mine, "files.write")
	theirs := f.newTask(t, func(d *draft) { d.createdBy = "u2" })
	nobodys := f.newTask(t, func(d *draft) { d.createdBy = "" })

	cases := []struct {
		name string
		mut  func(*tool.Call)
		id   string
		want string
	}{
		{"guest", func(c *tool.Call) { c.Role = "guest" }, string(mine.ID), "guests cannot"},
		{"a task cannot cancel a task", func(c *tool.Call) { c.RunKind = tool.RunTask }, string(mine.ID), "a task cannot cancel"},
		{"no id", nil, "  ", "id is required"},
		{"unknown id", nil, "missing", "unknown task missing"},
		{"another user's task", nil, string(theirs.ID), "unknown task"},
		{"a call without a user", func(c *tool.Call) { c.UserID = "" }, string(nobodys.ID), "unknown task"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c := toolCall(f, sess)
			if tc.mut != nil {
				tc.mut(&c)
			}
			err := f.svc.CancelFromTool(ctx, c, tc.id)
			mustContain(t, err, tc.want)
			if !errors.Is(err, ErrInvalid) {
				t.Fatalf("error %v does not wrap ErrInvalid", err)
			}
		})
	}
	for _, task := range []Task{mine, theirs, nobodys} {
		if got := f.get(t, task.ID); got.Status != StatusActive {
			t.Fatalf("a refused cancel left task %s %s", task.ID, got.Status)
		}
	}

	// The creator cancels it: the row stays, its grants go, and a second
	// cancel says so instead of succeeding again.
	if err := f.svc.CancelFromTool(ctx, toolCall(f, sess), " "+string(mine.ID)+" "); err != nil {
		t.Fatalf("CancelFromTool: %v", err)
	}
	if got := f.get(t, mine.ID); got.Status != StatusCancelled || got.NextRun != nil {
		t.Fatalf("after cancel: status %s, next_run %v", got.Status, got.NextRun)
	}
	gs, err := f.grants.ListGrants(ctx, "main")
	if err != nil || len(gs) != 0 {
		t.Fatalf("grants after cancel = %v, %v", gs, err)
	}
	mustContain(t, f.svc.CancelFromTool(ctx, toolCall(f, sess), string(mine.ID)), "is already cancelled")
}

func TestCancelByUserStopsTheirTasksOnly(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	f.user(t, "u1")
	f.user(t, "u2")
	mine := f.newTask(t, nil)
	theirs := f.newTask(t, func(d *draft) { d.createdBy = "u2" })
	n, err := f.svc.CancelByUser(ctx, "u1")
	if err != nil || n != 1 {
		t.Fatalf("cancelled %d, err %v", n, err)
	}
	if got := f.get(t, mine.ID); got.Status != StatusCancelled {
		t.Fatalf("u1 task status = %s", got.Status)
	}
	if got := f.get(t, theirs.ID); got.Status != StatusActive {
		t.Fatalf("u2 task status = %s", got.Status)
	}
}
