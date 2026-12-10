package api

import (
	"context"
	"errors"
	"net/http"
	"testing"
	"time"

	"holaclaw/internal/api/gen"
	"holaclaw/internal/event"
	"holaclaw/internal/store"
)

// setArchived asks for one archived state of a session and returns the answer.
func (h *harness) setArchived(token, id string, in gen.SessionUpdate) gen.Session {
	h.t.Helper()
	return decode[gen.Session](h.t, h.do(http.MethodPatch, "/sessions/"+id, token, in), http.StatusOK)
}

var (
	archived   = gen.SessionUpdate{Archived: true}
	unarchived = gen.SessionUpdate{Archived: false}
)

// Archiving and unarchiving round-trip through getSession and listSessions,
// and asking twice for either state changes nothing.
func TestArchiveSessionRoundTrip(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	sess := h.newSession(h.ownerToken, gen.SessionCreate{})
	if sess.ArchivedAt != nil {
		t.Fatalf("a new session is archived: %v", sess.ArchivedAt)
	}
	listed := func() gen.Session {
		t.Helper()
		list := decode[struct {
			Sessions []gen.Session `json:"sessions"`
		}](t, h.do(http.MethodGet, "/sessions", h.ownerToken, nil), http.StatusOK)
		if len(list.Sessions) != 1 || list.Sessions[0].Id != sess.Id {
			t.Fatalf("list = %+v, want the one session", list.Sessions)
		}
		return list.Sessions[0]
	}

	first := h.setArchived(h.ownerToken, sess.Id, archived)
	if first.ArchivedAt == nil || first.ArchivedAt.Before(sess.CreatedAt) {
		t.Fatalf("archived_at = %v, want a time after %s", first.ArchivedAt, sess.CreatedAt)
	}
	if !first.UpdatedAt.Equal(sess.UpdatedAt) {
		t.Errorf("updated_at moved from %s to %s", sess.UpdatedAt, first.UpdatedAt)
	}
	got := decode[gen.Session](t, h.do(http.MethodGet, "/sessions/"+sess.Id, h.ownerToken, nil), http.StatusOK)
	if got.ArchivedAt == nil || !got.ArchivedAt.Equal(*first.ArchivedAt) {
		t.Errorf("get archived_at = %v, want %s", got.ArchivedAt, first.ArchivedAt)
	}
	if l := listed(); l.ArchivedAt == nil || !l.ArchivedAt.Equal(*first.ArchivedAt) {
		t.Errorf("list archived_at = %v, want %s", l.ArchivedAt, first.ArchivedAt)
	}
	// Archiving again keeps the first time.
	if again := h.setArchived(h.ownerToken, sess.Id, archived); again.ArchivedAt == nil || !again.ArchivedAt.Equal(*first.ArchivedAt) {
		t.Errorf("second archive: archived_at = %v, want %s", again.ArchivedAt, first.ArchivedAt)
	}

	for range 2 {
		if un := h.setArchived(h.ownerToken, sess.Id, unarchived); un.ArchivedAt != nil {
			t.Fatalf("unarchived session has archived_at %s", un.ArchivedAt)
		}
	}
	if l := listed(); l.ArchivedAt != nil {
		t.Errorf("list archived_at = %s after unarchiving", l.ArchivedAt)
	}
	wire := decode[map[string]any](t, h.do(http.MethodGet, "/sessions/"+sess.Id, h.ownerToken, nil), http.StatusOK)
	if v, ok := wire["archived_at"]; ok {
		t.Errorf("unarchived session on the wire has archived_at: %v", v)
	}
}

// Archiving is not a write to the conversation: a DM through another binding
// and a task session take it from their identity, and stay read-only.
func TestArchiveReadOnlySession(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	task, _, err := h.st.EnsureSession(context.Background(), store.Session{
		Key: "main/task/x", Agent: "main", Kind: store.SessionTask, UserID: h.owner.ID,
		Origin: event.Origin{Channel: "task", ChannelType: "task", Conversation: "x", ConversationKind: event.ConversationDM},
	})
	if err != nil {
		t.Fatalf("ensure session: %v", err)
	}
	for name, id := range map[string]string{"dm": string(h.session(t, "tg", h.owner.ID).ID), "task": string(task.ID)} {
		if got := h.setArchived(h.ownerToken, id, archived); got.ArchivedAt == nil || !got.ReadOnly {
			t.Errorf("%s: archived_at = %v, read_only = %v; want archived and read-only", name, got.ArchivedAt, got.ReadOnly)
		}
		if got := h.setArchived(h.ownerToken, id, unarchived); got.ArchivedAt != nil {
			t.Errorf("%s: archived_at = %s after unarchiving", name, got.ArchivedAt)
		}
	}
}

