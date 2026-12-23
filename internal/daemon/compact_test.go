package daemon

import (
	"path/filepath"
	"strings"
	"testing"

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
