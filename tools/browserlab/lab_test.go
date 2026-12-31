package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"holaclaw/internal/browser/proto"
	"holaclaw/internal/provider"
)

// scripted answers each call with the next response, and the last for ever.
type scripted struct {
	mu    sync.Mutex
	resp  []*provider.Response
	err   error
	hang  bool
	calls int
}

func (*scripted) Name() string { return "scripted" }

func (s *scripted) Chat(ctx context.Context, _ provider.Request) (provider.Stream, error) {
	if s.hang {
		<-ctx.Done()
		return nil, ctx.Err()
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.err != nil {
		return nil, s.err
	}
	r := s.resp[min(s.calls, len(s.resp)-1)]
	s.calls++
	return &answered{resp: r}, nil
}

func says(name, args string) *provider.Response {
	return &provider.Response{
		ToolCalls: []provider.ToolCall{{ID: "c_" + name, Name: name, Arguments: args}},
		Finish:    provider.FinishToolCalls,
		Usage:     provider.Usage{PromptTokens: 10, CompletionTokens: 2},
	}
}

// fakeBrowser is one page that never changes.
type fakeBrowser struct {
	mu     sync.Mutex
	closed []string
	stale  bool
}

func (*fakeBrowser) Open(context.Context, string, proto.OpenRequest) (proto.Session, error) {
	return proto.Session{}, nil
}

func (*fakeBrowser) Observe(context.Context, string, proto.ObserveRequest) (proto.Observation, error) {
	return proto.Observation{
		URL: "https://shop.example/", Title: "Shop", Total: 40, Text: "Beans 14 EUR",
		Candidates: []proto.Candidate{{Ref: "e1", Role: "link", Name: "Beans"}},
	}, nil
}

func (b *fakeBrowser) Act(context.Context, string, proto.Action) (proto.ActResult, error) {
	if b.stale {
		return proto.ActResult{}, &proto.Error{Code: proto.ErrStaleRef}
	}
	return proto.ActResult{OK: true, URL: "https://shop.example/"}, nil
}
func (*fakeBrowser) Screenshot(context.Context, string, proto.ScreenshotRequest) (proto.Screenshot, error) {
	return proto.Screenshot{JPEG: []byte("jpeg")}, nil
}

func (*fakeBrowser) Content(context.Context, string) (proto.Content, error) {
	return proto.Content{URL: "https://shop.example/", HTML: "<p>Beans 14 EUR</p><p>Below the cut</p>"}, nil
}

func (b *fakeBrowser) Close(_ context.Context, agent string) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.closed = append(b.closed, agent)
	return nil
}

type bench struct {
	t   *testing.T
	lab *lab
	srv *httptest.Server
	web *fakeBrowser
}

func newBench(t *testing.T, p provider.Provider) *bench {
	t.Helper()
	log := slog.New(slog.DiscardHandler)
	st, err := openStore(t.TempDir(), log)
	if err != nil {
		t.Fatal(err)
	}
	web := &fakeBrowser{}
	l := newLab(st, models{planModel: provider.Model{Name: "scripted", Tools: true}, plan: p}, web, "v1", log)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	srv := httptest.NewServer(newMux(l, http.NotFoundHandler()))
	t.Cleanup(func() { srv.Close(); cancel(); <-done })
	go func() { defer close(done); l.work(ctx) }()
	return &bench{t: t, lab: l, srv: srv, web: web}
}

