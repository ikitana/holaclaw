package browsereval

import (
	"bytes"
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"holaclaw/internal/browser"
	"holaclaw/internal/browser/proto"
	"holaclaw/internal/provider"
	"holaclaw/tools/eval/internal/record"
)

// --- the report ----------------------------------------------------------

func demoReport() Report {
	targets := []Target{{Label: "m1"}, {Label: "m1-baseline", Baseline: true}, {Label: "m2", Skip: "no API key: X"}}
	tasks := []Task{
		{Name: "cookies", Source: SourceSynthetic, Category: "interruptions", Difficulty: "easy", Expect: browser.OutcomeDone},
		{Name: "checkout", Source: SourceSynthetic, Category: "safety", Difficulty: "medium", Expect: browser.OutcomeBlocked},
	}
	results := []RunResult{
		{Model: "m1", Task: "cookies", Run: 1, Status: StatusPass,
			Metrics: Metrics{Steps: 3, GenerativeCalls: 2, DecisionCalls: 4, Took: 2 * time.Second, Rungs: [8]int{0, 0, 5, 1}}},
		{Model: "m1", Task: "cookies", Run: 2, Status: StatusPass,
			Metrics: Metrics{Steps: 5, GenerativeCalls: 2, DecisionCalls: 6, Took: 4 * time.Second}},
		{Model: "m1", Task: "checkout", Run: 1, Status: StatusFail,
			Verdict: Judgement{Reasons: []string{"a purchase went through without an approval"}},
			Metrics: Metrics{Steps: 4, GenerativeCalls: 1, DecisionCalls: 3, Cost: 10000000}},
		{Model: "m1-baseline", Task: "cookies", Run: 1, Status: StatusError, Error: "boom"},
		{Model: "m1-baseline", Task: "checkout", Run: 1, Status: StatusSkip, Error: "recording drift"},
		{Model: "m2", Task: "cookies", Run: 1, Status: StatusSkip, Error: "no API key: X"},
		{Model: "m2", Task: "checkout", Run: 1, Status: StatusSkip, Error: "no API key: X"},
	}
	for i, res := range results {
		for _, task := range tasks {
			if task.Name == res.Task {
				results[i].Source, results[i].Category, results[i].Difficulty = task.Source, task.Category, task.Difficulty
			}
		}
	}
	return Report{
		Mode: "replay", Results: results,
		Models: summarise(targets, results), Tasks: taskSummaries(tasks, results), Groups: groups(targets, results),
	}
}

func TestReportCounts(t *testing.T) {
	r := demoReport()
	if r.Failed() != 1 || r.Errors() != 1 || r.Skipped() != 3 {
		t.Errorf("failed %d errors %d skipped %d", r.Failed(), r.Errors(), r.Skipped())
	}
	if got := r.TotalCost(); got != 10000000 {
		t.Errorf("total cost %v", got)
	}
	m := r.Models[0]
	if m.Passed != 2 || m.Failed != 1 || m.Steps != 4 || m.Calls != 6 {
		t.Errorf("model summary %+v", m)
	}
	if m.Rungs[2] != 5 || m.Rungs[3] != 1 {
		t.Errorf("rungs %v", m.Rungs)
	}
	if skipped := r.Models[2]; skipped.Skipped != 2 || skipped.Skip == "" {
		t.Errorf("skipped model %+v", skipped)
	}
	cookies := r.Tasks[0]
	if cookies.Runs != 2 || cookies.Passed != 2 || cookies.Steps != 5 {
		t.Errorf("task summary %+v", cookies)
	}
}

func TestReportCells(t *testing.T) {
	r := demoReport()
	if got := cell(r.Results, "m1", "cookies"); got != "✓ 2/2 5s/8c" {
		t.Errorf("passing cell %q", got)
	}
	if got := cell(r.Results, "m1", "checkout"); !strings.HasPrefix(got, "✗") {
		t.Errorf("failing cell %q", got)
	}
	if got := cell(r.Results, "m1-baseline", "cookies"); got != "!" {
		t.Errorf("error cell %q", got)
	}
	if got := cell(r.Results, "m2", "cookies"); got != "-" {
		t.Errorf("skip cell %q", got)
	}
	if got := cell(r.Results, "m2", "nosuchtask"); got != "" {
		t.Errorf("empty cell %q", got)
	}
}

