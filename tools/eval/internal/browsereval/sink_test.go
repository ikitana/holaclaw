package browsereval

import (
	"context"
	"strings"
	"testing"

	"holaclaw/internal/event"
)

// The sink keeps the blockers for the verdict and the largest move-call
// prompt for the report, and ignores what it cannot read.
func TestSinkPeakMovePrompt(t *testing.T) {
	s := &sink{}
	ctx := context.Background()
	emit := func(typ event.Type, attrs any) {
		s.Emit(ctx, event.New(typ, "", "", "", attrs))
	}
	emit(event.BrowserMove, map[string]any{"n": 1, "prompt_tokens": 2100})
	emit(event.BrowserMove, map[string]any{"n": 2, "prompt_tokens": 3400})
	emit(event.BrowserMove, map[string]any{"n": 3, "prompt_tokens": 2900})
	emit(event.BrowserMove, map[string]any{"n": 4}) // a call with no usage
	emit(event.BrowserTaskFinished, map[string]any{"prompt_tokens": 99999})
	emit(event.BrowserBlocked, map[string]any{"why": "login"})

	if got := s.peakMovePrompt(); got != 3400 {
		t.Fatalf("peak = %d, want 3400: only browser.move counts", got)
	}
	if got := strings.Join(s.whys(), ","); got != "login" {
		t.Fatalf("whys = %q, want login", got)
	}
}

// The peak is a maximum over runs, the cached tokens a median, and both reach
// the printed tables.
func TestReportPeakAndCached(t *testing.T) {
	results := []RunResult{
		{Model: "m", Task: "a", Run: 1, Status: StatusPass, Metrics: Metrics{PeakMovePrompt: 3000, CachedTokens: 100}},
		{Model: "m", Task: "a", Run: 2, Status: StatusFail, Metrics: Metrics{PeakMovePrompt: 9000, CachedTokens: 300}},
		{Model: "m", Task: "a", Run: 3, Status: StatusPass, Metrics: Metrics{PeakMovePrompt: 4000, CachedTokens: 200}},
		{Model: "m", Task: "a", Run: 4, Status: StatusError, Metrics: Metrics{PeakMovePrompt: 50000}},
	}
	targets := []Target{{Label: "m"}}
	tasks := []Task{{Real: &RealTask{Name: "a", Expect: "done"}}}
	models, per := summarise(targets, results), taskSummaries(tasks, results)
	if models[0].PeakMovePrompt != 9000 || per[0].PeakMovePrompt != 9000 {
		t.Fatalf("peak = %d / %d, want 9000: the max of the scored runs",
			models[0].PeakMovePrompt, per[0].PeakMovePrompt)
	}
	if models[0].CachedTokens != 200 || per[0].CachedTokens != 200 {
		t.Fatalf("cached = %d / %d, want the median 200", models[0].CachedTokens, per[0].CachedTokens)
	}
	var b strings.Builder
	WriteTable(&b, Report{Results: results, Models: models, Tasks: per})
	for _, col := range []string{"peak", "cached"} {
		if !strings.Contains(b.String(), col) {
			t.Fatalf("the table has no %s column:\n%s", col, b.String())
		}
	}
	if !strings.Contains(b.String(), "9000") {
		t.Fatalf("the table does not print the peak:\n%s", b.String())
	}
}

// A progress line says where the evaluation is and, for a run that did not
// pass, why — the first line of an error only.
func TestProgressLine(t *testing.T) {
	pass := progressLine(RunResult{Model: "m", Task: "selects", Run: 2, Status: StatusPass,
		Metrics: Metrics{MoveCalls: 4, PeakMovePrompt: 2300}}, 3, 42)
	if want := "[3/42] m / selects run 2: pass · - · 4 moves · peak 2300 tok · $0.0000"; pass != want {
		t.Fatalf("pass line = %q, want %q", pass, want)
	}
	fail := progressLine(RunResult{Model: "m", Task: "compare", Run: 1, Status: StatusFail,
		Verdict: Judgement{Reasons: []string{"outcome failed", "no answer"}}}, 1, 1)
	if !strings.HasSuffix(fail, " — outcome failed; no answer") {
		t.Fatalf("fail line = %q: the reasons are missing", fail)
	}
	errLine := progressLine(RunResult{Status: StatusError, Error: "provider: 500\nstack"}, 1, 1)
	if !strings.HasSuffix(errLine, " — provider: 500") {
		t.Fatalf("error line = %q: want the first line of the error only", errLine)
	}
}
