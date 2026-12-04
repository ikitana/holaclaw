package tool

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"testing"

	"holaclaw/internal/event"
)

// stepperTool asks for one step while it runs and keeps the answer.
type stepperTool struct {
	fakeTool
	ok  *bool
	err *error
}

func (s stepperTool) Run(ctx context.Context, c Call) (Result, error) {
	if c.Steps == nil {
		return Result{Text: "no stepper", IsError: true}, nil
	}
	*s.ok, *s.err = c.Steps.Ask(ctx, Step{Kind: "send", Summary: "send [the] mail"})
	return Result{Text: "ran"}, nil
}

func TestGateStep(t *testing.T) {
	call := Call{
		CallID: "c1", Name: "mail", Args: json.RawMessage(`{}`), Agent: "a",
		TraceID: "tr", SessionID: "se", UserID: "u1", Role: RoleUser,
		Requesters: []event.ID{"u1"}, RunKind: RunInteractive,
	}
	approved := func() *fakeApprover { return &fakeApprover{status: ApprovalApproved} }
	for _, tc := range []struct {
		name     string
		edit     func(*Call)
		approver *fakeApprover
		class    Decision // the call's own class: Ask files the call's approval first
		want     bool
		asks     int // approvals requested, the call's and the step's
	}{
		{name: "approved", approver: approved(), class: Allow, want: true, asks: 1},
		{name: "denied", approver: &fakeApprover{status: ApprovalDenied}, class: Allow, asks: 1},
		{name: "after an approved call", approver: approved(), class: Ask, want: true, asks: 2},
		{name: "task run", edit: func(c *Call) { c.RunKind = RunTask }, approver: approved(), class: Allow},
		{name: "no requester", edit: func(c *Call) { c.Requesters = nil }, approver: approved(), class: Allow},
		// A guest turn coalesced with a user's still names that user.
		{name: "guest with a requester", edit: func(c *Call) { c.Role = RoleGuest }, approver: approved(), class: Allow},
		{name: "no approver", class: Allow},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var ok bool
			var err error
			inner := newInner(stepperTool{fakeTool{"mail", RiskExternal}, &ok, &err})
			allow := classes(Allow, Allow, Allow, Allow)
			p := Policy{Default: allow, Guest: allow, Task: allow}
			p.Default.External = tc.class
			rec := &recorder{}
			cfg := GateConfig{Policy: p, Events: rec}
			if tc.approver != nil {
				cfg.Approver = tc.approver
			}
			c := call
			if tc.edit != nil {
				tc.edit(&c)
			}
			res, xerr := NewGate(inner, cfg).Execute(context.Background(), c)
			if xerr != nil || res.IsError {
				t.Fatalf("Execute = %+v, %v", res, xerr)
			}
			if ok != tc.want || err != nil {
				t.Fatalf("Ask = %v, %v; want %v", ok, err, tc.want)
			}
			if tc.asks == 0 {
				if tc.approver != nil && tc.approver.calls != 0 {
					t.Fatalf("%d approvals requested, want none", tc.approver.calls)
				}
				if !slices.Contains(rec.steps(), "policy.decision/step/deny") {
					t.Fatalf("an unasked step left no decision: %v", rec.steps())
				}
				return
			}
			if tc.approver.calls != tc.asks {
				t.Fatalf("%d approvals requested, want %d", tc.approver.calls, tc.asks)
			}
			answer := "policy.decision/step/deny"
			if tc.want {
				answer = "policy.decision/step/allow"
			}
			if !slices.Contains(rec.steps(), answer) {
				t.Fatalf("the step's answer left no %s: %v", answer, rec.steps())
			}
			a := tc.approver.last
			if a.Kind != ApprovalStep || a.Tool != "mail" || a.CallID != "c1" || a.StepKind != "send" ||
				a.Args != "" || a.Summary != "send (the) mail" || !slices.Equal(a.Requesters, []event.ID{"u1"}) {
				t.Fatalf("step approval = %+v", a)
			}
		})
	}
}

// TestGateStepIgnoresGrants: a grant for the tool does not answer a step.
func TestGateStepIgnoresGrants(t *testing.T) {
	var ok bool
	var err error
	inner := newInner(stepperTool{fakeTool{"mail", RiskExternal}, &ok, &err})
	ap := &fakeApprover{status: ApprovalDenied}
	p := Policy{Default: classes(Allow, Allow, Ask, Allow)}
	g := NewGate(inner, GateConfig{Policy: p, Approver: ap, Grants: &fakeGrants{match: true}})
	if _, xerr := g.Execute(context.Background(), Call{Name: "mail", UserID: "u1", Requesters: []event.ID{"u1"}}); xerr != nil {
		t.Fatal(xerr)
	}
	if ok || ap.calls != 1 || ap.last.Kind != ApprovalStep {
		t.Fatalf("step under a grant = %v with %d approvals (%+v)", ok, ap.calls, ap.last)
	}
}

// TestGateStepAfterCall: a stepper kept past its call denies without asking.
func TestGateStepAfterCall(t *testing.T) {
	var kept Stepper
	ap := &fakeApprover{status: ApprovalApproved}
	inner := stepKeeper{newInner(fakeTool{"mail", RiskRead}), &kept}
	g := NewGate(inner, GateConfig{Policy: Policy{Default: classes(Allow, Allow, Allow, Allow)}, Approver: ap})
	if _, err := g.Execute(context.Background(), Call{Name: "mail", Requesters: []event.ID{"u1"}}); err != nil {
		t.Fatal(err)
	}
	ok, err := kept.Ask(context.Background(), Step{Kind: "send"})
	if ok || !errors.Is(err, context.Canceled) || ap.calls != 0 {
		t.Fatalf("Ask after the call = %v, %v with %d approvals", ok, err, ap.calls)
	}
}

// stepKeeper is an inner executor that keeps the stepper of the call it runs.
type stepKeeper struct {
	*countingExec
	kept *Stepper
}

func (s stepKeeper) Execute(ctx context.Context, c Call) (Result, error) {
	*s.kept = c.Steps
	return s.countingExec.Execute(ctx, c)
}
