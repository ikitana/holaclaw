package daemon

import (
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"holaclaw/internal/api"
	"holaclaw/internal/auth"
	"holaclaw/internal/event"
	"holaclaw/internal/scratch"
	"holaclaw/internal/store"
	"holaclaw/internal/testmodel"
)

// keep writes one file in a scratch folder, creating the folder.
func keep(t *testing.T, dir, name, body string) {
	t.Helper()
	write(t, filepath.Join(dir, name), body)
}

func gone(path string) bool {
	_, err := os.Stat(path)
	return errors.Is(err, os.ErrNotExist)
}

// A turn runs with the scratch folder of its own session, and its system
// prompt says where files go to an agent with a tool that reaches it.
func TestTurnGetsTheScratchFolderOfItsSession(t *testing.T) {
	e := start(t, opts{tools: `["files","memory"]`}, testmodel.Step{Text: "ok"})
	sess := e.session("s1")
	evs := e.watch(sess.Id)
	e.send(sess.Id, "hello")
	evs.await(event.Reply)

	want := scratch.Dir(e.dataDir, "main", sess.Id)
	rule := filepath.Join(e.dataDir, "workspace", "main") + " is the workspace"
	if got := e.model.Requests()[0].System(); !strings.Contains(got, "your scratch folder") || !strings.Contains(got, rule) {
		t.Fatalf("the system prompt does not say where files go:\n%s", got)
	}
	// Naming it does not make it: the folder is there from its first use.
	if !gone(want) {
		t.Errorf("%s exists before any tool used it", want)
	}

	// Another conversation of the same person has its own folder, and so do a
	// room and a task run.
	st := e.daemon.App.Store
	stored, err := st.GetSession(e.ctx, event.ID(sess.Id))
	if err != nil {
		t.Fatal(err)
	}
	again, room, task := stored, stored, stored
	again.ID = "AGAIN"
	room.Origin.ConversationKind, room.UserID, room.ID = event.ConversationRoom, "ROOM", "ROOMSESSION"
	task.Kind, task.ID = store.SessionTask, "TASK"
	seen := map[string]string{}
	for name, s := range map[string]store.Session{"dm": stored, "again": again, "room": room, "task": task} {
		in, err := e.daemon.prepare(e.ctx, s, nil)
		if err != nil {
			t.Fatalf("prepare %s: %v", name, err)
		}
		if in.Call.Scratch != scratch.Dir(e.dataDir, "main", string(s.ID)) {
			t.Errorf("%s: scratch = %q, session %q", name, in.Call.Scratch, s.ID)
		}
		if in.Call.Fetched != scratch.FetchedList(e.dataDir, "main", string(s.ID)) {
			t.Errorf("%s: fetched list = %q, session %q", name, in.Call.Fetched, s.ID)
		}
		if other, dup := seen[in.Call.Scratch]; dup {
			t.Errorf("%s and %s share %s", name, other, in.Call.Scratch)
		}
		seen[in.Call.Scratch] = name
	}
	if seen[want] != "dm" {
		t.Errorf("the DM's folder is not %s: %v", want, seen)
	}
}

// An agent with no tool that takes a path is not told about the folder.
func TestTurnWithoutFileToolsIsNotToldAboutScratch(t *testing.T) {
	e := start(t, opts{}, testmodel.Step{Text: "ok"})
	sess := e.session("s1")
	evs := e.watch(sess.Id)
	e.send(sess.Id, "hello")
	evs.await(event.Reply)
	r := e.model.Requests()[0]
	if got := r.System() + r.Text(); strings.Contains(got, "scratch") {
		t.Fatalf("the prompt names a scratch folder:\n%s", got)
	}
}

