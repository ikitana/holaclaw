package tools

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"holaclaw/internal/tool"
)

// fakeTasks records what reached the service and answers with a fixed id.
type fakeTasks struct {
	mu     sync.Mutex
	call   tool.Call
	name   string
	prompt string
	cron   string
	at     time.Time
	did    string // the last action, with its id
	list   []TaskInfo
	calls  int
	err    error
}

func (f *fakeTasks) ListFromTool(_ context.Context, c tool.Call) ([]TaskInfo, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls++
	f.call = c
	return f.list, f.err
}

func (f *fakeTasks) act(c tool.Call, verb, id string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls++
	f.call, f.did = c, verb+id
	return f.err
}

func (f *fakeTasks) PauseFromTool(_ context.Context, c tool.Call, id string) error {
	return f.act(c, "pause", id)
}

func (f *fakeTasks) ResumeFromTool(_ context.Context, c tool.Call, id string) error {
	return f.act(c, "resume", id)
}

func (f *fakeTasks) DeleteFromTool(_ context.Context, c tool.Call, id string) error {
	return f.act(c, "delete", id)
}

func (f *fakeTasks) CreateFromTool(_ context.Context, c tool.Call, name, prompt, cron string, at time.Time) (string, time.Time, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls++
	f.call, f.name, f.prompt, f.cron, f.at = c, name, prompt, cron, at
	if f.err != nil {
		return "", time.Time{}, f.err
	}
	return "01TASK", time.Date(2026, 5, 4, 9, 0, 0, 0, time.UTC), nil
}

func registerTask(t *testing.T) (*tool.Registry, *fakeTasks) {
	t.Helper()
	r, c := tool.NewRegistry(), &fakeTasks{}
	if err := RegisterTask(r, c); err != nil {
		t.Fatalf("RegisterTask: %v", err)
	}
	return r, c
}

func runTask(t *testing.T, r *tool.Registry, c tool.Call, args string) tool.Result {
	t.Helper()
	return runTaskTool(t, r, "task.create", c, args)
}

func runTaskTool(t *testing.T, r *tool.Registry, name string, c tool.Call, args string) tool.Result {
	t.Helper()
	tl, ok := r.Get(name)
	if !ok {
		t.Fatalf("%s is not registered", name)
	}
	c.Name, c.Args = name, json.RawMessage(args)
	res, err := tl.Run(t.Context(), c)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	return res
}

// The description cap of docs/context.md. The size of each schema is logged
// so a change to it is visible in the diff.
func TestTaskSchemasFitTheBudget(t *testing.T) {
	r, _ := registerTask(t)
	risks := map[string]tool.Risk{
		"task.create": tool.RiskWrite, "task.list": tool.RiskRead, "task.pause": tool.RiskWrite,
		"task.resume": tool.RiskWrite, "task.delete": tool.RiskWrite,
	}
	for name, risk := range risks {
		tl, ok := r.Get(name)
		if !ok {
			t.Fatalf("%s is not registered", name)
		}
		n := tool.SchemaTokens(tl.Spec())
		t.Logf("%s schema: %d tokens", name, n)
		checkDescription(t, tl.Spec())
		if tl.Risk() != risk {
			t.Fatalf("%s risk %q, want %s", name, tl.Risk(), risk)
		}
	}
}

// task.cancel is gone, with no alias: a config that names it is told so.
func TestTaskCancelIsNotRegistered(t *testing.T) {
	r, _ := registerTask(t)
	if _, ok := r.Get("task.cancel"); ok {
		t.Fatal("task.cancel is registered")
	}
}

func TestRegisterTaskNeedsACreator(t *testing.T) {
	if err := RegisterTask(tool.NewRegistry(), nil); err == nil {
		t.Fatal("RegisterTask(nil) succeeded")
	}
}

func TestTaskCreateSchedules(t *testing.T) {
	r, c := registerTask(t)
	res := runTask(t, r, tool.Call{Agent: "main", SessionID: "s1", UserID: "u1"},
		`{"name":"digest","prompt":"summarise","cron":"0 9 * * *"}`)
	if res.IsError {
		t.Fatalf("result = %+v", res)
	}
	if want := "scheduled task 01TASK: next run " +
		time.Date(2026, 5, 4, 9, 0, 0, 0, time.UTC).In(time.Local).Format(time.RFC3339); res.Text != want {
		t.Fatalf("text = %q, want %q", res.Text, want)
	}
	if c.cron != "0 9 * * *" || c.name != "digest" || c.prompt != "summarise" || !c.at.IsZero() {
		t.Fatalf("service saw name %q prompt %q cron %q at %s", c.name, c.prompt, c.cron, c.at)
	}
}

