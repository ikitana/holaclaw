package agent

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"holaclaw/internal/event"
	"holaclaw/internal/provider"
	"holaclaw/internal/tool"
)

func wantTypes(t *testing.T, got []event.Type, want ...event.Type) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("event types\n got %v\nwant %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("event types\n got %v\nwant %v", got, want)
		}
	}
}

func lastReq(g *rig) provider.Request { return g.prov.reqs[len(g.prov.reqs)-1] }

func TestTurnPlainReply(t *testing.T) {
	g := newRig(t, textStep("hi there"))
	g.prov.steps[0].resp.Usage = provider.Usage{PromptTokens: 10, CompletionTokens: 3}
	var streamed strings.Builder
	res, err := g.r.Turn(context.Background(), TurnInput{
		SessionID: "S1", TraceID: "T1",
		History: []event.Message{{ID: "M1", Role: event.RoleUser, Text: "hello"}},
		OnText:  func(d string) { streamed.WriteString(d) },
	})
	if err != nil {
		t.Fatalf("Turn: %v", err)
	}
	if res.Stop != StopFinal || res.Steps != 1 {
		t.Fatalf("stop=%q steps=%d", res.Stop, res.Steps)
	}
	if res.Reply.Text != "hi there" || streamed.String() != "hi there" {
		t.Fatalf("reply=%q streamed=%q", res.Reply.Text, streamed.String())
	}
	if res.Usage != (event.Usage{PromptTokens: 10, CompletionTokens: 3, UnpricedCalls: 1}) {
		t.Fatalf("usage %+v", res.Usage)
	}
	if len(res.New) != 1 || len(g.tr.msgs) != 1 {
		t.Fatalf("appended %d messages, stored %d", len(res.New), len(g.tr.msgs))
	}
	m := res.New[0]
	if m.ID == "" || m.TraceID != "T1" || m.SessionID != "S1" || m.Schema != event.SchemaVersion || m.CreatedAt.IsZero() {
		t.Fatalf("message not stamped: %+v", m)
	}
	wantTypes(t, g.ev.types(),
		event.RunStarted, event.ContextBuilt, event.ModelRequest, event.ModelResponse,
		event.Reply, event.RunFinished)
}

func TestTurnToolCallEventSequence(t *testing.T) {
	g := newRig(t,
		callStep(call("c1", "echo", `{"text":"x"}`)),
		textStep("done"),
	).withTools(spec("echo", objectSchema))

	res, err := g.turn(context.Background())
	if err != nil {
		t.Fatalf("Turn: %v", err)
	}
	wantTypes(t, g.ev.types(),
		event.RunStarted, event.ContextBuilt, event.ModelRequest, event.ModelResponse,
		event.ToolCallEvent, event.ToolResult,
		event.ContextBuilt, event.ModelRequest, event.ModelResponse,
		event.Reply, event.RunFinished)

	if got := g.tools.names(); len(got) != 1 || got[0] != "echo" {
		t.Fatalf("executed %v", got)
	}
	c := g.tools.calls[0]
	if c.TraceID != "T1" || c.SessionID != "S1" || c.Agent != "test" || c.Workspace != "/ws" || c.CallID != "c1" {
		t.Fatalf("trusted call fields not copied: %+v", c)
	}
	if len(res.New) != 3 {
		t.Fatalf("new messages %d", len(res.New))
	}
	if res.New[0].Role != event.RoleAssistant || len(res.New[0].ToolCalls) != 1 {
		t.Fatalf("assistant tool-call message: %+v", res.New[0])
	}
	if res.New[1].Role != event.RoleTool || res.New[1].ToolCallID != "c1" || res.New[1].ToolName != "echo" {
		t.Fatalf("tool message: %+v", res.New[1])
	}
	if res.New[2].Text != "done" || res.Reply.ID != res.New[2].ID {
		t.Fatalf("reply: %+v", res.New[2])
	}
	// The second request carries the assistant call and its result back.
	if n := len(lastReq(g).Messages); n != 3 {
		t.Fatalf("second request messages: %d, want user+assistant+tool", n)
	}
}

func TestEventChainParentsAndIDs(t *testing.T) {
	g := newRig(t, callStep(call("c1", "echo", `{}`)), textStep("ok")).
		withTools(spec("echo", objectSchema))
	if _, err := g.turn(context.Background()); err != nil {
		t.Fatalf("Turn: %v", err)
	}
	root, ok := g.ev.first(event.RunStarted)
	if !ok || root.ParentID != "" {
		t.Fatalf("run.started missing or not root: %+v", root)
	}
	for _, e := range g.ev.evs {
		if e.TraceID != "T1" || e.SessionID != "S1" {
			t.Fatalf("%s: trace/session ids not set: %+v", e.Type, e)
		}
		if e.Type == event.RunStarted {
			continue
		}
		if e.ParentID != root.SpanID {
			t.Fatalf("%s: parent %q, want run span %q", e.Type, e.ParentID, root.SpanID)
		}
	}
	rep, _ := g.ev.first(event.Reply)
	if rep.MessageID == "" {
		t.Fatalf("reply event has no message id")
	}
	tc, _ := g.ev.first(event.ToolCallEvent)
	a := g.ev.attrs(t, tc)
	if a["tool"] != "echo" || a["args"] != "{}" || a["args_bytes"] != float64(2) {
		t.Fatalf("tool.call attrs: %v", a)
	}
	tr, _ := g.ev.first(event.ToolResult)
	if g.ev.attrs(t, tr)["is_error"] != false {
		t.Fatalf("tool.result attrs: %v", g.ev.attrs(t, tr))
	}
	cb, _ := g.ev.first(event.ContextBuilt)
	cba := g.ev.attrs(t, cb)
	if cba["prefix_hash"] != "deadbeef" || cba["message_ids"] == nil {
		t.Fatalf("context.built attrs: %v", cba)
	}
}

func TestToolCallArgsAttrCapped(t *testing.T) {
	big := `{"text":"` + strings.Repeat("a", 4000) + `"}`
	g := newRig(t, callStep(call("c1", "echo", big)), textStep("ok")).
		withTools(spec("echo", objectSchema))
	if _, err := g.turn(context.Background()); err != nil {
		t.Fatalf("Turn: %v", err)
	}
	tc, _ := g.ev.first(event.ToolCallEvent)
	got, _ := g.ev.attrs(t, tc)["args"].(string)
	if len(got) > maxArgsAttr+4 {
		t.Fatalf("args attr not capped: %d bytes", len(got))
	}
}

// A run that fails after its tools were withdrawn ends as an error, not as
// what withdrew them: the person gets the apology.
func TestFailureAfterToolsWithdrawnIsAnError(t *testing.T) {
	for name, tc := range map[string]struct {
		maxSteps int
		steps    []step
		event    event.Type
	}{
		"step limit": {1, []step{
			callStep(call("c1", "echo", `{"i":1}`)),
		}, event.RunStepLimit},
		"cut off twice": {0, []step{
			{resp: &provider.Response{Finish: provider.FinishLength, ToolCalls: []provider.ToolCall{call("c1", "echo", `{`)}}},
			{resp: &provider.Response{Finish: provider.FinishLength, ToolCalls: []provider.ToolCall{call("c2", "echo", `{`)}}},
		}, event.ToolRejected},
	} {
		t.Run(name, func(t *testing.T) {
			g := newRig(t, append(tc.steps, step{err: providerError(provider.ErrTimeout)})...).
				withTools(spec("echo", objectSchema))
			g.r.Def.MaxSteps = tc.maxSteps

			res, err := g.turn(context.Background())
			if provider.KindOf(err) != provider.ErrTimeout || res.Stop != StopError {
				t.Fatalf("err = %v, stop = %q, want the timeout and %q", err, res.Stop, StopError)
			}
			if len(lastReq(g).Tools) != 0 {
				t.Fatal("the call that failed still had tools")
			}
			fin, ok := g.ev.first(event.RunFinished)
			if !ok || g.ev.attrs(t, fin)["stop"] != string(StopError) {
				t.Fatalf("run.finished = %+v, want stop %q", fin, StopError)
			}
			// What withdrew the tools is still in the trace.
			if g.ev.count(tc.event) == 0 {
				t.Errorf("no %s event", tc.event)
			}
		})
	}
}

