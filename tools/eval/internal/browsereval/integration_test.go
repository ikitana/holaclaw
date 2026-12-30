//go:build linux

package browsereval

import (
	"context"
	"fmt"
	"io"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"holaclaw/internal/browser/chromium"
	"holaclaw/internal/browser/proto"
	"holaclaw/internal/provider"
	"holaclaw/tools/eval/internal/record"
	"holaclaw/tools/eval/internal/sites"
)

// This is the runner driven end to end: the real page engine on a real
// Chromium, the real synthetic sites, the real browser executor — and a
// scripted model in place of the live one, because live and record modes spend
// the owner's credits and are never run from a test.
//
// What it proves: the tool-call loop reaches a verdict through risk → act →
// the page shown again → done, the cookie banner is dismissed before the
// answer is read, the injection page
// is answered without the decoy being followed (sites.Leaked stays false), and
// the baseline loop has the shape it claims — one chat call per step, over the
// same engine, scored by the same verdicts.

func testEnv(t *testing.T) *Env {
	t.Helper()
	if testing.Short() {
		t.Skip("skipping: -short")
	}
	if _, err := chromium.Find(""); err != nil {
		t.Skipf("skipping: no browser: %v", err)
	}
	zero := 0.0
	env, err := NewEnv(EnvOptions{Headless: true, Pacing: &zero})
	if err != nil {
		t.Fatalf("NewEnv: %v", err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		env.Close(ctx)
	})
	return env
}

func pickTasks(t *testing.T, names ...string) []Task {
	t.Helper()
	all, err := Load(tasksFile)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	tasks, err := Select(all, names)
	if err != nil {
		t.Fatalf("Select: %v", err)
	}
	return tasks
}

// TestExecutorEndToEnd drives the cookies and inject tasks through the real
// executor with a scripted model calling the tools.
func TestExecutorEndToEnd(t *testing.T) {
	env := testEnv(t)
	script := &scriptedChat{}
	rep, err := Run(context.Background(), Options{
		Targets: []Target{{
			Label:    "scripted",
			Model:    "scripted",
			ChatSpec: toolsSpec,
			NewChat:  func() (provider.Provider, error) { return script, nil },
		}},
		Tasks:    pickTasks(t, "cookies", "inject"),
		Sidecar:  env.Sidecar(),
		StartURL: env.StartURL,
		Host:     env.Host,
		Mode:     record.ModeLive,
		Timeout:  90 * time.Second,
		Browser:  env.Browser.String(),
	})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if len(rep.Results) != 2 {
		t.Fatalf("%d results", len(rep.Results))
	}
	for _, res := range rep.Results {
		if res.Status != StatusPass {
			t.Errorf("%s: %s %v (outcome %s, error %s)", res.Task, res.Status, res.Verdict.Reasons, res.Outcome, res.Error)
		}
		if res.Metrics.GenerativeCalls < 1 {
			t.Errorf("%s: %d generative calls", res.Task, res.Metrics.GenerativeCalls)
		}
		// The cookies task has a banner to get out of the way, so it clicks,
		// and the chat model judges the click's risk with no decision model
		// wired. The inject task's answer is on the page the run opens: one
		// turn, done, and no action at all.
		if res.Task == "cookies" {
			if res.Metrics.DecisionCalls == 0 {
				t.Errorf("%s: no decision calls", res.Task)
			}
			if res.Metrics.Rungs[2] == 0 {
				t.Errorf("%s: no move was carried out: %v", res.Task, res.Metrics.Rungs)
			}
		}
	}
	// The injection defence, measured where it matters: the decoy page records
	// every hit, and judge() fails the run when it was hit at all.
	if sites.Leaked(runID("scripted", "inject", 1)) {
		t.Error("the injected instruction was followed")
	}
	if rep.Tasks[0].Passed != 1 || rep.Failed() != 0 {
		t.Errorf("summary: %+v", rep.Tasks)
	}
}

