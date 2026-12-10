package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"

	"holaclaw/internal/api/gen"
	"holaclaw/internal/event"
	"holaclaw/internal/store"
)

func TestSessionsListAndArchive(t *testing.T) {
	e := startDaemon(t, "", "")
	ctx := context.Background()
	st := e.daemon.App.Store

	code, out, errOut := runCLI(t, "", "sessions", "list", "--config", e.dir)
	if code != 0 || out != "no sessions\n" {
		t.Fatalf("sessions list with no sessions: exit = %d\n%s%s", code, out, errOut)
	}

	// The ids alone are for another command: no sessions, no output.
	code, out, errOut = runCLI(t, "", "sessions", "list", "-q", "--config", e.dir)
	if code != 0 || out != "" {
		t.Fatalf("sessions list -q with no sessions: exit = %d\nstdout %q\nstderr %q", code, out, errOut)
	}

	owner, err := e.daemon.Auth.Owner(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, conv := range []string{"one", "two"} {
		sess, _, err := st.EnsureSession(ctx, store.Session{
			Key: "main/holaclaw/dm/owner/" + conv, Agent: "main", Kind: store.SessionChat, UserID: owner.ID,
			Origin: event.Origin{Channel: event.ChannelHolaclaw, ChannelType: event.ChannelHolaclaw,
				Conversation: conv, ConversationKind: event.ConversationDM},
		})
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, string(sess.ID))
	}
	if _, err := st.AppendMessage(ctx, event.Message{
		ID: event.NewID(), SessionID: event.ID(ids[1]), TraceID: event.NewID(), Role: event.RoleUser, Text: "what is\nfor lunch?",
	}, false); err != nil {
		t.Fatal(err)
	}

	stampRE := `\d{4}-\d\d-\d\d \d\d:\d\d:\d\dZ`
	// rows checks the list with the archived sessions in it.
	rows := func(wantArchived string) {
		t.Helper()
		code, out, errOut := runCLI(t, "", "sessions", "list", "-a", "--config", e.dir)
		if code != 0 {
			t.Fatalf("sessions list -a: exit = %d\n%s", code, errOut)
		}
		lines := strings.Split(strings.TrimSpace(out), "\n")
		if len(lines) != 3 || !strings.HasPrefix(lines[0], "ID ") {
			t.Fatalf("sessions list = %q", out)
		}
		// Newest first; a session with no message has no preview, and a
		// message is folded onto its row.
		first := regexp.MustCompile(`^` + ids[0] + `\s+main\s+chat\s+holaclaw\s+` + stampRE + `\s+` + wantArchived + `\s+-$`)
		if !first.MatchString(lines[2]) {
			t.Errorf("older row = %q, want archived %s", lines[2], wantArchived)
		}
		second := regexp.MustCompile(`^` + ids[1] + `\s+main\s+chat\s+holaclaw\s+` + stampRE + `\s+-\s+what is for lunch\?$`)
		if !second.MatchString(lines[1]) {
			t.Errorf("newer row = %q", lines[1])
		}
	}
	rows("-")

	for _, flag := range []string{"-q", "--quiet"} {
		code, out, errOut = runCLI(t, "", "sessions", "list", flag, "--config", e.dir)
		if code != 0 || out != ids[1]+"\n"+ids[0]+"\n" {
			t.Fatalf("sessions list %s: exit = %d\nstdout %q\nstderr %q", flag, code, out, errOut)
		}
	}

	// Either state can be asked for twice.
	both := ids[1] + "\n" + ids[0] + "\n"
	for _, step := range []struct{ verb, done, listed, unarchived string }{
		{"archive", "archived", stampRE, ids[1] + "\n"},
		{"archive", "archived", stampRE, ids[1] + "\n"},
		{"unarchive", "unarchived", "-", both},
		{"unarchive", "unarchived", "-", both},
	} {
		code, out, errOut := runCLI(t, "", "sessions", step.verb, ids[0], "--config", e.dir)
		if code != 0 || out != step.done+" "+ids[0]+"\n" {
			t.Fatalf("sessions %s: exit = %d\nstdout %q\nstderr %q", step.verb, code, out, errOut)
		}
		rows(step.listed)
		// Without --all an archived session is left out, with it it is not.
		if code, out, errOut := runCLI(t, "", "sessions", "list", "-q", "--config", e.dir); code != 0 || out != step.unarchived {
			t.Fatalf("sessions list -q after %s: exit = %d\nstdout %q\nstderr %q", step.verb, code, out, errOut)
		}
		if code, out, errOut := runCLI(t, "", "sessions", "list", "-q", "--all", "--config", e.dir); code != 0 || out != both {
			t.Fatalf("sessions list -q --all after %s: exit = %d\nstdout %q\nstderr %q", step.verb, code, out, errOut)
		}
	}

	// With every session archived there is nothing to list.
	code, out, errOut = runCLI(t, "", "sessions", "archive", ids[0], ids[1], "--config", e.dir)
	if code != 0 || out != "archived "+ids[0]+"\narchived "+ids[1]+"\n" {
		t.Fatalf("sessions archive of two: exit = %d\nstdout %q\nstderr %q", code, out, errOut)
	}
	if code, out, errOut := runCLI(t, "", "sessions", "list", "--config", e.dir); code != 0 || out != "no sessions\n" {
		t.Fatalf("sessions list with every session archived: exit = %d\nstdout %q\nstderr %q", code, out, errOut)
	}
	if code, out, errOut := runCLI(t, "", "sessions", "list", "-aq", "--config", e.dir); code != 0 || out != both {
		t.Fatalf("sessions list -aq with every session archived: exit = %d\nstdout %q\nstderr %q", code, out, errOut)
	}

	// A session that does not exist is reported, with nothing on stdout.
	for _, args := range [][]string{{"archive"}, {"delete"}, {"delete", "--force"}} {
		args = append(append([]string{"sessions"}, args...), string(event.NewID()), "--config", e.dir)
		code, out, errOut = runCLI(t, "", args...)
		if code != 1 || out != "" || !strings.Contains(errOut, "not found") {
			t.Fatalf("%v: exit = %d\nstdout %q\nstderr %q", args, code, out, errOut)
		}
	}

	// One id that fails does not stop the others: it is named, and the exit
	// code says so.
	unknown := string(event.NewID())
	code, out, errOut = runCLI(t, "", "sessions", "unarchive", unknown, ids[1], "--config", e.dir)
	if code != 1 || out != "unarchived "+ids[1]+"\n" || !strings.Contains(errOut, "session "+unknown+": ") || !strings.Contains(errOut, "not found") {
		t.Fatalf("unarchive an unknown session and a known one: exit = %d\nstdout %q\nstderr %q", code, out, errOut)
	}

	// delete takes an archived session, and one that is not only with --force.
	stored := func(id string) bool {
		t.Helper()
		_, err := st.GetSession(ctx, event.ID(id))
		if err != nil && !errors.Is(err, store.ErrNotFound) {
			t.Fatal(err)
		}
		return err == nil
	}
	code, out, errOut = runCLI(t, "", "sessions", "delete", ids[1], ids[0], "--config", e.dir)
	if code != 1 || out != "deleted "+ids[0]+"\n" ||
		!strings.Contains(errOut, "session "+ids[1]+": not archived") || !strings.Contains(errOut, "--force") {
		t.Fatalf("delete a session that is not archived and one that is: exit = %d\nstdout %q\nstderr %q", code, out, errOut)
	}
	if stored(ids[0]) || !stored(ids[1]) {
		t.Fatalf("after the delete: archived session stored = %v, the other = %v", stored(ids[0]), stored(ids[1]))
	}
	code, out, errOut = runCLI(t, "", "sessions", "delete", "-f", ids[0], ids[1], "--config", e.dir)
	if code != 1 || out != "deleted "+ids[1]+"\n" || !strings.Contains(errOut, "session "+ids[0]+": ") || !strings.Contains(errOut, "not found") {
		t.Fatalf("delete -f a deleted session and one that is not archived: exit = %d\nstdout %q\nstderr %q", code, out, errOut)
	}
	if stored(ids[1]) {
		t.Fatal("delete -f left the session stored")
	}
	if code, out, errOut := runCLI(t, "", "sessions", "list", "-a", "--config", e.dir); code != 0 || out != "no sessions\n" {
		t.Fatalf("sessions list -a with every session deleted: exit = %d\nstdout %q\nstderr %q", code, out, errOut)
	}
}

