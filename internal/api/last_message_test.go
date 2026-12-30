package api

import (
	"context"
	"errors"
	"net/http"
	"reflect"
	"testing"
	"time"

	"holaclaw/internal/api/gen"
	"holaclaw/internal/event"
	"holaclaw/internal/store"
)

// TestSessionLastMessage: the preview is the last user or assistant message
// the messages list returns, in list and get, and absent while there is none.
func TestSessionLastMessage(t *testing.T) {
	h := newHarness(t)
	sess := h.newSession(h.ownerToken, gen.SessionCreate{Conversation: ptr("preview")})
	empty := h.newSession(h.ownerToken, gen.SessionCreate{Conversation: ptr("preview-empty")})
	id, trace := event.ID(sess.Id), event.NewID()
	h.appendInto(id, trace, event.RoleUser, "hi")
	h.appendInto(id, trace, event.RoleAssistant, "hello")
	h.appendInto(id, trace, event.RoleTool, "result")
	h.appendInto(id, trace, event.RoleSystem, "summary")
	if _, err := h.st.AppendMessage(context.Background(), event.Message{
		Schema: event.SchemaVersion, ID: event.NewID(), SessionID: id, TraceID: trace,
		Role: event.RoleUser, Text: "queued", CreatedAt: time.Now().UTC(),
	}, true); err != nil {
		t.Fatalf("append pending: %v", err)
	}

	msgs := decode[struct {
		Messages []gen.Message `json:"messages"`
	}](t, h.do(http.MethodGet, "/sessions/"+sess.Id+"/messages", h.ownerToken, nil), http.StatusOK).Messages
	if len(msgs) != 4 {
		t.Fatalf("messages = %d, want 4", len(msgs))
	}
	want := msgs[1]

	list := decode[struct {
		Sessions []gen.Session `json:"sessions"`
	}](t, h.do(http.MethodGet, "/sessions", h.ownerToken, nil), http.StatusOK)
	seen := 0
	for _, s := range list.Sessions {
		switch s.Id {
		case sess.Id:
			if s.LastMessage == nil || !reflect.DeepEqual(*s.LastMessage, want) {
				t.Errorf("listed last message = %+v, want %+v", s.LastMessage, want)
			}
			seen++
		case empty.Id:
			if s.LastMessage != nil {
				t.Errorf("empty session listed with last message %+v", s.LastMessage)
			}
			seen++
		}
	}
	if seen != 2 {
		t.Fatalf("listed %d of the 2 sessions", seen)
	}
	got := decode[gen.Session](t, h.do(http.MethodGet, "/sessions/"+sess.Id, h.ownerToken, nil), http.StatusOK)
	if got.LastMessage == nil || !reflect.DeepEqual(*got.LastMessage, want) {
		t.Errorf("got last message = %+v, want %+v", got.LastMessage, want)
	}
	wire := decode[map[string]any](t, h.do(http.MethodGet, "/sessions/"+empty.Id, h.ownerToken, nil), http.StatusOK)
	if _, ok := wire["last_message"]; ok {
		t.Errorf("empty session on the wire has last_message: %v", wire["last_message"])
	}
	// createSession answers without it, even for a conversation that has one.
	again := decode[gen.Session](t, h.do(http.MethodPost, "/sessions", h.ownerToken,
		gen.SessionCreate{Conversation: ptr("preview")}), http.StatusOK)
	if again.LastMessage != nil {
		t.Errorf("createSession last message = %+v, want none", again.LastMessage)
	}
}