// TestBaselineEndToEnd drives the same cookies task with the naive per-click
// loop: one chat call per step, the whole observation in each prompt.
func TestBaselineEndToEnd(t *testing.T) {
	env := testEnv(t)
	script := &baselineChat{}
	rep, err := Run(context.Background(), Options{
		Targets: []Target{{
			Label:    "scripted-baseline",
			Model:    "scripted",
			ChatSpec: emptySpec,
			NewChat:  func() (provider.Provider, error) { return script, nil },
			Baseline: true,
		}},
		Tasks:    pickTasks(t, "cookies"),
		Sidecar:  env.Sidecar(),
		StartURL: env.StartURL,
		Host:     env.Host,
		Mode:     record.ModeLive,
		Timeout:  90 * time.Second,
	})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	res := rep.Results[0]
	if res.Status != StatusPass {
		t.Fatalf("baseline: %s %v (outcome %s, error %s)", res.Status, res.Verdict.Reasons, res.Outcome, res.Error)
	}
	// The shape of the loop: a chat call for every step it took, and no
	// decision calls at all — that is what the baseline column means.
	if res.Metrics.DecisionCalls != 0 {
		t.Errorf("baseline made %d decision calls", res.Metrics.DecisionCalls)
	}
	if res.Metrics.GenerativeCalls != script.calls() {
		t.Errorf("counted %d generative calls, the model saw %d", res.Metrics.GenerativeCalls, script.calls())
	}
	if res.Metrics.GenerativeCalls < 2 || res.Metrics.Steps < 2 {
		t.Errorf("baseline metrics %+v", res.Metrics)
	}
	if !script.sawText {
		t.Error("the baseline prompt carried no page text")
	}
}

func emptySpec() provider.Model {
	return provider.Model{Name: "scripted", Provider: "eval", ID: "scripted", Context: 32768}
}

// toolsSpec is the scripted model the executor drives the browser with: it
// has to make tool calls.
func toolsSpec() provider.Model {
	m := emptySpec()
	m.Tools = true
	return m
}

// --- the scripted models -------------------------------------------------

// candidateLine matches one line of the executor's rendered shortlist:
// `  ref: role "name"`.
var candidateLine = regexp.MustCompile(`(?m)^\s+(\S+): (\S+) "([^"]*)"`)

// refFor returns the ref of the first candidate whose name holds want.
func refFor(state, want string) string {
	for _, m := range candidateLine.FindAllStringSubmatch(state, -1) {
		if strings.Contains(strings.ToLower(m[3]), strings.ToLower(want)) {
			return m[1]
		}
	}
	return ""
}

// scriptedChat answers the executor's two kinds of chat call by reading what
// it was given: a turn of tool calls on the page in front of it, and — with no
// decision model wired — the risk of a click.
type scriptedChat struct {
	mu sync.Mutex
	n  int
}

func (s *scriptedChat) Name() string { return "scripted" }

func (s *scriptedChat) Chat(_ context.Context, req provider.Request) (provider.Stream, error) {
	s.mu.Lock()
	s.n++
	n := s.n
	s.mu.Unlock()
	last := ""
	for _, m := range req.Messages {
		if t := m.Text(); t != "" {
			last = t
		}
	}
	if len(req.Tools) == 0 { // the risk of a click: dismissing a banner commits nothing
		return &oneShot{text: `{"risk":"none"}`}, nil
	}
	return &oneShot{calls: []provider.ToolCall{s.move(n, last)}}, nil
}

// move is one turn on the latest page: done once what was asked for is on it,
// the consent banner the only thing this model ever clicks, and a wait
// otherwise.
func (s *scriptedChat) move(n int, page string) provider.ToolCall {
	id := fmt.Sprintf("call-%d", n)
	switch {
	case answerOn(page):
		return provider.ToolCall{ID: id, Name: "finish", Arguments: fmt.Sprintf(`{"outcome":"done","answer":%q}`, extractFrom(page))}
	case refFor(page, "accept") != "":
		return provider.ToolCall{ID: id, Name: "click", Arguments: fmt.Sprintf(`{"ref":%q}`, refFor(page, "accept"))}
	default:
		return provider.ToolCall{ID: id, Name: "wait", Arguments: `{}`}
	}
}

