package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/url"
	"sync"
	"time"

	"holaclaw/internal/browser"
	"holaclaw/internal/browser/proto"
	"holaclaw/internal/event"
	"holaclaw/internal/markdown"
	"holaclaw/internal/provider"
)

// distant is a timeout that never fires: the lab enforces the executor's own
// limits on the run's clock instead. The run gets twice it, so a call the
// executor bounds by itself is told apart by its deadline.
const distant = 1000 * time.Hour

// shotTimeout bounds the picture and the copy of the page a turn keeps.
const shotTimeout = 15 * time.Second

// The states of a run.
const (
	statusRunning     = "running"
	statusFinished    = "finished"
	statusStopped     = "stopped"     // a person ended it
	statusError       = "error"       // the provider, the browser or the lab failed
	statusInterrupted = "interrupted" // the lab ended while it was running
)

// Run is what is known of one run without reading its turns: run.json.
type Run struct {
	ID      string `json:"id"`
	Case    string `json:"case,omitempty"`
	Request string `json:"request"`
	URL     string `json:"url,omitempty"`
	Want    string `json:"want,omitempty"` // the right answer, as the case had it then
	// Chat is the message the agent wrote the request from, and Asked every
	// call it made on it.
	Chat  string `json:"chat,omitempty"`
	Asked []Call `json:"asked,omitempty"`

	Version string    `json:"version"` // the code the lab was built from
	Plan    string    `json:"plan"`
	Decide  string    `json:"decide,omitempty"`
	Started time.Time `json:"started"`

	Status  string `json:"status"`
	Error   string `json:"error,omitempty"`
	Outcome string `json:"outcome,omitempty"` // done | blocked | failed
	Answer  string `json:"answer,omitempty"`
	Notes   string `json:"notes,omitempty"`
	EndURL  string `json:"end_url,omitempty"`

	// Opening is what the browser did before the first turn.
	Opening []Op `json:"opening,omitempty"`

	Turns     int   `json:"turns"`
	TookMS    int64 `json:"took_ms"` // stops left out
	ModelMS   int64 `json:"model_ms"`
	BrowserMS int64 `json:"browser_ms"`
	// Usage is everything that was paid for, answers asked for again included.
	Usage event.Usage `json:"usage"`

	// Assisted says a person answered in the model's place at least once: the
	// run says nothing about the loop.
	Assisted bool `json:"assisted,omitempty"`
	// Auto is the verdict of the case's match patterns, Mark a person's, which
	// wins: right | wrong | "".
	Auto string `json:"auto,omitempty"`
	Mark string `json:"mark,omitempty"`
	// BadTurn and Cause are the diagnosis: the first turn that went wrong, and
	// why, one of causes.
	BadTurn int    `json:"bad_turn,omitempty"`
	Cause   string `json:"cause,omitempty"`
}

// verdict is the person's, else the patterns'.
func (r Run) verdict() string {
	if r.Mark != "" {
		return r.Mark
	}
	return r.Auto
}

// Turn is one turn of the model: turn-NN.json.
type Turn struct {
	N int `json:"n"`
	// System, Tools and Messages are the request, exactly as the model gets it.
	System   string    `json:"system"`
	Tools    []Tool    `json:"tools"`
	Messages []Message `json:"messages"`
	// Shortened says older turns were folded away since the last request.
	Shortened bool `json:"shortened,omitempty"`

	// Answers is what the model answered: one, or more when it was asked
	// again. Used is the one that was carried out, and By a person's own
	// answer, carried out instead.
	Answers []Answer `json:"answers"`
	Used    int      `json:"used"`
	By      *Answer  `json:"by_person,omitempty"`
	Error   string   `json:"error,omitempty"`

	// Browser is what the browser was asked to do for this turn, and Side the
	// other model calls it took: what a move commits, a look at the screen.
	Browser []Op   `json:"browser"`
	Side    []Side `json:"side"`
}

// Tool is a tool as the model is offered it.
type Tool struct {
	Name        string          `json:"name"`
	Description string          `json:"description"`
	Parameters  json.RawMessage `json:"parameters"`
}

// Message is one message of a request. Images are only counted.
type Message struct {
	Role   string `json:"role"`
	Text   string `json:"text"`
	Images int    `json:"images,omitempty"`
	Calls  []Call `json:"calls,omitempty"`
	CallID string `json:"call_id,omitempty"`
	Tool   string `json:"tool,omitempty"`
	Parts  []Part `json:"parts,omitempty"` // the text taken apart, only when shown
}

// Call is one tool call.
type Call struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	Args string `json:"args"`
}

