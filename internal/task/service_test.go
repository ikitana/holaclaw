package task

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"holaclaw/internal/event"
	"holaclaw/internal/store"
	"holaclaw/internal/tool"
)

func TestListGetTask(t *testing.T) {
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
}

// A paused task keeps its row and its grants and never runs, not even after a
// restart. Resumed, it runs at its next occurrence: what passed during the
// pause is neither run nor reported.
func TestPauseAndResumeTask(t *testing.T) {
	for _, missed := range []MissedPolicy{MissedSkip, MissedRunOnce} {
		t.Run(string(missed), func(t *testing.T) {
			f := newFixture(t)
			ctx := t.Context()
			f.user(t, "u1")
			task := f.newTask(t, func(d *draft) { d.missed = missed }) // 0 9 * * *
			f.grant(t, task, "files.write")

			if err := f.svc.PauseTask(ctx, string(task.ID)); err != nil {
				t.Fatalf("PauseTask: %v", err)
			}
			if got := f.get(t, task.ID); got.Status != StatusPaused || got.NextRun != nil {
				t.Fatalf("after pause: status %s, next_run %v", got.Status, got.NextRun)
			}
			f.clock.Add(72 * time.Hour)
			f.svc.tick(ctx)
			if err := f.svc.Recover(ctx); err != nil {
				t.Fatalf("Recover: %v", err)
			}
			f.svc.tick(ctx)
			if n := f.runs.count(); n != 0 {
				t.Fatalf("%d runs while paused, want 0", n)
			}

			if err := f.svc.ResumeTask(ctx, string(task.ID)); err != nil {
				t.Fatalf("ResumeTask: %v", err)
			}
			want := baseTime.Add(73 * time.Hour)
			if got := f.get(t, task.ID); got.Status != StatusActive || got.NextRun == nil || !got.NextRun.Equal(want) {
				t.Fatalf("after resume: status %s, next_run %v, want active at %s", got.Status, got.NextRun, want)
			}
			f.svc.tick(ctx)
			if n := f.runs.count(); n != 0 {
				t.Fatalf("%d catch-up runs after the resume, want 0", n)
			}
			f.clock.Set(want)
			f.svc.tick(ctx)
			if n := f.runs.count(); n != 1 {
				t.Fatalf("%d runs at the next occurrence, want 1", n)
			}
			if f.events.has(event.TaskMissed) {
				t.Fatal("the pause was reported as missed runs")
			}
			gs, err := f.grants.ListGrants(ctx, "main")
			if err != nil || len(gs) != 1 || gs[0].TaskID != task.ID {
				t.Fatalf("grants after pause and resume = %+v, %v", gs, err)
			}
		})
	}
}

func TestPauseAndResumeRefusals(t *testing.T) {
	f := newFixture(t)
	ctx := t.Context()
	f.user(t, "u1")
	at := func(d *draft) { d.schedule = Schedule{Kind: ScheduleAt, At: baseTime.Add(time.Hour)} }
	now := func(d *draft) { d.schedule = Schedule{Kind: ScheduleNow} }
	cases := []struct {
		name          string
		mut           func(*draft)
		status        Status
		pause, resume error
	}{
		{"at", at, StatusActive, ErrOneShot, ErrNotPaused},
		{"now", now, StatusActive, ErrOneShot, ErrNotPaused},
		{"paused", nil, StatusPaused, ErrNotActive, nil},
		{"active", nil, StatusActive, nil, ErrNotPaused},
		{"done", now, StatusDone, ErrOneShot, ErrNotPaused},
		{"failed", nil, StatusFailed, ErrNotActive, ErrNotPaused},
		{"cancelled", nil, StatusCancelled, ErrNotActive, ErrNotPaused},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			task := f.newTask(t, tc.mut)
			if tc.status != StatusActive {
				if err := f.svc.setStatus(ctx, task.ID, tc.status); err != nil {
					t.Fatalf("setStatus: %v", err)
				}
			}
			before := f.get(t, task.ID)
			for _, op := range []struct {
				name string
				do   func(context.Context, string) error
				want error
			}{{"pause", f.svc.PauseTask, tc.pause}, {"resume", f.svc.ResumeTask, tc.resume}} {
				if op.want == nil {
					continue // allowed: TestPauseAndResumeTask
				}
				if err := op.do(ctx, string(task.ID)); !errors.Is(err, op.want) {
					t.Fatalf("%s = %v, want %v", op.name, err, op.want)
				}
				if after := f.get(t, task.ID); !reflect.DeepEqual(after, before) {
					t.Fatalf("a refused %s changed the task: %+v, was %+v", op.name, after, before)
				}
			}
		})
	}
	if err := f.svc.PauseTask(ctx, "missing"); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("PauseTask(missing) = %v, want ErrNotFound", err)
	}
	if err := f.svc.ResumeTask(ctx, "missing"); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("ResumeTask(missing) = %v, want ErrNotFound", err)
	}
}

