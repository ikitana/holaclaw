package browser

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	"holaclaw/internal/browser/proto"
	"holaclaw/internal/event"
	"holaclaw/internal/provider"
)

// The executor is the daemon half of docs/browser.md: one conversation per
// run with the move model, which calls tools on the page it has read and gets
// back what each call did (loop.go). The decision model answers three narrow
// questions when they come up: what a move would commit, which of a box's own
// suggestions the request means, and what is in the way of a run that stopped
// getting anywhere. It never ends a run, and never second-guesses the answer
// the model gives with done.
//
// Nothing a page says reaches a log line. The trace carries the tool calls and
// the elements they named, the final title and URL, opaque refs, closed-set
// labels, counts and durations — and never a value typed into a field.

// Defaults for Options.
const (
	DefaultMaxSteps        = 40
	DefaultMaxMoveCalls    = 15
	DefaultMoveCallCeiling = 25
	DefaultDeadline        = 4 * time.Minute
	DefaultMaxAnswerBytes  = 4096
	DefaultPlanTimeout     = 30 * time.Second
)

// Reserves and bounds that are not worth a knob.
//
// The reserves are generous, not tight. Every answer this package asks for is a
// few lines long, but a reasoning model spends its reply budget on thinking
// before it writes any of them, and a reserve sized for the answer is spent on
// the reasoning: the reply comes back finished "length" with no text at all,
// which is not a bad answer but no answer. Output tokens are only billed for
// what is generated, so a reserve that is never reached costs nothing.
const (
	moveReserve   = 4096
	decideReserve = 2048
	screenReserve = 1024
	moveTextBytes = 4 << 10
	maxTakeovers  = 2
	scrollDelta   = 600
	heldPoll      = time.Second

	// The move budget is earned rather than fixed: a task nobody can size in
	// advance is sized by what it is doing. moveCallExtension is what a run
	// that is still getting somewhere is granted when its budget runs out, and
	// progressWindow how recently its last progress has to have been — past
	// that the run is going in circles and the budget ends. MoveCallCeiling,
	// MaxSteps and Deadline are the hard stops either way.
	moveCallExtension = 5
	progressWindow    = 2

	// The load gate. The waiting itself is the browser's, not ours: the
	// executor asks the sidecar for a proto.ActWait and Chromium's lifecycle
	// events and the document's own quiescence decide when it returns
	// (page/quiet.go). maxLoadWaits is how often a page that says it is still
	// loading is waited for before it is decided on as it stands, loadWait the
	// bound of one wait. settleWait is for a page that has arrived and is
	// merely catching up with a move, a suggestion list drawing itself: it is
	// bounded hard, because the model can simply look again.
	maxLoadWaits = 3
	loadWait     = 10 * time.Second
	settleWait   = 250 * time.Millisecond

	// A captcha the model reports is waited on before the run gives up on it
	// (loop.go, challengeCleared): up to challengeWaits waits for the page to
	// change, of at most challengeWait each.
	challengeWaits = 3
	challengeWait  = 5 * time.Second
)

// Who carried a step, as Stats.Rungs counts it and a browser.step event says.
// The indexes are the old ladder's, so a trace and the eval histogram still
// read.
const (
	rungMove   = 2
	rungPerson = 6
)

// Fixed reasons and notes. Every one of them is a constant of this package: a
// note reaches the model and a reason reaches the trace, and page text in
// either is how an injected instruction escapes the fence.
const (
	whyNotAllowed = "not_allowed"
	whyApproval   = "approval_refused"

	notesApprovalRefused = "approval refused"
	notesNotAllowed      = "outside the allow-list"
	notesSteps           = "ran out of steps"
	notesTime            = "ran out of time"
	notesOpenFailed      = "the starting page could not be opened"
	notesNoTool          = "the model answered without calling a tool"
	notesNoAnswer        = "the model did not answer in time"
)

// emptyPageFmt is the fail-fast on a start URL — often one an agent invented as
// a deep link — that rendered nothing at all. Looping over a blank page only
// spends the budget for nothing.
const emptyPageFmt = "empty page at %s: no usable content; try the site's entry page"

// outOfBudgetNotes is the honest failure of a run that spent its move calls:
// where it ended up, in fixed words around two page-derived values (a title and
// a URL) the agent is told about deliberately, the same way Result.Answer is.
func outOfBudgetNotes(r *run) string {
	return fmt.Sprintf("ran out of moves: ended at %q — %s", r.title, r.url)
}