func TestStepLimitFinalAnswer(t *testing.T) {
	g := newRig(t,
		callStep(call("c1", "echo", `{"i":1}`)),
		callStep(call("c2", "echo", `{"i":2}`)),
		textStep("final answer"),
	).withTools(spec("echo", objectSchema))
	g.r.Def.MaxSteps = 2

	res, err := g.turn(context.Background())
	if err != nil {
		t.Fatalf("Turn: %v", err)
	}
	if res.Stop != StopStepLimit {
		t.Fatalf("stop %q", res.Stop)
	}
	if g.ev.count(event.RunStepLimit) != 1 {
		t.Fatalf("run.step_limit events: %d", g.ev.count(event.RunStepLimit))
	}
	last := lastReq(g)
	if len(last.Tools) != 0 {
		t.Fatalf("tools still offered on the last call: %v", last.Tools)
	}
	if !strings.Contains(last.Messages[len(last.Messages)-1].Text(), "Step limit reached") {
		t.Fatalf("no step-limit note in prompt: %+v", last.Messages)
	}
	if res.Reply.Text != "final answer" {
		t.Fatalf("reply %q", res.Reply.Text)
	}
}

func TestRepeatedCallDetector(t *testing.T) {
	g := newRig(t,
		callStep(call("c1", "echo", `{"a":1,"b":2}`)),
		callStep(call("c2", "echo", `{"b":2,"a":1}`)), // same args, other key order
		callStep(call("c3", "echo", `{"a":1,"b":2}`)),
		textStep("answering"),
	).withTools(spec("echo", objectSchema))

	res, err := g.turn(context.Background())
	if err != nil {
		t.Fatalf("Turn: %v", err)
	}
	if n := len(g.tools.calls); n != 2 {
		t.Fatalf("executed %d calls, want 2", n)
	}
	if g.ev.count(event.RunLoopDetected) != 1 {
		t.Fatalf("run.loop_detected: %d", g.ev.count(event.RunLoopDetected))
	}
	var rejected string
	for _, m := range res.New {
		if m.Role == event.RoleTool && strings.Contains(m.Text, "You already called") {
			rejected = m.Text
		}
	}
	if !strings.Contains(rejected, "echo") || !strings.Contains(rejected, "2 times") {
		t.Fatalf("feedback message: %q", rejected)
	}
	if res.Stop != StopFinal {
		t.Fatalf("stop %q", res.Stop)
	}
}

func TestRepeatedCallTwiceStopsTurn(t *testing.T) {
	g := newRig(t,
		callStep(call("c1", "echo", `{"a":1}`)),
		callStep(call("c2", "echo", `{"a":1}`)),
		callStep(call("c3", "echo", `{"a":1}`)),
		callStep(call("c4", "echo", `{"a":1}`)),
		textStep("giving up"),
	).withTools(spec("echo", objectSchema))

	res, err := g.turn(context.Background())
	if err != nil {
		t.Fatalf("Turn: %v", err)
	}
	if res.Stop != StopLoopDetected {
		t.Fatalf("stop %q", res.Stop)
	}
	if n := len(g.tools.calls); n != 2 {
		t.Fatalf("executed %d calls, want 2", n)
	}
	if len(lastReq(g).Tools) != 0 {
		t.Fatalf("tools still offered")
	}
}

func TestUnknownToolIsRejected(t *testing.T) {
	g := newRig(t,
		callStep(call("c1", "nope", `{}`)),
		textStep("sorry"),
	).withTools(spec("echo", objectSchema), spec("fetch", objectSchema))

	res, err := g.turn(context.Background())
	if err != nil {
		t.Fatalf("Turn: %v", err)
	}
	if len(g.tools.calls) != 0 {
		t.Fatalf("unknown tool was executed")
	}
	fb := res.New[1]
	if fb.Role != event.RoleTool || !strings.Contains(fb.Text, "echo") || !strings.Contains(fb.Text, "fetch") {
		t.Fatalf("feedback: %+v", fb)
	}
	rej, ok := g.ev.first(event.ToolRejected)
	if !ok || g.ev.attrs(t, rej)["reason"] != "unknown_tool" {
		t.Fatalf("tool.rejected: %+v", rej)
	}
}

func TestNonObjectArgumentsRejected(t *testing.T) {
	g := newRig(t,
		callStep(call("c1", "echo", `"just a string"`)),
		textStep("ok"),
	).withTools(spec("echo", objectSchema))

	res, err := g.turn(context.Background())
	if err != nil {
		t.Fatalf("Turn: %v", err)
	}
	if len(g.tools.calls) != 0 {
		t.Fatalf("invalid call was executed")
	}
	if !strings.Contains(res.New[1].Text, "must be a JSON object") {
		t.Fatalf("feedback: %q", res.New[1].Text)
	}
	rej, _ := g.ev.first(event.ToolRejected)
	if g.ev.attrs(t, rej)["reason"] != "bad_arguments" {
		t.Fatalf("reason: %v", g.ev.attrs(t, rej))
	}
}

func TestSchemaViolationFedBack(t *testing.T) {
	s := spec("echo", `{"type":"object","properties":{"text":{"type":"string"}},"required":["text"]}`)
	g := newRig(t,
		callStep(call("c1", "echo", `{"other":1}`)),
		textStep("ok"),
	).withTools(s)

	res, err := g.turn(context.Background())
	if err != nil {
		t.Fatalf("Turn: %v", err)
	}
	if len(g.tools.calls) != 0 {
		t.Fatalf("invalid call was executed")
	}
	if !strings.Contains(res.New[1].Text, `"text"`) {
		t.Fatalf("feedback does not name the field: %q", res.New[1].Text)
	}
	rej, _ := g.ev.first(event.ToolRejected)
	if g.ev.attrs(t, rej)["reason"] != "schema" {
		t.Fatalf("reason: %v", g.ev.attrs(t, rej))
	}
}

func TestThreeInvalidCallsWithdrawTools(t *testing.T) {
	g := newRig(t,
		callStep(call("c1", "nope", `{}`)),
		callStep(call("c2", "nope", `{}`)),
		callStep(call("c3", "nope", `{}`)),
		textStep("plain answer"),
	).withTools(spec("echo", objectSchema))

	res, err := g.turn(context.Background())
	if err != nil {
		t.Fatalf("Turn: %v", err)
	}
	if len(g.tools.calls) != 0 {
		t.Fatalf("executor was reached")
	}
	if g.ev.count(event.ToolRejected) != 3 {
		t.Fatalf("tool.rejected: %d", g.ev.count(event.ToolRejected))
	}
	if len(lastReq(g).Tools) != 0 || res.Stop != StopStepLimit {
		t.Fatalf("tools not withdrawn (stop=%q)", res.Stop)
	}
}

const refusal = "tool call validation failed: parameters for tool echo did not match schema: " +
	"errors: [`/format`: value must be one of 'text', 'markdown']"

func refusedStep() step {
	return step{err: &provider.Error{Kind: provider.ErrToolCall, Provider: "fake", Status: 400, Message: refusal}}
}

func TestRefusedToolCallIsCorrected(t *testing.T) {
	streamed := refusedStep()
	streamed.deltas = []string{"let me look"}
	for name, first := range map[string]step{"at once": refusedStep(), "after text": streamed} {
		t.Run(name, func(t *testing.T) {
			g := newRig(t, first, callStep(call("c1", "echo", `{}`)), textStep("done")).
				withTools(spec("echo", objectSchema))
			res, err := g.turn(context.Background())
			if err != nil {
				t.Fatalf("Turn: %v", err)
			}
			// The refused call is a step of its own.
			if res.Reply.Text != "done" || res.Steps != 3 || len(g.tools.calls) != 1 {
				t.Fatalf("reply=%q steps=%d calls=%d", res.Reply.Text, res.Steps, len(g.tools.calls))
			}
			msgs := g.prov.reqs[1].Messages
			if last := msgs[len(msgs)-1]; last.Role != provider.RoleUser || !strings.Contains(last.Text(), refusal) {
				t.Fatalf("the model was not told why: %+v", last)
			}
			for _, m := range g.tr.msgs {
				if strings.Contains(m.Text, "was rejected") {
					t.Fatalf("note stored: %q", m.Text)
				}
			}
			// The trace has both the refused call and the valid one.
			if a := g.ev.attrs(t, mustEvent(t, g, event.ModelError)); a["kind"] != "tool_call" {
				t.Fatalf("model.error attrs: %v", a)
			}
			if a := g.ev.attrs(t, mustEvent(t, g, event.ToolRejected)); a["reason"] != "provider" || a["problem"] != refusal {
				t.Fatalf("tool.rejected attrs: %v", a)
			}
			if n := g.ev.count(event.ToolCallEvent); n != 1 {
				t.Fatalf("%d tool.call events, want 1", n)
			}
		})
	}
}

