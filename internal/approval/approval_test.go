package approval

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"holaclaw/internal/event"
	"holaclaw/internal/store"
	"holaclaw/internal/tool"
)

func newDB(t *testing.T) *sql.DB {
	t.Helper()
	s, err := store.Open(context.Background(), t.TempDir())
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s.DB()
}

type recorder struct {
	mu  sync.Mutex
	evs []event.Event
}

func (r *recorder) Emit(_ context.Context, e event.Event) {
	r.mu.Lock()
	r.evs = append(r.evs, e)
	r.mu.Unlock()
}

func (r *recorder) all() []event.Event {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]event.Event(nil), r.evs...)
}

func (r *recorder) types() []event.Type {
	var out []event.Type
	for _, e := range r.all() {
		out = append(out, e.Type)
	}
	return out
}

func (r *recorder) count(t event.Type) int {
	n := 0
	for _, e := range r.all() {
		if e.Type == t {
			n++
		}
	}
	return n
}

func newService(t *testing.T, opts ...Option) (*Service, *recorder) {
	t.Helper()
	rec := &recorder{}
	return New(newDB(t), rec, opts...), rec
}

// askers are the requesters of the approvals these tests raise: every person
// the tests answer as.
var askers = []event.ID{"u", "u1", "u2", "user1"}

// resolveWhenPending resolves id as soon as the row exists, mimicking a human
// answering the prompt that was just raised.
func resolveWhenPending(t *testing.T, s *Service, id event.ID, approve bool, choice tool.GrantScope) {
	t.Helper()
	go func() {
		deadline := time.Now().Add(5 * time.Second)
		for time.Now().Before(deadline) {
			if _, err := s.Resolve(context.Background(), id, approve, choice, "user1"); err == nil {
				return
			}
			time.Sleep(time.Millisecond)
		}
	}()
}

// --- grants ------------------------------------------------------------

func TestGrantsCRUD(t *testing.T) {
	s, _ := newService(t)
	ctx := context.Background()

	g, err := s.AddGrant(ctx, tool.Grant{Agent: "a", Tool: "sh", Scope: tool.GrantAlways, UserID: "u1"})
	if err != nil {
		t.Fatal(err)
	}
	if g.ID == "" || g.CreatedAt.IsZero() {
		t.Fatalf("grant not filled in: %+v", g)
	}
	if _, err := s.AddGrant(ctx, tool.Grant{Agent: "b", Tool: "sh", Scope: tool.GrantAlways, UserID: "u1"}); err != nil {
		t.Fatal(err)
	}
	list, err := s.ListGrants(ctx, "a")
	if err != nil || len(list) != 1 || list[0].ID != g.ID {
		t.Fatalf("list = %+v err=%v", list, err)
	}
	if err := s.RevokeGrant(ctx, g.ID); err != nil {
		t.Fatal(err)
	}
	if list, _ := s.ListGrants(ctx, "a"); len(list) != 0 {
		t.Fatalf("grant survived revoke: %+v", list)
	}
	// Revoking twice is not an error.
	if err := s.RevokeGrant(ctx, g.ID); err != nil {
		t.Fatal(err)
	}
}

func TestAddGrantRejectsBadInput(t *testing.T) {
	s, _ := newService(t)
	ctx := context.Background()
	for _, g := range []tool.Grant{
		{Tool: "sh", Scope: tool.GrantAlways},
		{Agent: "a", Scope: tool.GrantAlways},
		{Agent: "a", Tool: "sh", Scope: tool.GrantOnce},
		{Agent: "a", Tool: "sh", Scope: ""},
	} {
		if _, err := s.AddGrant(ctx, g); err == nil {
			t.Fatalf("accepted %+v", g)
		}
	}
}

