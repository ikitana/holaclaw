package agent

import (
	"context"
	"testing"
	"testing/synctest"

	"holaclaw/internal/event"
	"holaclaw/internal/provider"
)

// rejectedStep is a call the server refuses: the prompt is over its window.
func rejectedStep() step { return step{err: providerError(provider.ErrContext)} }

// counted is a tool step whose response reports n prompt tokens. The fake
// builder estimates every prompt at 100.
func counted(id string, n int) step {
	s := callStep(call(id, "echo", `{}`))
	s.resp.Usage.PromptTokens = n
	return s
}

// A prompt the server refuses as too long is compacted and the step made
// again, where the turn used to fail.
func TestRejectedPromptCompactsAndRetries(t *testing.T) {
	g := newRig(t, rejectedStep(), textStep("done"))
	c := &compactTo{history: []event.Message{summaryMsg}}
	g.r.Compact = c.compact

	res, err := g.turn(context.Background())
	if err != nil {
		t.Fatalf("Turn: %v", err)
	}
	if c.calls != 1 || len(g.prov.reqs) != 2 {
		t.Fatalf("compactions = %d, model calls = %d", c.calls, len(g.prov.reqs))
	}
	if msgs := g.prov.reqs[1].Messages; len(msgs) != 1 || msgs[0].Text() != summaryMsg.Text {
		t.Fatalf("the step was not made again from the compacted history: %+v", msgs)
	}
	if res.Reply.Text != "done" || res.Steps != 1 {
		t.Fatalf("reply %q after %d steps", res.Reply.Text, res.Steps)
	}
	e, ok := g.ev.first(event.ModelError)
	if !ok || g.ev.attrs(t, e)["kind"] != string(provider.ErrContext) {
		t.Fatalf("the refusal is not in the trace: %+v", e)
	}
}

// The builder's own attempt on the same prompt, which changed nothing, does
// not use up the one the refusal gets.
func TestRejectedPromptCompactsAfterTheBuilderTried(t *testing.T) {
	g := newRig(t, rejectedStep(), textStep("done"))
	calls := 0
	g.r.Compact = func(context.Context, TurnInput) CompactResult {
		calls++
		if calls == 1 {
			return CompactResult{}
		}
		return CompactResult{Compacted: true, History: []event.Message{summaryMsg}}
	}
	g.b.overflow = func(h []event.Message) bool { return h[0].ID != "SUM" }

	res, err := g.turn(context.Background())
	if err != nil {
		t.Fatalf("Turn: %v", err)
	}
	if calls != 2 || res.Reply.Text != "done" {
		t.Fatalf("compactions = %d, reply %q", calls, res.Reply.Text)
	}
}

// A prompt refused again ends the turn with a reply that says why, and no
// error: the person is not told that something went wrong.
func TestPromptRejectedTwiceEndsTheTurn(t *testing.T) {
	g := newRig(t, rejectedStep(), rejectedStep())
	c := &compactTo{history: []event.Message{summaryMsg}}
	g.r.Compact = c.compact

	res, err := g.turn(context.Background())
	if err != nil {
		t.Fatalf("Turn: %v", err)
	}
	if c.calls != 1 || len(g.prov.reqs) != 2 {
		t.Fatalf("compactions = %d, model calls = %d", c.calls, len(g.prov.reqs))
	}
	if res.Reply.Text != tooLongReply || res.Stop != StopFinal {
		t.Fatalf("reply %q, stop %s", res.Reply.Text, res.Stop)
	}
	if n := len(g.tr.msgs); n != 1 || g.tr.msgs[0].Text != tooLongReply {
		t.Fatalf("stored %d messages, want the reply alone", n)
	}
}

// It is once for the turn, not once for each step.
func TestPromptRejectedOnALaterStep(t *testing.T) {
	g := newRig(t, rejectedStep(), callStep(call("c1", "echo", `{}`)), rejectedStep()).
		withTools(spec("echo", objectSchema))
	c := &compactTo{history: []event.Message{summaryMsg}}
	g.r.Compact = c.compact

	res, err := g.turn(context.Background())
	if err != nil {
		t.Fatalf("Turn: %v", err)
	}
	if c.calls != 1 || res.Reply.Text != tooLongReply {
		t.Fatalf("compactions = %d, reply %q", c.calls, res.Reply.Text)
	}
}

