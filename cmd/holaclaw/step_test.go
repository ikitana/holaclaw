package main

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"holaclaw/internal/api/gen"
	"holaclaw/internal/event"
	"holaclaw/internal/tool"
)

// stepReq is a step approval as a frontend sees it: it takes once or deny.
func stepReq() approvalReq {
	return approvalReq{tool: "browser.do", summary: "browser: a step classified purchase", answers: []string{"once", "deny"}}
}

// The plain prompt offers a step only once or no, and an s or an a denies it.
func TestPlainStepPrompt(t *testing.T) {
	for in, want := range map[string]approvalAnswer{
		"y\n": {approve: true, choice: choiceOnce},
		"s\n": {},
		"a\n": {},
	} {
		var errOut strings.Builder
		c := &cli{stdin: strings.NewReader(in), stdout: &strings.Builder{}, stderr: &errOut}
		p := newPlainSink(c, chatOptions{quiet: true}, true)
		got := p.approve(context.Background(), stepReq())
		p.close()
		if got != want {
			t.Errorf("%q: answer = %+v, want %+v", in, got, want)
		}
		if !strings.Contains(errOut.String(), "[y]es once / [n]o:") || strings.Contains(errOut.String(), "[s]ession") {
			t.Errorf("%q: prompt = %q", in, errOut.String())
		}
	}
}

// The modal offers a step only once or no; s and a do nothing.
func TestStepApprovalModal(t *testing.T) {
	m := newTestUI(t, &fakeEngine{})
	reply := make(chan approvalAnswer, 1)
	send(m, approvalMsg{reply: reply, req: stepReq()})
	if v := m.View(); strings.Contains(v, "[s] session") || strings.Contains(v, "[a] always") || !strings.Contains(v, "[y] once") {
		t.Errorf("the step modal offers more than once or no:\n%s", v)
	}
	send(m, keyMsg("s"))
	send(m, keyMsg("a"))
	if m.approval == nil {
		t.Fatal("s or a answered a step")
	}
	send(m, keyMsg("y"))
	if got := <-reply; !got.approve || got.choice != choiceOnce {
		t.Fatalf("answer = %+v", got)
	}
}

// The attached chat reads the answers an approval takes from its event, and
// an event without them takes all four.
func TestEventAnswers(t *testing.T) {
	attrs := map[string]any{"answers": []any{"once", "deny"}}
	if got := evList(gen.Event{Attrs: &attrs}, "answers"); !slices.Equal(got, []string{"once", "deny"}) {
		t.Fatalf("answers = %v", got)
	}
	old := approvalReq{answers: evList(gen.Event{}, "answers")}
	if !old.takes(choiceAlways) || !old.takes(choiceSession) {
		t.Fatal("an approval from an older daemon took less than all four answers")
	}
}

// `holaclaw approve --always` on a step fails and leaves no grant; a plain
// approve answers it once.
func TestApproveAlwaysOnAStep(t *testing.T) {
	e := startDaemon(t, "", "")
	ctx := context.Background()
	owner, err := e.daemon.Auth.Owner(ctx)
	if err != nil {
		t.Fatal(err)
	}
	a := tool.Approval{ID: event.NewID(), Kind: tool.ApprovalStep, Agent: "main", Tool: "browser.do",
		CallID: "c1", StepKind: "purchase", Requesters: []event.ID{owner.ID}}
	waitCtx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		_, _ = e.daemon.Approvals.Request(waitCtx, a)
	}()
	t.Cleanup(func() { cancel(); <-done })
	deadline := time.Now().Add(5 * time.Second)
	for {
		if got, err := e.daemon.Approvals.Get(ctx, a.ID); err == nil && got.Status == tool.ApprovalPending {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the step approval never became pending")
		}
		time.Sleep(10 * time.Millisecond)
	}

	for _, flag := range []string{"--always", "--session"} {
		if code, out, errOut := runCLI(t, "", "approve", flag, "--config", e.dir, string(a.ID)); code != 1 {
			t.Fatalf("approve %s on a step: exit = %d\n%s%s", flag, code, out, errOut)
		}
	}
	if code, out, errOut := runCLI(t, "", "approve", "--config", e.dir, string(a.ID)); code != 0 {
		t.Fatalf("approve on a step: exit = %d\n%s%s", code, out, errOut)
	}
	if gs, _ := e.daemon.Approvals.ListGrants(ctx, "main"); len(gs) != 0 {
		t.Fatalf("a step left grants: %+v", gs)
	}
}
