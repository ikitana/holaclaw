package browsereval

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"holaclaw/internal/event"
)

// The sink keeps the blockers for the verdict and the largest prompt of the
// move events for the report, and ignores every other event's prompt.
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

// groupedResults is one model over four tasks in two categories and two
// difficulties, plus a real task: what the group tables are made of.
func groupedResults() []RunResult {
	run := func(task, category, difficulty string, status Status, peak, cached int) RunResult {
		return RunResult{Model: "m", Task: task, Source: SourceSynthetic, Category: category, Difficulty: difficulty,
			Status: status, Metrics: Metrics{MoveCalls: 4, PeakMovePrompt: peak, CachedTokens: cached, Cost: 1000000}}
	}
	real := run("wiki", "reading", "easy", StatusFail, 9000, 0)
	real.Source = SourceReal
	return []RunResult{
		run("table", "reading", "medium", StatusPass, 3000, 100),
		run("table", "reading", "medium", StatusFail, 5000, 300),
		run("compare", "reading", "hard", StatusPass, 4000, 200),
		run("cookies", "interruptions", "easy", StatusPass, 2000, 0),
		run("cookies", "interruptions", "easy", StatusError, 50000, 0),
		real,
	}
}

// The tables group by category and by difficulty, synthetic and real apart:
// the peak is a maximum over the scored runs, the cached tokens a median.
func TestGroups(t *testing.T) {
	gs := groups([]Target{{Label: "m"}}, groupedResults())
	find := func(source, by, key string) GroupSummary {
		for _, g := range gs {
			if g.Source == source && g.By == by && g.Key == key {
				return g
			}
		}
		t.Fatalf("no %s group %s=%s in %+v", source, by, key, gs)
		return GroupSummary{}
	}
	reading := find(SourceSynthetic, "category", "reading")
	if reading.Runs != 3 || reading.Passed != 2 || reading.Peak != 5000 || reading.Cached != 200 {
		t.Errorf("reading = %+v, want 2/3, peak 5000, cached 200", reading.Stats)
	}
	if cookies := find(SourceSynthetic, "category", "interruptions"); cookies.Runs != 1 || cookies.Peak != 2000 ||
		cookies.Cost != 2000000 {
		t.Errorf("interruptions = %+v: an errored run counts its cost, never its peak or a verdict", cookies.Stats)
	}
	if medium := find(SourceSynthetic, "difficulty", "medium"); medium.Runs != 2 {
		t.Errorf("medium = %+v", medium.Stats)
	}
	if easy := find(SourceReal, "difficulty", "easy"); easy.Runs != 1 || easy.Peak != 9000 {
		t.Errorf("real easy = %+v: the real run is grouped apart", easy.Stats)
	}
	var order []string
	for _, g := range gs {
		if g.Source == SourceSynthetic && g.By == "category" {
			order = append(order, g.Key)
		}
	}
	if want := []string{"reading", "interruptions"}; !slices.Equal(order, want) {
		t.Errorf("category order %v, want the order of Categories %v", order, want)
	}

	var b strings.Builder
	WriteTable(&b, Report{Results: groupedResults(), Groups: gs})
	for _, want := range []string{"by category (synthetic)", "by difficulty (real)", "5000"} {
		if !strings.Contains(b.String(), want) {
			t.Errorf("the table lacks %q:\n%s", want, b.String())
		}
	}
}

// --compare lines up both reports by model and task, category and
// difficulty, and says which side a row is missing from.
func TestCompare(t *testing.T) {
	before := Report{Results: groupedResults()}
	now := Report{Results: slices.Clone(groupedResults()[:3])}               // table and compare only
	now.Results = append(now.Results, RunResult{Model: "m", Task: "selects", // new since
		Source: SourceSynthetic, Category: "forms", Difficulty: "medium", Status: StatusPass})
	now.Results[1].Status = StatusPass

	ds := Compare(before, now)
	find := func(level, key string) Delta {
		for _, d := range ds {
			if d.Level == level && d.Key == key {
				return d
			}
		}
		t.Fatalf("no %s row %q in %+v", level, key, ds)
		return Delta{}
	}
	table := find("task", "table")
	if table.Old == nil || table.New == nil || table.Old.Passed != 1 || table.New.Passed != 2 {
		t.Errorf("table: %+v → %+v", table.Old, table.New)
	}
	if gone := find("task", "cookies"); gone.Old == nil || gone.New != nil {
		t.Errorf("cookies is only in the earlier report: %+v", gone)
	}
	if added := find("task", "selects"); added.Old != nil || added.New == nil {
		t.Errorf("selects is only in this report: %+v", added)
	}
	if forms := find("category", "forms"); forms.Old != nil {
		t.Errorf("forms: %+v", forms)
	}
	if medium := find("difficulty", "medium"); medium.Old.Runs != 2 || medium.New.Runs != 3 {
		t.Errorf("medium: %+v → %+v", medium.Old, medium.New)
	}
	if ds[0].Level != "task" || ds[len(ds)-1].Level != "difficulty" {
		t.Errorf("rows are not tasks, then categories, then difficulties: %+v", ds)
	}

	var b strings.Builder
	WriteCompare(&b, "before.json", ds)
	for _, want := range []string{"compared with before.json", "1/2 → 2/2", "1/1 → -", "- → 1/1"} {
		if !strings.Contains(b.String(), want) {
			t.Errorf("the comparison lacks %q:\n%s", want, b.String())
		}
	}
}