// With no compactor, or one that finds nothing to compact, the step is not
// made again: the same prompt would be refused.
func TestRejectedPromptWithNothingToCompact(t *testing.T) {
	g := newRig(t, rejectedStep())
	// Another model is no answer to a prompt that is too long.
	g.r.Fallback = &ModelRef{Model: provider.Model{Name: "backup"}, Provider: &fakeProvider{name: "fb"}}
	res, err := g.turn(context.Background())
	if err != nil {
		t.Fatalf("no compactor: Turn: %v", err)
	}
	if g.ev.count(event.ModelFallback) != 0 {
		t.Fatal("no compactor: the fallback model was asked")
	}
	if res.Reply.Text != tooLongReply || len(g.prov.reqs) != 1 {
		t.Fatalf("no compactor: reply %q after %d model calls", res.Reply.Text, len(g.prov.reqs))
	}

	g = newRig(t, rejectedStep())
	c := &compactTo{}
	g.r.Compact = c.compact
	if res, err = g.turn(context.Background()); err != nil {
		t.Fatalf("nothing compacted: Turn: %v", err)
	}
	if c.calls != 1 || res.Reply.Text != tooLongReply || len(g.prov.reqs) != 1 {
		t.Fatalf("nothing compacted: compactions = %d, reply %q, model calls = %d", c.calls, res.Reply.Text, len(g.prov.reqs))
	}
}

// A fallback model with a smaller window refuses the prompt sized for the main
// one. It is built again for the fallback, which is not the turn's one retry.
func TestPromptRejectedByTheFallbackIsBuiltAgain(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		g := newRig(t, failSteps(maxCallRetries+1, providerError(provider.ErrServer))...)
		fb := &fakeProvider{name: "fb", steps: []step{rejectedStep(), rejectedStep(), textStep("done")}}
		g.r.Fallback = &ModelRef{Model: provider.Model{Name: "backup", Provider: "fb"}, Provider: fb}
		c := &compactTo{history: []event.Message{summaryMsg}}
		g.r.Compact = c.compact

		res, err := g.turn(context.Background())
		if err != nil {
			t.Fatalf("Turn: %v", err)
		}
		// Built for main, again for the fallback, and once more after the
		// compaction its second refusal gets.
		if g.b.builds != 3 || g.b.last.Model.Name != "backup" || c.calls != 1 {
			t.Fatalf("builds = %d, last for %q, compactions = %d", g.b.builds, g.b.last.Model.Name, c.calls)
		}
		if len(fb.reqs) != 3 || res.Reply.Text != "done" {
			t.Fatalf("fallback calls = %d, reply %q", len(fb.reqs), res.Reply.Text)
		}
	})
}

// A turn whose compaction failed does not ask for the one after it: a session
// is allowed few failures, and one turn would use them up.
func TestFailedCompactionAsksForNoneAfterTheTurn(t *testing.T) {
	g := newRig(t, rejectedStep())
	g.b.compact = true
	c := &compactTo{reason: "failed"}
	g.r.Compact = c.compact

	res, err := g.turn(context.Background())
	if err != nil {
		t.Fatalf("Turn: %v", err)
	}
	if c.calls != 1 || res.Reply.Text != tooLongReply || res.NeedsCompaction {
		t.Fatalf("compactions = %d, reply %q, needs compaction = %v", c.calls, res.Reply.Text, res.NeedsCompaction)
	}

	// Nothing to cut yet is not a failure.
	g = newRig(t, rejectedStep())
	g.b.compact = true
	g.r.Compact = (&compactTo{reason: reasonNoCut}).compact
	if res, err = g.turn(context.Background()); err != nil || !res.NeedsCompaction {
		t.Fatalf("nothing to cut: needs compaction = %v, err %v", res.NeedsCompaction, err)
	}
}

// Any other refusal still fails the turn.
func TestOtherProviderErrorsStillFail(t *testing.T) {
	g := newRig(t, step{err: providerError(provider.ErrBadRequest)})
	c := &compactTo{history: []event.Message{summaryMsg}}
	g.r.Compact = c.compact
	if _, err := g.turn(context.Background()); provider.KindOf(err) != provider.ErrBadRequest {
		t.Fatalf("Turn: %v, want the provider's error", err)
	}
	if c.calls != 0 {
		t.Fatalf("compactions = %d", c.calls)
	}
}