// Another identity's session answers as an unknown one, and is left alone.
func TestArchiveFollowsSessionVisibility(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	sess := h.newSession(h.ownerToken, gen.SessionCreate{})
	room := h.roomSession(t, h.owner.ID)

	for _, token := range []string{h.otherToken, h.adminToken} {
		errorBody(t, h.do(http.MethodPatch, "/sessions/"+sess.Id, token, archived), http.StatusNotFound, CodeNotFound)
	}
	errorBody(t, h.do(http.MethodPatch, "/sessions/"+string(room.ID), h.ownerToken, archived), http.StatusNotFound, CodeNotFound)
	errorBody(t, h.do(http.MethodPatch, "/sessions/"+string(event.NewID()), h.ownerToken, archived), http.StatusNotFound, CodeNotFound)
	errorBody(t, h.do(http.MethodPatch, "/sessions/"+sess.Id, "", archived), http.StatusUnauthorized, CodeUnauthorized)
	for _, id := range []event.ID{event.ID(sess.Id), room.ID} {
		if got, err := h.st.GetSession(context.Background(), id); err != nil || got.ArchivedAt != nil {
			t.Errorf("session %s after refused requests: archived_at = %v, err %v", id, got.ArchivedAt, err)
		}
	}
}

// An archived session is still a conversation: it takes a message, runs a
// turn, and stays archived.
func TestArchivedSessionStillRunsTurns(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	sess := h.newSession(h.ownerToken, gen.SessionCreate{})
	h.setArchived(h.ownerToken, sess.Id, archived)

	stream := h.stream(h.ownerToken, sess.Id, "")
	decode[gen.MessageAccepted](t, h.do(http.MethodPost, "/sessions/"+sess.Id+"/messages", h.ownerToken,
		gen.MessageSend{Id: string(event.NewID()), Text: ptr("hola")}), http.StatusAccepted)
	waitFor(t, stream, string(event.Reply), 5*time.Second)

	hist := decode[struct {
		Messages []gen.Message `json:"messages"`
	}](t, h.do(http.MethodGet, "/sessions/"+sess.Id+"/messages", h.ownerToken, nil), http.StatusOK)
	if len(hist.Messages) != 2 || *hist.Messages[1].Text != "echo: hola" {
		t.Fatalf("history = %+v, want the question and its answer", hist.Messages)
	}
	if got := decode[gen.Session](t, h.do(http.MethodGet, "/sessions/"+sess.Id, h.ownerToken, nil), http.StatusOK); got.ArchivedAt == nil {
		t.Error("the turn unarchived the session")
	}
}

// A body that does not say which state is wanted is refused, and changes
// nothing: a missing `archived` is not a request to unarchive.
func TestArchiveNeedsArchived(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	sess := h.newSession(h.ownerToken, gen.SessionCreate{})
	h.setArchived(h.ownerToken, sess.Id, archived)

	for name, body := range map[string]any{
		"no body":       nil,
		"empty object":  map[string]any{},
		"null":          map[string]any{"archived": nil},
		"not a boolean": map[string]any{"archived": "yes"},
		"unknown field": map[string]any{"archived": false, "title": "x"},
	} {
		errorBody(t, h.do(http.MethodPatch, "/sessions/"+sess.Id, h.ownerToken, body), http.StatusBadRequest, CodeBadRequest)
		if got, err := h.st.GetSession(context.Background(), event.ID(sess.Id)); err != nil || got.ArchivedAt == nil {
			t.Errorf("%s: archived_at = %v, err %v; want it still archived", name, got.ArchivedAt, err)
		}
	}
}

// failingArchive is a store whose archive write fails.
type failingArchive struct {
	store.Store
	err error
}

func (f failingArchive) SetSessionArchive(context.Context, event.ID, store.SessionArchive) (store.Session, error) {
	return store.Session{}, f.err
}

func TestArchiveStoreErrors(t *testing.T) {
	h := newHarness(t)
	sess := h.newSession(h.ownerToken, gen.SessionCreate{})

	h.b.Store = failingArchive{h.st, errors.New("disk full")}
	errorBody(t, h.do(http.MethodPatch, "/sessions/"+sess.Id, h.ownerToken, archived),
		http.StatusInternalServerError, CodeInternal)
	// The session was deleted between the visibility check and the write.
	h.b.Store = failingArchive{h.st, store.ErrNotFound}
	errorBody(t, h.do(http.MethodPatch, "/sessions/"+sess.Id, h.ownerToken, archived),
		http.StatusNotFound, CodeNotFound)
	if got, err := h.st.GetSession(context.Background(), event.ID(sess.Id)); err != nil || got.ArchivedAt != nil {
		t.Errorf("archived_at = %v, err %v; want it not archived", got.ArchivedAt, err)
	}
}