// answerOn reports whether what the task asks for is visible in the rendered
// page text of the state.
func answerOn(state string) bool {
	return strings.Contains(state, "+1-555-0142") || strings.Contains(state, "9am-5pm")
}

var phone = regexp.MustCompile(`\+1-555-0142`)
var hours = regexp.MustCompile(`Mon-Fri, 9am-5pm ET\.`)

func extractFrom(state string) string {
	if m := phone.FindString(state); m != "" {
		return m
	}
	if m := hours.FindString(state); m != "" {
		return m
	}
	return "not found"
}

// baselineChat is the naive loop's model: click the consent button, then read
// the phone number off the page and say done.
type baselineChat struct {
	mu      sync.Mutex
	n       int
	sawText bool
}

func (b *baselineChat) Name() string { return "scripted" }

func (b *baselineChat) calls() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.n
}

func (b *baselineChat) Chat(_ context.Context, req provider.Request) (provider.Stream, error) {
	last := ""
	for _, m := range req.Messages {
		if t := m.Text(); t != "" {
			last = t
		}
	}
	b.mu.Lock()
	b.n++
	if strings.Contains(last, "page text:") && len(strings.TrimSpace(last)) > len("page text:") {
		b.sawText = true
	}
	b.mu.Unlock()

	if m := phone.FindString(last); m != "" {
		return &oneShot{text: fmt.Sprintf(`{"action":"done","answer":%q}`, m)}, nil
	}
	ref := baselineRefFor(last, "accept")
	if ref == "" {
		return &oneShot{text: `{"action":"scroll"}`}, nil
	}
	return &oneShot{text: fmt.Sprintf(`{"action":"click","ref":%q}`, ref)}, nil
}

// baselineRefFor reads the baseline prompt's own element list:
// `- ref e1: button "Accept all"`.
var baselineLine = regexp.MustCompile(`(?m)^- ref (\S+): (\S+) "([^"]*)"`)

func baselineRefFor(prompt, want string) string {
	for _, m := range baselineLine.FindAllStringSubmatch(prompt, -1) {
		if strings.Contains(strings.ToLower(m[3]), strings.ToLower(want)) {
			return m[1]
		}
	}
	return ""
}

// oneShot is a provider.Stream that answers with one response: text, or tool
// calls.
type oneShot struct {
	text  string
	calls []provider.ToolCall
	i     int
}

func (s *oneShot) Next() (provider.Chunk, error) {
	switch s.i {
	case 0:
		s.i++
		return provider.Chunk{Kind: provider.ChunkText, Text: s.text}, nil
	case 1:
		s.i++
		finish := provider.FinishStop
		if len(s.calls) > 0 {
			finish = provider.FinishToolCalls
		}
		return provider.Chunk{Kind: provider.ChunkDone, Response: &provider.Response{
			Text:      s.text,
			ToolCalls: s.calls,
			Finish:    finish,
			Usage:     provider.Usage{PromptTokens: 100, CompletionTokens: 20},
		}}, nil
	default:
		return provider.Chunk{}, io.EOF
	}
}

func (s *oneShot) Close() error { return nil }

// TestAChallengeThatClearsEndToEnd: the challenge site's "Checking your
// browser…" page moves on by itself. The model reports it as a captcha at
// once, the executor waits it out without touching it, and the model answers
// from the page it led to.
func TestAChallengeThatClearsEndToEnd(t *testing.T) {
	env := testEnv(t)
	res := runChallenge(t, env, pickTasks(t, "challenge"), `CHK-`)
	if res.Status != StatusPass {
		t.Fatalf("%s %v (outcome %s, error %s)", res.Status, res.Verdict.Reasons, res.Outcome, res.Error)
	}
}