// A message that started a turn with nobody writing it is in no transcript
// and no preview: a task's result in its chat, and the prompt of a run in
// the task's session. The trace still has it.
func TestTranscriptLeavesOutWhatNobodyWrote(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	messages := func(path string) []gen.Message {
		t.Helper()
		return decode[struct {
			Messages []gen.Message `json:"messages"`
		}](t, h.do(http.MethodGet, path, h.ownerToken, nil), http.StatusOK).Messages
	}
	texts := func(msgs []gen.Message) []string {
		out := make([]string, 0, len(msgs))
		for _, m := range msgs {
			out = append(out, *m.Text)
		}
		return out
	}

	chat := h.newSession(h.ownerToken, gen.SessionCreate{Conversation: ptr("reports")})
	id, trace := event.ID(chat.Id), event.NewID()
	h.appendInto(id, event.NewID(), event.RoleUser, "hi")
	h.appendInto(id, event.NewID(), event.RoleAssistant, "hello")
	// Results fill more than a page of the store on their own.
	for range 3 {
		if _, err := h.st.AppendMessage(ctx, event.Message{
			ID: event.NewID(), SessionID: id, TraceID: trace, Role: event.RoleUser, Text: "3 unread",
			Task: &event.TaskResult{ID: "t1", Name: "digest"},
		}, false); err != nil {
			t.Fatalf("append task result: %v", err)
		}
	}
	h.appendInto(id, trace, event.RoleAssistant, "your digest ran")

	path := "/sessions/" + chat.Id + "/messages"
	if got := texts(messages(path)); !reflect.DeepEqual(got, []string{"hi", "hello", "your digest ran"}) {
		t.Errorf("transcript = %q", got)
	}
	// A reply delivered as an assistant message names its task and is shown.
	other := h.newSession(h.ownerToken, gen.SessionCreate{Conversation: ptr("delivered")})
	if _, err := h.st.AppendMessage(ctx, event.Message{
		ID: event.NewID(), SessionID: event.ID(other.Id), TraceID: event.NewID(), Role: event.RoleAssistant, Text: "3 unread",
		Task: &event.TaskResult{ID: "t1", Name: "digest"},
	}, false); err != nil {
		t.Fatalf("append task reply: %v", err)
	}
	shown := messages("/sessions/" + other.Id + "/messages")
	if len(shown) != 1 || shown[0].Task == nil || shown[0].Task.Id != "t1" || shown[0].Role != gen.MessageRoleAssistant {
		t.Errorf("transcript = %+v, want the task's reply with its task", shown)
	}
	last := decode[gen.Session](t, h.do(http.MethodGet, "/sessions/"+other.Id, h.ownerToken, nil), http.StatusOK)
	if last.LastMessage == nil || *last.LastMessage.Text != "3 unread" {
		t.Errorf("last message = %+v, want the task's reply", last.LastMessage)
	}
	// A page is filled past what was left out, and the next one goes on.
	page := messages(path + "?limit=2")
	if got := texts(page); !reflect.DeepEqual(got, []string{"hi", "hello"}) {
		t.Fatalf("first page = %q", got)
	}
	page = messages(path + "?limit=2&after=" + page[1].Id)
	if got := texts(page); !reflect.DeepEqual(got, []string{"your digest ran"}) {
		t.Errorf("second page = %q", got)
	}
	got := decode[gen.Session](t, h.do(http.MethodGet, "/sessions/"+chat.Id, h.ownerToken, nil), http.StatusOK)
	if got.LastMessage == nil || *got.LastMessage.Text != "your digest ran" {
		t.Errorf("last message = %+v", got.LastMessage)
	}

	tr := decode[gen.Trace](t, h.do(http.MethodGet, "/traces/"+string(trace), h.ownerToken, nil), http.StatusOK)
	results := 0
	for _, m := range tr.Messages {
		if m.Task != nil && m.Task.Id == "t1" {
			results++
		}
	}
	if results != 3 {
		t.Errorf("trace has %d task results, want 3: %+v", results, tr.Messages)
	}

	run, _, err := h.st.EnsureSession(ctx, store.Session{
		Key: "main/task/t1", Agent: "main", Kind: store.SessionTask, UserID: h.owner.ID,
	})
	if err != nil {
		t.Fatalf("ensure task session: %v", err)
	}
	h.appendInto(run.ID, trace, event.RoleUser, "Summarise my unread notifications.")
	h.appendInto(run.ID, trace, event.RoleAssistant, "3 unread")
	h.appendInto(run.ID, event.NewID(), event.RoleUser, "Summarise my unread notifications.")
	if got := texts(messages("/sessions/" + string(run.ID) + "/messages")); !reflect.DeepEqual(got, []string{"3 unread"}) {
		t.Errorf("task session transcript = %q", got)
	}
	got = decode[gen.Session](t, h.do(http.MethodGet, "/sessions/"+string(run.ID), h.ownerToken, nil), http.StatusOK)
	if got.LastMessage == nil || *got.LastMessage.Text != "3 unread" {
		t.Errorf("task session last message = %+v", got.LastMessage)
	}
}