func TestRefusedToolCallsWithdrawTools(t *testing.T) {
	// A refused call and an invalid one count toward the same limit.
	g := newRig(t, refusedStep(), callStep(call("c1", "nope", `{}`)), refusedStep(), textStep("plain answer")).
		withTools(spec("echo", objectSchema))
	res, err := g.turn(context.Background())
	if err != nil || res.Reply.Text != "plain answer" {
		t.Fatalf("err=%v reply=%q", err, res.Reply.Text)
	}
	if len(lastReq(g).Tools) != 0 || res.Stop != StopStepLimit || g.ev.count(event.ToolRejected) != 3 {
		t.Fatalf("tools=%d stop=%q rejected=%d", len(lastReq(g).Tools), res.Stop, g.ev.count(event.ToolRejected))
	}

	// Without tools there is nothing left to correct: the turn fails, and the
	// fallback is not for the model's own mistakes.
	g = newRig(t, refusedStep(), refusedStep(), refusedStep(), refusedStep()).withTools(spec("echo", objectSchema))
	g.r.Fallback = &ModelRef{Model: provider.Model{Name: "backup"}, Provider: &fakeProvider{name: "fb"}}
	if _, err := g.turn(context.Background()); provider.KindOf(err) != provider.ErrToolCall {
		t.Fatalf("err=%v", err)
	}
	if len(g.prov.reqs) != 4 || g.ev.count(event.ModelFallback) != 0 {
		t.Fatalf("model calls=%d, want 4; fallbacks=%d", len(g.prov.reqs), g.ev.count(event.ModelFallback))
	}
}

func TestRepairedCallEmitsEvent(t *testing.T) {
	st := callStep(call("c1", "echo", `{"a":1}`))
	st.resp.Repairs = map[string]string{"c1": "trailing-comma"}
	g := newRig(t, st, textStep("ok")).withTools(spec("echo", objectSchema))
	if _, err := g.turn(context.Background()); err != nil {
		t.Fatalf("Turn: %v", err)
	}
	e, ok := g.ev.first(event.ToolRepaired)
	if !ok || g.ev.attrs(t, e)["stage"] != "trailing-comma" {
		t.Fatalf("tool.repaired: %+v", e)
	}
}

func TestToolErrorIsFedBack(t *testing.T) {
	g := newRig(t, callStep(call("c1", "echo", `{}`)), textStep("recovered")).
		withTools(spec("echo", objectSchema))
	g.tools.fn = func(tool.Call) (tool.Result, error) { return tool.Result{}, errors.New("boom") }

	res, err := g.turn(context.Background())
	if err != nil {
		t.Fatalf("Turn: %v", err)
	}
	if !strings.Contains(res.New[1].Text, "boom") {
		t.Fatalf("feedback: %q", res.New[1].Text)
	}
	tr, _ := g.ev.first(event.ToolResult)
	if g.ev.attrs(t, tr)["is_error"] != true {
		t.Fatalf("tool.result not marked as error")
	}
}

func TestTaintSticksToLaterCalls(t *testing.T) {
	g := newRig(t,
		callStep(call("c1", "fetch", `{}`)),
		callStep(call("c2", "echo", `{}`)),
		textStep("done"),
	).withTools(spec("fetch", objectSchema), spec("echo", objectSchema))
	g.tools.fn = func(c tool.Call) (tool.Result, error) {
		return tool.Result{Text: "x", Tainted: c.Name == "fetch"}, nil
	}

	res, err := g.turn(context.Background())
	if err != nil {
		t.Fatalf("Turn: %v", err)
	}
	if g.tools.calls[0].Tainted {
		t.Fatalf("first call already tainted")
	}
	if !g.tools.calls[1].Tainted {
		t.Fatalf("taint did not propagate to the second call")
	}
	if !res.New[1].Tainted {
		t.Fatalf("tool message not marked tainted")
	}
	if !res.Reply.Tainted {
		t.Fatalf("reply not marked tainted")
	}
}

// Taint decays: only the configured number of calls after a tainted result
// still count as tainted, not every later call in the turn (docs/security.md) — otherwise one tainted fetch would force every later exec/external
// call to Ask for the rest of the turn.
func TestTaintDecays(t *testing.T) {
	g := newRig(t,
		callStep(call("c1", "fetch", `{}`)),
		callStep(call("c2", "echo", `{"n":1}`)),
		callStep(call("c3", "echo", `{"n":2}`)),
		callStep(call("c4", "echo", `{"n":3}`)),
		textStep("done"),
	).withTools(spec("fetch", objectSchema), spec("echo", objectSchema))
	g.r.TaintDecay = 2
	g.tools.fn = func(c tool.Call) (tool.Result, error) {
		return tool.Result{Text: "x", Tainted: c.Name == "fetch"}, nil
	}

	if _, err := g.turn(context.Background()); err != nil {
		t.Fatalf("Turn: %v", err)
	}
	want := []bool{false, true, true, false} // fetch, +2 decayed calls, then clear
	for i, w := range want {
		if got := g.tools.calls[i].Tainted; got != w {
			t.Errorf("call %d tainted = %v, want %v", i, got, w)
		}
	}
}

func TestAttachmentsReachTheReply(t *testing.T) {
	g := newRig(t, callStep(call("c1", "echo", `{}`)), textStep("here")).
		withTools(spec("echo", objectSchema))
	g.tools.fn = func(tool.Call) (tool.Result, error) {
		return tool.Result{Text: "ok", Attachments: []event.Attachment{{ID: "A1", MIME: "image/png"}}}, nil
	}
	res, err := g.turn(context.Background())
	if err != nil {
		t.Fatalf("Turn: %v", err)
	}
	if len(res.Reply.Attachments) != 1 || res.Reply.Attachments[0].ID != "A1" {
		t.Fatalf("attachments: %+v", res.Reply.Attachments)
	}
}

// A turn that reacted and wrote no text ends with an empty, silent reply: no
// "your reply was empty" nudge, nothing to send. One that also wrote text
// sends the text.
func TestReactionOnlyTurnIsSilent(t *testing.T) {
	// The loop goes by Result.Reacted, not by the tool's name; "react"
	// itself is hidden from a call without CanReact.
	g := newRig(t, callStep(call("c1", "ack", `{"emoji":"👍"}`)), textStep("")).
		withTools(spec("ack", objectSchema))
	g.tools.fn = func(tool.Call) (tool.Result, error) {
		return tool.Result{Text: "reacted 👍", Reacted: true}, nil
	}
	res, err := g.turn(context.Background())
	if err != nil {
		t.Fatalf("Turn: %v", err)
	}
	if res.Reply.ID == "" || !Silent(res.Reply) || res.Steps != 2 {
		t.Fatalf("reply = %+v, steps %d", res.Reply, res.Steps)
	}

	g = newRig(t, callStep(call("c1", "ack", `{"emoji":"👍"}`)), textStep("done")).
		withTools(spec("ack", objectSchema))
	g.tools.fn = func(tool.Call) (tool.Result, error) {
		return tool.Result{Text: "reacted 👍", Reacted: true}, nil
	}
	if res, err = g.turn(context.Background()); err != nil || Silent(res.Reply) || res.Reply.Text != "done" {
		t.Fatalf("reply = %+v, %v", res.Reply, err)
	}

	// Without a reaction an empty answer is still nudged, then replaced.
	g = newRig(t, textStep(""), textStep(""))
	if res, err = g.turn(context.Background()); err != nil || Silent(res.Reply) {
		t.Fatalf("no reaction: reply = %+v, %v", res.Reply, err)
	}
}