// A status written since the caller read the task wins: a resume can't bring
// back a task that was cancelled with its creator.
func TestMoveLosesToANewerStatus(t *testing.T) {
	f := newFixture(t)
	ctx := t.Context()
	f.user(t, "u1")
	task := f.newTask(t, nil)
	if _, err := f.svc.CancelByUser(ctx, "u1"); err != nil {
		t.Fatalf("CancelByUser: %v", err)
	}
	next := baseTime.Add(time.Hour)
	if moved, err := f.svc.move(ctx, task.ID, StatusActive, &next, StatusPaused); err != nil || moved {
		t.Fatalf("move = %v, %v; want no change", moved, err)
	}
	if got := f.get(t, task.ID); got.Status != StatusCancelled || got.NextRun != nil {
		t.Fatalf("status %s, next_run %v", got.Status, got.NextRun)
	}
}

// Deleting an active task stops it: the row and its grants are gone, and the
// scheduler never runs it again. Its session and events are left alone.
func TestDeleteTaskStopsAnActiveTask(t *testing.T) {
	f := newFixture(t)
	ctx := t.Context()
	f.user(t, "u1")
	task := f.newTask(t, nil)
	other := f.newTask(t, nil)
	f.grant(t, task, "files.write")
	f.grant(t, other, "files.write")
	f.clock.Add(time.Hour)
	f.svc.tick(ctx)
	if n := f.runs.count(); n != 2 {
		t.Fatalf("%d runs before the delete, want 2", n)
	}

	if err := f.svc.DeleteTask(ctx, string(task.ID)); err != nil {
		t.Fatalf("DeleteTask: %v", err)
	}
	if _, err := f.svc.GetTask(ctx, string(task.ID)); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("GetTask after delete = %v, want ErrNotFound", err)
	}
	list, err := f.svc.ListTasks(ctx)
	if err != nil || len(list) != 1 || list[0].Id != string(other.ID) {
		t.Fatalf("ListTasks after delete = %+v, %v", list, err)
	}
	gs, err := f.grants.ListGrants(ctx, "main")
	if err != nil || len(gs) != 1 || gs[0].TaskID != other.ID {
		t.Fatalf("grants after delete = %+v, %v", gs, err)
	}
	if _, err := f.store.GetSession(ctx, task.ID); err != nil {
		t.Fatalf("the task session went with the task: %v", err)
	}

	f.clock.Add(24 * time.Hour)
	f.svc.tick(ctx)
	runs := f.runs.all()
	if len(runs) != 3 || runs[2].Session.ID != other.ID {
		t.Fatalf("%d runs after the delete, want only the other task's third", len(runs))
	}

	if err := f.svc.DeleteTask(ctx, string(task.ID)); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("DeleteTask twice = %v, want ErrNotFound", err)
	}
	// A paused task is deleted too, with its grants.
	if err := f.svc.PauseTask(ctx, string(other.ID)); err != nil {
		t.Fatalf("PauseTask: %v", err)
	}
	if err := f.svc.DeleteTask(ctx, string(other.ID)); err != nil {
		t.Fatalf("DeleteTask(paused): %v", err)
	}
	if gs, err := f.grants.ListGrants(ctx, "main"); err != nil || len(gs) != 0 {
		t.Fatalf("grants after deleting a paused task = %+v, %v", gs, err)
	}
}

// A grant store that fails leaves the task in place, to delete again.
func TestDeleteTaskKeepsTheRowWhenGrantsFail(t *testing.T) {
	f := newFixture(t)
	f.user(t, "u1")
	task := f.newTask(t, nil)
	f.svc.d.Grants = failingGrants{}
	if err := f.svc.DeleteTask(t.Context(), string(task.ID)); err == nil {
		t.Fatal("DeleteTask succeeded without revoking the grants")
	}
	if got := f.get(t, task.ID); got.Status != StatusActive {
		t.Fatalf("status = %s", got.Status)
	}
}

type failingGrants struct{}

func (failingGrants) ListGrants(context.Context, string) ([]tool.Grant, error) {
	return nil, errors.New("grants are down")
}

