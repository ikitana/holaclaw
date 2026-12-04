package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"

	"holaclaw/internal/api/gen"
	"holaclaw/internal/approval"
	"holaclaw/internal/auth"
	"holaclaw/internal/event"
	"holaclaw/internal/tool"
)

// Approvals and the grants they leave belong to people: a client token sees
// and answers its own, an admin token sees everyone's (docs/security.md §5).

// --- approvals ----------------------------------------------------------------

// defaultApprovalLimit is how many approvals GET /approvals returns;
// maxApprovalLimit is the cap the spec declares. The history is never pruned.
const (
	defaultApprovalLimit = 100
	maxApprovalLimit     = 500
)

// ListApprovals returns the approvals the caller requested, or everyone's at
// admin scope, pending ones unless the status says otherwise
// (docs/security.md §5).
func (h *handlers) ListApprovals(w http.ResponseWriter, r *http.Request, params gen.ListApprovalsParams) {
	if h.b.Approvals == nil {
		notImplemented(w, "approvals")
		return
	}
	f, ok := approvalFilter(r.Context())
	if params.Status != nil {
		if !params.Status.Valid() {
			writeError(w, http.StatusBadRequest, CodeBadRequest, "status must be pending, resolved or all")
			return
		}
		f.Status = approval.Status(*params.Status)
	}
	f.Limit = defaultApprovalLimit
	if params.Limit != nil {
		f.Limit = *params.Limit
	}
	if f.Limit < 1 || f.Limit > maxApprovalLimit {
		badRequest(w, fmt.Sprintf("limit must be between 1 and %d", maxApprovalLimit))
		return
	}
	var list []tool.Approval
	if ok {
		var err error
		if list, err = h.b.Approvals.List(r.Context(), f); err != nil {
			h.b.fail(w, "list approvals", err)
			return
		}
	}
	out := make([]gen.Approval, 0, len(list))
	for _, a := range list {
		out = append(out, toGenApproval(a))
	}
	writeJSON(w, http.StatusOK, struct {
		Approvals []gen.Approval `json:"approvals"`
	}{out})
}

// approvalFilter is which approvals the caller lists: its own at client
// scope, everyone's at admin scope. false: a caller with no identity, which
// lists none.
func approvalFilter(ctx context.Context) (approval.Filter, bool) {
	p, _ := PrincipalFrom(ctx)
	if p.Scope == auth.ScopeAdmin {
		return approval.Filter{}, true
	}
	return approval.Filter{Requester: p.UserID}, p.UserID != ""
}

// ResolveApproval records the decision of one of the approval's requesters.
// The first decision stands: a second attempt is a conflict, never a silent
// overwrite.
func (h *handlers) ResolveApproval(w http.ResponseWriter, r *http.Request, id gen.Id) {
	if h.b.Approvals == nil {
		notImplemented(w, "approvals")
		return
	}
	var in gen.ApprovalResolve
	if !decodeJSON(w, r, &in) {
		return
	}
	choice := tool.GrantOnce
	if in.Choice != nil {
		choice = tool.GrantScope(*in.Choice)
	}
	p, _ := PrincipalFrom(r.Context())
	a, err := h.b.Approvals.Resolve(r.Context(), event.ID(id), in.Approve, choice, p.UserID)
	switch {
	case errors.Is(err, approval.ErrNotRequester) && p.Scope != auth.ScopeAdmin:
		// A client token doesn't see other people's approvals, so it can't
		// tell one from an id that doesn't exist either.
		notFound(w)
		return
	case errors.Is(err, approval.ErrNotRequester):
		writeError(w, http.StatusForbidden, CodeForbidden, "only the people who asked answer an approval")
		return
	case errors.Is(err, approval.ErrAnswerNotOffered):
		writeError(w, http.StatusBadRequest, CodeBadRequest, "this approval does not take that answer")
		return
	case errors.Is(err, approval.ErrNotPending):
		writeError(w, http.StatusConflict, CodeConflict, "approval is already resolved")
		return
	case errors.Is(err, approval.ErrNotFound):
		notFound(w)
		return
	case err != nil:
		h.b.fail(w, "resolve approval", err)
		return
	}
	writeJSON(w, http.StatusOK, toGenApproval(a))
}