func TestDroppedStreamRetriesOnce(t *testing.T) {
	g := newRig(t,
		step{resp: &provider.Response{Finish: provider.FinishDropped}},
		textStep("second try"),
	)
	res, err := g.turn(context.Background())
	if err != nil {
		t.Fatalf("Turn: %v", err)
	}
	if res.Reply.Text != "second try" || res.Steps != 1 {
		t.Fatalf("reply=%q steps=%d", res.Reply.Text, res.Steps)
	}
	e, ok := g.ev.first(event.ModelError)
	if !ok || g.ev.attrs(t, e)["kind"] != "dropped" {
		t.Fatalf("model.error: %+v", e)
	}
}

// A history ending with the assistant is never sent: ollama would hand that
// old answer back as the reply.
func TestAssistantLastIsNotSent(t *testing.T) {
	g := newRig(t, textStep("unused"))
	res, err := g.r.Turn(context.Background(), TurnInput{
		SessionID: "S1",
		TraceID:   "T1",
		History: []event.Message{
			{Schema: event.SchemaVersion, ID: "M1", Role: event.RoleUser, Text: "rain in Sevilla?"},
			{Schema: event.SchemaVersion, ID: "M2", Role: event.RoleAssistant, Text: "no rain"},
		},
		Call: tool.Call{Agent: "test", Role: "owner", RunKind: tool.RunInteractive, Workspace: "/ws"},
	})
	if !errors.Is(err, ErrAssistantLast) {
		t.Fatalf("err = %v", err)
	}
	if len(g.prov.reqs) != 0 {
		t.Fatalf("provider called %d times", len(g.prov.reqs))
	}
	if res.Reply.Text == "no rain" {
		t.Fatalf("old answer replayed: %+v", res.Reply)
	}
}

func TestDroppedTwiceFails(t *testing.T) {
	g := newRig(t,
		step{resp: &provider.Response{Finish: provider.FinishDropped}},
		step{resp: &provider.Response{Finish: provider.FinishDropped}},
	)
	res, err := g.turn(context.Background())
	if !errors.Is(err, ErrDroppedStream) {
		t.Fatalf("err = %v", err)
	}
	if res.Stop != StopError {
		t.Fatalf("stop %q", res.Stop)
	}
	if g.ev.count(event.ModelError) != 2 {
		t.Fatalf("model.error count %d", g.ev.count(event.ModelError))
	}
}

// cutOffStep is a response the output limit cut off in a tool call, after
// the sentence that announced it.
func cutOffStep(name string) step {
	return step{resp: &provider.Response{
		Text: "Saving it now:", Finish: provider.FinishLength,
		ToolCalls: []provider.ToolCall{call("c1", name, `{"content":"half of`)},
	}}
}

// A tool call the output limit cut off does not run, and the model is told
// so, and what to do about it: it is not asked for a shorter answer.
func TestCutOffToolCallIsReportedToTheModel(t *testing.T) {
	g := newRig(t, cutOffStep("echo"), callStep(call("c2", "echo", `{}`)), textStep("saved")).
		withTools(spec("echo", objectSchema))

	res, err := g.turn(context.Background())
	if err != nil {
		t.Fatalf("Turn: %v", err)
	}
	if len(g.tools.calls) != 1 || g.tools.calls[0].CallID != "c2" {
		t.Fatalf("tool calls = %+v, want only the one that was whole", g.tools.calls)
	}
	second := g.prov.reqs[1]
	note := second.Messages[len(second.Messages)-1].Text()
	for _, want := range []string{"echo", "did not run", "output limit", "in parts"} {
		if !strings.Contains(note, want) {
			t.Errorf("the note does not say %q: %q", want, note)
		}
	}
	if len(second.Tools) == 0 {
		t.Error("the tools were withdrawn after one cut-off call")
	}
	// Nothing of the cut-off response is kept: not its sentence either.
	for _, m := range g.tr.msgs {
		if strings.Contains(m.Text, "Saving it now") || strings.Contains(m.Text, "cut off") {
			t.Errorf("the transcript kept %q", m.Text)
		}
	}
	if res.Reply.Text != "saved" {
		t.Fatalf("reply %q", res.Reply.Text)
	}
	if n := g.ev.count(event.ToolRejected); n != 1 {
		t.Errorf("tool.rejected events = %d, want 1", n)
	}
}

// A second cut-off in a row takes the tools away and has the model tell the
// person what happened: the sentence that announced the call is never the
// reply.
func TestSecondCutOffToolCallHasTheModelSaySo(t *testing.T) {
	g := newRig(t, cutOffStep("echo"), cutOffStep("echo"), textStep("I could not save it: it is too long for one step.")).
		withTools(spec("echo", objectSchema))

	res, err := g.turn(context.Background())
	if err != nil {
		t.Fatalf("Turn: %v", err)
	}
	if len(g.tools.calls) != 0 {
		t.Fatal("a cut-off tool call was executed")
	}
	last := lastReq(g)
	note := last.Messages[len(last.Messages)-1].Text()
	for _, want := range []string{"echo", "again", "did not run", "Tell the user"} {
		if !strings.Contains(note, want) {
			t.Errorf("the note does not say %q: %q", want, note)
		}
	}
	if len(last.Tools) != 0 {
		t.Error("the tools were still offered after two cut-off calls")
	}
	if res.Reply.Text != "I could not save it: it is too long for one step." {
		t.Fatalf("reply %q", res.Reply.Text)
	}
	if strings.Contains(res.Reply.Text, "[…]") || strings.Contains(res.Reply.Text, "Saving it now") {
		t.Errorf("the reply reads like progress: %q", res.Reply.Text)
	}
	if n := g.ev.count(event.ToolRejected); n != 2 {
		t.Errorf("tool.rejected events = %d, want 2", n)
	}
}

// A model that is cut off in a call even with the tools withdrawn gets no
// more steps: the person is told plainly.
func TestThirdCutOffToolCallEndsTheTurn(t *testing.T) {
	g := newRig(t, cutOffStep("echo"), cutOffStep("echo"), cutOffStep("")).
		withTools(spec("echo", objectSchema))

	res, err := g.turn(context.Background())
	if err != nil {
		t.Fatalf("Turn: %v", err)
	}
	if len(g.tools.calls) != 0 || len(g.prov.reqs) != 3 {
		t.Fatalf("tool calls = %d, model calls = %d", len(g.tools.calls), len(g.prov.reqs))
	}
	if res.Reply.Text != cutOffReply {
		t.Fatalf("reply %q, want %q", res.Reply.Text, cutOffReply)
	}
}

// One retry for each cut-off, not one for the turn: a call that was whole
// in between starts the count again, as when a file is written in parts.
func TestCutOffToolCallsAreCountedInARow(t *testing.T) {
	g := newRig(t,
		cutOffStep("echo"), callStep(call("c2", "echo", `{}`)),
		cutOffStep("echo"), callStep(call("c4", "echo", `{}`)),
		textStep("saved in two parts"),
	).withTools(spec("echo", objectSchema))

	res, err := g.turn(context.Background())
	if err != nil {
		t.Fatalf("Turn: %v", err)
	}
	if len(g.tools.calls) != 2 {
		t.Fatalf("tool calls = %d, want the two that were whole", len(g.tools.calls))
	}
	if len(lastReq(g).Tools) == 0 {
		t.Error("the tools were withdrawn though no two cut-offs were in a row")
	}
	if res.Reply.Text != "saved in two parts" {
		t.Fatalf("reply %q", res.Reply.Text)
	}
}

// A cut-off call with no name is still reported.
func TestCutOffToolCallWithNoName(t *testing.T) {
	g := newRig(t, cutOffStep(""), textStep("ok")).withTools(spec("echo", objectSchema))
	if _, err := g.turn(context.Background()); err != nil {
		t.Fatalf("Turn: %v", err)
	}
	last := lastReq(g)
	if note := last.Messages[len(last.Messages)-1].Text(); !strings.Contains(note, "The output limit cut your call to a tool") {
		t.Errorf("note = %q", note)
	}
}

func TestTruncatedTextGetsMarker(t *testing.T) {
	g := newRig(t, step{
		deltas: []string{"a long answer that stops"},
		resp:   &provider.Response{Text: "a long answer that stops", Finish: provider.FinishLength},
	})
	res, err := g.turn(context.Background())
	if err != nil {
		t.Fatalf("Turn: %v", err)
	}
	if !strings.HasSuffix(res.Reply.Text, " […]") {
		t.Fatalf("reply %q", res.Reply.Text)
	}
}