// Answer is one answer to a turn's request.
type Answer struct {
	Text   string `json:"text,omitempty"`
	Calls  []Call `json:"calls"`
	Finish string `json:"finish,omitempty"`
	Prompt int    `json:"prompt_tokens,omitempty"`
	Output int    `json:"output_tokens,omitempty"`
	TookMS int64  `json:"took_ms,omitempty"`
}

// Op is one call to the browser.
type Op struct {
	Op     string        `json:"op"` // open | observe | act | screenshot | content
	Action *proto.Action `json:"action,omitempty"`
	URL    string        `json:"url,omitempty"`
	Ref    string        `json:"ref,omitempty"` // the element a screenshot zoomed in on
	OK     bool          `json:"ok"`
	Error  string        `json:"error,omitempty"`
	// Total and Shown are how many elements the page has and how many of them
	// were handed to the loop; TextBytes and Cut the same for its text.
	Total     int   `json:"total,omitempty"`
	Shown     int   `json:"shown,omitempty"`
	TextBytes int   `json:"text_bytes,omitempty"`
	Cut       bool  `json:"cut,omitempty"`
	TookMS    int64 `json:"took_ms"`
}

// Side is one model call that is not a turn.
type Side struct {
	Kind   string `json:"kind"` // decide | chat
	Asked  string `json:"asked"`
	Answer string `json:"answer"`
	Error  string `json:"error,omitempty"`
	TookMS int64  `json:"took_ms"`
}

// active is a run in flight. It wraps the models and the browser the executor
// is given, and writes down everything that passes; the executor itself is
// the one production runs, unchanged.
type active struct {
	store  *store
	clock  *clock
	gate   *gate
	notify func()
	agent  string
	side   browser.Sidecar
	cancel context.CancelFunc
	shots  sync.WaitGroup
	// picture is given each turn's screenshot, for the live view.
	picture func(jpeg []byte)

	planTimeout time.Duration

	mu    sync.Mutex
	run   Run
	turns []*Turn
}

// update changes the run or the turn it is on, saves both and tells the pages.
func (a *active) update(f func(t *Turn)) {
	a.mu.Lock()
	t := a.last()
	f(t)
	if n := a.last(); n != nil {
		a.store.logErr(a.store.saveTurn(a.run.ID, n))
	}
	a.store.logErr(a.store.saveRun(a.run))
	a.mu.Unlock()
	a.notify()
}

func (a *active) last() *Turn {
	if len(a.turns) == 0 {
		return nil
	}
	return a.turns[len(a.turns)-1]
}

// answers is how many answers the model has given on the current turn.
func (a *active) answers() int {
	a.mu.Lock()
	defer a.mu.Unlock()
	if t := a.last(); t != nil {
		return len(t.Answers)
	}
	return 0
}

// ── the model ───────────────────────────────────────────────────────────────

// model is the plan role as the executor calls it.
type model struct {
	a     *active
	inner provider.Provider
}

func (m *model) Name() string { return m.inner.Name() }

// Chat is a turn when the request offers tools, else one of the loop's side
// questions, which are recorded and never stopped at.
func (m *model) Chat(ctx context.Context, req provider.Request) (provider.Stream, error) {
	if len(req.Tools) == 0 {
		return m.sideCall(ctx, req)
	}
	a := m.a
	n := a.newTurn(req)
	a.keepPage(ctx, n)

	cmd, err := a.gate.wait(ctx, stopAsk, n)
	if err != nil {
		return nil, err
	}
	if cmd.Do == doCalls {
		return a.byPerson(cmd, n)
	}
	var got []*provider.Response
	resp, err := m.ask(ctx, req)
	if err != nil {
		return nil, err
	}
	got = append(got, resp)
	used := 0
	for {
		cmd, err := a.gate.wait(ctx, stopAct, n)
		if err != nil {
			return nil, err
		}
		switch cmd.Do {
		case doCalls:
			return a.byPerson(cmd, n)
		case doAgain:
			// A failure here is only another answer that did not come: the
			// ones there are can still be used.
			if resp, err := m.ask(ctx, req); err == nil {
				got = append(got, resp)
			} else if ctx.Err() != nil {
				return nil, err
			}
		case doUse:
			used = cmd.Use
			a.update(func(t *Turn) { t.Used = used })
		default:
			if used != 0 {
				a.update(func(*Turn) { a.run.Assisted = true })
			}
			return &answered{resp: got[used]}, nil
		}
	}
}

// ask is one call to the model, under the limit the executor puts on it.
func (m *model) ask(ctx context.Context, req provider.Request) (*provider.Response, error) {
	resp, took, err := m.call(ctx, req, true)
	m.a.update(func(t *Turn) {
		m.a.run.ModelMS += took
		if err != nil {
			t.Error = err.Error()
			return
		}
		t.Error = ""
		m.a.run.Usage.Add(event.Call(resp.Usage))
		t.Answers = append(t.Answers, Answer{
			Text: resp.Text, Calls: callsFrom(resp.ToolCalls), Finish: string(resp.Finish),
			Prompt: resp.Usage.PromptTokens, Output: resp.Usage.CompletionTokens, TookMS: took,
		})
	})
	return resp, err
}