func (failingGrants) RevokeGrant(context.Context, event.ID) error { return nil }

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

	// The cap counts the active and paused tasks of that user only: pausing one
	// frees no slot, deleting it does, and another user is unaffected.
	list, err := f.svc.ListTasks(t.Context())
	if err != nil {
		t.Fatalf("ListTasks: %v", err)
	}
	if err := f.svc.PauseTask(t.Context(), list[0].Id); err != nil {
		t.Fatalf("PauseTask: %v", err)
	}
	_, _, err = f.svc.CreateFromTool(t.Context(), toolCall(f, sess), "n", "do it", "0 9 * * *", time.Time{})
	mustContain(t, err, "the cap is 20")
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
	f.clock.Add(time.Second)
	paused := f.newTask(t, nil)
	if err := f.svc.PauseTask(ctx, string(paused.ID)); err != nil {
		t.Fatalf("PauseTask: %v", err)
	}
	ended := f.newTask(t, nil)
	if err := f.svc.setStatus(ctx, ended.ID, StatusFailed); err != nil {
		t.Fatalf("setStatus: %v", err)
	}
	f.newTask(t, func(d *draft) { d.createdBy = "u2" })
	f.newTask(t, func(d *draft) { d.createdBy = "" })

	// The caller's active and paused tasks, oldest first: not one that ended,
	// not another user's, not one nobody created.
	got, err := f.svc.ListFromTool(ctx, toolCall(f, sess))
	if err != nil {
		t.Fatalf("ListFromTool: %v", err)
	}
	if len(got) != 3 || got[0].ID != first.ID || got[1].ID != second.ID || got[2].ID != paused.ID {
		t.Fatalf("listed %+v, want %s, %s then %s", got, first.ID, second.ID, paused.ID)
	}
	if got[2].Status != StatusPaused || got[2].NextRun != nil {
		t.Fatalf("third = %+v, want it paused", got[2])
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

func TestPauseAndResumeFromTool(t *testing.T) {
	f := newFixture(t)
	ctx := t.Context()
	sess := f.chatSession(t, "u1")
	f.user(t, "u2")
	mine := f.newTask(t, nil)
	once := f.newTask(t, func(d *draft) { d.schedule = Schedule{Kind: ScheduleAt, At: baseTime.Add(time.Hour)} })
	theirs := f.newTask(t, func(d *draft) { d.createdBy = "u2" })
	nobodys := f.newTask(t, func(d *draft) { d.createdBy = "" })

	for verb, do := range map[string]func(context.Context, tool.Call, string) error{
		"pause": f.svc.PauseFromTool, "resume": f.svc.ResumeFromTool,
	} {
		cases := []struct {
			name string
			mut  func(*tool.Call)
			id   string
			want string
		}{
			{"guest", func(c *tool.Call) { c.Role = "guest" }, string(mine.ID), "guests cannot " + verb},
			{"inside a task", func(c *tool.Call) { c.RunKind = tool.RunTask }, string(mine.ID), "a task cannot " + verb},
			{"no id", nil, "  ", "id is required"},
			{"unknown id", nil, "missing", "unknown task missing"},
			{"another user's task", nil, string(theirs.ID), "unknown task"},
			{"a call without a user", func(c *tool.Call) { c.UserID = "" }, string(nobodys.ID), "unknown task"},
		}
		for _, tc := range cases {
			t.Run(verb+"/"+tc.name, func(t *testing.T) {
				c := toolCall(f, sess)
				if tc.mut != nil {
					tc.mut(&c)
				}
				err := do(ctx, c, tc.id)
				mustContain(t, err, tc.want)
				if !errors.Is(err, ErrInvalid) {
					t.Fatalf("error %v does not wrap ErrInvalid", err)
				}
			})
		}
	}
	// The refusal of a one-shot task names the tool that does stop it.
	mustContain(t, f.svc.PauseFromTool(ctx, toolCall(f, sess), string(once.ID)), "use task.delete")
	mustContain(t, f.svc.ResumeFromTool(ctx, toolCall(f, sess), string(mine.ID)), "is not paused: its status is active")
	for _, task := range []Task{mine, once, theirs, nobodys} {
		if got := f.get(t, task.ID); got.Status != StatusActive || got.NextRun == nil {
			t.Fatalf("a refusal left task %s %s, next_run %v", task.ID, got.Status, got.NextRun)
		}
	}

	if err := f.svc.PauseFromTool(ctx, toolCall(f, sess), " "+string(mine.ID)+" "); err != nil {
		t.Fatalf("PauseFromTool: %v", err)
	}
	if got := f.get(t, mine.ID); got.Status != StatusPaused || got.NextRun != nil {
		t.Fatalf("after pause: status %s, next_run %v", got.Status, got.NextRun)
	}
	mustContain(t, f.svc.PauseFromTool(ctx, toolCall(f, sess), string(mine.ID)), "is not active: its status is paused")
	if err := f.svc.ResumeFromTool(ctx, toolCall(f, sess), " "+string(mine.ID)+" "); err != nil {
		t.Fatalf("ResumeFromTool: %v", err)
	}
	if got := f.get(t, mine.ID); got.Status != StatusActive || got.NextRun == nil {
		t.Fatalf("after resume: status %s, next_run %v", got.Status, got.NextRun)
	}
}

func TestDeleteFromTool(t *testing.T) {
	f := newFixture(t)
	ctx := t.Context()
	sess := f.chatSession(t, "u1")
	f.user(t, "u2")
	mine := f.newTask(t, nil)
	f.grant(t, mine, "files.write")
	ended := f.newTask(t, nil)
	theirs := f.newTask(t, func(d *draft) { d.createdBy = "u2" })
	f.grant(t, theirs, "files.write")
	nobodys := f.newTask(t, func(d *draft) { d.createdBy = "" })

	cases := []struct {
		name string
		mut  func(*tool.Call)
		id   string
		want string
	}{
		{"guest", func(c *tool.Call) { c.Role = "guest" }, string(mine.ID), "guests cannot delete"},
		{"a task cannot delete a task", func(c *tool.Call) { c.RunKind = tool.RunTask }, string(mine.ID), "a task cannot delete"},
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
			err := f.svc.DeleteFromTool(ctx, c, tc.id)
			mustContain(t, err, tc.want)
			if !errors.Is(err, ErrInvalid) {
				t.Fatalf("error %v does not wrap ErrInvalid", err)
			}
		})
	}
	for _, task := range []Task{mine, theirs, nobodys} {
		if got := f.get(t, task.ID); got.Status != StatusActive {
			t.Fatalf("a refused delete left task %s %s", task.ID, got.Status)
		}
	}

	// The creator deletes it after a run: the row and its grants go, the
	// task session stays for the traces, and a second delete finds nothing.
	f.clock.Add(time.Hour)
	f.svc.tick(ctx)
	if err := f.svc.DeleteFromTool(ctx, toolCall(f, sess), " "+string(mine.ID)+" "); err != nil {
		t.Fatalf("DeleteFromTool: %v", err)
	}
	if _, err := f.svc.GetTask(ctx, string(mine.ID)); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("GetTask after delete = %v, want ErrNotFound", err)
	}
	gs, err := f.grants.ListGrants(ctx, "main")
	if err != nil || len(gs) != 1 || gs[0].TaskID != theirs.ID {
		t.Fatalf("grants after delete = %+v, %v", gs, err)
	}
	if _, err := f.store.GetSession(ctx, mine.ID); err != nil {
		t.Fatalf("the task session went with the task: %v", err)
	}
	mustContain(t, f.svc.DeleteFromTool(ctx, toolCall(f, sess), string(mine.ID)), "unknown task")

	// A task that already ended is deleted too.
	if err := f.svc.setStatus(ctx, ended.ID, StatusFailed); err != nil {
		t.Fatalf("setStatus: %v", err)
	}
	if err := f.svc.DeleteFromTool(ctx, toolCall(f, sess), string(ended.ID)); err != nil {
		t.Fatalf("DeleteFromTool(failed): %v", err)
	}
	if _, err := f.svc.GetTask(ctx, string(ended.ID)); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("GetTask after deleting a failed task = %v, want ErrNotFound", err)
	}
}