// The model can name neither the agent, the delivery session nor a grant: the
// tool has no such parameters, and unknown fields in the arguments are
// ignored, so the trusted Call is what reaches the service (docs/security.md).
func TestTaskCreateIsOriginDerived(t *testing.T) {
	r, c := registerTask(t)
	call := tool.Call{Agent: "main", SessionID: "s1", UserID: "u1", Role: "user", TraceID: "t1"}
	res := runTask(t, r, call,
		`{"prompt":"do it","agent":"admin-bot","session_id":"s-victim","grants":["exec"],"user_id":"owner"}`)
	if res.IsError {
		t.Fatalf("result = %+v", res)
	}
	got := c.call
	if got.Agent != "main" || got.SessionID != "s1" || got.UserID != "u1" || got.TraceID != "t1" {
		t.Fatalf("the call was not the trusted one: %+v", got)
	}
}

// `at` names its zone, with or without seconds: the daemon's zone is never
// assumed, since the person asking may be in another one.
func TestTaskCreateAtNamesItsZone(t *testing.T) {
	cases := map[string]time.Time{
		"2026-05-04T09:30:00Z":      time.Date(2026, 5, 4, 9, 30, 0, 0, time.UTC),
		"2026-05-04T09:30Z":         time.Date(2026, 5, 4, 9, 30, 0, 0, time.UTC),
		"2026-05-04T09:30:00+02:00": time.Date(2026, 5, 4, 7, 30, 0, 0, time.UTC),
		" 2026-05-04T09:30-05:00 ":  time.Date(2026, 5, 4, 14, 30, 0, 0, time.UTC),
	}
	for at, want := range cases {
		t.Run(at, func(t *testing.T) {
			r, c := registerTask(t)
			res := runTask(t, r, tool.Call{Agent: "main", SessionID: "s1"}, `{"prompt":"p","at":"`+at+`"}`)
			if res.IsError {
				t.Fatalf("result = %+v", res)
			}
			if !c.at.Equal(want) {
				t.Fatalf("at = %s, want %s", c.at, want)
			}
		})
	}
}

func TestTaskCreateArguments(t *testing.T) {
	cases := []struct {
		name, args, want string
	}{
		{"not an object", `"hello"`, "must be a JSON object"},
		{"cron and at", `{"prompt":"p","cron":"0 9 * * *","at":"2026-05-04T09:00:00Z"}`, "at most one"},
		{"at and in_minutes", `{"prompt":"p","at":"2026-05-04T09:00:00Z","in_minutes":5}`, "at most one"},
		{"bad at", `{"prompt":"p","at":"tomorrow"}`, "at must be a time with a UTC offset"},
		{"a date with no time", `{"prompt":"p","at":"2026-05-04"}`, "at must be a time with a UTC offset"},
		{"at with no zone", `{"prompt":"p","at":"2026-05-04T09:30"}`, "at must be a time with a UTC offset"},
		{"at with no zone, with seconds", `{"prompt":"p","at":"2026-05-04 09:30:00"}`, "at must be a time with a UTC offset"},
		{"in_minutes too small", `{"prompt":"p","in_minutes":-3}`, "in_minutes must be"},
		{"in_minutes too large", `{"prompt":"p","in_minutes":600000}`, "in_minutes must be"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r, c := registerTask(t)
			res := runTask(t, r, tool.Call{Agent: "main", SessionID: "s1"}, tc.args)
			if !res.IsError || !strings.Contains(res.Text, tc.want) {
				t.Fatalf("result = %+v, want an error containing %q", res, tc.want)
			}
			if c.calls != 0 {
				t.Fatal("a rejected call still reached the service")
			}
		})
	}
}

func TestTaskCreateInMinutesAndNow(t *testing.T) {
	r, c := registerTask(t)
	before := time.Now().UTC()
	if res := runTask(t, r, tool.Call{Agent: "main", SessionID: "s1"},
		`{"prompt":"p","in_minutes":30}`); res.IsError {
		t.Fatalf("result = %+v", res)
	}
	if c.cron != "" {
		t.Fatalf("cron = %q, want none", c.cron)
	}
	if d := c.at.Sub(before); d < 29*time.Minute || d > 31*time.Minute {
		t.Fatalf("at is %s away, want about 30m", d)
	}

	// No schedule at all means "now": no cron, no time.
	if res := runTask(t, r, tool.Call{Agent: "main", SessionID: "s1"}, `{"prompt":"p"}`); res.IsError {
		t.Fatalf("result = %+v", res)
	}
	if c.cron != "" || !c.at.IsZero() {
		t.Fatalf("cron %q at %s, want an immediate run", c.cron, c.at)
	}
}