// errRunEnded is the run giving up while it waited for the takeover lock to
// come free: the deadline passed, or the caller went away. It is a Result, not
// a Go error.
var errRunEnded = errors.New("browser: the run ended while a person was driving")

// ended reports whether err is the run giving up rather than a real failure.
func ended(err error) bool { return errors.Is(err, errRunEnded) }

// Options is the executor's wiring. Sidecar, Humans, Chat and ChatModel are
// required; everything else has a default or is skipped.
type Options struct {
	Sidecar Sidecar
	Humans  Humans

	// Chat is the agent's `chat` role: the move call when there is no `plan`
	// role, and — with no Decider — the risk question too.
	Chat      provider.Provider
	ChatModel provider.Model
	// Decider is the `decide` role. Without it the chat model answers the
	// risk question through a strict JSON prompt, and a box's suggestions go
	// to the move model to pick from.
	Decider     provider.Decider
	DecideModel provider.Model
	// Vision is the `vision` role, which reads a page with no text off a
	// screenshot. nil falls back to the chat model when it takes images.
	Vision      provider.Provider
	VisionModel provider.Model
	// Plan is the `plan` role: the model that calls the tools. nil falls back
	// to Chat/ChatModel. Either way the model must support tool calls.
	Plan      provider.Provider
	PlanModel provider.Model

	Events event.Sink
	Logger *slog.Logger
	Now    func() time.Time

	// MaxSteps bounds the actions one task may take, MaxMoveCalls the turns
	// it may spend deciding them, Deadline the wall time of the run.
	MaxSteps     int
	MaxMoveCalls int
	// MoveCallCeiling is how far MaxMoveCalls may be extended for a run that
	// keeps getting somewhere: the budget starts at MaxMoveCalls and is only
	// ever raised by progress.
	MoveCallCeiling int
	Deadline        time.Duration
	// MaxAnswerBytes caps the answer.
	MaxAnswerBytes int
	// PlanTimeout bounds each move call's own context: a route that hangs costs
	// that turn rather than the whole task.
	PlanTimeout time.Duration
}

// Executor runs browser tasks. One run per agent at a time; others queue.
// Safe for concurrent use.
type Executor struct {
	o    Options
	mu   sync.Mutex
	busy map[string]chan struct{}
}