func TestFallbackOnServerErrorAndStickiness(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		g := newRig(t, failSteps(maxCallRetries+1, providerError(provider.ErrServer))...)
		fb := &fakeProvider{name: "fb", steps: []step{
			callStep(call("c1", "echo", `{}`)),
			textStep("from fallback"),
		}}
		g.withTools(spec("echo", objectSchema))
		g.r.Fallback = &ModelRef{Model: provider.Model{Name: "backup", Provider: "fb"}, Provider: fb}

		res, err := g.turn(context.Background())
		if err != nil {
			t.Fatalf("Turn: %v", err)
		}
		if res.Reply.Text != "from fallback" {
			t.Fatalf("reply %q", res.Reply.Text)
		}
		if len(g.prov.reqs) != maxCallRetries+1 || len(fb.reqs) != 2 {
			t.Fatalf("stickiness: main=%d fallback=%d", len(g.prov.reqs), len(fb.reqs))
		}
		e, ok := g.ev.first(event.ModelFallback)
		if !ok {
			t.Fatalf("no model.fallback event")
		}
		a := g.ev.attrs(t, e)
		if a["from"] != "main" || a["to"] != "backup" || a["reason"] != "server" {
			t.Fatalf("model.fallback attrs: %v", a)
		}
	})
}

func TestFallbackKinds(t *testing.T) {
	cases := []struct {
		kind  provider.ErrorKind
		want  bool
		calls int // on the main model
	}{
		{provider.ErrTimeout, true, 1},
		{provider.ErrServer, true, maxCallRetries + 1},
		{provider.ErrNetwork, true, 1},
		{provider.ErrRateLimit, true, maxCallRetries + 1},
		{provider.ErrUsageLimit, true, 1},
		{provider.ErrAuth, false, 1},
		{provider.ErrBadRequest, false, 1},
	}
	for _, c := range cases {
		t.Run(string(c.kind), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				g := newRig(t, failSteps(c.calls, providerError(c.kind))...)
				fb := &fakeProvider{name: "fb", steps: []step{textStep("fallback reply")}}
				g.r.Fallback = &ModelRef{Model: provider.Model{Name: "backup"}, Provider: fb}
				res, err := g.turn(context.Background())
				used := g.ev.count(event.ModelFallback) == 1
				if used != c.want {
					t.Fatalf("fallback used = %v, want %v", used, c.want)
				}
				if len(g.prov.reqs) != c.calls {
					t.Fatalf("main model called %d times, want %d", len(g.prov.reqs), c.calls)
				}
				if c.want {
					if err != nil || res.Reply.Text != "fallback reply" {
						t.Fatalf("err=%v reply=%q", err, res.Reply.Text)
					}
				} else {
					if provider.KindOf(err) != c.kind || res.Stop != StopError {
						t.Fatalf("err=%v stop=%q", err, res.Stop)
					}
					if g.ev.count(event.ModelError) != 1 {
						t.Fatalf("no model.error")
					}
				}
			})
		})
	}
}

// failSteps is n calls that fail with err.
func failSteps(n int, err error) []step {
	s := make([]step, n)
	for i := range s {
		s[i] = step{err: err}
	}
	return s
}

func TestRetryWaitsThenAnswers(t *testing.T) {
	rateLimit := func(after time.Duration) error {
		return &provider.Error{Kind: provider.ErrRateLimit, Provider: "fake", Status: 429, RetryAfter: after}
	}
	cases := map[string]struct {
		errs  []error
		waits []time.Duration
	}{
		"retry after": {[]error{rateLimit(7 * time.Second)}, []time.Duration{7 * time.Second}},
		"capped":      {[]error{rateLimit(time.Hour)}, []time.Duration{time.Minute}},
		"backoff": {
			[]error{rateLimit(0), providerError(provider.ErrServer), rateLimit(0)},
			[]time.Duration{2 * time.Second, 4 * time.Second, 8 * time.Second},
		},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				g := newRig(t)
				for _, err := range c.errs {
					g.prov.steps = append(g.prov.steps, step{err: err})
				}
				g.prov.steps = append(g.prov.steps, textStep("hi"))
				start := time.Now()
				res, err := g.turn(context.Background())
				if err != nil || res.Reply.Text != "hi" || res.Steps != 1 {
					t.Fatalf("err=%v reply=%q steps=%d", err, res.Reply.Text, res.Steps)
				}
				var total time.Duration
				n := 0
				for _, e := range g.ev.evs {
					if e.Type != event.ModelError {
						continue
					}
					a := g.ev.attrs(t, e)
					if a["retry"] != float64(n+1) || a["wait_ms"] != float64(c.waits[n].Milliseconds()) ||
						a["kind"] != string(provider.KindOf(c.errs[n])) {
						t.Fatalf("model.error %d: %v", n+1, a)
					}
					total += c.waits[n]
					n++
				}
				if n != len(c.errs) {
					t.Fatalf("%d model.error events, want %d", n, len(c.errs))
				}
				if got := time.Since(start); got != total {
					t.Fatalf("waited %v, want %v", got, total)
				}
			})
		})
	}
}

func TestRetriesGiveUp(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		g := newRig(t, failSteps(maxCallRetries+1, providerError(provider.ErrRateLimit))...)
		res, err := g.turn(context.Background())
		if provider.KindOf(err) != provider.ErrRateLimit || res.Stop != StopError {
			t.Fatalf("err=%v stop=%q", err, res.Stop)
		}
		if len(g.prov.reqs) != maxCallRetries+1 || g.ev.count(event.ModelError) != maxCallRetries+1 {
			t.Fatalf("calls=%d model.error=%d", len(g.prov.reqs), g.ev.count(event.ModelError))
		}
	})
}

// The fallback model is retried too, and has nothing after it.
func TestFallbackGetsItsOwnRetries(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		g := newRig(t, failSteps(maxCallRetries+1, providerError(provider.ErrServer))...)
		fb := &fakeProvider{name: "fb", steps: failSteps(maxCallRetries+1, providerError(provider.ErrRateLimit))}
		g.r.Fallback = &ModelRef{Model: provider.Model{Name: "backup"}, Provider: fb}
		_, err := g.turn(context.Background())
		if provider.KindOf(err) != provider.ErrRateLimit {
			t.Fatalf("err %v", err)
		}
		if len(g.prov.reqs) != maxCallRetries+1 || len(fb.reqs) != maxCallRetries+1 {
			t.Fatalf("main=%d fallback=%d", len(g.prov.reqs), len(fb.reqs))
		}
	})
}

func TestCancelEndsRetryWait(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		g := newRig(t, step{err: providerError(provider.ErrRateLimit)}, textStep("unused"))
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		start := time.Now()
		res, err := g.turn(ctx)
		if !errors.Is(err, context.DeadlineExceeded) || res.Stop != StopAborted {
			t.Fatalf("err=%v stop=%q", err, res.Stop)
		}
		if len(g.prov.reqs) != 1 || time.Since(start) != time.Second {
			t.Fatalf("calls=%d waited=%v", len(g.prov.reqs), time.Since(start))
		}
	})
}

func TestNoFallbackReturnsTypedError(t *testing.T) {
	g := newRig(t, step{err: providerError(provider.ErrTimeout)})
	res, err := g.turn(context.Background())
	if provider.KindOf(err) != provider.ErrTimeout {
		t.Fatalf("err %v", err)
	}
	if res.Stop != StopError || len(res.New) != 0 {
		t.Fatalf("result %+v", res)
	}
}

func TestNoRetryOrFallbackAfterTextStreamed(t *testing.T) {
	g := newRig(t, step{deltas: []string{"partial"}, err: providerError(provider.ErrServer)})
	fb := &fakeProvider{name: "fb", steps: []step{textStep("nope")}}
	g.r.Fallback = &ModelRef{Model: provider.Model{Name: "backup"}, Provider: fb}

	_, err := g.turn(context.Background())
	if provider.KindOf(err) != provider.ErrServer {
		t.Fatalf("err %v", err)
	}
	if g.ev.count(event.ModelFallback) != 0 || len(fb.reqs) != 0 || len(g.prov.reqs) != 1 {
		t.Fatalf("retried or fell back after streaming text")
	}
}