// chatOf makes a session of an agent for an identity.
func chatOf(t *testing.T, e *env, key, agent string, kind store.SessionKind, user event.ID) store.Session {
	t.Helper()
	s, _, err := e.daemon.App.Store.EnsureSession(e.ctx, store.Session{
		Key: key, Agent: agent, Kind: kind, UserID: user,
		Origin: event.Origin{Channel: event.ChannelHolaclaw, ChannelType: event.ChannelHolaclaw,
			Conversation: key, ConversationKind: event.ConversationDM},
	})
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// Deleting an identity removes the scratch folders of its sessions in every
// agent, whether or not its memory is kept, and nobody else's.
func TestDeleteIdentityRemovesItsScratch(t *testing.T) {
	e := start(t, opts{}, testmodel.Step{Text: "ok"})
	u, err := e.client.CreateIdentity(e.ctx, "ana", "user")
	if err != nil {
		t.Fatal(err)
	}
	id, owner := event.ID(u.Id), event.ID(e.ownerID())
	dir := func(s store.Session) string { return scratch.Dir(e.dataDir, s.Agent, string(s.ID)) }
	mine := dir(chatOf(t, e, "main/holaclaw/dm/ana/1", "main", store.SessionChat, id))
	second := dir(chatOf(t, e, "main/holaclaw/dm/ana/2", "main", store.SessionChat, id))
	// An agent that is no longer configured still has its sessions.
	old := dir(chatOf(t, e, "retired/holaclaw/dm/ana/1", "retired", store.SessionChat, id))
	owners := dir(chatOf(t, e, "main/holaclaw/dm/owner/1", "main", store.SessionChat, owner))
	for _, d := range []string{mine, second, old, owners} {
		keep(t, d, "work/report.txt", "draft")
	}
	workspace := filepath.Join(e.dataDir, "workspace", "main", "shared.txt")
	write(t, workspace, "shared")

	if _, err := e.client.DeleteIdentity(e.ctx, u.Id, true); err != nil {
		t.Fatal(err)
	}
	if !gone(mine) || !gone(second) || !gone(old) {
		t.Error("the deleted identity's scratch folders are still there")
	}
	if gone(owners) || gone(workspace) {
		t.Error("deleting an identity removed a folder that is not its own")
	}
}

// Deleting a room removes the scratch folder of the room's session.
func TestDeleteRoomRemovesItsScratch(t *testing.T) {
	f := newRoomFixture(t, "c1")
	d := f.e.daemon
	in, err := d.prepare(f.e.ctx, f.sess, nil)
	if err != nil {
		t.Fatal(err)
	}
	if in.Call.Scratch != scratch.Dir(f.e.dataDir, "main", string(f.sess.ID)) {
		t.Fatalf("room scratch = %q", in.Call.Scratch)
	}
	members := scratch.Dir(f.e.dataDir, "main", string(chatOf(t, f.e, "main/holaclaw/dm/member", "main", store.SessionChat, f.user.ID).ID))
	keep(t, in.Call.Scratch, "minutes.txt", "x")
	keep(t, members, "own.txt", "x")

	if _, err := d.Auth.DeleteIdentity(f.e.ctx, f.room.ID, false, f.owner.ID); err != nil {
		t.Fatal(err)
	}
	if !gone(in.Call.Scratch) {
		t.Error("the deleted room's scratch folder is still there")
	}
	if gone(members) {
		t.Error("deleting a room removed a member's scratch folder")
	}
}

// A scratch folder goes with its session, and with nothing else: not with
// another conversation of the same person, and not when it is archived.
func TestDeleteSessionRemovesItsScratch(t *testing.T) {
	e := start(t, opts{}, testmodel.Step{Text: "ok"})
	st := e.daemon.App.Store
	owner := event.ID(e.ownerID())
	run := chatOf(t, e, "main/task/run1", "main", store.SessionTask, owner)
	first := chatOf(t, e, "main/holaclaw/dm/c1", "main", store.SessionChat, owner)
	second := chatOf(t, e, "main/holaclaw/dm/c2", "main", store.SessionChat, owner)
	dir := func(s store.Session) string { return scratch.Dir(e.dataDir, s.Agent, string(s.ID)) }
	for _, s := range []store.Session{run, first, second} {
		keep(t, dir(s), "notes.txt", "x")
	}

	if _, err := st.SetSessionArchive(e.ctx, second.ID, store.SessionArchived); err != nil {
		t.Fatal(err)
	}
	if gone(dir(second)) {
		t.Fatal("archiving a session removed its scratch folder")
	}
	for _, s := range []store.Session{run, first} {
		if err := e.daemon.forgetSession(e.ctx, s.ID); err != nil {
			t.Fatalf("forgetSession %s: %v", s.Key, err)
		}
		if !gone(dir(s)) {
			t.Errorf("the scratch folder of %s outlived its session", s.Key)
		}
	}
	if gone(dir(second)) {
		t.Error("deleting a session removed the folder of another conversation of the same person")
	}
	// A session that never used its folder has nothing to remove.
	if err := e.daemon.forgetSession(e.ctx, first.ID); err != nil {
		t.Errorf("forgetSession with no folder: %v", err)
	}
	if err := e.daemon.forgetSession(e.ctx, "no-such-session"); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("forgetSession of a missing session = %v", err)
	}
}