func (m *model) sideCall(ctx context.Context, req provider.Request) (provider.Stream, error) {
	// The executor bounds some of these calls and not others.
	end, ok := ctx.Deadline()
	resp, took, err := m.call(ctx, req, ok && time.Until(end) <= distant)
	s := Side{Kind: "chat", Asked: req.System + "\n\n" + textOf(req.Messages), TookMS: took}
	m.a.update(func(t *Turn) {
		m.a.run.ModelMS += took
		if err != nil {
			s.Error = err.Error()
		} else {
			s.Answer = resp.Text
			m.a.run.Usage.Add(event.Call(resp.Usage))
		}
		if t != nil {
			t.Side = append(t.Side, s)
		}
	})
	if err != nil {
		return nil, err
	}
	return &answered{resp: resp}, nil
}

func (m *model) call(ctx context.Context, req provider.Request, bounded bool) (*provider.Response, int64, error) {
	if bounded {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, m.a.planTimeout)
		defer cancel()
	}
	start := time.Now()
	stream, err := m.inner.Chat(ctx, req)
	var resp *provider.Response
	if err == nil {
		resp, err = provider.Collect(stream, nil)
	}
	return resp, time.Since(start).Milliseconds(), err
}

// byPerson answers a turn with the calls a person wrote.
func (a *active) byPerson(cmd command, n int) (provider.Stream, error) {
	calls, err := callsOf(cmd.Calls, n)
	if err != nil {
		return nil, err
	}
	a.update(func(t *Turn) {
		t.By = &Answer{Text: cmd.Text, Calls: callsFrom(calls)}
		a.run.Assisted = true
	})
	return &answered{resp: &provider.Response{Text: cmd.Text, ToolCalls: calls, Finish: provider.FinishToolCalls}}, nil
}

// answered is a finished answer as the stream the executor collects.
type answered struct{ resp *provider.Response }

func (s *answered) Next() (provider.Chunk, error) {
	return provider.Chunk{Kind: provider.ChunkDone, Response: s.resp}, nil
}

func (s *answered) Close() error { return nil }

func (a *active) newTurn(req provider.Request) int {
	t := &Turn{System: req.System, Answers: []Answer{}, Browser: []Op{}, Side: []Side{}}
	for _, s := range req.Tools {
		t.Tools = append(t.Tools, Tool{Name: s.Name, Description: s.Description, Parameters: s.Parameters})
	}
	for _, msg := range req.Messages {
		out := Message{Role: string(msg.Role), Text: msg.Text(), Calls: callsFrom(msg.ToolCalls), CallID: msg.ToolCallID, Tool: msg.ToolName}
		for _, p := range msg.Parts {
			if p.Image != nil {
				out.Images++
			}
		}
		t.Messages = append(t.Messages, out)
	}
	a.update(func(prev *Turn) {
		// The conversation only grows, until its oldest turns are folded.
		t.Shortened = prev != nil && len(t.Messages) <= len(prev.Messages)
		t.N = len(a.turns) + 1
		a.turns = append(a.turns, t)
		a.run.Turns = t.N
	})
	return t.N
}

// keepPage keeps a picture and the whole text of the page a turn is decided
// on, to be held against what the model was shown of it. It runs beside the
// model call, while the browser has nothing else to do, and outlives a call
// that answers first.
func (a *active) keepPage(ctx context.Context, n int) {
	a.shots.Go(func() {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), shotTimeout)
		defer cancel()
		if s, err := a.side.Screenshot(ctx, a.agent, proto.ScreenshotRequest{}); err == nil {
			a.store.logErr(a.store.saveFile(a.run.ID, turnName(n)+".jpg", s.JPEG))
			a.picture(s.JPEG)
		} else {
			a.store.log.Warn("browserlab: no picture of the turn", "turn", n, "err", err)
		}
		if c, err := a.side.Content(ctx, a.agent); err == nil {
			base, _ := url.Parse(c.URL)
			if md, err := markdown.FromHTML(c.HTML, base); err == nil {
				a.store.logErr(a.store.saveFile(a.run.ID, turnName(n)+".page.md", []byte(md)))
			}
		}
		a.notify()
	})
}

func callsFrom(in []provider.ToolCall) []Call {
	out := make([]Call, 0, len(in))
	for _, c := range in {
		out = append(out, Call{ID: c.ID, Name: c.Name, Args: c.Arguments})
	}
	return out
}