func TestUsageLimitEvent(t *testing.T) {
	reset := time.Date(2026, 2, 3, 4, 0, 0, 0, time.UTC)
	g := newRig(t, step{err: &provider.Error{
		Kind: provider.ErrUsageLimit, Provider: "fake", ResetAt: reset,
	}})
	_, err := g.turn(context.Background())
	if provider.KindOf(err) != provider.ErrUsageLimit {
		t.Fatalf("err %v", err)
	}
	e, ok := g.ev.first(event.ModelUsageLimit)
	if !ok {
		t.Fatalf("no model.usage_limit event")
	}
	if got := g.ev.attrs(t, e)["reset_at"]; got != reset.Format(time.RFC3339) {
		t.Fatalf("reset time: %v", got)
	}
}

func TestAbortMidStream(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	g := newRig(t, step{deltas: []string{"partial ", "more"}})
	g.prov.steps[0].during = cancel

	res, err := g.turn(ctx)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err %v", err)
	}
	if res.Stop != StopAborted {
		t.Fatalf("stop %q", res.Stop)
	}
	if len(res.New) != 1 || !strings.HasSuffix(res.New[0].Text, " [aborted]") {
		t.Fatalf("partial message: %+v", res.New)
	}
	if g.ev.count(event.RunAborted) != 1 || g.ev.count(event.RunFinished) != 1 {
		t.Fatalf("events %v", g.ev.types())
	}
}

func TestAbortBeforeFirstCallStoresNothing(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	g := newRig(t, textStep("never"))
	res, err := g.turn(ctx)
	if !errors.Is(err, context.Canceled) || res.Stop != StopAborted {
		t.Fatalf("err=%v stop=%q", err, res.Stop)
	}
	if len(res.New) != 0 || len(g.prov.reqs) != 0 {
		t.Fatalf("work happened after cancellation: %+v", res.New)
	}
}

func TestEmptyReplyReElicitsThenFallsBack(t *testing.T) {
	g := newRig(t, textStep(""), textStep(""))
	res, err := g.turn(context.Background())
	if err != nil {
		t.Fatalf("Turn: %v", err)
	}
	if res.Reply.Text != emptyReply {
		t.Fatalf("reply %q", res.Reply.Text)
	}
	if !strings.Contains(lastReq(g).Messages[len(lastReq(g).Messages)-1].Text(), "empty") {
		t.Fatalf("no empty-reply note")
	}
}

func TestEmptyReplyRecoveredOnRetry(t *testing.T) {
	g := newRig(t, textStep(""), textStep("here it is"))
	res, err := g.turn(context.Background())
	if err != nil {
		t.Fatalf("Turn: %v", err)
	}
	if res.Reply.Text != "here it is" || res.Steps != 2 {
		t.Fatalf("reply=%q steps=%d", res.Reply.Text, res.Steps)
	}
}

func TestNeedsCompactionSurfaced(t *testing.T) {
	g := newRig(t, textStep("ok"))
	g.b.compact = true
	res, err := g.turn(context.Background())
	if err != nil || !res.NeedsCompaction {
		t.Fatalf("res=%+v err=%v", res, err)
	}
}

func TestBuilderErrorStopsTurn(t *testing.T) {
	g := newRig(t, textStep("never"))
	g.b.buildErr = errors.New("budget blown")
	res, err := g.turn(context.Background())
	if err == nil || !strings.Contains(err.Error(), "budget blown") {
		t.Fatalf("err %v", err)
	}
	if res.Stop != StopError || len(g.prov.reqs) != 0 {
		t.Fatalf("result %+v", res)
	}
}

func TestTranscriptErrorStopsTurn(t *testing.T) {
	g := newRig(t, textStep("hello"))
	g.tr.err = errors.New("disk full")
	_, err := g.turn(context.Background())
	if err == nil || !strings.Contains(err.Error(), "disk full") {
		t.Fatalf("err %v", err)
	}
}

func TestNoExecutorIgnoresToolCalls(t *testing.T) {
	g := newRig(t, step{resp: &provider.Response{
		Text: "I would call a tool", Finish: provider.FinishToolCalls,
		ToolCalls: []provider.ToolCall{call("c1", "echo", `{}`)},
	}})
	res, err := g.turn(context.Background())
	if err != nil {
		t.Fatalf("Turn: %v", err)
	}
	if res.Reply.Text != "I would call a tool" {
		t.Fatalf("reply %q", res.Reply.Text)
	}
}

func TestCanonicalArgsEquality(t *testing.T) {
	cases := [][2]string{
		{`{"a":1,"b":2}`, `{"b":2,"a":1}`},
		{`{"a":{"x":1,"y":2}}`, `{"a":{"y":2,"x":1}}`},
		{` {"a": 1 } `, `{"a":1}`},
	}
	for _, c := range cases {
		if canonicalArgs(c[0]) != canonicalArgs(c[1]) {
			t.Fatalf("%s != %s", canonicalArgs(c[0]), canonicalArgs(c[1]))
		}
	}
	if canonicalArgs(`{"a":1}`) == canonicalArgs(`{"a":2}`) {
		t.Fatalf("different arguments canonicalised equal")
	}
	if got := canonicalArgs(`not json`); got != "not json" {
		t.Fatalf("unparsable args changed: %q", got)
	}
}

func TestValidateArgsTable(t *testing.T) {
	schema := json.RawMessage(`{
		"type":"object",
		"required":["path"],
		"properties":{
			"path":{"type":"string"},
			"count":{"type":"integer"},
			"ratio":{"type":"number"},
			"deep":{"type":"boolean"},
			"mode":{"enum":["fast","slow"]},
			"tags":{"type":"array","items":{"type":"string"}},
			"opts":{"type":"object","required":["k"],"properties":{"k":{"type":"string"}}}
		}}`)
	cases := []struct {
		name string
		args string
		want string // substring of the expected error, "" = valid
	}{
		{"ok", `{"path":"/a"}`, ""},
		{"ok full", `{"path":"/a","count":2,"ratio":1.5,"deep":true,"mode":"fast","tags":["x"],"opts":{"k":"v"}}`, ""},
		{"missing required", `{"count":1}`, `"path"`},
		{"wrong type", `{"path":7}`, `"path" must be a string`},
		{"float for integer", `{"path":"/a","count":1.5}`, `"count" must be an integer`},
		{"bad enum", `{"path":"/a","mode":"medium"}`, `"mode" must be one of: fast, slow`},
		{"bad array", `{"path":"/a","tags":"x"}`, `"tags" must be an array`},
		{"bad array item", `{"path":"/a","tags":[1]}`, `"tags[0]" must be a string`},
		{"nested required", `{"path":"/a","opts":{}}`, `"opts.k"`},
		{"nested type", `{"path":"/a","opts":{"k":3}}`, `"opts.k" must be a string`},
		{"unknown keys ignored", `{"path":"/a","extra":{"whatever":1}}`, ""},
		{"not an object", `[1,2]`, "must be an object"},
	}
	for _, c := range cases {
		err := validateArgs(schema, json.RawMessage(c.args))
		if c.want == "" {
			if err != nil {
				t.Fatalf("%s: unexpected error %v", c.name, err)
			}
			continue
		}
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Fatalf("%s: err = %v, want containing %q", c.name, err, c.want)
		}
	}
	if err := validateArgs(nil, json.RawMessage(`{}`)); err != nil {
		t.Fatalf("empty schema: %v", err)
	}
	if err := validateArgs(json.RawMessage(`not a schema`), json.RawMessage(`{}`)); err != nil {
		t.Fatalf("unusable schema: %v", err)
	}
}