// A session, or an identity, deleted while a turn runs: the turn is stopped
// and has ended before the folder is removed, so no tool call of it makes the
// folder again. A read-only tree a command left in it does not stop either.
func TestDeletingStopsTheTurnBeforeItRemovesTheFolder(t *testing.T) {
	for name, del := range map[string]func(e *env, id string) error{
		"session":  func(e *env, id string) error { return e.client.DeleteSession(e.ctx, id) },
		"identity": func(e *env, _ string) error { return e.daemon.beforeDeleteUser(e.ctx, event.ID(e.ownerID())) },
	} {
		t.Run(name, func(t *testing.T) {
			e := start(t, opts{}, testmodel.Step{Text: "never", Delay: time.Minute})
			sess := e.session("s1")
			dir := scratch.Dir(e.dataDir, "main", sess.Id)
			keep(t, dir, "go/pkg/mod/lib/a.go", "package a\n")
			locked := filepath.Join(dir, "go", "pkg", "mod", "lib")
			if err := os.Chmod(locked, 0o500); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = os.Chmod(locked, 0o700) }) // if the test fails, let TempDir clean up

			e.send(sess.Id, "hello")
			for deadline := time.Now().Add(wait); len(e.model.Requests()) == 0; time.Sleep(10 * time.Millisecond) {
				if time.Now().After(deadline) {
					t.Fatal("the turn never reached the model")
				}
			}
			if err := del(e, sess.Id); err != nil {
				t.Fatalf("delete: %v", err)
			}
			// The turn was stopped, not waited out: its model call takes a minute.
			if len(e.model.Requests()) != 1 {
				t.Errorf("model calls = %d, want the one that was cut", len(e.model.Requests()))
			}
			if !gone(dir) {
				t.Error("the scratch folder is still there")
			}
		})
	}
}

// An operator clears the folder of a conversation while a turn runs in it:
// the turn is stopped and has ended before the folder goes. Clearing what is
// not that conversation's folder stops nothing.
func TestClearingStopsTheTurnBeforeItRemovesTheFolder(t *testing.T) {
	e := start(t, opts{}, testmodel.Step{Text: "never", Delay: time.Minute})
	sess := e.session("s1")
	id := event.ID(sess.Id)
	dir := scratch.Dir(e.dataDir, "main", sess.Id)
	keep(t, dir, "notes.txt", "x")
	keep(t, scratch.Dir(e.dataDir, "zeta", sess.Id), "notes.txt", "x")

	e.send(sess.Id, "hello")
	for deadline := time.Now().Add(wait); len(e.model.Requests()) == 0; time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the turn never reached the model")
		}
	}
	back := scratchBackend{d: e.daemon}
	// Another agent's folder under the same name is not this conversation's.
	if err := back.ClearScratch(e.ctx, "zeta", sess.Id); err != nil {
		t.Fatalf("clear another agent's folder: %v", err)
	}
	if err := back.ClearScratch(e.ctx, "main", "no-such-session"); !errors.Is(err, scratch.ErrNotFound) {
		t.Fatalf("clear a missing folder = %v", err)
	}
	if !e.daemon.Sessions.Busy(id) {
		t.Fatal("clearing another folder stopped the turn")
	}

	if err := back.ClearScratch(e.ctx, "main", sess.Id); err != nil {
		t.Fatalf("clear: %v", err)
	}
	stopped(t, e, id)
	if len(e.model.Requests()) != 1 {
		t.Errorf("model calls = %d, want the one that was cut", len(e.model.Requests()))
	}
	if !gone(dir) {
		t.Error("the scratch folder is still there")
	}
}

// stopped fails the test unless the turn of a session, whose model call takes
// a minute, is over. The session's loop looks at its mailbox once more after a
// turn, so it is given a moment to settle.
func stopped(t *testing.T, e *env, id event.ID) {
	t.Helper()
	for deadline := time.Now().Add(wait); e.daemon.Sessions.Busy(id); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the turn is still running")
		}
	}
}

