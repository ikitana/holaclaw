package daemon

import (
	"path/filepath"
	"strings"
	"testing"
	"time"

	"holaclaw/internal/api/gen"
	"holaclaw/internal/event"
	"holaclaw/internal/provider"
	"holaclaw/internal/scratch"
	"holaclaw/internal/testmodel"
)

// A turn whose tool results outgrow the window compacts itself between two
// steps: the daemon summarises the start of the turn, and the model goes on
// from the summary and the newest result. No result is cut to make room, and
// no call is capped at the reply reserve.
func TestTurnCompactsItselfWhenThePromptDoesNotFit(t *testing.T) {
	read := func(id string, offset string) testmodel.Step {
		return testmodel.Step{ToolCalls: []provider.ToolCall{
			call(id, "files.read", `{"path":"big.txt","offset":`+offset+`}`),
		}}
	}
	e := start(t, opts{tools: `["files"]`},
		read("c1", "1"), read("c2", "2"), read("c3", "3"),
		testmodel.Step{Text: "Goal\n- say what big.txt holds"}, // the summarize call
		testmodel.Step{Text: "It holds the same word, many times."},
	)
	sess := e.session("compact")
	// About 2400 tokens a read, in an 8192 window: the third does not fit.
	line := strings.TrimSpace(strings.Repeat("word ", 16)) + "\n"
	write(t, filepath.Join(scratch.Dir(e.dataDir, "main", sess.Id), "big.txt"), strings.Repeat(line, 150))

	evs := e.watch(sess.Id)
	acc := e.send(sess.Id, "What does big.txt hold?")
	evs.await(event.RunFinished)

	msgs := e.history(sess.Id)
	if got := text(msgs[len(msgs)-1]); got != "It holds the same word, many times." {
		t.Fatalf("reply = %q", got)
	}

	tr, err := e.client.GetTrace(e.ctx, acc.TraceId)
	if err != nil {
		t.Fatalf("get trace: %v", err)
	}
	compacted := 0
	for _, ev := range tr.Events {
		if ev.Type != string(event.ContextCompacted) {
			continue
		}
		compacted++
		if a := *ev.Attrs; a["outcome"] != "committed" || a["trigger"] != "overflow" {
			t.Errorf("context.compacted = %v", a)
		}
	}
	if compacted != 1 {
		t.Fatalf("context.compacted events = %d, want 1", compacted)
	}

	reqs := e.model.Requests()
	if len(reqs) != 5 {
		t.Fatalf("model calls = %d, want 5", len(reqs))
	}
	for i, r := range reqs {
		if strings.Contains(string(r.Raw), `"max_tokens"`) {
			t.Errorf("model call %d sets max_tokens: the reply reserve is not a limit", i+1)
		}
		if strings.Contains(r.Text(), "full result truncated") {
			t.Errorf("model call %d was sent a cut result", i+1)
		}
	}
	last := reqs[4]
	if !strings.Contains(last.Text(), "[summary] Goal") ||
		!strings.Contains(last.Text(), "Request in progress: What does big.txt hold?") {
		t.Fatalf("the last prompt lacks the summary or the request:\n%.400s", last.Text())
	}
	if m := last.Last(); m.Role != "tool" || m.ToolCallID != "c3" {
		t.Fatalf("the last prompt ends with %s %q, want the result of c3", m.Role, m.ToolCallID)
	}
}

// growthScript is two turns that each read big.txt, which leaves the history
// over its mark after the second, then the summarize call and a third turn.
func growthScript(summarize testmodel.Step) []testmodel.Step {
	read := func(id string) testmodel.Step {
		return testmodel.Step{ToolCalls: []provider.ToolCall{call(id, "files.read", `{"path":"big.txt"}`)}}
	}
	return []testmodel.Step{
		read("c1"), {Text: "one"},
		read("c2"), {Text: "two"},
		summarize,
		{Text: "three"},
	}
}

// growth starts a daemon on growthScript and runs its first two turns.
func growth(t *testing.T, summarize testmodel.Step) (*env, gen.Session, *stream) {
	t.Helper()
	e := start(t, opts{tools: `["files"]`}, growthScript(summarize)...)
	sess := e.session("compact")
	line := strings.TrimSpace(strings.Repeat("word ", 16)) + "\n"
	write(t, filepath.Join(scratch.Dir(e.dataDir, "main", sess.Id), "big.txt"), strings.Repeat(line, 150))
	evs := e.watch(sess.Id)
	e.send(sess.Id, "What does big.txt hold?")
	evs.await(event.RunFinished)
	e.send(sess.Id, "Read it again.")
	evs.await(event.RunFinished)
	return e, sess, evs
}

// The compaction after a turn does not keep the session busy: the reply is
// out, and a client that reads busy once the run has finished sees the
// session idle. A message sent while it runs waits for it, and its turn
// starts from the summary.
func TestSessionIsNotBusyWhileItCompactsAfterATurn(t *testing.T) {
	e, sess, evs := growth(t, testmodel.Step{Text: "Goal\n- say what big.txt holds", Delay: time.Second})

	deadline := time.Now().Add(5 * time.Second)
	for e.model.Calls() < 5 { // the summarize call is on its way
		if time.Now().After(deadline) {
			t.Fatal("no summarize call: the turn did not ask for a compaction")
		}
		time.Sleep(time.Millisecond)
	}
	got, err := e.client.GetSession(e.ctx, sess.Id)
	if err != nil {
		t.Fatalf("get session: %v", err)
	}
	if got.Busy == nil || *got.Busy {
		t.Fatal("the session is busy while it compacts after a turn")
	}

	e.send(sess.Id, "And now?")
	if a := *evs.await(event.ContextCompacted).Attrs; a["outcome"] != "committed" || a["trigger"] != "growth" {
		t.Fatalf("context.compacted = %v", a)
	}
	evs.await(event.RunFinished)
	reqs := e.model.Requests()
	if len(reqs) != 6 {
		t.Fatalf("model calls = %d, want 6", len(reqs))
	}
	if last := reqs[5].Text(); !strings.Contains(last, "[summary] Goal") || !strings.Contains(last, "And now?") {
		t.Fatalf("the turn after the compaction lacks the summary or its message:\n%.400s", last)
	}
}

// A compaction that fails after a turn costs nothing but itself: the reply
// was delivered, and the session answers the next message.
func TestFailedCompactionAfterATurnLeavesTheSessionWorking(t *testing.T) {
	e, sess, evs := growth(t, testmodel.Step{Status: 400})

	if a := *evs.await(event.ContextCompacted).Attrs; a["outcome"] != "failed" || a["trigger"] != "growth" {
		t.Fatalf("context.compacted = %v", a)
	}
	msgs := e.history(sess.Id)
	if got := text(msgs[len(msgs)-1]); got != "two" {
		t.Fatalf("reply = %q, want the one of the turn before the compaction", got)
	}
	e.send(sess.Id, "And now?")
	evs.await(event.RunFinished)
	msgs = e.history(sess.Id)
	if got := text(msgs[len(msgs)-1]); got != "three" {
		t.Fatalf("reply = %q, want the next turn's", got)
	}
}