// Taint is a property of the context, not of one turn: untrusted content that
// entered an earlier turn is still in the history window the builder renders.
// Provenance carries over always (the reply stays marked and wrapped);
// escalation carries over only when that content scored as steering, for the
// configured decay window and not forever (docs/security.md).
func TestTaintCarriesOverFromHistory(t *testing.T) {
	window := func(score float64, tainted bool) []event.Message {
		return []event.Message{
			{Schema: event.SchemaVersion, ID: "M1", Role: event.RoleUser, Text: "fetch it"},
			{Schema: event.SchemaVersion, ID: "M2", Role: event.RoleAssistant, Text: "",
				ToolCalls: []event.ToolCall{{ID: "c0", Name: "fetch", Arguments: "{}"}}},
			{Schema: event.SchemaVersion, ID: "M3", Role: event.RoleTool, ToolCallID: "c0",
				ToolName: "fetch", Text: "the page", Tainted: tainted, TaintScore: score},
			{Schema: event.SchemaVersion, ID: "M4", Role: event.RoleUser, Text: "now run echo"},
		}
	}
	clean := []event.Message{{Schema: event.SchemaVersion, ID: "M1", Role: event.RoleUser, Text: "run echo"}}

	for _, tc := range []struct {
		name           string
		history        []event.Message
		armed, tainted bool
		wantReplyScore float64
	}{
		// Steering content: the next turn starts armed.
		{"injected history", window(0.9, true), true, true, 0.9},
		// Untrusted but ordinary: still wrapped, arms nothing.
		{"clean untrusted history", window(0.1, true), false, true, 0.1},
		// Stored before the scorer existed: a bool with no score. Wrapped,
		// but it does not arm — escalation is bounded by design.
		{"legacy tainted history", window(0, true), false, true, 0},
		{"clean history", clean, false, false, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g := newRig(t, callStep(call("c1", "echo", `{}`)), textStep("done")).
				withTools(spec("echo", objectSchema))
			g.tools.fn = func(tool.Call) (tool.Result, error) { return tool.Result{Text: "x"}, nil }

			res, err := g.r.Turn(context.Background(), TurnInput{
				SessionID: "S1", TraceID: "T1", History: tc.history,
				Call: tool.Call{Agent: "test", Role: "owner", RunKind: tool.RunInteractive, Workspace: "/ws"},
			})
			if err != nil {
				t.Fatalf("Turn: %v", err)
			}
			if len(g.tools.calls) == 0 {
				t.Fatal("the tool was never called")
			}
			if got := g.tools.calls[0].Tainted; got != tc.armed {
				t.Errorf("first call tainted = %v, want %v", got, tc.armed)
			}
			if got := res.Reply.Tainted; got != tc.tainted {
				t.Errorf("reply tainted = %v, want %v", got, tc.tainted)
			}
			if got := res.Reply.TaintScore; got != tc.wantReplyScore {
				t.Errorf("reply score = %v, want %v", got, tc.wantReplyScore)
			}
		})
	}
}

// The caller may declare the turn tainted itself (inlined documents, a tainted
// recall hit): that reaches the policy gate too.
func TestTaintFromTheCallTemplate(t *testing.T) {
	g := newRig(t, callStep(call("c1", "echo", `{}`)), textStep("done")).
		withTools(spec("echo", objectSchema))
	g.tools.fn = func(tool.Call) (tool.Result, error) { return tool.Result{Text: "x"}, nil }

	if _, err := g.r.Turn(context.Background(), TurnInput{
		SessionID: "S1", TraceID: "T1",
		History: []event.Message{{Schema: event.SchemaVersion, ID: "M1", Role: event.RoleUser, Text: "hi"}},
		Call: tool.Call{Agent: "test", Role: "owner", RunKind: tool.RunInteractive,
			Workspace: "/ws", Tainted: true},
	}); err != nil {
		t.Fatalf("Turn: %v", err)
	}
	if !g.tools.calls[0].Tainted {
		t.Fatal("the caller's taint did not reach the tool call")
	}
}

func TestPerTurnStepLimitOnlyTightens(t *testing.T) {
	r := &Runner{Def: Definition{MaxSteps: 6}}
	for in, want := range map[int]int{0: 6, 3: 3, 6: 6, 20: 6} {
		if got := r.maxSteps(TurnInput{MaxSteps: in}); got != want {
			t.Errorf("MaxSteps %d → %d, want %d", in, got, want)
		}
	}
	if got := (&Runner{}).maxSteps(TurnInput{MaxSteps: 2}); got != 2 {
		t.Errorf("default agent limit with a run limit of 2 → %d", got)
	}
}

func TestSkillSaveNotLastIsRejected(t *testing.T) {
	g := newRig(t,
		callStep(call("c1", SkillSaveTool, `{}`), call("c2", "echo", `{}`)),
		textStep("done"),
	).withTools(spec(SkillSaveTool, objectSchema), spec("echo", objectSchema))

	res, err := g.turn(context.Background())
	if err != nil {
		t.Fatalf("Turn: %v", err)
	}
	if got := g.tools.names(); len(got) != 1 || got[0] != "echo" {
		t.Fatalf("executed %v, want only echo", got)
	}
	e, ok := g.ev.first(event.ToolRejected)
	if !ok || g.ev.attrs(t, e)["reason"] != "not_last" || g.ev.attrs(t, e)["tool"] != SkillSaveTool {
		t.Fatalf("tool.rejected: %+v", e)
	}
	if res.New[1].ToolCallID != "c1" || !strings.Contains(res.New[1].Text, "must be the last call") {
		t.Fatalf("feedback: %+v", res.New[1])
	}
	if len(lastReq(g).Tools) == 0 || res.Stop != StopFinal {
		t.Fatalf("tools withdrawn after a rejected save (stop=%q)", res.Stop)
	}
}

func TestSkillSaveNotLastDoesNotCountAsInvalid(t *testing.T) {
	s := callStep(call("a", SkillSaveTool, `{}`), call("b", "echo", `{"i":1}`))
	g := newRig(t,
		callStep(call("x", SkillSaveTool, `{}`), call("y", "echo", `{"i":2}`)),
		callStep(call("x2", SkillSaveTool, `{}`), call("y2", "echo", `{"i":3}`)),
		s,
		textStep("done"),
	).withTools(spec(SkillSaveTool, objectSchema), spec("echo", objectSchema))
	if _, err := g.turn(context.Background()); err != nil {
		t.Fatalf("Turn: %v", err)
	}
	if g.ev.count(event.RunStepLimit) != 0 {
		t.Fatalf("three rejected saves withdrew the tools")
	}
}

func TestSkillSaveLastEndsTheTurn(t *testing.T) {
	g := newRig(t,
		callStep(call("c1", "echo", `{}`), call("c2", SkillSaveTool, `{}`)),
		textStep("saved it"),
	).withTools(spec(SkillSaveTool, objectSchema), spec("echo", objectSchema))

	res, err := g.turn(context.Background())
	if err != nil {
		t.Fatalf("Turn: %v", err)
	}
	if got := g.tools.names(); len(got) != 2 || got[1] != SkillSaveTool {
		t.Fatalf("executed %v", got)
	}
	last := lastReq(g)
	if len(last.Tools) != 0 {
		t.Fatalf("tools still offered after a save: %v", last.Tools)
	}
	if !strings.Contains(last.Messages[len(last.Messages)-1].Text(), "skill is saved") {
		t.Fatalf("no saved note in prompt: %+v", last.Messages)
	}
	if res.Stop != StopFinal || res.Reply.Text != "saved it" {
		t.Fatalf("stop %q reply %q", res.Stop, res.Reply.Text)
	}
	if g.ev.count(event.RunStepLimit) != 0 || g.ev.count(event.ToolRejected) != 0 {
		t.Fatalf("unexpected events: %v", g.ev.types())
	}
}

func TestSkillSaveFailureKeepsTools(t *testing.T) {
	g := newRig(t,
		callStep(call("c1", SkillSaveTool, `{}`)),
		callStep(call("c2", SkillSaveTool, `{"fixed":true}`)),
		textStep("saved"),
	).withTools(spec(SkillSaveTool, objectSchema))
	g.tools.fn = func(c tool.Call) (tool.Result, error) {
		if c.CallID == "c1" {
			return tool.Result{Text: "SKL111: 1 step(s)", IsError: true}, nil
		}
		return tool.Result{Text: "saved skill x (new)"}, nil
	}
	if _, err := g.turn(context.Background()); err != nil {
		t.Fatalf("Turn: %v", err)
	}
	if len(g.prov.reqs) != 3 || len(g.prov.reqs[1].Tools) == 0 {
		t.Fatalf("tools withdrawn after a failed save")
	}
	if len(g.prov.reqs[2].Tools) != 0 {
		t.Fatalf("tools still offered after the fixed save")
	}
}