func (b *bench) post(path string, body any) (int, string) {
	b.t.Helper()
	raw, _ := json.Marshal(body)
	resp, err := http.Post(b.srv.URL+path, "application/json", bytes.NewReader(raw))
	if err != nil {
		b.t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	var got struct {
		Error string `json:"error"`
	}
	_ = json.NewDecoder(resp.Body).Decode(&got)
	return resp.StatusCode, got.Error
}

func (b *bench) ok(path string, body any) {
	b.t.Helper()
	if code, msg := b.post(path, body); code != http.StatusOK {
		b.t.Fatalf("POST %s = %d %s", path, code, msg)
	}
}

func (b *bench) until(what string, f func() bool) {
	b.t.Helper()
	for end := time.Now().Add(10 * time.Second); time.Now().Before(end); time.Sleep(5 * time.Millisecond) {
		if f() {
			return
		}
	}
	b.t.Fatalf("never happened: %s", what)
}

func (b *bench) stopAt(kind string, turn int) int {
	b.t.Helper()
	var at *waiting
	b.until("a stop at "+kind, func() bool {
		at = b.lab.state().Stop
		return at != nil && at.Kind == kind && at.Turn == turn
	})
	return at.ID
}

// ended waits for the nth run to end and returns it.
func (b *bench) ended(n int) view {
	b.t.Helper()
	var rs []Run
	b.until("the end of the runs", func() bool {
		rs, _ = b.lab.store.runs()
		return len(rs) == n && b.lab.current() == nil && len(b.lab.state().Queued) == 0
	})
	v, err := b.lab.view(rs[0].ID)
	if err != nil {
		b.t.Fatal(err)
	}
	return v
}

func TestRunKeepsWhatTheModelSaw(t *testing.T) {
	b := newBench(t, &scripted{resp: []*provider.Response{says("find", `{"query":"beans"}`), says("finish", `{"outcome":"done","answer":"14 EUR"}`)}})
	b.ok("/api/cases", Case{Name: "beans", Request: "Price of the beans", URL: "https://shop.example/", Want: "14", Match: []string{"14"}})
	b.ok("/api/runs", startIn{Cases: []string{"beans"}})
	v := b.ended(1)

	if v.Run.Status != statusFinished || v.Run.Outcome != "done" || v.Run.Answer != "14 EUR" || v.Run.verdict() != verdictRight {
		t.Fatalf("run = %+v", v.Run)
	}
	if v.Run.Assisted || v.Run.Usage.PromptTokens != 20 || len(v.Turns) != 2 {
		t.Fatalf("run = %+v with %d turns", v.Run, len(v.Turns))
	}
	first, second := v.Turns[0], v.Turns[1]
	if first.System == "" || len(first.Tools) == 0 || !strings.Contains(first.Messages[0].Text, "Beans 14 EUR") {
		t.Errorf("the first request is not whole: %+v", first)
	}
	if last := second.Messages[len(second.Messages)-1]; last.Role != "tool" || last.CallID != "c_find" {
		t.Errorf("the second request ends with %+v, want what find returned", last)
	}
	page, err := os.ReadFile(filepath.Join(b.lab.store.runDir(v.Run.ID), "turn-01.page.md"))
	if err != nil || !strings.Contains(string(page), "Below the cut") {
		t.Errorf("the whole page = %q, %v", page, err)
	}
	if len(b.web.closed) != 1 {
		t.Errorf("closed browsers = %v", b.web.closed)
	}
}

func TestRunKeepsHowItWasAsked(t *testing.T) {
	b := newBench(t, &scripted{resp: []*provider.Response{says("finish", `{"outcome":"done","answer":"one"}`), says("finish", `{"outcome":"done","answer":"two"}`)}})
	asked := []Call{{ID: "c", Name: "browser.do", Args: `{"intent":"x"}`}, {ID: "d", Name: "web.search", Args: `{"query":"x"}`}}
	b.ok("/api/runs", startIn{Request: "x", Chat: "what is x?", Asked: asked})
	v := b.ended(1)
	if v.Run.Chat != "what is x?" || !slices.Equal(v.Run.Asked, asked) {
		t.Errorf("run = %+v", v.Run)
	}
	if err := os.Remove(filepath.Join(b.lab.store.runDir(v.Run.ID), "turn-01.jpg")); err != nil {
		t.Fatal(err)
	}
	if v, err := b.lab.view(v.Run.ID); err != nil || !slices.Equal(v.Pictures, []int{0}) {
		t.Errorf("pictures = %v, %v, want only the end's", v.Pictures, err)
	}

	// A case has the message it was written from, and nobody's calls.
	b.ok("/api/cases", Case{Name: "y", Request: "y", Want: "y", Chat: "what is y?"})
	b.ok("/api/runs", startIn{Cases: []string{"y"}, Asked: asked})
	if v := b.ended(2); v.Run.Chat != "what is y?" || v.Run.Asked != nil {
		t.Errorf("the case's run = %+v", v.Run)
	}
}

func TestStepByStep(t *testing.T) {
	b := newBench(t, &scripted{resp: []*provider.Response{says("finish", `{"outcome":"done","answer":"one"}`), says("finish", `{"outcome":"done","answer":"two"}`)}})
	b.lab.deadline = 300 * time.Millisecond
	b.ok("/api/runs", startIn{Request: "x", Step: true})

	id := b.stopAt(stopAsk, 1)
	// Longer than the run may take: a stop must not count.
	time.Sleep(2 * b.lab.deadline)
	if code, _ := b.post("/api/command", command{Stop: id, Do: doAgain}); code == http.StatusOK {
		t.Error("asked again before the model answered")
	}
	b.ok("/api/command", command{Stop: id, Do: doStep})
	next := b.stopAt(stopAct, 1)
	if _, msg := b.post("/api/command", command{Stop: id, Do: doStep}); msg != errOldStop.Error() {
		t.Errorf("a command for the stop before = %q", msg)
	}
	b.ok("/api/command", command{Stop: next, Do: doAgain})
	b.until("a second answer", func() bool { s := b.lab.state().Stop; return s != nil && s.ID > next })
	at := b.stopAt(stopAct, 1)
	if code, _ := b.post("/api/command", command{Stop: at, Do: doUse, Use: 2}); code == http.StatusOK {
		t.Error("used an answer there is not")
	}
	b.ok("/api/command", command{Stop: at, Do: doUse, Use: 1})
	b.until("the choice", func() bool { s := b.lab.state().Stop; return s != nil && s.ID > at })
	b.ok("/api/command", command{Stop: b.stopAt(stopAct, 1), Do: doRun})

	v := b.ended(1)
	if v.Run.Answer != "two" || !v.Run.Assisted || len(v.Turns[0].Answers) != 2 || v.Run.Usage.PromptTokens != 20 {
		t.Fatalf("run = %+v", v.Run)
	}
	if v.Run.TookMS >= b.lab.deadline.Milliseconds() {
		t.Errorf("took %d ms: the stops were counted", v.Run.TookMS)
	}
}

func TestPersonAnswersForTheModel(t *testing.T) {
	p := &scripted{resp: []*provider.Response{says("finish", `{"outcome":"stuck","answer":"theirs"}`)}}
	b := newBench(t, p)
	b.ok("/api/runs", startIn{Request: "x", Step: true})
	id := b.stopAt(stopAsk, 1)
	for _, bad := range []callIn{{Name: ""}, {Name: "finish", Args: json.RawMessage(`[]`)}} {
		if code, _ := b.post("/api/command", command{Stop: id, Do: doCalls, Calls: []callIn{bad}}); code == http.StatusOK {
			t.Errorf("took the call %+v", bad)
		}
	}
	b.ok("/api/command", command{Stop: id, Do: doCalls, Calls: []callIn{{Name: "finish", Args: json.RawMessage(`{"outcome":"done","answer":"mine"}`)}}})
	v := b.ended(1)
	if v.Run.Answer != "mine" || !v.Run.Assisted || p.calls != 0 {
		t.Fatalf("run = %+v after %d model calls", v.Run, p.calls)
	}
}

func TestLimitsHold(t *testing.T) {
	t.Run("the run's", func(t *testing.T) {
		b := newBench(t, &scripted{hang: true})
		b.lab.deadline = 100 * time.Millisecond
		b.ok("/api/runs", startIn{Request: "x"})
		// As in production: a run out of time is a failed result, not an error.
		if v := b.ended(1); v.Run.Status != statusFinished || v.Run.Outcome != "failed" || !strings.Contains(v.Run.Notes, "time") {
			t.Fatalf("run = %+v", v.Run)
		}
	})
	t.Run("a call's", func(t *testing.T) {
		b := newBench(t, &scripted{hang: true})
		b.lab.planTimeout = 30 * time.Millisecond
		b.ok("/api/runs", startIn{Request: "x"})
		if v := b.ended(1); v.Run.Outcome != "failed" || len(v.Turns) != 2 || v.Turns[0].Error == "" {
			t.Fatalf("run = %+v", v.Run)
		}
	})
}

func TestStopAndFailure(t *testing.T) {
	b := newBench(t, &scripted{hang: true})
	b.ok("/api/runs", startIn{Request: "x", Times: 3})
	b.until("a run", func() bool { return b.lab.current() != nil })
	b.ok("/api/stop", map[string]bool{"all": true})
	if v := b.ended(1); v.Run.Status != statusStopped {
		t.Fatalf("run = %+v", v.Run)
	}

	b = newBench(t, &scripted{err: &provider.Error{Kind: provider.ErrAuth, Provider: "p", Message: "no key"}})
	b.ok("/api/runs", startIn{Request: "x"})
	if v := b.ended(1); v.Run.Status != statusError || !strings.Contains(v.Run.Error, "no key") {
		t.Fatalf("run = %+v", v.Run)
	}
}

func TestEngineAnswersAFailedActionAsAResult(t *testing.T) {
	res, err := engine{&fakeBrowser{stale: true}}.Act(context.Background(), "a", proto.Action{})
	if err != nil || res.OK || res.Code != proto.ErrStaleRef {
		t.Fatalf("Act = %+v, %v", res, err)
	}
}

func TestOwnPagesOnly(t *testing.T) {
	b := newBench(t, &scripted{hang: true})
	for name, change := range map[string]func(*http.Request){
		"another site's page": func(r *http.Request) { r.Header.Set("Origin", "https://evil.example") },
		"a sandboxed page":    func(r *http.Request) { r.Header.Set("Origin", "null") },
		"a domain":            func(r *http.Request) { r.Host = "evil.example" },
		"a plain form":        func(r *http.Request) { r.Header.Set("Content-Type", "text/plain") },
	} {
		r, _ := http.NewRequest(http.MethodPost, b.srv.URL+"/api/runs", strings.NewReader(`{"request":"x"}`))
		r.Header.Set("Content-Type", "application/json")
		change(r)
		resp, err := http.DefaultClient.Do(r)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode < 400 {
			t.Errorf("%s started a run", name)
		}
	}
	for _, path := range []string{"/api/runs/..%2f..%2fx", "/api/runs/x/..%2frun.json", "/api/runs/none"} {
		resp, err := http.Get(b.srv.URL + path)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusNotFound {
			t.Errorf("GET %s = %d", path, resp.StatusCode)
		}
	}
}

func TestReviewIsKept(t *testing.T) {
	b := newBench(t, &scripted{resp: []*provider.Response{says("finish", `{"outcome":"done","answer":"a"}`)}})
	b.ok("/api/runs", startIn{Request: "x"})
	id := b.ended(1).Run.ID
	b.ok("/api/runs/"+id+"/comments", Comment{Turn: 1, Text: "why?"})
	b.ok("/api/runs/"+id+"/mark", markIn{Mark: verdictWrong, BadTurn: 1, Cause: causes[0]})
	v, err := b.lab.view(id)
	if err != nil || len(v.Comments) != 1 || v.Comments[0].Author != "you" || v.Run.verdict() != verdictWrong || v.Run.BadTurn != 1 {
		t.Fatalf("view = %+v, %v", v, err)
	}
	for path, body := range map[string]any{
		"/api/runs/" + id + "/mark":     markIn{Cause: "bad luck"},
		"/api/runs/" + id + "/comments": Comment{Text: " "},
		"/api/runs/none/comments":       Comment{Text: "x"},
		"/api/cases":                    Case{Name: "../x", Request: "x"},
		"/api/runs":                     startIn{Cases: []string{"none"}},
	} {
		if code, _ := b.post(path, body); code == http.StatusOK {
			t.Errorf("POST %s took %+v", path, body)
		}
	}
}

func TestInterruptedRun(t *testing.T) {
	dir, log := t.TempDir(), slog.New(slog.DiscardHandler)
	s, err := openStore(dir, log)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.saveRun(Run{ID: "r1", Status: statusRunning}); err != nil {
		t.Fatal(err)
	}
	if s, err = openStore(dir, log); err != nil {
		t.Fatal(err)
	}
	if r, err := s.loadRun("r1"); err != nil || r.Status != statusInterrupted {
		t.Fatalf("run = %+v, %v", r, err)
	}
}

func TestJudge(t *testing.T) {
	c := Case{Match: []string{"(?i)in stock", "14"}}
	for _, tt := range []struct{ outcome, answer, want string }{
		{"done", "In stock, 14 EUR", verdictRight}, {"done", "14 EUR", verdictWrong}, {"failed", "In stock, 14", verdictWrong},
	} {
		if got := c.judge(tt.outcome, tt.answer); got != tt.want {
			t.Errorf("judge(%q, %q) = %q", tt.outcome, tt.answer, got)
		}
	}
	if got := (Case{}).judge("done", "x"); got != "" {
		t.Errorf("a case without patterns judged %q", got)
	}
}

func writeConfig(t *testing.T, provider string) string {
	t.Helper()
	dir := t.TempDir()
	files := map[string]string{
		"config.toml": "version = 1\n[server]\nsecrets_dir = \"" + t.TempDir() + "\"\n" + provider +
			"\n[models.driver]\nprovider = \"p\"\nid = \"driver\"\ncontext = 8192\ntools = true\n",
		"agents/main/agent.toml": "version = 1\n[models]\nchat = \"driver\"\n",
		"agents/main/prompt.md":  "Hello.\n",
	}
	for name, body := range files {
		p := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func TestModelsOfAnAgent(t *testing.T) {
	dir := writeConfig(t, "[providers.p]\ntype = \"openai-compatible\"\nbase_url = \"http://127.0.0.1:1/v1\"\nauth = \"none\"\n")
	m, err := loadModels(modelFlags{configDir: dir})
	if err != nil || m.planModel.Name != "driver" || m.decide != nil {
		t.Fatalf("models = %+v, %v", m, err)
	}
	if _, err := os.Stat(filepath.Join(dir, "data")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the agent's data directory was touched: %v", err)
	}
	for name, f := range map[string]modelFlags{
		"agent":  {configDir: dir, agent: "none"},
		"plan":   {configDir: dir, plan: "none"},
		"decide": {configDir: dir, decide: "driver"},
	} {
		if _, err := loadModels(f); err == nil {
			t.Errorf("took a bad --%s", name)
		}
	}
}

func TestCodexLoginIsLeftToTheDaemon(t *testing.T) {
	dir := writeConfig(t, "[providers.p]\ntype = \"codex\"\nauth = \"subscription\"\n")
	if _, err := loadModels(modelFlags{configDir: dir}); !errors.Is(err, errUsage) || !strings.Contains(err.Error(), "Codex") {
		t.Fatalf("err = %v", err)
	}
}

func TestModelsOfTheList(t *testing.T) {
	list := filepath.Join(t.TempDir(), "models.toml")
	if err := os.WriteFile(list, []byte(`
[[models]]
name = "free"
base_url = "http://127.0.0.1:1/v1"
id = "free"
context = 8192
tools = true
[[models]]
name = "paid"
base_url = "http://127.0.0.1:1/v1"
id = "paid"
tools = true
paid = true
`), 0o600); err != nil {
		t.Fatal(err)
	}
	if m, err := loadModels(modelFlags{list: list, plan: "free"}); err != nil || m.planModel.ID != "free" {
		t.Fatalf("models = %+v, %v", m, err)
	}
	for name, f := range map[string]modelFlags{
		"no plan": {list: list}, "unknown": {list: list, plan: "x"}, "paid": {list: list, plan: "paid"},
		"decide without an endpoint": {list: list, plan: "free", decide: "free"},
	} {
		if _, err := loadModels(f); err == nil {
			t.Errorf("%s: no error", name)
		}
	}
}

func TestClean(t *testing.T) {
	dir := t.TempDir()
	s, err := openStore(dir, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	if err := errors.Join(
		s.saveCase(Case{Name: "kept", Request: "x", Want: "y"}),
		s.saveRun(Run{ID: "r1"}), s.saveFile("r1", "final.jpg", []byte("x")),
		s.saveRun(Run{ID: "r2"}),
		os.WriteFile(filepath.Join(dir, "runs", "r2", "run.json"), []byte(`{"id":""}`), 0o600), // a damaged run
		os.Mkdir(filepath.Join(dir, "runs", "mine"), 0o700),
		os.WriteFile(filepath.Join(dir, "findings.md"), []byte("f"), 0o600),
	); err != nil {
		t.Fatal(err)
	}
	if n, err := s.clean(); err != nil || n != 2 {
		t.Fatalf("clean = %d, %v", n, err)
	}
	if left, err := os.ReadDir(filepath.Join(dir, "runs")); err != nil || len(left) != 1 || left[0].Name() != "mine" {
		t.Errorf("left = %v, %v", left, err)
	}
	if cs, err := s.cases(); err != nil || len(cs) != 1 {
		t.Errorf("cases = %v, %v", cs, err)
	}
	if _, err := os.Stat(filepath.Join(dir, "findings.md")); err != nil {
		t.Error(err)
	}
	if n, err := s.clean(); err != nil || n != 0 {
		t.Errorf("cleaning again = %d, %v", n, err)
	}
}