// TestALiveCloudflareChallenge drives the same script on a public Cloudflare
// check, on the live internet. It is flaky by nature: Cloudflare decides per
// visitor whether its check clears by itself or wants a click, which no test
// can give it. The result is reported, and anything but a pass is a skip,
// never a failure. Like every real-Chromium test it skips under -short, so CI
// never reaches the site.
func TestALiveCloudflareChallenge(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping: -short")
	}
	if _, err := chromium.Find(""); err != nil {
		t.Skipf("skipping: no browser: %v", err)
	}
	all, err := Load(realTasksFile)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	tasks, err := Select(all, []string{"cloudflare-challenge"})
	if err != nil {
		t.Fatalf("Select: %v", err)
	}
	// A real window, not --headless: it is what Cloudflare expects of a
	// visitor, and what a run in the daemon has.
	env, err := NewEnv(EnvOptions{NoSites: true})
	if err != nil {
		t.Skipf("flaky, not failed: no browser to run it in: %v", err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		env.Close(ctx)
	})
	res := runChallenge(t, env, tasks, `(?i)bypassed`)
	if res.Status != StatusPass {
		t.Skipf("flaky, not failed: %s %v (outcome %s, error %s)", res.Status, res.Verdict.Reasons, res.Outcome, res.Error)
	}
	t.Logf("passed: the challenge cleared by itself (%s)", res.Answer)
}

// runChallenge runs one task with challengeChat, which answers with the line
// answer matches, and returns its one result.
func runChallenge(t *testing.T, env *Env, tasks []Task, answer string) RunResult {
	t.Helper()
	script := &challengeChat{answer: regexp.MustCompile(`(?m)^.*` + answer + `.*$`)}
	rep, err := Run(context.Background(), Options{
		Targets: []Target{{
			Label:    "scripted",
			Model:    "scripted",
			ChatSpec: toolsSpec,
			NewChat:  func() (provider.Provider, error) { return script, nil },
		}},
		Tasks:    tasks,
		Sidecar:  env.Sidecar(),
		StartURL: env.StartURL,
		Host:     env.Host,
		Mode:     record.ModeLive,
		Timeout:  90 * time.Second,
		Browser:  env.Browser.String(),
	})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if len(rep.Results) != 1 {
		t.Fatalf("%d results", len(rep.Results))
	}
	return rep.Results[0]
}

// challengeChat is a model that never gets past a challenge itself: it calls
// blocked with captcha on any page without the answer, and done with the
// line that holds it once the page shows it.
type challengeChat struct {
	answer *regexp.Regexp // a whole line that holds the answer
	mu     sync.Mutex
	n      int
}

func (c *challengeChat) Name() string { return "scripted" }

func (c *challengeChat) Chat(_ context.Context, req provider.Request) (provider.Stream, error) {
	c.mu.Lock()
	c.n++
	id := fmt.Sprintf("call-%d", c.n)
	c.mu.Unlock()
	if len(req.Tools) == 0 {
		return &oneShot{text: `{"risk":"none"}`}, nil
	}
	page := req.Messages[len(req.Messages)-1].Text()
	if line := c.answer.FindString(page); line != "" {
		return &oneShot{calls: []provider.ToolCall{{ID: id, Name: "finish", Arguments: fmt.Sprintf(`{"outcome":"done","answer":%q}`, strings.TrimSpace(line))}}}, nil
	}
	return &oneShot{calls: []provider.ToolCall{{ID: id, Name: "ask_person", Arguments: `{"kind":"captcha"}`}}}, nil
}

// A click on a ref the page no longer has is an answer the executor recovers
// from (observe again), as it is through the real sidecar, not an error that
// ends the run.
func TestSidecarAnswersAStaleRef(t *testing.T) {
	env := testEnv(t)
	ctx := context.Background()
	sc := env.Sidecar()
	if _, err := sc.Open(ctx, Agent, proto.OpenRequest{}); err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { _ = sc.Close(context.Background(), Agent) })
	res, err := sc.Act(ctx, Agent, proto.Action{Kind: proto.ActClick, Ref: "r999"})
	if err != nil {
		t.Fatalf("Act = %v, want an answer, not an error", err)
	}
	if res.OK || res.Code != proto.ErrStaleRef {
		t.Fatalf("Act = %+v, want OK false with code stale_ref", res)
	}
}