func textOf(ms []provider.Message) string {
	s := ""
	for _, m := range ms {
		s += m.Text() + "\n"
	}
	return s
}

// ── the decision model ──────────────────────────────────────────────────────

// decider is the decide role as the executor calls it.
type decider struct {
	a     *active
	inner provider.Decider
}

func (d *decider) Decide(ctx context.Context, req provider.DecisionRequest) (*provider.DecisionResponse, error) {
	start := time.Now()
	resp, err := d.inner.Decide(ctx, req)
	took := time.Since(start).Milliseconds()
	asked, _ := json.MarshalIndent(req.Questions, "", "  ")
	s := Side{Kind: "decide", Asked: req.State + "\n\n" + string(asked), TookMS: took}
	if err != nil {
		s.Error = err.Error()
	}
	d.a.update(func(t *Turn) {
		d.a.run.ModelMS += took
		if resp != nil {
			b, _ := json.MarshalIndent(resp.Answers, "", "  ")
			s.Answer = string(b)
			d.a.run.Usage.Add(event.Call(resp.Usage))
		}
		if t != nil {
			t.Side = append(t.Side, s)
		}
	})
	return resp, err
}

// ── the browser ─────────────────────────────────────────────────────────────

// recorded is the browser as the executor calls it.
type recorded struct{ a *active }

func (b *recorded) note(op Op, start time.Time, err error) {
	op.TookMS = time.Since(start).Milliseconds()
	if err != nil {
		op.OK, op.Error = false, err.Error()
	}
	b.a.update(func(t *Turn) {
		b.a.run.BrowserMS += op.TookMS
		if t == nil {
			b.a.run.Opening = append(b.a.run.Opening, op)
		} else {
			t.Browser = append(t.Browser, op)
		}
	})
}

func (b *recorded) Open(ctx context.Context, agent string, req proto.OpenRequest) (proto.Session, error) {
	start := time.Now()
	s, err := b.a.side.Open(ctx, agent, req)
	b.note(Op{Op: "open", OK: true}, start, err)
	return s, err
}

func (b *recorded) Observe(ctx context.Context, agent string, req proto.ObserveRequest) (proto.Observation, error) {
	start := time.Now()
	o, err := b.a.side.Observe(ctx, agent, req)
	b.note(Op{Op: "observe", OK: true, URL: o.URL, Total: o.Total, Shown: len(o.Candidates), TextBytes: len(o.Text), Cut: o.Truncated}, start, err)
	return o, err
}

func (b *recorded) Act(ctx context.Context, agent string, act proto.Action) (proto.ActResult, error) {
	start := time.Now()
	res, err := b.a.side.Act(ctx, agent, act)
	op := Op{Op: "act", Action: &act, URL: res.URL, OK: res.OK}
	if !res.OK && res.Code != "" {
		op.Error = (&proto.Error{Code: res.Code, Detail: res.Detail}).Error()
	}
	b.note(op, start, err)
	return res, err
}

func (b *recorded) Screenshot(ctx context.Context, agent string, req proto.ScreenshotRequest) (proto.Screenshot, error) {
	start := time.Now()
	s, err := b.a.side.Screenshot(ctx, agent, req)
	b.note(Op{Op: "screenshot", OK: true, Ref: req.Ref}, start, err)
	return s, err
}

func (b *recorded) Content(ctx context.Context, agent string) (proto.Content, error) {
	start := time.Now()
	c, err := b.a.side.Content(ctx, agent)
	b.note(Op{Op: "content", OK: true, URL: c.URL}, start, err)
	return c, err
}

func (b *recorded) Close(ctx context.Context, agent string) error { return b.a.side.Close(ctx, agent) }

// engine answers an action that failed with a code the way the sidecar does:
// as a result, which the executor recovers from, not as an error.
type engine struct{ browser.Sidecar }

func (e engine) Act(ctx context.Context, agent string, a proto.Action) (proto.ActResult, error) {
	res, err := e.Sidecar.Act(ctx, agent, a)
	var pe *proto.Error
	if errors.As(err, &pe) {
		res.OK, res.Code, res.Detail = false, pe.Code, pe.Detail
		return res, nil
	}
	return res, err
}

// nobody is the people of a run: a risky step is always refused and nobody
// takes the browser over, so a run in the lab never buys or sends anything.
type nobody struct{}

func (nobody) Approve(context.Context, browser.Task, browser.RiskKind, string) (bool, error) {
	return false, nil
}

func (nobody) Takeover(context.Context, browser.Task, browser.Blocker) (bool, error) {
	return false, browser.ErrNoDriver
}

func (nobody) WaitReleased(context.Context, browser.Task) error { return nil }