// Deleting a session stops its turn before anything derived from it is
// removed, the recall memory included: a turn left running could save a
// summary after it was forgotten.
func TestForgettingASessionStopsItsTurn(t *testing.T) {
	e := start(t, opts{}, testmodel.Step{Text: "never", Delay: time.Minute})
	sess := e.session("s1")
	id := event.ID(sess.Id)
	e.send(sess.Id, "hello")
	for deadline := time.Now().Add(wait); len(e.model.Requests()) == 0; time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the turn never reached the model")
		}
	}
	if err := e.daemon.forgetSession(e.ctx, id); err != nil {
		t.Fatalf("forgetSession: %v", err)
	}
	stopped(t, e, id)
}

// The admin API lists the folders with what they hold and whose session they
// are, and clears one.
func TestScratchAPIListsAndClears(t *testing.T) {
	e := start(t, opts{listen: true}, testmodel.Step{Text: "ok"})
	if got, err := e.client.ListScratch(e.ctx); err != nil || len(got) != 0 {
		t.Fatalf("list with no folders = %v, %v", got, err)
	}
	sess := e.session("s1")
	small := scratch.Dir(e.dataDir, "main", sess.Id)
	big := scratch.Dir(e.dataDir, "main", "01JSOMEONEELSE")
	other := scratch.Dir(e.dataDir, "zeta", sess.Id)
	keep(t, small, "a.txt", "abc")
	keep(t, big, "deep/b.bin", strings.Repeat("x", 4096))
	keep(t, other, "c.txt", "c")

	got, err := e.client.ListScratch(e.ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 3 {
		t.Fatalf("list = %+v, want three folders", got)
	}
	// By agent, the largest first.
	if got[0].Agent != "main" || got[0].Id != "01JSOMEONEELSE" || got[0].Size != 4096 {
		t.Errorf("first = %+v, want main's 4096-byte folder", got[0])
	}
	if got[1].Agent != "main" || got[1].Size != 3 || got[1].Id != sess.Id {
		t.Errorf("second = %+v, want the 3-byte folder of %s", got[1], sess.Id)
	}
	if got[2].Agent != "zeta" || got[2].Id != sess.Id || got[2].ModifiedAt.IsZero() {
		t.Errorf("third = %+v, want the other agent's folder", got[2])
	}

	if err := e.client.ClearScratch(e.ctx, "main", got[0].Id); err != nil {
		t.Fatal(err)
	}
	if !gone(big) || gone(small) || gone(other) {
		t.Fatal("clear did not delete exactly the folder it named")
	}
	// What is not a folder is a 404, and reaches nothing.
	workspace := filepath.Join(e.dataDir, "workspace", "main", "keep.txt")
	write(t, workspace, "x")
	var ce *api.ClientError
	for _, c := range []struct{ agent, id string }{
		{"main", got[0].Id},
		{"main", "no-such-session"},
		{"ghost", got[1].Id},
		{"..", got[1].Id},
		{"main", ".."},
	} {
		err := e.client.ClearScratch(e.ctx, c.agent, c.id)
		if !errors.As(err, &ce) || ce.Status != http.StatusNotFound {
			t.Errorf("clear %q %q = %v, want 404", c.agent, c.id, err)
		}
	}
	if gone(small) || gone(workspace) {
		t.Fatal("a refused clear deleted something")
	}

	// Admin scope only: a client token is refused both operations.
	secret, _, err := e.daemon.Auth.CreateToken(e.ctx, "app", auth.ScopeClient, event.ID(e.ownerID()))
	if err != nil {
		t.Fatal(err)
	}
	client, err := api.Dial("http://"+e.tcpAddr(), secret)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := client.ListScratch(e.ctx); !errors.As(err, &ce) || ce.Status != http.StatusForbidden {
		t.Errorf("list with a client token = %v, want 403", err)
	}
	if err := client.ClearScratch(e.ctx, "main", got[1].Id); !errors.As(err, &ce) || ce.Status != http.StatusForbidden {
		t.Errorf("clear with a client token = %v, want 403", err)
	}
	if gone(small) {
		t.Fatal("a client token cleared a folder")
	}
}
