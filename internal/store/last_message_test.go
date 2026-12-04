package store

import (
	"context"
	"reflect"
	"testing"

	"holaclaw/internal/event"
)

var _ LastMessageLister = (*SQLite)(nil)

func TestLastMessages(t *testing.T) {
	ctx := context.Background()
	s := newStore(t)
	trace := event.NewID()
	add := func(m event.Message, pending bool) event.Message {
		t.Helper()
		if _, err := s.AppendMessage(ctx, m, pending); err != nil {
			t.Fatalf("append: %v", err)
		}
		return m
	}

	// A: a turn followed by what never counts.
	a := mustSession(t, s, "main/tg-main/a")
	add(msg(a.ID, trace, event.RoleUser, "hi"), false)
	add(msg(a.ID, trace, event.RoleAssistant, "hello"), false)
	add(msg(a.ID, trace, event.RoleTool, "result"), false)
	add(msg(a.ID, trace, event.RoleSystem, "summary"), false)
	add(msg(a.ID, trace, event.RoleUser, "queued"), true)
	// B: empty. C: nothing that counts.
	b := mustSession(t, s, "main/tg-main/b")
	c := mustSession(t, s, "main/tg-main/c")
	add(msg(c.ID, trace, event.RoleTool, "result"), false)
	add(msg(c.ID, trace, event.RoleSystem, "notice"), false)
	add(msg(c.ID, trace, event.RoleUser, "queued"), true)
	// D: an assistant message that only calls tools still counts.
	d := mustSession(t, s, "main/tg-main/d")
	add(msg(d.ID, trace, event.RoleUser, "do it"), false)
	calls := msg(d.ID, trace, event.RoleAssistant, "")
	calls.ToolCalls = []event.ToolCall{{ID: "c1", Name: "memory.save", Arguments: "{}"}}
	add(calls, false)

	got, err := s.LastMessages(ctx)
	if err != nil {
		t.Fatalf("last messages: %v", err)
	}
	if len(got) != 2 {
		t.Fatalf("last messages = %d sessions, want 2 (a, d): %v", len(got), got)
	}
	transcript, err := s.ListMessages(ctx, a.ID, "", 0)
	if err != nil {
		t.Fatalf("list messages: %v", err)
	}
	if want := transcript[1]; !reflect.DeepEqual(got[a.ID], want) {
		t.Errorf("a = %+v, want the listed assistant message %+v", got[a.ID], want)
	}
	if m := got[d.ID]; m.ID != calls.ID || len(m.ToolCalls) != 1 {
		t.Errorf("d = %+v, want the tool-calling assistant message", m)
	}
	for _, id := range []event.ID{b.ID, c.ID} {
		if m, ok := got[id]; ok {
			t.Errorf("session %s has last message %+v, want none", id, m)
		}
	}

	// The filter answers only the sessions asked for.
	got, err = s.LastMessages(ctx, b.ID, d.ID)
	if err != nil {
		t.Fatalf("last messages b, d: %v", err)
	}
	if _, ok := got[a.ID]; ok || len(got) != 1 || got[d.ID].ID != calls.ID {
		t.Errorf("last messages b, d = %v, want d alone", got)
	}
}

// A mailbox entry taken after the answer is placed after it: the last message
// follows the transcript's order, not the ids.
func TestLastMessagesFollowsTranscriptOrder(t *testing.T) {
	ctx := context.Background()
	s := newStore(t)
	sess := mustSession(t, s, "main/tg-main/order")
	trace := event.NewID()
	queued := msg(sess.ID, trace, event.RoleUser, "queued first")
	answer := msg(sess.ID, trace, event.RoleAssistant, "answered later")
	if _, err := s.AppendMessage(ctx, queued, true); err != nil {
		t.Fatalf("append queued: %v", err)
	}
	if _, err := s.AppendMessage(ctx, answer, false); err != nil {
		t.Fatalf("append answer: %v", err)
	}
	if _, err := s.TakePending(ctx, sess.ID, false); err != nil {
		t.Fatalf("take pending: %v", err)
	}
	got, err := s.LastMessages(ctx, sess.ID)
	if err != nil {
		t.Fatalf("last messages: %v", err)
	}
	if got[sess.ID].ID != queued.ID {
		t.Errorf("last message = %q, want the taken entry %q", got[sess.ID].Text, queued.Text)
	}
}

func TestLastMessagesClosedStore(t *testing.T) {
	s := newStore(t)
	_ = s.db.Close()
	if _, err := s.LastMessages(context.Background()); err == nil {
		t.Error("last messages on a closed store: no error")
	}
}
