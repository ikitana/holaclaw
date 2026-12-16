package api

import (
	"context"
	"errors"
	"net/http"
	"testing"
	"time"

	"holaclaw/internal/api/gen"
	"holaclaw/internal/auth"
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

// A DM through another binding and a task session are read-only for a token,
// archiving included: both go on elsewhere. The socket writes to any session.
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
	for name, id := range map[string]event.ID{"dm": h.session(t, "tg", h.owner.ID).ID, "task": task.ID} {
		path := "/sessions/" + string(id)
		stored := func() store.Session {
			t.Helper()
			got, err := h.st.GetSession(context.Background(), id)
			if err != nil {
				t.Fatalf("%s: get session: %v", name, err)
			}
			return got
		}
		errorBody(t, h.do(http.MethodPatch, path, h.ownerToken, archived), http.StatusConflict, CodeConflict)
		if got := stored(); got.ArchivedAt != nil {
			t.Errorf("%s: archived_at = %s after a refused archive", name, got.ArchivedAt)
		}
		if rec := h.socket(http.MethodPatch, path, archived); rec.Code != http.StatusOK {
			t.Errorf("%s: archive over the socket = %d: %s", name, rec.Code, rec.Body)
		}
		errorBody(t, h.do(http.MethodPatch, path, h.ownerToken, unarchived), http.StatusConflict, CodeConflict)
		if got := stored(); got.ArchivedAt == nil {
			t.Errorf("%s: a refused unarchive cleared archived_at", name)
		}
	}
}

// A token archives its identity's sessions only: another's answers as an
// unknown one, and is left alone. Neither an admin's admin token nor the
// owner's client token goes past that.
func TestArchiveNeedsOwnSession(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	sess := h.newSession(h.ownerToken, gen.SessionCreate{})
	room := h.roomSession(t, h.owner.ID)
	others := h.newSession(h.otherToken, gen.SessionCreate{})

	for _, token := range []string{h.otherToken, h.adminToken} {
		errorBody(t, h.do(http.MethodPatch, "/sessions/"+sess.Id, token, archived), http.StatusNotFound, CodeNotFound)
	}
	for _, token := range []string{h.adminToken, h.ownerToken} {
		errorBody(t, h.do(http.MethodPatch, "/sessions/"+others.Id, token, archived), http.StatusNotFound, CodeNotFound)
	}
	errorBody(t, h.do(http.MethodPatch, "/sessions/"+string(room.ID), h.ownerToken, archived), http.StatusNotFound, CodeNotFound)
	errorBody(t, h.do(http.MethodPatch, "/sessions/"+string(event.NewID()), h.ownerToken, archived), http.StatusNotFound, CodeNotFound)
	errorBody(t, h.do(http.MethodPatch, "/sessions/"+sess.Id, "", archived), http.StatusUnauthorized, CodeUnauthorized)
	for _, id := range []event.ID{event.ID(sess.Id), event.ID(others.Id), room.ID} {
		if got, err := h.st.GetSession(context.Background(), id); err != nil || got.ArchivedAt != nil {
			t.Errorf("session %s after refused requests: archived_at = %v, err %v", id, got.ArchivedAt, err)
		}
	}
}

// Admins archive their own conversations, as everyone does.
func TestAdminArchivesOwnSession(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	for _, token := range []string{h.adminToken, h.token("ada-phone", auth.ScopeClient, h.admin.ID)} {
		sess := h.newSession(token, gen.SessionCreate{})
		if got := h.setArchived(token, sess.Id, archived); got.ArchivedAt == nil {
			t.Error("an admin did not archive their own session")
		}
	}
}

// The owner's admin token archives any identity's conversation, and gains
// nothing else over it. A read-only session refuses it as it refuses its own
// identity.
func TestOwnerArchivesAnySession(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	for _, token := range []string{h.otherToken, h.adminToken} {
		sess := h.newSession(token, gen.SessionCreate{})
		if got := h.setArchived(h.ownerAdmin, sess.Id, archived); got.ArchivedAt == nil {
			t.Error("the owner did not archive another identity's session")
		}
		if got := h.setArchived(h.ownerAdmin, sess.Id, unarchived); got.ArchivedAt != nil {
			t.Errorf("archived_at = %s after the owner unarchived it", got.ArchivedAt)
		}
		for _, method := range []string{http.MethodGet, http.MethodDelete} {
			errorBody(t, h.do(method, "/sessions/"+sess.Id, h.ownerAdmin, nil), http.StatusNotFound, CodeNotFound)
		}
	}
	errorBody(t, h.do(http.MethodPatch, "/sessions/"+string(event.NewID()), h.ownerAdmin, archived), http.StatusNotFound, CodeNotFound)

	for _, id := range []event.ID{h.session(t, "tg", h.other.ID).ID, h.roomSession(t, h.other.ID).ID} {
		errorBody(t, h.do(http.MethodPatch, "/sessions/"+string(id), h.ownerAdmin, archived), http.StatusConflict, CodeConflict)
		if got, err := h.st.GetSession(context.Background(), id); err != nil || got.ArchivedAt != nil {
			t.Errorf("read-only session %s: archived_at = %v, err %v", id, got.ArchivedAt, err)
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
