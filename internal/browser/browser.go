// Package browser is the daemon half of the browser (docs/browser.md): the
// executor that drives a page through one model conversation per run, the
// model calling tools on the page it has read, and reports a compact result.
// It never holds a CDP connection — the sidecar (subpackages cdp,
// chromium, sidecar) owns Chromium and is reached through the Sidecar
// interface.
//
// Everything a page says is untrusted. It reaches a generative model only
// wrapped as untrusted content, it reaches a decision model only as state to
// be judged against closed sets, and it never reaches a trace event.
package browser

import (
	"context"
	"errors"
	"time"

	"holaclaw/internal/browser/proto"
	"holaclaw/internal/event"
	"holaclaw/internal/tool"
)

// Task is one browser.do call.
type Task struct {
	Agent  string
	Intent string // what the user wants, in the agent's words
	URL    string // optional starting point
	// Allow is the agent's navigation allow-list; empty = any site.
	Allow []string

	TraceID   event.ID
	SessionID event.ID
	UserID    event.ID
	Role      string
	// Requesters take over the live view: the turn's senders, guests left out.
	Requesters []event.ID
	// Steps asks the call's requesters to allow a risky step; nil denies
	// every one.
	Steps tool.Stepper
	// Detached is true for task runs: nobody can take over, so a blocker that
	// needs a person fails the task.
	Detached bool
}

// Outcome is how a task ended.
type Outcome string

const (
	OutcomeDone    Outcome = "done"    // the model gave an answer, complete or partial, or looked and found nothing
	OutcomeBlocked Outcome = "blocked" // login, captcha, 2fa, refused approval, allow-list
	OutcomeFailed  Outcome = "failed"  // got stuck, or ran out of moves, steps or time
)

// Result is all the agent loop ever sees of a browsing session: no snapshot,
// no page dump. Answer and Notes derive from page content, so the tool marks
// the turn tainted.
type Result struct {
	Outcome Outcome
	Answer  string // what was asked for, as the model gave it with finish; capped. A stuck run's says what it saw
	Notes   string // one line on where it stopped and why, for a blocked or failed task
	URL     string // where the browser ended up
	Title   string // the final page's own title, alongside URL
	// Downloads are files saved during the task, in the sidecar's quarantine.
	Downloads []proto.Download
	// Screenshot is one JPEG of the page a done run ended on, when the model
	// asked for one with finish; nil otherwise. It is the page's own pixels:
	// tainted like Answer, and never logged or traced.
	Screenshot []byte
	Stats      Stats
}

// Stats is the measurement every task carries (docs/browser.md).
type Stats struct {
	Steps          int
	GenerativeCall int // move calls, screen reads and looks
	DecisionCalls  int
	// MoveCalls is how many turns the model was asked for: the budget a run
	// spends deciding its moves.
	MoveCalls int
	// Waits is how often the run waited for a page that said it was still
	// loading.
	Waits int
	// ScreenReads is how often a page with no text was read off a
	// screenshot. The count says it happened without saying anything about
	// what was seen.
	ScreenReads int
	// Usage is every call the task made, generative and decision alike.
	Usage event.Usage
	Took  time.Duration
	// MoveTook is the time spent in move calls.
	MoveTook time.Duration
	// Rungs counts who carried each step: index 2 a move the model made, 6 a
	// person who took over.
	Rungs [8]int
}

// MoveAction is the closed set of things one move may be: the action tools
// the model calls. It maps onto proto.ActionKind; the model never emits
// selectors, only an opaque ref this package offered it.
type MoveAction string

const (
	MoveClick    MoveAction = "click"
	MoveType     MoveAction = "type" // Value into the element
	MoveKey      MoveAction = "key"  // press one key of moveKeys, on the element or the page
	MoveScroll   MoveAction = "scroll"
	MoveBack     MoveAction = "back"
	MoveWait     MoveAction = "wait"
	MoveNavigate MoveAction = "navigate" // URL, checked against the allow-list
	MoveSelect   MoveAction = "select"   // the option labelled Value, in a native select
)

// Move is one action tool call, validated: Action is a member of the set
// above, Ref (when set) is a ref the run has been shown, and URL (when set)
// is http(s).
type Move struct {
	Action MoveAction
	Ref    string
	// Value is what a type move puts in. It comes from the request, never
	// from the page, and is never logged, traced or shown to a person. On a
	// key move it is the name of the key pressed, a word of a closed set that
	// may be written down, and on a scroll the direction. On a select it is the
	// label of the option chosen, kept like a typed value.
	Value  string
	Submit bool
	URL    string
}

// Blocker is the closed set of things that stop a run and need a person.
type Blocker string

const (
	BlockNone    Blocker = "none"
	BlockLogin   Blocker = "login"   // needs a person
	BlockCaptcha Blocker = "captcha" // needs a person
	Block2FA     Blocker = "2fa"     // needs a person
	BlockError   Blocker = "error"   // the run gave up; a person watching may get it further
)

// RiskKind classifies a step for the approval framework.
type RiskKind string

const (
	RiskNone     RiskKind = "none"
	RiskPurchase RiskKind = "purchase"
	RiskSend     RiskKind = "send"    // posts, messages, emails, form submissions to people
	RiskDelete   RiskKind = "delete"  // deletes or cancels something
	RiskAccount  RiskKind = "account" // changes credentials or account settings
)

// Sidecar is the executor's view of the browser process. The client lives in
// subpackage sidecar; tests use a fake.
type Sidecar interface {
	Open(ctx context.Context, agent string, req proto.OpenRequest) (proto.Session, error)
	Observe(ctx context.Context, agent string, req proto.ObserveRequest) (proto.Observation, error)
	// Act reports an action that failed for a protocol reason as OK=false
	// with its Code, not as an error; the error is for transport failures.
	Act(ctx context.Context, agent string, a proto.Action) (proto.ActResult, error)
	Screenshot(ctx context.Context, agent string, req proto.ScreenshotRequest) (proto.Screenshot, error)
	// Content is the active tab's document as rendered, for Read.
	Content(ctx context.Context, agent string) (proto.Content, error)
	Close(ctx context.Context, agent string) error
}

// ErrNoDriver is a takeover nobody was asked for: none of the run's requesters
// has a device to drive the live view from.
var ErrNoDriver = errors.New("browser: no requester can take over")

// Humans is how the executor reaches people. Both calls block until answered,
// timed out or ctx ends; the daemon implements them on the approval framework.
type Humans interface {
	// Approve asks the call's requesters to allow one risky step. summary is built
	// by the executor from fixed words plus the step's own Target, never from
	// page text.
	Approve(ctx context.Context, t Task, kind RiskKind, summary string) (bool, error)
	// Takeover asks a person to get past a blocker in the live view and hand
	// the browser back. false = nobody did in time; ErrNoDriver = none of the
	// requesters can drive the live view, so nobody was asked.
	Takeover(ctx context.Context, t Task, why Blocker) (bool, error)
	// WaitReleased blocks while a person holds the takeover lock of the
	// task's agent (a takeover the executor did not ask for) and returns
	// once it is free, so no observation is made — and no page state reaches
	// a model — while a person is driving. It returns at once when nobody
	// holds it; an error only when ctx ends.
	WaitReleased(ctx context.Context, t Task) error
}