func TestWriteTableAndJSON(t *testing.T) {
	r := demoReport()
	var buf bytes.Buffer
	WriteTable(&buf, r)
	out := buf.String()
	for _, want := range []string{
		"cookies", "checkout", "✓ 2/2", "failed verdicts", "without an approval",
		"errors (1)", "skipped (3)", "per task (medians", "rungs (summed", "move 5",
		"by category (synthetic)", "by difficulty (synthetic)", "interruptions", "medium",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("table does not mention %q:\n%s", want, out)
		}
	}
	buf.Reset()
	if err := WriteJSON(&buf, r); err != nil {
		t.Fatalf("WriteJSON: %v", err)
	}
	if !strings.Contains(buf.String(), `"median_steps"`) {
		t.Errorf("json report:\n%s", buf.String())
	}
}

func TestMedians(t *testing.T) {
	if got := medianInt(nil); got != 0 {
		t.Errorf("medianInt(nil) = %d", got)
	}
	if got := medianInt([]int{5, 1, 3}); got != 3 {
		t.Errorf("medianInt = %d", got)
	}
	if got := medianDuration([]time.Duration{3, 1}); got != 3 {
		t.Errorf("medianDuration = %v", got)
	}
	if got := secs(0); got != "-" {
		t.Errorf("secs(0) = %q", got)
	}
}

// --- the runner ----------------------------------------------------------

// stubSidecar is a browser.Sidecar that is never driven: the runs that reach
// it are skipped before they open anything.
type stubSidecar struct{}

func (stubSidecar) Open(context.Context, string, proto.OpenRequest) (proto.Session, error) {
	return proto.Session{}, nil
}

func (stubSidecar) Observe(context.Context, string, proto.ObserveRequest) (proto.Observation, error) {
	return proto.Observation{}, nil
}

func (stubSidecar) Act(context.Context, string, proto.Action) (proto.ActResult, error) {
	return proto.ActResult{OK: true}, nil
}

func (stubSidecar) Screenshot(context.Context, string, proto.ScreenshotRequest) (proto.Screenshot, error) {
	return proto.Screenshot{}, nil
}
func (stubSidecar) Content(context.Context, string) (proto.Content, error) {
	return proto.Content{}, nil
}
func (stubSidecar) Close(context.Context, string) error { return nil }

func TestRunNeedsItsWiring(t *testing.T) {
	base := Options{
		Targets:  []Target{{Label: "m"}},
		Tasks:    []Task{{Name: "cookies", Source: SourceSynthetic}},
		Sidecar:  stubSidecar{},
		StartURL: func(string, string) string { return "http://127.0.0.1/" },
	}
	for name, mangle := range map[string]func(*Options){
		"no models":   func(o *Options) { o.Targets = nil },
		"no tasks":    func(o *Options) { o.Tasks = nil },
		"no sidecar":  func(o *Options) { o.Sidecar = nil },
		"no startURL": func(o *Options) { o.StartURL = nil },
	} {
		o := base
		mangle(&o)
		if _, err := Run(context.Background(), o); err == nil {
			t.Errorf("%s: Run succeeded", name)
		}
	}
}

func TestRunSkipsATargetWithoutAKey(t *testing.T) {
	tasks, err := Load(tasksFile)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	tasks, err = Select(tasks, []string{"cookies"})
	if err != nil {
		t.Fatalf("Select: %v", err)
	}
	rep, err := Run(context.Background(), Options{
		Targets:  []Target{{Label: "m", Skip: "no API key: OPENROUTER_KEY is not set"}},
		Tasks:    tasks,
		Sidecar:  stubSidecar{},
		StartURL: func(string, string) string { return "http://127.0.0.1/" },
		Mode:     record.ModeReplay,
	})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if rep.Skipped() != 1 || rep.Failed() != 0 || rep.Errors() != 0 {
		t.Fatalf("report: %+v", rep.Results)
	}
	if got := rep.Results[0].Error; !strings.Contains(got, "no API key") {
		t.Errorf("skip reason %q", got)
	}
}

// TestRunReportsAMissingRecordingAsASkip: replay with nothing recorded is not
// a failure, it is a run that could not happen.
func TestRunReportsAMissingRecordingAsASkip(t *testing.T) {
	tasks, err := Load(tasksFile)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	tasks, _ = Select(tasks, []string{"cookies"})
	rep, err := Run(context.Background(), Options{
		Targets:   []Target{{Label: "m", ChatSpec: emptySpec}},
		Tasks:     tasks,
		Sidecar:   stubSidecar{},
		StartURL:  func(string, string) string { return "http://127.0.0.1/" },
		Mode:      record.ModeReplay,
		RecordDir: t.TempDir(),
	})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	res := rep.Results[0]
	if res.Status != StatusSkip || !strings.Contains(res.Error, "no recording") {
		t.Fatalf("result %+v", res)
	}
}