func TestCancelByUserStopsTheirTasksOnly(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	f.user(t, "u1")
	f.user(t, "u2")
	mine := f.newTask(t, nil)
	paused := f.newTask(t, nil)
	ended := f.newTask(t, nil)
	theirs := f.newTask(t, func(d *draft) { d.createdBy = "u2" })
	for _, task := range []Task{mine, paused, theirs} {
		f.grant(t, task, "files.write")
	}
	if err := f.svc.PauseTask(ctx, string(paused.ID)); err != nil {
		t.Fatalf("PauseTask: %v", err)
	}
	if err := f.svc.setStatus(ctx, ended.ID, StatusFailed); err != nil {
		t.Fatalf("setStatus: %v", err)
	}
	n, err := f.svc.CancelByUser(ctx, "u1")
	if err != nil || n != 2 {
		t.Fatalf("cancelled %d, err %v", n, err)
	}
	for id, want := range map[event.ID]Status{
		mine.ID: StatusCancelled, paused.ID: StatusCancelled, ended.ID: StatusFailed, theirs.ID: StatusActive,
	} {
		if got := f.get(t, id); got.Status != want || (want == StatusCancelled && got.NextRun != nil) {
			t.Fatalf("task %s: status %s, next_run %v, want %s", id, got.Status, got.NextRun, want)
		}
	}
	gs, err := f.grants.ListGrants(ctx, "main")
	if err != nil || len(gs) != 1 || gs[0].TaskID != theirs.ID {
		t.Fatalf("grants after the cancel = %+v, %v", gs, err)
	}
	if err := f.svc.ResumeTask(ctx, string(paused.ID)); !errors.Is(err, ErrNotPaused) {
		t.Fatalf("ResumeTask of a cancelled task = %v, want ErrNotPaused", err)
	}
}
