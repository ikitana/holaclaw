package approval

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"testing"

	"holaclaw/internal/event"
	"holaclaw/internal/tool"
)

// A step approval is stored and traced linked to its call, and takes only
// once or deny: session and always are refused and leave no grant.
func TestStepApproval(t *testing.T) {
	s, rec := newService(t)
	ctx := context.Background()
	a, err := s.insert(ctx, tool.Approval{
		Kind: tool.ApprovalStep, Requesters: askers, Agent: "a", Tool: "browser.do",
		CallID: "c1", StepKind: "purchase", Summary: "buy", SessionID: "s1", TraceID: "tr",
	})
	if err != nil {
		t.Fatal(err)
	}
	got, err := s.Get(ctx, a.ID)
	if err != nil || got.Kind != tool.ApprovalStep || got.CallID != "c1" || got.StepKind != "purchase" ||
		!slices.Equal(got.Answers, []string{"once", "deny"}) {
		t.Fatalf("stored step = %+v, %v", got, err)
	}

	for _, scope := range []tool.GrantScope{tool.GrantSession, tool.GrantAlways, "forever"} {
		if _, err := s.Resolve(ctx, a.ID, true, scope, "u1"); !errors.Is(err, ErrAnswerNotOffered) {
			t.Fatalf("Resolve %s = %v, want ErrAnswerNotOffered", scope, err)
		}
	}
	if _, err := s.Resolve(ctx, a.ID, true, tool.GrantAlways, "stranger"); !errors.Is(err, ErrNotRequester) {
		t.Fatalf("a stranger's always = %v, want ErrNotRequester", err)
	}
	if got, _ := s.Get(ctx, a.ID); got.Status != tool.ApprovalPending {
		t.Fatalf("a refused answer settled it: %+v", got)
	}
	out, err := s.Resolve(ctx, a.ID, true, tool.GrantOnce, "u1")
	if err != nil || out.Status != tool.ApprovalApproved || out.Choice != tool.GrantOnce {
		t.Fatalf("Resolve once = %+v, %v", out, err)
	}
	// Settled already: that is the more useful answer than one not offered.
	if _, err := s.Resolve(ctx, a.ID, true, tool.GrantAlways, "u1"); !errors.Is(err, ErrNotPending) {
		t.Fatalf("always on a settled step = %v, want ErrNotPending", err)
	}
	if gs, _ := s.ListGrants(ctx, "a"); len(gs) != 0 {
		t.Fatalf("a step left grants: %+v", gs)
	}

	for _, e := range rec.all() {
		var attrs map[string]any
		if err := json.Unmarshal(e.Attrs, &attrs); err != nil {
			t.Fatal(err)
		}
		if attrs["kind"] != "step" || attrs["parent_tool"] != "browser.do" || attrs["step_kind"] != "purchase" || attrs["call_id"] != "c1" {
			t.Fatalf("%s attrs = %v", e.Type, attrs)
		}
		if e.Type == event.ApprovalRequested && !slices.Equal(attrs["answers"].([]any), []any{"once", "deny"}) {
			t.Fatalf("requested answers = %v", attrs["answers"])
		}
	}
	if rec.count(event.ApprovalRequested) != 1 || rec.count(event.ApprovalResolved) != 1 {
		t.Fatalf("events = %v", rec.types())
	}
}

// A tool approval still takes all four answers, and says so.
func TestToolApprovalAnswers(t *testing.T) {
	s, rec := newService(t)
	ctx := context.Background()
	a, err := s.insert(ctx, tool.Approval{Requesters: askers, Agent: "a", Tool: "sh"})
	if err != nil {
		t.Fatal(err)
	}
	got, _ := s.Get(ctx, a.ID)
	if got.Kind != tool.ApprovalTool || !slices.Equal(got.Answers, []string{"once", "session", "always", "deny"}) {
		t.Fatalf("tool approval = %+v", got)
	}
	var attrs map[string]any
	_ = json.Unmarshal(rec.all()[0].Attrs, &attrs)
	if attrs["kind"] != "tool" || attrs["parent_tool"] != nil || len(attrs["answers"].([]any)) != 4 {
		t.Fatalf("requested attrs = %v", attrs)
	}
	if _, err := s.Resolve(ctx, a.ID, true, "forever", "u1"); !errors.Is(err, ErrAnswerNotOffered) {
		t.Fatalf("an unknown answer = %v, want ErrAnswerNotOffered", err)
	}
}