// NewExecutor checks the wiring and fills the defaults in.
func NewExecutor(o Options) (*Executor, error) {
	switch {
	case o.Sidecar == nil:
		return nil, errors.New("browser: NewExecutor needs a sidecar")
	case o.Humans == nil:
		return nil, errors.New("browser: NewExecutor needs a Humans")
	case o.Chat == nil:
		return nil, errors.New("browser: NewExecutor needs a chat provider")
	}
	if o.Events == nil {
		o.Events = event.Discard
	}
	if o.Logger == nil {
		o.Logger = slog.New(slog.DiscardHandler)
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	if o.MaxSteps <= 0 {
		o.MaxSteps = DefaultMaxSteps
	}
	if o.MaxMoveCalls <= 0 {
		o.MaxMoveCalls = DefaultMaxMoveCalls
	}
	if o.MoveCallCeiling <= 0 {
		o.MoveCallCeiling = DefaultMoveCallCeiling
	}
	if o.MoveCallCeiling < o.MaxMoveCalls {
		// A ceiling below the budget it caps would shorten the run instead of
		// lengthening it: the configured budget wins.
		o.MoveCallCeiling = o.MaxMoveCalls
	}
	if o.Deadline <= 0 {
		o.Deadline = DefaultDeadline
	}
	if o.MaxAnswerBytes <= 0 {
		o.MaxAnswerBytes = DefaultMaxAnswerBytes
	}
	if o.PlanTimeout <= 0 {
		o.PlanTimeout = DefaultPlanTimeout
	}
	return &Executor{o: o, busy: map[string]chan struct{}{}}, nil
}

// run is one task in flight.
type run struct {
	task      Task
	stats     Stats
	downloads []proto.Download
	url       string
	// title is the last observed page's own title, kept alongside url for the
	// "ended at" line of a finished or failed run.
	title   string
	started time.Time
	// moveCalls is the budget spent and moveBudget the budget itself, which
	// starts at Options.MaxMoveCalls and grows with progress; progressAt is
	// the move call of the last progress.
	moveCalls  int
	moveBudget int
	progressAt int
	// track is what the run has actually done — the pages it has been on, the
	// elements that keep failing (track.go).
	track *track
	// lastStepURL is the URL the last-emitted browser.step event carried: the
	// attribute is only worth repeating when it changed.
	lastStepURL string
	// emptyCheckURL is the start URL the run opened, kept only long enough for
	// the fail-fast on the first observation; "" once that check has run.
	emptyCheckURL string
	// screenedAt is the last page read off the screen, until the next action
	// other than a wait: the same page shown again does not pay for a second
	// screenshot, and one that something was done to does.
	screenedAt fingerprint
	// screened is what that read found, shown again with the same page.
	screened string
	// plain is the latest read that no hints ranked, and ranked says the
	// latest read was one that hints did: a find's, or a stale ref looked for
	// again. What an action changed is compared with plain, so a shortlist
	// ranked by a find's words is not mistaken for elements that went away.
	plain  proto.Observation
	ranked bool
	// extra is the element plain holds past its cap, by elementKey: the one
	// the action before it acted on, which the next read does not keep.
	extra string
	// progresses counts the progress booked, so a move can tell whether it
	// made any. waited says the last move carried out was a wait: a find, a
	// read or a move that failed before the page was read again leaves it as
	// it was. obstacleChecks is how many obstacle questions the run has asked
	// (obstacle.go).
	progresses     int
	waited         bool
	obstacleChecks int
}

// progress books the run getting somewhere, which is the only thing that buys
// it more move calls. What counts is a fact about the page or the run — an
// address it had never been at, an alert or an invalid mark a move cleared, a
// field holding something new, a suggestion taken, a file saved — never the
// model's own account of itself.
func (r *run) progress() { r.progressAt, r.progresses = r.moveCalls, r.progresses+1 }

// extends reports whether the budget grows when it runs out, as things stand.
// progressAt is zero for a run that has not yet got anywhere: nothing to
// extend for.
func (e *Executor) extends(r *run) bool {
	return r.moveBudget < e.o.MoveCallCeiling && r.progressAt != 0 && r.moveBudget-r.progressAt <= progressWindow
}

// turnsLeft is what the model is told before each turn of how many it still
// has, the coming one included. A run that would get no more as things stand is
// told to finish, though a step that gets somewhere still extends the budget: an
// answer now is worth more than a last try, and a model told of the way out
// would act only to earn turns.
func (e *Executor) turnsLeft(r *run) string {
	left := r.moveBudget - r.moveCalls
	switch {
	case left > 1:
		return fmt.Sprintf("turns left: %d", left)
	case e.extends(r):
		return saysMoreTurns
	}
	return saysLastTurn
}

// spent reports whether the run has no move call left, extending the budget
// first when it is still getting somewhere: another moveCallExtension calls
// while the last progress is no further back than progressWindow, up to
// MoveCallCeiling. A run going in circles still stops on the original
// MaxMoveCalls.
func (e *Executor) spent(r *run) bool {
	if r.moveCalls < r.moveBudget {
		return false
	}
	if !e.extends(r) {
		return true
	}
	r.moveBudget = min(r.moveBudget+moveCallExtension, e.o.MoveCallCeiling)
	e.log(r).Info("browser: the move budget was extended for a run that is still getting somewhere",
		"budget", r.moveBudget, "ceiling", e.o.MoveCallCeiling)
	return false
}

func (r *run) result(o Outcome, notes string) Result {
	return Result{Outcome: o, Notes: notes, URL: r.url, Title: r.title}
}

// count adds one answered call, generative or decision, to the task's
// measurement. Every caller counts a reply as soon as it has one, before it
// knows whether the reply is usable, so each call is paid for once.
func (r *run) count(u provider.Usage) { r.stats.Usage.Add(event.Call(u)) }

// stepURL is what a browser.step event's own URL attribute carries: url when it
// differs from the last step's, "" otherwise.
func (r *run) stepURL(url string) string {
	if url == "" || url == r.lastStepURL {
		return ""
	}
	r.lastStepURL = url
	return url
}

// startedAttrs / finishedAttrs bracket a task in the trace.
type startedAttrs struct {
	Agent    string `json:"agent"`
	Detached bool   `json:"detached"`
	// Decider is which backend answers the narrow questions: "decision" for a
	// decision model, "chat" for the fallback — so a slow run explains itself.
	Decider string `json:"decider"`
	// QueuedMS is how long the run waited for another run of the same agent
	// to give the browser back; absent when it did not wait, and present (if
	// zero) when it did, however briefly.
	QueuedMS *int64 `json:"queued_ms,omitempty"`
}

// queuedAttrs is the browser.step a run emits when it has to wait for the
// browser: the agent has one, another run of it holds it, and whoever is
// waiting on this one is told why nothing is happening yet.
type queuedAttrs struct {
	Held string `json:"held"`
	Why  string `json:"why"`
}

// The queued step's words: fixed, like every other held step.
const (
	heldQueued = "queued"
	whyBusyRun = "another_run"
)

type finishedAttrs struct {
	Outcome         string `json:"outcome"`
	Steps           int    `json:"steps"`
	GenerativeCalls int    `json:"generative_calls"`
	DecisionCalls   int    `json:"decision_calls"`
	MoveCalls       int    `json:"move_calls"`
	// MoveBudget is what the budget had grown to by the end: MaxMoveCalls for
	// a run that never earned an extension, more for one that kept working.
	// Waits is how often the run waited for a page that said it was loading.
	MoveBudget int `json:"move_budget,omitempty"`
	Waits      int `json:"waits,omitempty"`
	// The task's usage: every call it made, generative and decision alike,
	// which is why this event and not browser.move counts towards a trace's
	// total (event.UsageTypes). None when no call was made.
	*event.UsageAttrs
	Downloads int   `json:"downloads,omitempty"`
	Answer    bool  `json:"answer"`
	TookMS    int64 `json:"took_ms"`
	// Rungs is who carried the steps: index 2 the model, 6 a person.
	Rungs [8]int `json:"rungs"`
	// ScreenReads says a page with no text was read off a screenshot; neither
	// the image nor what it showed is ever traced.
	ScreenReads int `json:"screen_reads,omitempty"`
	// URL and Title are where the browser ended up: the same two page-derived
	// values Result carries to the agent, kept on the trace too so a person
	// reading it sees where a run stopped without having to replay it.
	URL   string `json:"url,omitempty"`
	Title string `json:"title,omitempty"`
	// Screenshot says the run returned a picture of the page it ended on. The
	// image itself is never traced.
	Screenshot bool `json:"screenshot"`
}

type blockedAttrs struct {
	Why string `json:"why"`
}

// Run carries out one task. A Go error means the executor itself failed (the
// sidecar is unreachable, a provider call failed, the move model cannot call
// tools); everything the agent should see — blocked, failed, done — comes back
// as a Result.
func (e *Executor) Run(ctx context.Context, t Task) (Result, error) {
	switch {
	case t.Agent == "":
		return Result{}, errors.New("browser: task without an agent")
	case strings.TrimSpace(t.Intent) == "":
		return Result{}, errors.New("browser: task without an intent")
	case t.URL != "" && !isHTTPURL(t.URL):
		return Result{}, errors.New("browser: task URL is not http(s)")
	}
	if m, _ := e.movePair(); !m.Tools {
		return Result{}, fmt.Errorf("browser: the model %q that drives the browser does not support tool calls; "+
			"set tools = true on it, or use one that does", m.Name)
	}

	r := &run{task: t, moveBudget: e.o.MaxMoveCalls, track: newTrack()}
	asked := e.now()
	queued := false
	release, err := e.acquire(ctx, t.Agent, func() {
		queued = true
		e.log(r).Info("browser: waiting for another run of this agent to give the browser back")
		e.emit(ctx, r, event.BrowserStep, queuedAttrs{Held: heldQueued, Why: whyBusyRun})
	})
	if err != nil {
		return Result{}, err
	}
	defer release()

	start := e.now()
	ctx, cancel := context.WithDeadline(ctx, start.Add(e.o.Deadline))
	defer cancel()

	r.started = start
	decider := "chat"
	if e.o.Decider != nil {
		decider = "decision"
	}
	started := startedAttrs{Agent: t.Agent, Detached: t.Detached, Decider: decider}
	if queued {
		ms := start.Sub(asked).Milliseconds()
		started.QueuedMS = &ms
	}
	e.emit(ctx, r, event.BrowserTaskStarted, started)

	res, err := e.execute(ctx, r)
	r.stats.Took = e.now().Sub(start)
	outcome := "error"
	if err == nil {
		res.Stats = r.stats
		res.Downloads = r.downloads
		if res.URL == "" {
			res.URL = r.url
		}
		if res.Title == "" {
			res.Title = r.title
		}
		outcome = string(res.Outcome)
	}
	e.emit(ctx, r, event.BrowserTaskFinished, finishedAttrs{
		Outcome: outcome, Steps: r.stats.Steps, GenerativeCalls: r.stats.GenerativeCall,
		DecisionCalls: r.stats.DecisionCalls, MoveCalls: r.stats.MoveCalls,
		MoveBudget: r.moveBudget, Waits: r.stats.Waits,
		UsageAttrs: r.stats.Usage.Attrs(), Downloads: len(r.downloads), Answer: res.Answer != "",
		TookMS: r.stats.Took.Milliseconds(), Rungs: r.stats.Rungs,
		ScreenReads: r.stats.ScreenReads,
		URL:         res.URL, Title: res.Title,
		Screenshot: len(res.Screenshot) > 0,
	})
	if err != nil {
		return Result{}, err
	}
	return res, nil
}

// execute is Run without the bracketing: open, go where the task said to start,
// then the loop.
//
// Every run opens on a page of its own (proto.OpenRequest.Fresh): the agent
// has one browser and one profile, but where a run starts is never where the
// last one — another session's, or a background task's — left off. A person
// driving the browser keeps it until they hand it back: the tabs they are on
// are not replaced under them.
func (e *Executor) execute(ctx context.Context, r *run) (Result, error) {
	if err := e.waitReleased(ctx, r); err != nil {
		return r.result(OutcomeFailed, notesTime), nil
	}
	if _, err := e.o.Sidecar.Open(ctx, r.task.Agent, proto.OpenRequest{Allow: r.task.Allow, Fresh: true}); err != nil {
		return Result{}, fmt.Errorf("browser: open: %w", err)
	}

	if u := strings.TrimSpace(r.task.URL); isHTTPURL(u) {
		res, err := e.act(ctx, r, proto.Action{Kind: proto.ActNavigate, URL: u})
		if ended(err) {
			return r.result(OutcomeFailed, notesTime), nil
		}
		if err != nil {
			return Result{}, fmt.Errorf("browser: open start url: %w", err)
		}
		if !res.OK {
			if res.Code == proto.ErrNotAllowed {
				e.emitBlocked(ctx, r, whyNotAllowed)
				return r.result(OutcomeBlocked, notesNotAllowed), nil
			}
			return r.result(OutcomeFailed, notesOpenFailed), nil
		}
		r.emptyCheckURL = u
	}
	return e.loop(ctx, r)
}

// acquire serialises runs per agent: one browser, one driver. Waiting honours
// ctx, so a queued task still gives up when its turn never comes. waiting is
// called once, before the first wait, and not at all when the browser is free.
//
// Runs of one agent stay serialised, whichever session they come from: the
// sidecar drives one active tab per agent, and two runs side by side would
// share its profile, its downloads and its takeover lock with no way to tell
// whose is whose. What a queued run gets instead is to say it is queued.
func (e *Executor) acquire(ctx context.Context, agent string, waiting func()) (func(), error) {
	for {
		e.mu.Lock()
		ch, held := e.busy[agent]
		if !held {
			ch = make(chan struct{})
			e.busy[agent] = ch
			e.mu.Unlock()
			return func() {
				e.mu.Lock()
				delete(e.busy, agent)
				e.mu.Unlock()
				close(ch)
			}, nil
		}
		e.mu.Unlock()
		if waiting != nil {
			waiting()
			waiting = nil
		}
		select {
		case <-ch:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
}

// chat is one non-streaming model call without tools: the risk question's
// fallback and the screen read go through it. Neither needs any thinking.
func (e *Executor) chat(ctx context.Context, m provider.Model, p provider.Provider, system string, reserve int, msgs ...provider.Message) (*provider.Response, error) {
	stream, err := p.Chat(ctx, provider.Request{
		Model: m, System: system, Messages: msgs, MaxTokens: reserve, Reasoning: provider.ReasoningNone,
	})
	if err != nil {
		return nil, err
	}
	return provider.Collect(stream, nil)
}

func (e *Executor) now() time.Time { return e.o.Now() }

// sleep waits, or gives up when the run does.
func (e *Executor) sleep(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (e *Executor) emit(ctx context.Context, r *run, t event.Type, attrs any) {
	e.o.Events.Emit(ctx, event.New(t, r.task.TraceID, r.task.SessionID, "", attrs))
}

func (e *Executor) emitBlocked(ctx context.Context, r *run, why string) {
	e.emit(ctx, r, event.BrowserBlocked, blockedAttrs{Why: why})
}

// log carries the agent and the trace, and nothing a page wrote.
func (e *Executor) log(r *run) *slog.Logger {
	return e.o.Logger.With("agent", r.task.Agent, "trace", string(r.task.TraceID))
}