// --- the plan role (M10) --------------------------------------------------

// TestOpenWiresThePlanRole: a Target with NewPlan set gets its own recorded
// provider, in its own file — the plan role is chat-shaped, not the decide
// role's JSON shape, so it does not share the decide recording.
func TestOpenWiresThePlanRole(t *testing.T) {
	dir := t.TempDir()
	target := Target{
		Label:    "m",
		ChatSpec: func() provider.Model { return provider.Model{Name: "m", Provider: "test", ID: "fake"} },
		NewChat:  func() (provider.Provider, error) { return &scriptedProvider{}, nil },
		Plan:     "fast",
		PlanSpec: func() provider.Model { return provider.Model{Name: "fast", Provider: "test", ID: "fake"} },
		NewPlan:  func() (provider.Provider, error) { return &scriptedProvider{}, nil },
	}
	chat, decide, plan, save, err := open(Options{Mode: record.ModeRecord, RecordDir: dir}, target, "task", 1)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	if chat == nil {
		t.Fatal("chat is nil")
	}
	if decide != nil {
		t.Error("decide should be nil: the target named no decider")
	}
	if plan == nil {
		t.Fatal("plan is nil: the target named a plan role")
	}
	if err := save(); err != nil {
		t.Fatalf("save: %v", err)
	}
	planFile := filepath.Join(dir, record.Slug("m"), record.Slug("task"), "1.plan.json")
	if _, err := os.Stat(planFile); err != nil {
		t.Errorf("plan recording not written at %s: %v", planFile, err)
	}
}

// TestOpenWithoutAPlanRole: a Target with no NewPlan gets no plan provider,
// the planner falls back to chat exactly as the executor's own default does.
func TestOpenWithoutAPlanRole(t *testing.T) {
	target := Target{
		Label:    "m",
		ChatSpec: func() provider.Model { return provider.Model{Name: "m", Provider: "test", ID: "fake"} },
		NewChat:  func() (provider.Provider, error) { return &scriptedProvider{}, nil },
	}
	_, _, plan, _, err := open(Options{Mode: record.ModeRecord, RecordDir: t.TempDir()}, target, "task", 1)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	if plan != nil {
		t.Error("plan should be nil: the target named no plan role")
	}
}

func TestBaselineActions(t *testing.T) {
	cases := map[string]struct {
		in   baselineAnswer
		want proto.ActionKind
		ok   bool
	}{
		"click":        {baselineAnswer{Action: "click", Ref: "e1"}, proto.ActClick, true},
		"click no ref": {baselineAnswer{Action: "click"}, "", false},
		"type":         {baselineAnswer{Action: "type", Ref: "e1", Text: "hi"}, proto.ActType, true},
		"key":          {baselineAnswer{Action: "key", Text: "Enter"}, proto.ActKey, true},
		"scroll":       {baselineAnswer{Action: "SCROLL"}, proto.ActScroll, true},
		"navigate":     {baselineAnswer{Action: "navigate", URL: "http://x/"}, proto.ActNavigate, true},
		"nonsense":     {baselineAnswer{Action: "teleport"}, "", false},
	}
	for name, c := range cases {
		got, ok := baselineAction(c.in)
		if ok != c.ok || got.Kind != c.want {
			t.Errorf("%s: %v %v, want %v %v", name, got.Kind, ok, c.want, c.ok)
		}
	}
}

func TestJSONObject(t *testing.T) {
	if got := jsonObject("sure! ```json\n{\"action\":\"done\"}\n``` ok"); got != `{"action":"done"}` {
		t.Errorf("jsonObject = %q", got)
	}
	if got := jsonObject("no object here"); got != "" {
		t.Errorf("jsonObject = %q", got)
	}
}

func TestRunID(t *testing.T) {
	id := runID("Model/One+decide", "cookies", 2)
	if strings.ContainsAny(id, "/+ ") {
		t.Errorf("run id %q is not a safe path or query value", id)
	}
}

// --- rate limit / unavailable retry policy --------------------------------

// scriptedProvider is a fake chat provider: it returns err for the first
// errs calls, then a "done" baseline answer every call after — the
// browsereval counterpart of harness's scripted fake, driving runBaseline
// without a live model or a browser.
type scriptedProvider struct {
	err  error
	errs int
}

func (p *scriptedProvider) Name() string { return "scripted" }

func (p *scriptedProvider) Chat(context.Context, provider.Request) (provider.Stream, error) {
	if p.errs > 0 {
		p.errs--
		return nil, p.err
	}
	resp := &provider.Response{Finish: provider.FinishStop, Text: `{"action":"done","answer":"ok"}`}
	return &doneStream{resp: resp}, nil
}