// countingLast counts the store's last-message reads and the ids asked for.
type countingLast struct {
	store.Store
	inner store.LastMessageLister
	calls [][]event.ID
}

func (c *countingLast) LastMessages(ctx context.Context, ids ...event.ID) (map[event.ID]event.Message, error) {
	c.calls = append(c.calls, ids)
	return c.inner.LastMessages(ctx, ids...)
}

func TestListSessionsLastMessageIsOneStoreCall(t *testing.T) {
	h := newHarness(t)
	var one gen.Session
	for _, conv := range []string{"a", "b", "c", "d", "e"} {
		one = h.newSession(h.ownerToken, gen.SessionCreate{Conversation: ptr(conv)})
		h.appendInto(event.ID(one.Id), event.NewID(), event.RoleUser, conv)
	}
	c := &countingLast{Store: h.st, inner: h.st}
	h.b.Store = c

	list := decode[struct {
		Sessions []gen.Session `json:"sessions"`
	}](t, h.do(http.MethodGet, "/sessions", h.ownerToken, nil), http.StatusOK)
	if len(c.calls) != 1 || len(c.calls[0]) != 0 {
		t.Fatalf("list: last message calls = %v, want one for every session", c.calls)
	}
	for _, s := range list.Sessions {
		if s.LastMessage == nil {
			t.Errorf("session %s listed without its last message", s.Id)
		}
	}
	c.calls = nil
	decode[gen.Session](t, h.do(http.MethodGet, "/sessions/"+one.Id, h.ownerToken, nil), http.StatusOK)
	if len(c.calls) != 1 || len(c.calls[0]) != 1 || c.calls[0][0] != event.ID(one.Id) {
		t.Fatalf("get: last message calls = %v, want one for %s", c.calls, one.Id)
	}
}

// A store that cannot read the last message leaves the preview out.
func TestSessionLastMessageAbsentWithoutALister(t *testing.T) {
	h := newHarness(t)
	sess := h.newSession(h.ownerToken, gen.SessionCreate{Conversation: ptr("no-preview")})
	h.appendInto(event.ID(sess.Id), event.NewID(), event.RoleUser, "hi")
	h.b.Store = noTraceLister{h.st}

	if got := decode[gen.Session](t, h.do(http.MethodGet, "/sessions/"+sess.Id, h.ownerToken, nil), http.StatusOK); got.LastMessage != nil {
		t.Errorf("get without a lister: last message %+v", got.LastMessage)
	}
	list := decode[struct {
		Sessions []gen.Session `json:"sessions"`
	}](t, h.do(http.MethodGet, "/sessions", h.ownerToken, nil), http.StatusOK)
	for _, s := range list.Sessions {
		if s.LastMessage != nil {
			t.Errorf("list without a lister: last message %+v", s.LastMessage)
		}
	}
}

// failingLast reads no last message: the store answered everything else.
type failingLast struct{ store.Store }

func (failingLast) LastMessages(context.Context, ...event.ID) (map[event.ID]event.Message, error) {
	return nil, errors.New("disk on fire")
}

func TestSessionLastMessageFailureIsAnInternalError(t *testing.T) {
	h := newHarness(t)
	sess := h.newSession(h.ownerToken, gen.SessionCreate{Conversation: ptr("failing-preview")})
	h.b.Store = failingLast{h.st}

	errorBody(t, h.do(http.MethodGet, "/sessions", h.ownerToken, nil), http.StatusInternalServerError, CodeInternal)
	errorBody(t, h.do(http.MethodGet, "/sessions/"+sess.Id, h.ownerToken, nil), http.StatusInternalServerError, CodeInternal)
}