func TestMatchGrantScopes(t *testing.T) {
	s, _ := newService(t)
	ctx := context.Background()
	mustGrant := func(g tool.Grant) {
		t.Helper()
		if _, err := s.AddGrant(ctx, g); err != nil {
			t.Fatal(err)
		}
	}
	mustGrant(tool.Grant{Agent: "a", Tool: "always", Scope: tool.GrantAlways, UserID: "u1"})
	mustGrant(tool.Grant{Agent: "a", Tool: "sess", Scope: tool.GrantSession, SessionID: "s1", UserID: "u1"})
	mustGrant(tool.Grant{Agent: "a", Tool: "task", Scope: tool.GrantTask, TaskID: "t1"})
	mustGrant(tool.Grant{Agent: "a", Tool: "sh", Scope: tool.GrantAlways, Pattern: "git status", UserID: "u1"})

	cases := []struct {
		name                                  string
		agent, tn, session, task, user, patrn string
		want                                  bool
	}{
		{"always any session", "a", "always", "sX", "", "u1", "", true},
		{"always another person", "a", "always", "sX", "", "u2", "", false},
		{"always nobody", "a", "always", "sX", "", "", "", false},
		{"wrong agent", "b", "always", "sX", "", "u1", "", false},
		{"wrong tool", "a", "other", "sX", "", "u1", "", false},
		{"session match", "a", "sess", "s1", "", "u1", "", true},
		{"session another person", "a", "sess", "s1", "", "u2", "", false},
		{"session mismatch", "a", "sess", "s2", "", "u1", "", false},
		{"session empty", "a", "sess", "", "", "u1", "", false},
		{"task match", "a", "task", "sX", "t1", "u2", "", true},
		{"task match with nobody", "a", "task", "sX", "t1", "", "", true},
		{"task mismatch", "a", "task", "sX", "t2", "u1", "", false},
		{"task empty", "a", "task", "sX", "", "u1", "", false},
		{"pattern prefix", "a", "sh", "sX", "", "u1", "git status -s", true},
		{"pattern exact", "a", "sh", "sX", "", "u1", "git status", true},
		{"pattern word boundary", "a", "sh", "sX", "", "u1", "git statusx", false},
		{"pattern other command", "a", "sh", "sX", "", "u1", "rm -rf /", false},
		{"pattern metacharacter", "a", "sh", "sX", "", "u1", "git status; rm -rf /", false},
		{"pattern empty call", "a", "sh", "sX", "", "u1", "", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, ok := s.MatchGrant(ctx, tc.agent, tc.tn, tc.session, tc.task, tc.user, tc.patrn)
			if ok != tc.want {
				t.Fatalf("MatchGrant = %v, want %v", ok, tc.want)
			}
		})
	}
}

// A newer grant of someone else never hides an older one of this person:
// the person is filtered in the query, not checked on the first row found.
func TestMatchGrantIsNotShadowedByAnotherPerson(t *testing.T) {
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	s, _ := newService(t, WithNow(func() time.Time { now = now.Add(time.Second); return now }))
	ctx := context.Background()
	for _, g := range []tool.Grant{
		{Agent: "a", Tool: "sh", Scope: tool.GrantAlways, UserID: "u1"},
		{Agent: "a", Tool: "sh", Scope: tool.GrantAlways, UserID: "u2"},
		{Agent: "a", Tool: "sh", Scope: tool.GrantSession, SessionID: "s1", UserID: "u3"},
	} {
		if _, err := s.AddGrant(ctx, g); err != nil {
			t.Fatal(err)
		}
	}
	g, ok := s.MatchGrant(ctx, "a", "sh", "s1", "", "u1", "")
	if !ok || g.UserID != "u1" {
		t.Fatalf("MatchGrant = %+v, %v; want u1's grant", g, ok)
	}
}

func TestAddGrantNeedsThePersonItCovers(t *testing.T) {
	s, _ := newService(t)
	for _, scope := range []tool.GrantScope{tool.GrantSession, tool.GrantAlways} {
		if _, err := s.AddGrant(context.Background(), tool.Grant{Agent: "a", Tool: "sh", Scope: scope, SessionID: "s1"}); err == nil {
			t.Fatalf("a %s grant without a person was accepted", scope)
		}
	}
}