// The turn's reply lookup reaches the builder: the model sees the quote.
func TestTurnPassesReplyTarget(t *testing.T) {
	g := newRig(t, textStep("cheaper"))
	g.r.Builder = NewBuilder()
	target := event.Message{ID: "A1", SessionID: "S1", Role: event.RoleAssistant, Text: "84 EUR"}
	_, err := g.r.Turn(context.Background(), TurnInput{
		SessionID: "S1", TraceID: "T1",
		History:     []event.Message{{ID: "M1", SessionID: "S1", Role: event.RoleUser, Text: "less", ReplyTo: "A1"}},
		ReplyTarget: func(context.Context, event.ID) (event.Message, error) { return target, nil },
	})
	if err != nil {
		t.Fatalf("Turn: %v", err)
	}
	if got := g.prov.reqs[0].Messages[0].Text(); !strings.HasPrefix(got, `[In reply to assistant: "84 EUR"]`+"\nless") {
		t.Fatalf("prompt = %q", got)
	}
}

// The files rule is in the system prompt of a turn that has a tool to reach
// the folders with, and of no other: it is not worth its tokens there. It
// names the workspace and no scratch folder, so the prompt is the same in
// every conversation of the agent.
func TestTurnTellsWhereFilesGo(t *testing.T) {
	system := func(g *rig, call tool.Call) string {
		t.Helper()
		g.r.Builder = NewBuilder()
		g.r.Def.Workspace = "/data/workspace/main"
		_, err := g.r.Turn(context.Background(), TurnInput{
			SessionID: "S1", TraceID: "T1", Call: call,
			History: []event.Message{{ID: "M1", SessionID: "S1", Role: event.RoleUser, Text: "hello"}},
		})
		if err != nil {
			t.Fatalf("Turn: %v", err)
		}
		return g.prov.reqs[0].System
	}
	with := func(names ...string) *rig {
		specs := make([]provider.ToolSpec, 0, len(names))
		for _, n := range names {
			specs = append(specs, spec(n, objectSchema))
		}
		return newRig(t, textStep("hi")).withTools(specs...)
	}
	const tidy = "Delete the files that you no longer need."

	for _, name := range []string{"files.read", "files.write", "files.list", "files.rm", "attachment.list", "attachment.open", "attach", "exec"} {
		got := system(with(name), tool.Call{Scratch: "/data/scratch/main/0123abcd"})
		if !strings.Contains(got, "your scratch folder") || !strings.Contains(got, "/data/workspace/main is the workspace") {
			t.Errorf("%s: the system prompt does not say where files go:\n%s", name, got)
		}
		// The descriptions of the tools leave these rules to the prompt.
		for _, rule := range []string{"a relative path starts at your scratch folder", "an absolute path only in your scratch folder or in the workspace"} {
			if !strings.Contains(got, rule) {
				t.Errorf("%s: the system prompt does not say %q:\n%s", name, rule, got)
			}
		}
		if strings.Contains(got, "0123abcd") {
			t.Errorf("%s: the system prompt names the conversation's folder:\n%s", name, got)
		}
		// Only an agent that can delete is told to.
		if can := name == "files.rm" || name == "exec"; strings.Contains(got, tidy) != can {
			t.Errorf("%s: told to delete = %v, want %v:\n%s", name, !can, can, got)
		}
	}
	// An agent with the files tools of before files.rm, and nothing else.
	if got := system(with("files.read", "files.write", "files.list", "attach"), tool.Call{}); strings.Contains(got, tidy) {
		t.Errorf("an agent with no tool that deletes is told to delete:\n%s", got)
	}
	a := system(with("files.read", "files.rm"), tool.Call{Scratch: "/data/scratch/main/aaaa"})
	if b := system(with("files.read", "files.rm"), tool.Call{Scratch: "/data/scratch/main/bbbb"}); a != b {
		t.Errorf("two conversations get different system prompts:\n%s\n%s", a, b)
	}
	for name, g := range map[string]*rig{
		"a tool that takes no path": with("echo"),
		"no tools":                  newRig(t, textStep("hi")),
	} {
		if got := system(g, tool.Call{}); strings.Contains(got, "scratch") {
			t.Errorf("%s: the system prompt names the scratch folder:\n%s", name, got)
		}
	}
}

// imageRig runs one tool call whose result shows an image to the model.
func imageRig(t *testing.T) *rig {
	g := newRig(t, callStep(call("c1", "echo", `{}`)), textStep("a chart")).
		withTools(spec("echo", objectSchema))
	g.r.Model.Vision = true
	g.tools.fn = func(tool.Call) (tool.Result, error) {
		return tool.Result{Text: "chart.png is an image", Images: []tool.Image{
			{Name: "chart.png", MIME: "image/png", Data: []byte("PNG")},
		}}, nil
	}
	return g
}

// An image in a tool result is stored as a blob with the tool message, for
// the model: it never reaches the reply.
func TestToolResultImageIsStoredWithTheToolMessage(t *testing.T) {
	g := imageRig(t)
	var stored []string
	g.r.Blobs = func(_ context.Context, data []byte, mime string) (string, error) {
		stored = append(stored, mime+":"+string(data))
		return "blob1", nil
	}
	in := g.input()
	in.Images = func(context.Context, event.Attachment) ([]byte, error) { return []byte("PNG"), nil }
	res, err := g.r.Turn(context.Background(), in)
	if err != nil {
		t.Fatalf("Turn: %v", err)
	}
	if len(stored) != 1 || stored[0] != "image/png:PNG" {
		t.Fatalf("stored = %v", stored)
	}
	if !g.tools.calls[0].Vision {
		t.Error("the call did not say the model reads images")
	}
	tm := g.tr.msgs[1]
	if tm.Role != event.RoleTool || len(tm.Attachments) != 1 {
		t.Fatalf("tool message = %+v", tm)
	}
	a := tm.Attachments[0]
	if a.BlobID != "blob1" || a.Kind != event.KindImage || a.MIME != "image/png" || a.Name != "chart.png" || a.Size != 3 || a.ID == "" {
		t.Errorf("attachment = %+v", a)
	}
	if len(res.Reply.Attachments) != 0 {
		t.Errorf("the image was sent with the reply: %+v", res.Reply.Attachments)
	}
}

// An image that cannot be stored is dropped, and the result says so: the turn
// goes on.
func TestToolResultImageThatCannotBeStored(t *testing.T) {
	for name, blobs := range map[string]func(context.Context, []byte, string) (string, error){
		"no blob store": nil,
		"store fails":   func(context.Context, []byte, string) (string, error) { return "", errors.New("disk full") },
	} {
		t.Run(name, func(t *testing.T) {
			g := imageRig(t)
			g.r.Blobs = blobs
			res, err := g.turn(context.Background())
			if err != nil || res.Reply.Text != "a chart" {
				t.Fatalf("Turn: %q, %v", res.Reply.Text, err)
			}
			tm := g.tr.msgs[1]
			if len(tm.Attachments) != 0 || tm.Text != "chart.png is an image\n(image unavailable)" {
				t.Errorf("tool message = %q, attachments %+v", tm.Text, tm.Attachments)
			}
		})
	}
}

// A run that cannot show an image is not told otherwise: a model that reads
// none, or a caller that gave the builder no way to load one.
func TestToolCallVisionNeedsAModelAndALoader(t *testing.T) {
	loader := func(context.Context, event.Attachment) ([]byte, error) { return nil, nil }
	for name, tc := range map[string]struct {
		vision bool
		images func(context.Context, event.Attachment) ([]byte, error)
	}{
		"no vision":            {false, loader},
		"vision but no loader": {true, nil},
	} {
		t.Run(name, func(t *testing.T) {
			g := newRig(t, callStep(call("c1", "echo", `{}`)), textStep("done")).
				withTools(spec("echo", objectSchema))
			g.r.Model.Vision = tc.vision
			in := g.input()
			in.Images = tc.images
			if _, err := g.r.Turn(context.Background(), in); err != nil {
				t.Fatalf("Turn: %v", err)
			}
			if g.tools.calls[0].Vision {
				t.Error("Vision set for a run that cannot show an image")
			}
		})
	}
}