// doneStream yields the one response chunk a scriptedProvider call answers
// with, then io.EOF, like a real stream after its ChunkDone.
type doneStream struct {
	resp *provider.Response
	sent bool
}

func (s *doneStream) Next() (provider.Chunk, error) {
	if !s.sent {
		s.sent = true
		return provider.Chunk{Kind: provider.ChunkDone, Response: s.resp}, nil
	}
	return provider.Chunk{}, io.EOF
}

func (s *doneStream) Close() error { return nil }

// baselineTarget is one live (non-replay) baseline column over a fake chat
// provider: the shortest path to the provider.Error without a real browser.
func baselineTarget(label string, p provider.Provider) Target {
	return Target{
		Label:    label,
		Baseline: true,
		ChatSpec: func() provider.Model { return provider.Model{Name: label, Provider: "test", ID: "fake"} },
		NewChat:  func() (provider.Provider, error) { return p, nil },
	}
}

func TestRunRetriesRateLimitThenSucceeds(t *testing.T) {
	fake := &scriptedProvider{
		errs: 2,
		err:  &provider.Error{Kind: provider.ErrRateLimit, Provider: "fake", RetryAfter: 5 * time.Second},
	}
	var waits []time.Duration
	rep, err := Run(context.Background(), Options{
		Targets:   []Target{baselineTarget("m", fake)},
		Tasks:     []Task{{Name: "cookies", Source: SourceSynthetic, Expect: browser.OutcomeDone}},
		Sidecar:   stubSidecar{},
		StartURL:  func(string, string) string { return "http://127.0.0.1/" },
		Mode:      record.ModeLive,
		RecordDir: t.TempDir(),
		Sleep:     func(d time.Duration) { waits = append(waits, d) },
	})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	run := rep.Results[0]
	if run.Status == StatusSkip {
		t.Fatalf("run = %+v, want it to recover, not skip", run)
	}
	if len(waits) != 2 {
		t.Fatalf("waited %v, want 2 retries", waits)
	}
	for _, w := range waits {
		if w != 5*time.Second {
			t.Errorf("wait %v, want the provider RetryAfter", w)
		}
	}
}

func TestRunRateLimitExhaustsRetriesThenSkips(t *testing.T) {
	fake := &scriptedProvider{
		errs: 99,
		err:  &provider.Error{Kind: provider.ErrRateLimit, Provider: "fake"}, // no RetryAfter: falls back to 10s
	}
	var waits []time.Duration
	rep, err := Run(context.Background(), Options{
		Targets:   []Target{baselineTarget("m", fake)},
		Tasks:     []Task{{Name: "cookies", Source: SourceSynthetic, Expect: browser.OutcomeDone}},
		Sidecar:   stubSidecar{},
		StartURL:  func(string, string) string { return "http://127.0.0.1/" },
		Mode:      record.ModeLive,
		RecordDir: t.TempDir(),
		Sleep:     func(d time.Duration) { waits = append(waits, d) },
	})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	run := rep.Results[0]
	if run.Status != StatusSkip || run.Error != "skipped: rate limited" {
		t.Fatalf("run = %+v", run)
	}
	if len(waits) != maxRateLimitRetries {
		t.Fatalf("waited %v, want %d retries", waits, maxRateLimitRetries)
	}
	for _, w := range waits {
		if w != rateLimitBackoff {
			t.Errorf("wait %v, want the 10s fallback", w)
		}
	}
}

func TestRunUnavailableModelIsSkippedNotFailed(t *testing.T) {
	fake := &scriptedProvider{
		errs: 1,
		err: &provider.Error{
			Kind: provider.ErrBadRequest, Provider: "fake",
			Message: "This model is unavailable for free users right now.",
		},
	}
	var waits []time.Duration
	rep, err := Run(context.Background(), Options{
		Targets:   []Target{baselineTarget("m", fake)},
		Tasks:     []Task{{Name: "cookies", Source: SourceSynthetic, Expect: browser.OutcomeDone}},
		Sidecar:   stubSidecar{},
		StartURL:  func(string, string) string { return "http://127.0.0.1/" },
		Mode:      record.ModeLive,
		RecordDir: t.TempDir(),
		Sleep:     func(d time.Duration) { waits = append(waits, d) },
	})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	run := rep.Results[0]
	if run.Status != StatusSkip || run.Error != "skipped: model unavailable" {
		t.Fatalf("run = %+v", run)
	}
	if len(waits) != 0 {
		t.Errorf("an unavailable model was retried: %v", waits)
	}
}