func TestFlushGrants(t *testing.T) {
	s, _ := newService(t)
	ctx := context.Background()
	for _, g := range []tool.Grant{
		{Agent: "a", Tool: "sh", Scope: tool.GrantAlways, UserID: "u1"},
		{Agent: "a", Tool: "w", Scope: tool.GrantSession, SessionID: "s1", UserID: "u1"},
		{Agent: "a", Tool: "sh", Scope: tool.GrantAlways, UserID: "u2"},
		{Agent: "a", Tool: "sh", Scope: tool.GrantTask, TaskID: "t1"},
	} {
		if _, err := s.AddGrant(ctx, g); err != nil {
			t.Fatal(err)
		}
	}
	// The list is what the flush would delete: never the task grant.
	gs, err := s.PersonalGrants(ctx, "u1")
	if err != nil || len(gs) != 2 || gs[0].UserID != "u1" || gs[1].UserID != "u1" {
		t.Fatalf("u1's grants = %+v, %v; want u1's two", gs, err)
	}
	if gs, err := s.PersonalGrants(ctx, ""); err != nil || len(gs) != 3 {
		t.Fatalf("everyone's grants = %+v, %v; want 3", gs, err)
	}
	if n, err := s.FlushGrants(ctx, "u1"); err != nil || n != 2 {
		t.Fatalf("flush u1 = %d, %v; want 2", n, err)
	}
	if _, ok := s.MatchGrant(ctx, "a", "sh", "s1", "", "u2", ""); !ok {
		t.Fatal("flushing u1 took u2's grant")
	}
	if n, err := s.FlushGrants(ctx, ""); err != nil || n != 1 {
		t.Fatalf("flush all = %d, %v; want 1", n, err)
	}
	gs, _ = s.ListGrants(ctx, "a")
	if len(gs) != 1 || gs[0].Scope != tool.GrantTask {
		t.Fatalf("left = %+v, want only the task grant", gs)
	}
}

func TestMatchGrantFailsClosedOnDBError(t *testing.T) {
	s, _ := newService(t)
	if _, err := s.AddGrant(context.Background(), tool.Grant{Agent: "a", Tool: "sh", Scope: tool.GrantAlways, UserID: "u1"}); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, ok := s.MatchGrant(ctx, "a", "sh", "s1", "", "u1", ""); ok {
		t.Fatal("a failed lookup must report no match")
	}
}

// --- approvals ---------------------------------------------------------

func TestRequestApproved(t *testing.T) {
	s, rec := newService(t)
	id := event.NewID()
	resolveWhenPending(t, s, id, true, tool.GrantOnce)

	got, err := s.Request(context.Background(), tool.Approval{Requesters: askers,
		ID: id, Agent: "a", Tool: "sh",
		Summary: "sh: ls", Args: `{"command":"ls"}`, SessionID: "s1", TraceID: "tr1",
	})
	if err != nil {
		t.Fatal(err)
	}
	if got.Status != tool.ApprovalApproved || got.Choice != tool.GrantOnce {
		t.Fatalf("got %+v", got)
	}
	if got.ResolvedBy != "user1" || got.ResolvedAt == nil {
		t.Fatalf("resolution not recorded: %+v", got)
	}
	if got.ExpiresAt.Sub(got.CreatedAt) != DefaultTimeout {
		t.Fatalf("expiry = %v", got.ExpiresAt.Sub(got.CreatedAt))
	}
	// A "once" choice persists nothing.
	if gs, _ := s.ListGrants(context.Background(), "a"); len(gs) != 0 {
		t.Fatalf("once created a grant: %+v", gs)
	}
	if rec.count(event.ApprovalRequested) != 1 || rec.count(event.ApprovalResolved) != 1 {
		t.Fatalf("events = %v", rec.types())
	}
}

