package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"
	"time"

	"holaclaw/internal/api/gen"
	"holaclaw/internal/store"
	"holaclaw/internal/tool"
)

func TestTasksList(t *testing.T) {
	e := startDaemon(t, "", "")
	ctx := context.Background()

	code, out, errOut := runCLI(t, "", "tasks", "list", "--config", e.dir)
	if code != 0 || out != "no tasks\n" {
		t.Fatalf("tasks list with no tasks: exit = %d\n%s%s", code, out, errOut)
	}

	owner, err := e.daemon.Auth.Owner(ctx)
	if err != nil {
		t.Fatal(err)
	}
	// Tasks come from an agent's tools, so the test calls what the tools call.
	sess, _, err := e.daemon.App.Store.EnsureSession(ctx, store.Session{
		Key: "main/test/dm/owner", Agent: "main", Kind: store.SessionChat, UserID: owner.ID, CreatedAt: time.Now(),
	})
	if err != nil {
		t.Fatal(err)
	}
	call := tool.Call{Agent: "main", SessionID: sess.ID, UserID: owner.ID, Role: "owner", RunKind: tool.RunInteractive}
	tasks := e.daemon.App.Tasks
	recurring, _, err := tasks.CreateFromTool(ctx, call, "notifications", "Summarise my\nunread notifications.", "0 8 * * MON-FRI", time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	once, _, err := tasks.CreateFromTool(ctx, call, "", "Send the invoice.", "", time.Now().Add(48*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if err := tasks.PauseFromTool(ctx, call, once); err == nil || !strings.Contains(err.Error(), "use task.delete") {
		t.Fatalf("pause of a one-shot task = %v", err)
	}
	if err := tasks.PauseFromTool(ctx, call, recurring); err != nil {
		t.Fatal(err)
	}

	// What `task.list` shows: the paused task as paused, and nothing to a guest.
	listed, err := tasks.ListFromTool(ctx, call)
	if err != nil || len(listed) != 2 {
		t.Fatalf("ListFromTool = %+v, %v", listed, err)
	}
	if l := listed[0]; l.ID != recurring || l.Name != "notifications" || l.Cron != "0 8 * * MON-FRI" ||
		l.Prompt != "Summarise my\nunread notifications." || !l.Paused || !l.Next.IsZero() {
		t.Fatalf("listed task = %+v", l)
	}
	if l := listed[1]; l.ID != once || l.Paused || l.Next.IsZero() {
		t.Fatalf("listed one-shot task = %+v", l)
	}
	guest := call
	guest.Role = "guest"
	if _, err := tasks.ListFromTool(ctx, guest); err == nil {
		t.Fatal("a guest listed tasks")
	}

	code, out, errOut = runCLI(t, "", "tasks", "list", "--config", e.dir)
	if code != 0 {
		t.Fatalf("tasks list: exit = %d\n%s", code, errOut)
	}
	lines := strings.Split(strings.TrimSpace(out), "\n")
	if len(lines) != 3 || !strings.HasPrefix(lines[0], "ID ") {
		t.Fatalf("tasks list = %q", out)
	}
	// Newest first; a prompt is folded onto its row, and a task that never
	// ran has no last run.
	stampRE := `\d{4}-\d\d-\d\d \d\d:\d\d:\d\dZ`
	wantOnce := regexp.MustCompile(`^` + once + `\s+main\s+-\s+at ` + stampRE + `\s+active\s+` + stampRE + `\s+-\s+Send the invoice\.$`)
	if !wantOnce.MatchString(lines[1]) {
		t.Errorf("one-shot row = %q", lines[1])
	}
	wantRecurring := regexp.MustCompile(`^` + recurring + `\s+main\s+notifications\s+0 8 \* \* MON-FRI\s+paused\s+-\s+-\s+Summarise my unread notifications\.$`)
	if !wantRecurring.MatchString(lines[2]) {
		t.Errorf("recurring row = %q", lines[2])
	}
}

// An admin pauses, resumes and deletes any user's task from the CLI. The
// daemon's refusals are reported.
func TestTasksPauseResumeAndDelete(t *testing.T) {
	e := startDaemon(t, "", "")
	ctx := context.Background()
	owner, err := e.daemon.Auth.Owner(ctx)
	if err != nil {
		t.Fatal(err)
	}
	sess, _, err := e.daemon.App.Store.EnsureSession(ctx, store.Session{
		Key: "main/test/dm/owner", Agent: "main", Kind: store.SessionChat, UserID: owner.ID, CreatedAt: time.Now(),
	})
	if err != nil {
		t.Fatal(err)
	}
	call := tool.Call{Agent: "main", SessionID: sess.ID, UserID: owner.ID, Role: "owner", RunKind: tool.RunInteractive}
	tasks := e.daemon.App.Tasks
	first, _, err := tasks.CreateFromTool(ctx, call, "digest", "Summarise my notifications.", "0 8 * * *", time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	second, _, err := tasks.CreateFromTool(ctx, call, "invoice", "Send the invoice.", "0 9 * * *", time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	status := func(id string) string {
		t.Helper()
		_, out, _ := runCLI(t, "", "tasks", "list", "--config", e.dir)
		for _, line := range strings.Split(out, "\n") {
			if strings.HasPrefix(line, id) {
				return strings.Fields(strings.SplitN(line, " * * *", 2)[1])[0]
			}
		}
		return ""
	}

	once, _, err := tasks.CreateFromTool(ctx, call, "gift", "Buy the gift.", "", time.Now().Add(48*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	// run is one command that must succeed and print what it did.
	run := func(verb, id, done string) {
		t.Helper()
		code, out, errOut := runCLI(t, "", "tasks", verb, id, "--config", e.dir)
		if code != 0 || out != done+" "+id+"\n" {
			t.Fatalf("tasks %s %s: exit = %d\n%s%s", verb, id, code, out, errOut)
		}
	}
	// refused is one command that must print the API's error and nothing else.
	refused := func(verb, id, want string) {
		t.Helper()
		code, out, errOut := runCLI(t, "", "tasks", verb, id, "--config", e.dir)
		if code != 1 || out != "" || !strings.Contains(errOut, want) {
			t.Fatalf("tasks %s %s: exit = %d\nstdout %q\nstderr %q, want %q", verb, id, code, out, errOut, want)
		}
	}

	run("pause", first, "paused")
	if got := status(first); got != "paused" {
		t.Fatalf("status after pause = %q", got)
	}
	refused("pause", first, "the task is not active")
	refused("pause", once, "the task runs only once")
	run("resume", first, "resumed")
	if got := status(first); got != "active" {
		t.Fatalf("status after resume = %q", got)
	}
	refused("resume", first, "the task is not paused")
	run("pause", first, "paused")

	// Delete takes a task in any status, one that runs once included.
	for _, id := range []string{first, second, once} {
		run("delete", id, "deleted")
	}
	if code, out, _ := runCLI(t, "", "tasks", "list", "--config", e.dir); code != 0 || out != "no tasks\n" {
		t.Fatalf("tasks list after the deletes: exit = %d\n%s", code, out)
	}
	if listed, err := tasks.ListFromTool(ctx, call); err != nil || len(listed) != 0 {
		t.Fatalf("active tasks after the deletes = %+v, %v", listed, err)
	}

	for _, verb := range []string{"pause", "resume", "delete"} {
		refused(verb, "no-such-task", "not found")
	}
}

func TestTasksListUsage(t *testing.T) {
	for _, args := range [][]string{
		{"tasks", "list", "extra"},
		{"tasks", "show"},
		{"tasks", "cancel", "a"}, // removed: pause or delete instead
		{"tasks", "pause"},
		{"tasks", "resume"},
		{"tasks", "resume", "a", "b"},
		{"tasks", "delete"},
		{"tasks", "delete", "a", "b"},
	} {
		if code, _, errOut := runCLI(t, "", args...); code != 2 || !strings.Contains(errOut, "usage: holaclaw tasks") {
			t.Errorf("%v: exit = %d, stderr = %q", args, code, errOut)
		}
	}
}

// A refusal from the daemon is reported, with nothing on stdout.
func TestTasksListRefused(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/v1/status" {
			_ = json.NewEncoder(w).Encode(gen.Status{})
			return
		}
		w.WriteHeader(http.StatusForbidden)
		_ = json.NewEncoder(w).Encode(gen.Error{Code: "forbidden", Message: "the admin scope is required"})
	}))
	t.Cleanup(srv.Close)
	code, out, errOut := runCLI(t, "", "tasks", "list", "--addr", srv.URL)
	if code != 1 || out != "" || !strings.Contains(errOut, "the admin scope is required") {
		t.Fatalf("exit = %d\nstdout %q\nstderr %q", code, out, errOut)
	}
}