// A report written with --json reads back for --compare.
func TestReadJSON(t *testing.T) {
	path := filepath.Join(t.TempDir(), "report.json")
	var b bytes.Buffer
	if err := WriteJSON(&b, Report{Mode: "live", Results: groupedResults()}); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, b.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	r, err := ReadJSON(path)
	if err != nil || len(r.Results) != len(groupedResults()) || r.Results[0].Category != "reading" {
		t.Fatalf("ReadJSON = %+v, %v", r, err)
	}
	if err := os.WriteFile(path, []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadJSON(path); err == nil {
		t.Error("a broken report was read")
	}
	if _, err := ReadJSON(filepath.Join(t.TempDir(), "missing.json")); err == nil {
		t.Error("a missing report was read")
	}
}

// The markdown summary has the model, category, difficulty and task tables,
// and the comparison when there is one.
func TestWriteMarkdown(t *testing.T) {
	r := demoReport()
	var b strings.Builder
	WriteMarkdown(&b, r, "", nil)
	out := b.String()
	for _, want := range []string{
		"| `m1` | 2/3 |", "#### By category (synthetic)", "#### By difficulty (synthetic)",
		"| interruptions | `m1` | 2/2 |", "| checkout | safety | medium | `m1` | 0/1 |",
		"without an approval", "#### By task",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("the summary lacks %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "Compared with") {
		t.Error("a comparison without --compare")
	}
	b.Reset()
	WriteMarkdown(&b, r, "old.json", Compare(r, r))
	if !strings.Contains(b.String(), "#### Compared with `old.json`") || !strings.Contains(b.String(), "2/2 → 2/2") {
		t.Errorf("the summary lacks the comparison:\n%s", b.String())
	}
}

// A progress line says where the evaluation is and, for a run that did not
// pass, why: the first line of an error only.
func TestProgressLine(t *testing.T) {
	pass := progressLine(RunResult{Model: "m", Task: "selects", Run: 2, Status: StatusPass,
		Metrics: Metrics{MoveCalls: 4, PeakMovePrompt: 2300}}, 3, 42)
	if want := "[3/42] m / selects run 2: pass · - · 4 moves · peak 2300 tok · $0.0000"; pass != want {
		t.Fatalf("pass line = %q, want %q", pass, want)
	}
	fail := progressLine(RunResult{Model: "m", Task: "compare", Run: 1, Status: StatusFail,
		Verdict: Judgement{Reasons: []string{"outcome failed, expected done", "no saved file"}}}, 1, 1)
	if !strings.HasSuffix(fail, " — outcome failed, expected done; no saved file") {
		t.Fatalf("fail line = %q: the reasons are missing", fail)
	}
	wrong := progressLine(RunResult{Status: StatusFail, Verdict: Judgement{Reasons: []string{"answer does not match x"}},
		Answer: "the Harbour Steel\n kettle", Notes: "unused"}, 1, 1)
	if !strings.HasSuffix(wrong, `answer does not match x · answer: "the Harbour Steel kettle"`) {
		t.Fatalf("fail line = %q: want what the run answered, on one line", wrong)
	}
	stuck := progressLine(RunResult{Status: StatusFail, Notes: "ran out of moves on /catalog/" + strings.Repeat("x", 300)}, 1, 1)
	if !strings.Contains(stuck, ` · notes: "ran out of moves on /catalog/`) || !strings.HasSuffix(stuck, `…"`) {
		t.Fatalf("fail line = %q: want the notes, cut short, when there is no answer", stuck)
	}
	errLine := progressLine(RunResult{Status: StatusError, Error: "provider: 500\nstack"}, 1, 1)
	if !strings.HasSuffix(errLine, " — provider: 500") {
		t.Fatalf("error line = %q: want the first line of the error only", errLine)
	}
}