func TestRequestDenied(t *testing.T) {
	s, _ := newService(t)
	id := event.NewID()
	resolveWhenPending(t, s, id, false, tool.GrantAlways)
	got, err := s.Request(context.Background(), tool.Approval{ID: id, Requesters: askers, Agent: "a", Tool: "sh"})
	if err != nil {
		t.Fatal(err)
	}
	if got.Status != tool.ApprovalDenied {
		t.Fatalf("status = %q", got.Status)
	}
	if got.Choice != "" {
		t.Fatalf("a denial must not carry a choice: %q", got.Choice)
	}
	if gs, _ := s.ListGrants(context.Background(), "a"); len(gs) != 0 {
		t.Fatalf("denial created a grant: %+v", gs)
	}
}

func TestRequestTimeoutDenies(t *testing.T) {
	s, rec := newService(t, WithTimeout(40*time.Millisecond))
	got, err := s.Request(context.Background(), tool.Approval{Requesters: askers, Agent: "a", Tool: "sh"})
	if err != nil {
		t.Fatal(err)
	}
	if got.Status != tool.ApprovalExpired {
		t.Fatalf("status = %q, want expired", got.Status)
	}
	stored, err := s.Get(context.Background(), got.ID)
	if err != nil || stored.Status != tool.ApprovalExpired {
		t.Fatalf("stored = %+v err=%v", stored, err)
	}
	if rec.count(event.ApprovalResolved) != 1 {
		t.Fatalf("events = %v", rec.types())
	}
	// A timed-out approval is no longer pending, so it cannot be resolved.
	if _, err := s.Resolve(context.Background(), got.ID, true, tool.GrantOnce, "u"); !errors.Is(err, ErrNotPending) {
		t.Fatalf("err = %v", err)
	}
}

func TestRequestContextCancelled(t *testing.T) {
	s, _ := newService(t)
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		time.Sleep(20 * time.Millisecond)
		cancel()
	}()
	got, err := s.Request(ctx, tool.Approval{Requesters: askers, Agent: "a", Tool: "sh"})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v", err)
	}
	stored, err := s.Get(context.Background(), got.ID)
	if err != nil {
		t.Fatal(err)
	}
	if stored.Status != tool.ApprovalDenied || stored.ResolvedBy != "system:cancelled" {
		t.Fatalf("stored = %+v", stored)
	}
}