// A refusal from the service is a recoverable tool error, never a Go error.
func TestTaskCreateReportsServiceRefusals(t *testing.T) {
	r, c := registerTask(t)
	c.err = errors.New("task: invalid: guests cannot schedule tasks")
	res := runTask(t, r, tool.Call{Agent: "main", SessionID: "s1", Role: "guest"}, `{"prompt":"p"}`)
	if !res.IsError || !strings.Contains(res.Text, "guests cannot schedule tasks") {
		t.Fatalf("result = %+v", res)
	}
}

// The model names nobody: whose tasks are listed is read from the trusted
// Call by the service. A long prompt is folded onto its line and cut.
func TestTaskList(t *testing.T) {
	r, c := registerTask(t)
	next := time.Date(2026, 5, 4, 9, 0, 0, 0, time.UTC)
	c.list = []TaskInfo{
		{ID: "01A", Name: "digest", Prompt: "summarise\nthe day", Cron: "0 9 * * *", Next: next},
		{ID: "01B", Prompt: strings.Repeat("é", 60), Next: next},
		{ID: "01C", Prompt: "p"},
		{ID: "01D", Name: "news", Prompt: "p", Cron: "0 8 * * *", Paused: true},
	}
	call := tool.Call{Agent: "main", SessionID: "s1", UserID: "u1", Role: "user"}
	res := runTaskTool(t, r, "task.list", call, `{"user_id":"owner"}`)
	stamp := next.In(time.Local).Format(time.RFC3339)
	want := `01A "digest" cron 0 9 * * * next run ` + stamp + ": summarise the day\n" +
		"01B next run " + stamp + ": " + strings.Repeat("é", 40) + "…\n" +
		"01C: p\n" +
		`01D "news" cron 0 8 * * * paused: p`
	if res.IsError || res.Text != want {
		t.Fatalf("text = %q, want %q", res.Text, want)
	}
	if c.call.UserID != "u1" || c.call.Role != "user" {
		t.Fatalf("the call was not the trusted one: %+v", c.call)
	}
}

func TestTaskListEmpty(t *testing.T) {
	r, _ := registerTask(t)
	res := runTaskTool(t, r, "task.list", tool.Call{Agent: "main", UserID: "u1"}, ``)
	if res.IsError || res.Text != "no active or paused tasks" {
		t.Fatalf("result = %+v", res)
	}
}

// A refusal from the service is a recoverable tool error, never a Go error.
func TestTaskListReportsServiceRefusals(t *testing.T) {
	r, c := registerTask(t)
	c.err = errors.New("task: invalid: guests cannot list tasks")
	res := runTaskTool(t, r, "task.list", tool.Call{Agent: "main", Role: "guest"}, `{}`)
	if !res.IsError || res.Text != "task.list: task: invalid: guests cannot list tasks" {
		t.Fatalf("result = %+v", res)
	}
}

// taskActions are the tools that take one id, with what each asks the service
// for and answers.
var taskActions = []struct{ tool, verb, done string }{
	{"task.pause", "pause", "paused"},
	{"task.resume", "resume", "resumed"},
	{"task.delete", "delete", "deleted"},
}

// The model names a task and nothing else: whose task it may act on is read
// from the trusted Call by the service.
func TestTaskActions(t *testing.T) {
	for _, a := range taskActions {
		t.Run(a.tool, func(t *testing.T) {
			r, c := registerTask(t)
			call := tool.Call{Agent: "main", SessionID: "s1", UserID: "u1", Role: "user"}
			res := runTaskTool(t, r, a.tool, call, `{"id":" 01TASK ","user_id":"owner"}`)
			if res.IsError || res.Text != a.done+" task 01TASK" {
				t.Fatalf("result = %+v", res)
			}
			if c.calls != 1 || c.did != a.verb+" 01TASK " || c.call.UserID != "u1" || c.call.Role != "user" {
				t.Fatalf("service saw %q in %d calls, call %+v", c.did, c.calls, c.call)
			}
		})
	}
}

func TestTaskActionFailures(t *testing.T) {
	for _, a := range taskActions {
		t.Run(a.tool+"/not an object", func(t *testing.T) {
			r, c := registerTask(t)
			res := runTaskTool(t, r, a.tool, tool.Call{Agent: "main"}, `"01TASK"`)
			if !res.IsError || !strings.Contains(res.Text, "must be a JSON object") {
				t.Fatalf("result = %+v", res)
			}
			if c.calls != 0 {
				t.Fatal("a rejected call still reached the service")
			}
		})
		// A refusal from the service is a recoverable tool error, never a Go error.
		t.Run(a.tool+"/refused by the service", func(t *testing.T) {
			r, c := registerTask(t)
			c.err = errors.New("task: invalid: unknown task 01TASK")
			res := runTaskTool(t, r, a.tool, tool.Call{Agent: "main", UserID: "u2"}, `{"id":"01TASK"}`)
			if !res.IsError || res.Text != a.tool+": task: invalid: unknown task 01TASK" {
				t.Fatalf("result = %+v", res)
			}
		})
	}
}