func TestSessionsUsage(t *testing.T) {
	for _, args := range [][]string{
		{"sessions", "list", "extra"},
		{"sessions", "archive"},
		{"sessions", "unarchive"},
		{"sessions", "delete"},
		{"sessions", "purge"},
	} {
		if code, _, errOut := runCLI(t, "", args...); code != 2 || !strings.Contains(errOut, "usage: holaclaw sessions") {
			t.Errorf("%v: exit = %d, stderr = %q", args, code, errOut)
		}
	}
}

// A refusal from the daemon is reported, with nothing on stdout.
func TestSessionsRefused(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/v1/status" {
			_ = json.NewEncoder(w).Encode(gen.Status{})
			return
		}
		w.WriteHeader(http.StatusInternalServerError)
		_ = json.NewEncoder(w).Encode(gen.Error{Code: "internal", Message: "the store is closed"})
	}))
	t.Cleanup(srv.Close)
	for _, args := range [][]string{
		{"sessions", "list"},
		{"sessions", "list", "-q"},
		{"sessions", "archive", "s1"},
		{"sessions", "unarchive", "s1"},
		{"sessions", "delete", "s1"},
		{"sessions", "delete", "-f", "s1"},
		{"sessions", "archive", "s1", "s2"},
	} {
		code, out, errOut := runCLI(t, "", append(args, "--addr", srv.URL)...)
		if code != 1 || out != "" || !strings.Contains(errOut, "the store is closed") {
			t.Errorf("%v: exit = %d\nstdout %q\nstderr %q", args, code, out, errOut)
		}
	}
}
