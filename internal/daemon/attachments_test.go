package daemon

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"holaclaw/internal/event"
	"holaclaw/internal/store"
	"holaclaw/internal/testmodel"
	"holaclaw/internal/tool"
)

// attachFixture is a daemon with the owner, another user and a room, each
// with a conversation that was sent files.
type attachFixture struct {
	e                 *env
	owner, ana        event.ID
	dm, dm2, anas, rm store.Session
}

func newAttachFixture(t *testing.T) *attachFixture {
	t.Helper()
	e := start(t, opts{}, testmodel.Step{Text: "ok"})
	f := &attachFixture{e: e, owner: event.ID(e.ownerID())}
	u, err := e.client.CreateIdentity(e.ctx, "ana", "user")
	if err != nil {
		t.Fatal(err)
	}
	f.ana = event.ID(u.Id)
	room, _, err := e.daemon.App.Store.EnsureRoom(e.ctx, "fake", "c1", event.NewID().Time())
	if err != nil {
		t.Fatal(err)
	}
	session := func(key string, user event.ID, kind event.ConversationKind) store.Session {
		t.Helper()
		s, _, err := e.daemon.App.Store.EnsureSession(e.ctx, store.Session{
			Key: key, Agent: "main", Kind: store.SessionChat, UserID: user,
			Origin: event.Origin{Channel: "fake", ChannelType: "fake", Conversation: key, ConversationKind: kind},
		})
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	f.dm = session("main/fake/dm/owner", f.owner, event.ConversationDM)
	f.dm2 = session("main/fake/dm/owner-2", f.owner, event.ConversationDM)
	f.anas = session("main/fake/dm/ana", f.ana, event.ConversationDM)
	f.rm = session("main/fake/room/c1", room.ID, event.ConversationRoom)
	return f
}

// send stores a message with one attachment and returns the attachment.
func (f *attachFixture) send(t *testing.T, sess store.Session, m event.Message, name, body string) event.Attachment {
	t.Helper()
	st := f.e.daemon.App.Store
	b, err := st.PutBlob(f.e.ctx, strings.NewReader(body), "text/plain")
	if err != nil {
		t.Fatal(err)
	}
	a := event.Attachment{ID: event.NewID(), BlobID: b.ID, SHA256: b.ID, MIME: b.MIME, Name: name, Size: b.Size, Kind: event.KindDocument}
	m.ID, m.SessionID, m.TraceID, m.Attachments = event.NewID(), sess.ID, event.NewID(), []event.Attachment{a}
	if _, err := st.AppendMessage(f.e.ctx, m, false); err != nil {
		t.Fatal(err)
	}
	return a
}

// call is the tool call a turn of sess makes.
func (f *attachFixture) call(t *testing.T, sess store.Session) tool.Call {
	t.Helper()
	in, err := f.e.daemon.prepare(f.e.ctx, sess, nil)
	if err != nil {
		t.Fatal(err)
	}
	return in.Call
}

// run runs one of the attachment tools as a turn of sess.
func (f *attachFixture) run(t *testing.T, sess store.Session, name string, args map[string]any) tool.Result {
	t.Helper()
	tl, ok := f.e.daemon.App.Registry.Get(name)
	if !ok {
		t.Fatalf("%s is not registered", name)
	}
	c := f.call(t, sess)
	c.Name = name
	var err error
	if c.Args, err = json.Marshal(args); err != nil {
		t.Fatal(err)
	}
	res, err := tl.Run(f.e.ctx, c)
	if err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	return res
}

// fromUser is a message a person sent; no id is a message with no sender.
func fromUser(id event.ID) event.Message {
	return event.Message{Role: event.RoleUser, UserID: id, Text: "see attached"}
}

// A conversation lists and opens the attachments of its own partition and of
// no other, whatever id it is given.
func TestAttachmentsStayInTheirPartition(t *testing.T) {
	f := newAttachFixture(t)
	mine := f.send(t, f.dm, fromUser(f.owner), "mine.txt", "owner's file")
	mine2 := f.send(t, f.dm2, fromUser(f.owner), "mine-too.txt", "another conversation of the owner")
	theirs := f.send(t, f.anas, fromUser(f.ana), "theirs.txt", "ana's file")
	rooms := f.send(t, f.rm, fromUser(f.ana), "minutes.txt", "the room's file")
	// A session of another agent with the same person is another conversation.
	other := f.dm
	other.ID, other.Key, other.Agent = "", "retired/fake/dm/owner", "retired"
	other, _, err := f.e.daemon.App.Store.EnsureSession(f.e.ctx, other)
	if err != nil {
		t.Fatal(err)
	}
	elsewhere := f.send(t, other, fromUser(f.owner), "elsewhere.txt", "another agent's")

	listed := func(sess store.Session) []event.ID {
		t.Helper()
		got, err := attachments{f.e.daemon}.ListAttachments(f.e.ctx, f.call(t, sess))
		if err != nil {
			t.Fatal(err)
		}
		var ids []event.ID
		for _, a := range got {
			ids = append(ids, a.ID)
		}
		return ids
	}
	// Both of the owner's DMs are one partition, newest first: a file sent
	// in one conversation is found from the other.
	for _, sess := range []store.Session{f.dm, f.dm2} {
		if got := listed(sess); !slices.Equal(got, []event.ID{mine2.ID, mine.ID}) {
			t.Errorf("the owner's list = %v, want %v", got, []event.ID{mine2.ID, mine.ID})
		}
	}
	if got := listed(f.anas); !slices.Equal(got, []event.ID{theirs.ID}) {
		t.Errorf("ana's list = %v, want only hers", got)
	}
	if got := listed(f.rm); !slices.Equal(got, []event.ID{rooms.ID}) {
		t.Errorf("the room's list = %v, want only the room's", got)
	}

	res := f.run(t, f.dm, "attachment.open", map[string]any{"id": string(mine2.ID)})
	want := filepath.Join(f.call(t, f.dm).Scratch, "attachments", string(mine2.ID), "mine-too.txt")
	if res.IsError || !strings.HasPrefix(res.Text, want+"\n") {
		t.Fatalf("open of my own = %q (err=%v), want %s", res.Text, res.IsError, want)
	}
	if got, err := os.ReadFile(want); err != nil || string(got) != "another conversation of the owner" {
		t.Fatalf("copy = %q, %v", got, err)
	}
	for name, id := range map[string]string{
		"another person's attachment": string(theirs.ID),
		"a room's attachment":         string(rooms.ID),
		"another agent's attachment":  string(elsewhere.ID),
		"another person's blob id":    theirs.BlobID,
		"my own blob id":              mine.BlobID,
		"a message id":                string(event.NewID()),
	} {
		if res := f.run(t, f.dm, "attachment.open", map[string]any{"id": id}); !res.IsError {
			t.Errorf("%s: open succeeded: %q", name, res.Text)
		}
	}
	if res := f.run(t, f.anas, "attachment.open", map[string]any{"id": string(mine.ID)}); !res.IsError {
		t.Errorf("ana opened the owner's attachment: %q", res.Text)
	}
	if ents, _ := os.ReadDir(filepath.Join(f.call(t, f.dm).Scratch, "attachments")); len(ents) != 1 {
		t.Errorf("the owner's scratch holds %d copies, want the one that was opened", len(ents))
	}
}

// An attachment is outside content unless the owner sent it.
func TestAttachmentTaintFollowsTheSender(t *testing.T) {
	f := newAttachFixture(t)
	tainted := func(sess store.Session, a event.Attachment) bool {
		t.Helper()
		res := f.run(t, sess, "attachment.open", map[string]any{"id": string(a.ID)})
		if res.IsError {
			t.Fatalf("open %s: %s", a.Name, res.Text)
		}
		return res.Tainted
	}
	for _, tc := range []struct {
		name string
		sess store.Session
		msg  event.Message
		want bool
	}{
		{"the owner, in their DM", f.dm, fromUser(f.owner), false},
		{"no sender: the session's user, the owner", f.dm, fromUser(""), false},
		{"a user, in their DM", f.anas, fromUser(f.ana), true},
		{"no sender: the session's user, not the owner", f.anas, fromUser(""), true},
		{"a user, in a room", f.rm, fromUser(f.ana), true},
		{"the owner, in a room", f.rm, fromUser(f.owner), false},
		{"no sender in a room: the room is nobody", f.rm, fromUser(""), true},
		{"someone who no longer exists", f.dm, fromUser("gone"), true},
		{"the agent's own file", f.dm, event.Message{Role: event.RoleAssistant, Text: "here"}, false},
		{"the agent's file, made from outside content", f.dm, event.Message{Role: event.RoleAssistant, Text: "here", Tainted: true}, true},
	} {
		a := f.send(t, tc.sess, tc.msg, "f.txt", tc.name)
		if got := tainted(tc.sess, a); got != tc.want {
			t.Errorf("%s: tainted = %v, want %v", tc.name, got, tc.want)
		}
	}
}

// Deleting a session removes its scratch folder, and with it the copies it
// made. A copy another conversation of the person made of one of its
// attachments is that conversation's working file, and stays.
func TestDeleteSessionRemovesItsAttachmentCopies(t *testing.T) {
	f := newAttachFixture(t)
	removed := f.send(t, f.dm, fromUser(f.owner), "gone.txt", "of the deleted session")
	kept := f.send(t, f.dm2, fromUser(f.owner), "kept.txt", "of the other session")
	never := f.send(t, f.dm, fromUser(f.owner), "never-opened.txt", "no copy")
	for _, sess := range []store.Session{f.dm, f.dm2} {
		for _, a := range []event.Attachment{removed, kept} {
			if res := f.run(t, sess, "attachment.open", map[string]any{"id": string(a.ID)}); res.IsError {
				t.Fatal(res.Text)
			}
		}
	}
	dir, dir2 := f.call(t, f.dm).Scratch, f.call(t, f.dm2).Scratch

	// Over the API, as `holaclaw sessions delete` does.
	if err := f.e.client.DeleteSession(f.e.ctx, string(f.dm.ID)); err != nil {
		t.Fatal(err)
	}
	if !gone(dir) {
		t.Error("the deleted session's scratch folder is still there")
	}
	for _, a := range []event.Attachment{removed, kept} {
		if gone(filepath.Join(dir2, "attachments", string(a.ID), a.Name)) {
			t.Errorf("deleting a session removed %s from another conversation's scratch folder", a.Name)
		}
	}
	// The other conversation no longer lists what went with the session.
	res := f.run(t, f.dm2, "attachment.list", nil)
	if res.IsError || strings.Contains(res.Text, string(removed.ID)) || strings.Contains(res.Text, string(never.ID)) ||
		!strings.Contains(res.Text, string(kept.ID)) {
		t.Errorf("list after the delete = %q", res.Text)
	}
	// A session with no scratch folder at all is deleted like any other.
	if err := f.e.client.DeleteSession(f.e.ctx, string(f.anas.ID)); err != nil {
		t.Fatalf("delete a session with no scratch folder: %v", err)
	}
}