func TestDoubleResolve(t *testing.T) {
	s, _ := newService(t)
	ctx := context.Background()
	a, err := s.insert(ctx, tool.Approval{Requesters: askers, Agent: "a", Tool: "sh"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Resolve(ctx, a.ID, true, tool.GrantOnce, "u1"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Resolve(ctx, a.ID, false, "", "u2"); !errors.Is(err, ErrNotPending) {
		t.Fatalf("err = %v, want ErrNotPending", err)
	}
	stored, _ := s.Get(ctx, a.ID)
	if stored.Status != tool.ApprovalApproved || stored.ResolvedBy != "u1" {
		t.Fatalf("the first decision must stand: %+v", stored)
	}
	if _, err := s.Resolve(ctx, "nosuch", true, "", "u"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("err = %v, want ErrNotFound", err)
	}
	if _, err := s.Get(ctx, "nosuch"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("err = %v", err)
	}
}

func TestResolvePersistsGrants(t *testing.T) {
	s, _ := newService(t, WithGrantPattern(func(a tool.Approval) string {
		var v struct {
			Command string `json:"command"`
		}
		_ = json.Unmarshal([]byte(a.Args), &v)
		return v.Command
	}))
	ctx := context.Background()

	sess, _ := s.insert(ctx, tool.Approval{Requesters: askers, Agent: "a", Tool: "sh", SessionID: "s1", Args: `{"command":"ls -l"}`})
	if _, err := s.Resolve(ctx, sess.ID, true, tool.GrantSession, "u1"); err != nil {
		t.Fatal(err)
	}
	always, _ := s.insert(ctx, tool.Approval{Requesters: askers, Agent: "a", Tool: "sh", SessionID: "s1", Args: `{"command":"ls -l"}`})
	if _, err := s.Resolve(ctx, always.ID, true, tool.GrantAlways, "u1"); err != nil {
		t.Fatal(err)
	}
	gs, err := s.ListGrants(ctx, "a")
	if err != nil || len(gs) != 2 {
		t.Fatalf("grants = %+v err=%v", gs, err)
	}
	byScope := map[tool.GrantScope]tool.Grant{}
	for _, g := range gs {
		byScope[g.Scope] = g
	}
	if g := byScope[tool.GrantSession]; g.SessionID != "s1" || g.Pattern != "ls -l" || g.CreatedBy != "u1" || g.UserID != "u1" {
		t.Fatalf("session grant = %+v", g)
	}
	if g := byScope[tool.GrantAlways]; g.SessionID != "" || g.Pattern != "ls -l" || g.UserID != "u1" {
		t.Fatalf("always grant = %+v", g)
	}
}

func TestConcurrentApprovalsAreIndependent(t *testing.T) {
	s, _ := newService(t, WithTimeout(5*time.Second))
	ctx := context.Background()

	id1, id2 := event.NewID(), event.NewID()
	done1 := make(chan tool.Approval, 1)
	done2 := make(chan tool.Approval, 1)
	go func() {
		a, _ := s.Request(ctx, tool.Approval{ID: id1, Requesters: askers, Agent: "a", Tool: "sh", SessionID: "s1"})
		done1 <- a
	}()
	go func() {
		a, _ := s.Request(ctx, tool.Approval{ID: id2, Requesters: askers, Agent: "a", Tool: "sh", SessionID: "s2"})
		done2 <- a
	}()

	// Both rows must become pending before either is answered.
	waitPending(t, s, 2)

	if _, err := s.Resolve(ctx, id1, true, tool.GrantOnce, "u1"); err != nil {
		t.Fatal(err)
	}
	select {
	case a := <-done1:
		if a.Status != tool.ApprovalApproved {
			t.Fatalf("status = %q", a.Status)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("resolving session 1 did not wake it")
	}
	select {
	case a := <-done2:
		t.Fatalf("session 2 must stay suspended, got %+v", a)
	case <-time.After(100 * time.Millisecond):
	}
	if _, err := s.Resolve(ctx, id2, false, "", "u1"); err != nil {
		t.Fatal(err)
	}
	select {
	case a := <-done2:
		if a.Status != tool.ApprovalDenied {
			t.Fatalf("status = %q", a.Status)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("session 2 never woke")
	}
}

func waitPending(t *testing.T, s *Service, n int) []tool.Approval {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		p, err := s.List(context.Background(), Filter{})
		if err != nil {
			t.Fatal(err)
		}
		if len(p) >= n {
			return p
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatalf("only saw fewer than %d pending approvals", n)
	return nil
}

func TestListPending(t *testing.T) {
	s, _ := newService(t)
	ctx := context.Background()
	a, _ := s.insert(ctx, tool.Approval{Requesters: askers, Agent: "a", Tool: "sh"})
	b, _ := s.insert(ctx, tool.Approval{Requesters: askers, Agent: "a", Tool: "sh"})
	p, err := s.List(ctx, Filter{})
	if err != nil || len(p) != 2 {
		t.Fatalf("pending = %d err=%v", len(p), err)
	}
	if _, err := s.Resolve(ctx, a.ID, true, tool.GrantOnce, "u"); err != nil {
		t.Fatal(err)
	}
	p, _ = s.List(ctx, Filter{})
	if len(p) != 1 || p[0].ID != b.ID {
		t.Fatalf("pending = %+v", p)
	}
}

func TestExpireStale(t *testing.T) {
	s, _ := newService(t)
	ctx := context.Background()
	toolReq, _ := s.insert(ctx, tool.Approval{Requesters: askers, Agent: "a", Tool: "sh"})
	done, _ := s.insert(ctx, tool.Approval{Requesters: askers, Agent: "a", Tool: "sh"})
	if _, err := s.Resolve(ctx, done.ID, true, tool.GrantOnce, "u1"); err != nil {
		t.Fatal(err)
	}

	n, err := s.ExpireStale(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Fatalf("expired %d rows, want 1", n)
	}
	if got, _ := s.Get(ctx, toolReq.ID); got.Status != tool.ApprovalExpired || got.ResolvedBy != "system:restart" {
		t.Fatalf("tool approval survived a restart: %+v", got)
	}
	if got, _ := s.Get(ctx, done.ID); got.Status != tool.ApprovalApproved {
		t.Fatalf("a resolved approval changed: %q", got.Status)
	}
}

// Every approval is a tool call: the tool timeout, approval.requested, and the
// row stored as kind tool.
func TestInsertPendsAToolCall(t *testing.T) {
	s, rec := newService(t)
	ctx := context.Background()
	a, err := s.insert(ctx, tool.Approval{Requesters: askers, Agent: "a", Tool: "sh"})
	if err != nil {
		t.Fatal(err)
	}
	if a.Status != tool.ApprovalPending {
		t.Fatalf("approval = %+v", a)
	}
	if a.ExpiresAt.Sub(a.CreatedAt) != DefaultTimeout {
		t.Fatalf("expiry = %v", a.ExpiresAt.Sub(a.CreatedAt))
	}
	if rec.count(event.ApprovalRequested) != 1 {
		t.Fatalf("events = %v", rec.types())
	}
	stored, err := s.Get(ctx, a.ID)
	if err != nil || stored.Tool != "sh" {
		t.Fatalf("stored = %+v, %v", stored, err)
	}
}

// The guard's verdict is data in the row and the event; without one both
// leave it out, and a zero score is a score.
func TestGuardVerdictIsStored(t *testing.T) {
	zero, low := 0.0, 0.12
	for _, tc := range []struct {
		name  string
		score *float64
		label tool.GuardLabel
		want  []string
		not   []string
	}{
		{"verdict", &low, "destructive", []string{`"guard_score":0.12`, `"guard_label":"destructive"`}, nil},
		{"zero score", &zero, "benign", []string{`"guard_score":0`, `"guard_label":"benign"`}, nil},
		{"no verdict", nil, "", nil, []string{"guard_score", "guard_label"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, rec := newService(t)
			ctx := context.Background()
			a, err := s.insert(ctx, tool.Approval{Agent: "a", Tool: "sh", GuardScore: tc.score, GuardLabel: tc.label})
			if err != nil {
				t.Fatal(err)
			}
			got, err := s.Get(ctx, a.ID)
			if err != nil {
				t.Fatal(err)
			}
			if (got.GuardScore == nil) != (tc.score == nil) || (got.GuardScore != nil && *got.GuardScore != *tc.score) || got.GuardLabel != tc.label {
				t.Fatalf("stored verdict = %v / %q", got.GuardScore, got.GuardLabel)
			}
			attrs := string(rec.all()[0].Attrs)
			for _, w := range tc.want {
				if !strings.Contains(attrs, w) {
					t.Errorf("approval.requested = %s, want %s", attrs, w)
				}
			}
			for _, n := range tc.not {
				if strings.Contains(attrs, n) {
					t.Errorf("approval.requested = %s, want no %s", attrs, n)
				}
			}
		})
	}
}

func TestRequestEventCapsArgs(t *testing.T) {
	s, rec := newService(t)
	long := strings.Repeat("x", 2*tool.MaxApprovalArgs)
	a, err := s.insert(context.Background(), tool.Approval{Requesters: askers, Agent: "a", Tool: "sh", Args: long})
	if err != nil {
		t.Fatal(err)
	}
	if len(a.Args) > tool.MaxApprovalArgs+4 {
		t.Fatalf("stored args are %d bytes", len(a.Args))
	}
	evs := rec.all()
	if len(evs) != 1 || evs[0].Type != event.ApprovalRequested {
		t.Fatalf("events = %v", rec.types())
	}
	var attrs requestedAttrs
	if err := json.Unmarshal(evs[0].Attrs, &attrs); err != nil {
		t.Fatal(err)
	}
	if len(attrs.Args) > tool.MaxApprovalArgs+4 {
		t.Fatalf("event carried %d bytes of arguments", len(attrs.Args))
	}
	if attrs.ID != a.ID || attrs.Tool != "sh" {
		t.Fatalf("attrs = %+v", attrs)
	}
	stored, _ := s.Get(context.Background(), a.ID)
	if len(stored.Args) > tool.MaxApprovalArgs+4 {
		t.Fatalf("db kept %d bytes", len(stored.Args))
	}
}

func TestInjectedClock(t *testing.T) {
	fixed := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	s, _ := newService(t, WithNow(func() time.Time { return fixed }))
	a, err := s.insert(context.Background(), tool.Approval{Requesters: askers, Agent: "a", Tool: "sh"})
	if err != nil {
		t.Fatal(err)
	}
	if !a.CreatedAt.Equal(fixed) || !a.ExpiresAt.Equal(fixed.Add(DefaultTimeout)) {
		t.Fatalf("clock not injected: %+v", a)
	}
	g, err := s.AddGrant(context.Background(), tool.Grant{Agent: "a", Tool: "sh", Scope: tool.GrantAlways, UserID: "u1"})
	if err != nil {
		t.Fatal(err)
	}
	if !g.CreatedAt.Equal(fixed) {
		t.Fatalf("grant clock = %v", g.CreatedAt)
	}
}

// Only a requester answers, owners and admins included: the role of whoever
// answers plays no part here.
func TestOnlyARequesterResolves(t *testing.T) {
	s, _ := newService(t)
	ctx := context.Background()
	a, err := s.insert(ctx, tool.Approval{Requesters: []event.ID{"alice", "bob", "alice", ""}, Agent: "a", Tool: "sh"})
	if err != nil {
		t.Fatal(err)
	}
	if stored, _ := s.Get(ctx, a.ID); !slices.Equal(stored.Requesters, []event.ID{"alice", "bob"}) {
		t.Fatalf("requesters = %q, want alice and bob once each", stored.Requesters)
	}
	for _, by := range []event.ID{"owner", ""} {
		if _, err := s.Resolve(ctx, a.ID, true, tool.GrantAlways, by); !errors.Is(err, ErrNotRequester) {
			t.Fatalf("resolve by %q: err = %v, want ErrNotRequester", by, err)
		}
	}
	if stored, _ := s.Get(ctx, a.ID); stored.Status != tool.ApprovalPending {
		t.Fatalf("a refused answer changed the approval: %+v", stored)
	}
	// Any sender of a coalesced turn answers it.
	got, err := s.Resolve(ctx, a.ID, true, tool.GrantAlways, "bob")
	if err != nil || got.ResolvedBy != "bob" {
		t.Fatalf("resolve by bob = %+v, %v", got, err)
	}
	if _, ok := s.MatchGrant(ctx, "a", "sh", "", "", "bob", ""); !ok {
		t.Fatal("bob's always is not his grant")
	}
	if _, ok := s.MatchGrant(ctx, "a", "sh", "", "", "alice", ""); ok {
		t.Fatal("bob's always covered alice")
	}
	// Settled: a requester gets ErrNotPending, anyone else still ErrNotRequester.
	if _, err := s.Resolve(ctx, a.ID, false, "", "alice"); !errors.Is(err, ErrNotPending) {
		t.Fatalf("err = %v, want ErrNotPending", err)
	}
	if _, err := s.Resolve(ctx, a.ID, false, "", "owner"); !errors.Is(err, ErrNotRequester) {
		t.Fatalf("err = %v, want ErrNotRequester", err)
	}
}

// An approval nobody requested, one whose user is gone, is denied at once instead of
// holding its turn for the whole timeout, and stays on record.
func TestApprovalWithoutRequestersIsDeniedAtOnce(t *testing.T) {
	s, _ := newService(t, WithTimeout(time.Hour))
	ctx := context.Background()
	done := make(chan struct{})
	var got tool.Approval
	var err error
	go func() {
		defer close(done)
		got, err = s.Request(ctx, tool.Approval{Agent: "a", Tool: "sh", Requesters: []event.ID{""}})
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("an approval nobody may answer waited")
	}
	if err != nil || got.Status != tool.ApprovalDenied || got.ResolvedBy != NoRequester {
		t.Fatalf("got %+v, %v; want denied by %s", got, err, NoRequester)
	}
	stored, err := s.Get(ctx, got.ID)
	if err != nil || stored.Status != tool.ApprovalDenied {
		t.Fatalf("stored = %+v, %v", stored, err)
	}
	if _, err := s.Resolve(ctx, got.ID, true, tool.GrantOnce, "owner"); !errors.Is(err, ErrNotRequester) {
		t.Fatalf("resolve err = %v, want ErrNotRequester", err)
	}
}

func TestListFilters(t *testing.T) {
	now := time.Now()
	s, _ := newService(t, WithNow(func() time.Time { now = now.Add(time.Second); return now }))
	ctx := context.Background()
	mine, _ := s.insert(ctx, tool.Approval{Requesters: []event.ID{"alice"}, Agent: "a", Tool: "sh"})
	shared, _ := s.insert(ctx, tool.Approval{Requesters: []event.ID{"alice", "bob"}, Agent: "a", Tool: "sh"})
	theirs, _ := s.insert(ctx, tool.Approval{Requesters: []event.ID{"bob"}, Agent: "a", Tool: "sh"})
	if _, err := s.Resolve(ctx, shared.ID, false, "", "bob"); err != nil {
		t.Fatal(err)
	}
	ids := func(f Filter) []event.ID {
		t.Helper()
		list, err := s.List(ctx, f)
		if err != nil {
			t.Fatal(err)
		}
		var out []event.ID
		for _, a := range list {
			out = append(out, a.ID)
		}
		return out
	}
	for _, tc := range []struct {
		name string
		f    Filter
		want []event.ID
	}{
		{"everyone's pending", Filter{}, []event.ID{mine.ID, theirs.ID}},
		{"alice's pending", Filter{Requester: "alice"}, []event.ID{mine.ID}},
		{"alice's resolved", Filter{Requester: "alice", Status: Resolved}, []event.ID{shared.ID}},
		{"alice's all", Filter{Requester: "alice", Status: All}, []event.ID{mine.ID, shared.ID}},
		{"everyone's all", Filter{Status: All}, []event.ID{mine.ID, shared.ID, theirs.ID}},
		{"nobody's", Filter{Requester: "carol", Status: All}, nil},
		// A limit keeps the newest, still oldest first.
		{"the newest two", Filter{Status: All, Limit: 2}, []event.ID{shared.ID, theirs.ID}},
		{"a limit above the count", Filter{Status: All, Limit: 10}, []event.ID{mine.ID, shared.ID, theirs.ID}},
	} {
		if got := ids(tc.f); !slices.Equal(got, tc.want) {
			t.Errorf("%s = %q, want %q", tc.name, got, tc.want)
		}
		// Count agrees with List, the limit aside.
		f := tc.f
		f.Limit = 0
		if n, err := s.Count(ctx, f); err != nil || n != len(ids(f)) {
			t.Errorf("%s: count = %d, %v; want %d", tc.name, n, err, len(ids(f)))
		}
	}
	if _, err := s.List(ctx, Filter{Status: "done"}); err == nil {
		t.Fatal("an unknown status was accepted")
	}
	if _, err := s.Count(ctx, Filter{Status: "done"}); err == nil {
		t.Fatal("count accepted an unknown status")
	}
}
