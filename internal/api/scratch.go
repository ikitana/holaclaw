package api

import (
	"context"
	"errors"
	"net/http"

	"holaclaw/internal/api/gen"
	"holaclaw/internal/scratch"
)

// --- scratch ------------------------------------------------------------------
//
// The scratch folders of the conversations (docs/sessions.md §8). One lasts
// as long as its session, so an admin sees what they hold and clears them
// here.

// ScratchBackend is the scratch folders, in wire types like TaskBackend; the
// daemon implements it. ClearScratch answers scratch.ErrNotFound for a folder
// that is not there.
type ScratchBackend interface {
	ListScratch(ctx context.Context) ([]gen.ScratchFolder, error)
	ClearScratch(ctx context.Context, agent, id string) error
}

func (h *handlers) ListScratch(w http.ResponseWriter, r *http.Request) {
	if h.b.Scratch == nil {
		notImplemented(w, "scratch")
		return
	}
	folders, err := h.b.Scratch.ListScratch(r.Context())
	if err != nil {
		h.b.fail(w, "list scratch", err)
		return
	}
	if folders == nil {
		folders = []gen.ScratchFolder{}
	}
	writeJSON(w, http.StatusOK, struct {
		Folders []gen.ScratchFolder `json:"folders"`
	}{folders})
}

func (h *handlers) ClearScratch(w http.ResponseWriter, r *http.Request, agent gen.Agent, id gen.Id) {
	if h.b.Scratch == nil {
		notImplemented(w, "scratch")
		return
	}
	switch err := h.b.Scratch.ClearScratch(r.Context(), agent, id); {
	case errors.Is(err, scratch.ErrNotFound):
		notFound(w)
	case err != nil:
		h.b.fail(w, "clear scratch", err)
	default:
		w.WriteHeader(http.StatusNoContent)
	}
}