func toGenApproval(a tool.Approval) gen.Approval {
	out := gen.Approval{
		Id:          string(a.ID),
		Kind:        gen.ApprovalKind(a.Kind),
		Status:      gen.ApprovalStatus(a.Status),
		CallId:      optString(a.CallID),
		StepKind:    optString(a.StepKind),
		TraceId:     optID(a.TraceID),
		SessionId:   optID(a.SessionID),
		Agent:       optString(a.Agent),
		Tool:        optString(a.Tool),
		Summary:     optString(a.Summary),
		ArgsExcerpt: optString(a.Args),
		GuardScore:  a.GuardScore,
		ResolvedBy:  optID(a.ResolvedBy),
		ResolvedAt:  a.ResolvedAt,
		CreatedAt:   a.CreatedAt,
		ExpiresAt:   a.ExpiresAt,
	}
	if a.Kind == tool.ApprovalStep {
		out.ParentTool = optString(a.Tool)
	}
	for _, s := range a.Answers {
		out.Answers = append(out.Answers, gen.ApprovalAnswers(s))
	}
	if a.GuardLabel != "" {
		out.GuardLabel = ptr(gen.ApprovalGuardLabel(a.GuardLabel))
	}
	if a.Choice != "" {
		out.Choice = ptr(gen.ApprovalChoice(a.Choice))
	}
	if len(a.Requesters) > 0 {
		reqs := make([]string, len(a.Requesters))
		for i, id := range a.Requesters {
			reqs[i] = string(id)
		}
		out.Requesters = &reqs
	}
	return out
}

// --- grants -------------------------------------------------------------------

// ListGrants returns the session and always grants of the caller, admins
// included; at admin scope, of one identity, or of everyone when asked.
func (h *handlers) ListGrants(w http.ResponseWriter, r *http.Request, params gen.ListGrantsParams) {
	if h.b.Approvals == nil {
		notImplemented(w, "grants")
		return
	}
	user, ok := grantsOwner(w, r, params.User, params.All != nil && *params.All)
	if !ok {
		return
	}
	list, err := h.b.Approvals.PersonalGrants(r.Context(), user)
	if err != nil {
		h.b.fail(w, "list grants", err)
		return
	}
	out := make([]gen.Grant, 0, len(list))
	for _, g := range list {
		out = append(out, toGenGrant(g))
	}
	writeJSON(w, http.StatusOK, struct {
		Grants []gen.Grant `json:"grants"`
	}{out})
}

// FlushGrants deletes the session and always grants of the caller, admins
// included; at admin scope, of one identity, or of everyone only when asked.
func (h *handlers) FlushGrants(w http.ResponseWriter, r *http.Request, params gen.FlushGrantsParams) {
	if h.b.Approvals == nil {
		notImplemented(w, "grants")
		return
	}
	user, ok := grantsOwner(w, r, params.User, params.All != nil && *params.All)
	if !ok {
		return
	}
	n, err := h.b.Approvals.FlushGrants(r.Context(), user)
	if err != nil {
		h.b.fail(w, "flush grants", err)
		return
	}
	writeJSON(w, http.StatusOK, struct {
		Deleted int `json:"deleted"`
	}{n})
}

// grantsOwner is whose grants a call covers: the caller's own unless it names
// one identity, or "" for everyone when all is set. Only an admin token names
// someone else or asks for everyone. false: the error is written.
func grantsOwner(w http.ResponseWriter, r *http.Request, user *string, all bool) (event.ID, bool) {
	switch {
	case user != nil && *user == "":
		writeError(w, http.StatusBadRequest, CodeBadRequest, "user must not be empty")
		return "", false
	case user != nil && all:
		writeError(w, http.StatusBadRequest, CodeBadRequest, "user and all do not go together")
		return "", false
	}
	p, _ := PrincipalFrom(r.Context())
	admin := p.Scope == auth.ScopeAdmin
	switch {
	case all && !admin:
		writeError(w, http.StatusForbidden, CodeForbidden, "only an admin token covers everyone's grants")
		return "", false
	case all:
		return "", true
	case user != nil && (admin || event.ID(*user) == p.UserID):
		return event.ID(*user), true
	case user != nil:
		writeError(w, http.StatusForbidden, CodeForbidden, "a client token covers only its own grants")
		return "", false
	case p.UserID == "":
		writeError(w, http.StatusForbidden, CodeForbidden, "this token has no identity to cover")
		return "", false
	}
	return p.UserID, true
}

func toGenGrant(g tool.Grant) gen.Grant {
	return gen.Grant{
		Id:        string(g.ID),
		Agent:     g.Agent,
		Tool:      g.Tool,
		Pattern:   optString(g.Pattern),
		Scope:     gen.GrantScope(g.Scope),
		SessionId: optID(g.SessionID),
		UserId:    string(g.UserID),
		CreatedBy: optID(g.CreatedBy),
		CreatedAt: g.CreatedAt,
	}
}