// A response that reports more prompt tokens than the estimate lowers the
// budget of the next prompts of the turn, and the room of their replies. One
// that reports fewer, or nothing, changes nothing.
func TestReportedPromptTokensCorrectTheEstimate(t *testing.T) {
	for _, tc := range []struct {
		name     string
		reported []int // by the first steps of the turn
		drift    float64
		room     int // max_tokens of the last call
	}{
		{"more than estimated", []int{150}, 1.5, 8192 - 150},
		{"then fewer: the correction stays", []int{150, 50}, 1.5, 8192 - 150},
		{"then more still", []int{150, 300}, 3, 8192 - 300},
		{"fewer than estimated", []int{50}, 0, 8192 - 100},
		{"as estimated", []int{100}, 0, 8192 - 100},
		{"no usage reported", []int{0}, 0, 8192 - 100},
	} {
		var steps []step
		for i, n := range tc.reported {
			steps = append(steps, counted(string(rune('a'+i)), n))
		}
		g := newRig(t, append(steps, textStep("done"))...).withTools(spec("echo", objectSchema))
		g.r.Model.MaxOutput = 100000
		if _, err := g.turn(context.Background()); err != nil {
			t.Fatalf("%s: Turn: %v", tc.name, err)
		}
		if g.b.last.Drift != tc.drift {
			t.Errorf("%s: the last prompt was built with drift %v, want %v", tc.name, g.b.last.Drift, tc.drift)
		}
		if n := lastReq(g).MaxTokens; n != tc.room {
			t.Errorf("%s: max_tokens = %d, want %d", tc.name, n, tc.room)
		}
		if n := g.prov.reqs[0].MaxTokens; n != 8192-100 {
			t.Errorf("%s: max_tokens of the first call = %d: nothing was reported yet", tc.name, n)
		}
	}
}

// model.response carries the estimate next to what the server counted.
func TestModelResponseCarriesTheEstimate(t *testing.T) {
	s := textStep("done")
	s.resp.Usage.PromptTokens = 130
	g := newRig(t, s)
	if _, err := g.turn(context.Background()); err != nil {
		t.Fatalf("Turn: %v", err)
	}
	e, ok := g.ev.first(event.ModelResponse)
	if !ok {
		t.Fatal("no model.response")
	}
	attrs := g.ev.attrs(t, e)
	if attrs["estimated_prompt_tokens"] != float64(100) || attrs[event.AttrPromptTokens] != float64(130) {
		t.Fatalf("estimated %v, reported %v", attrs["estimated_prompt_tokens"], attrs[event.AttrPromptTokens])
	}
}

// The builder gives the history less when the estimate was shown to be low,
// and never more.
func TestDriftLowersTheHistoryBudget(t *testing.T) {
	budget := available(t, budgetInput(4000))
	in := budgetInput(4000, userMsg("u1", words(budget/4)), asstMsg("a1", "ok"), userMsg("u2", words(budget/2)))
	base := build(t, in)
	if base.Overflow || len(base.MessageIDs) != 3 {
		t.Fatalf("the history does not fit to begin with: %v", promptIDs(base))
	}
	for _, drift := range []float64{0, 0.5, 1} {
		in.Drift = drift
		if p := build(t, in); p.Overflow || len(p.MessageIDs) != 3 {
			t.Errorf("drift %v changed the prompt: %v", drift, promptIDs(p))
		}
	}
	// The server counts twice the estimate: only half of what was estimated
	// to fit does, so the older turn is left out.
	in.Drift = 2
	p := build(t, in)
	if !p.Overflow || !p.NeedsCompaction || len(p.MessageIDs) != 1 {
		t.Fatalf("drift 2: overflow %v, kept %v", p.Overflow, promptIDs(p))
	}
	b := p.Breakdown
	if counted := 2 * b.Total; counted > b.Window-b.ReplyReserve {
		t.Errorf("the prompt as the server counts it is %d, over the %d it has", counted, b.Window-b.ReplyReserve)
	}
	if got, want := b.room(2), b.Window-2*b.Total; got != want {
		t.Errorf("room = %d, want %d", got, want)
	}
}
