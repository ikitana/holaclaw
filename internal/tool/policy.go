package tool

import (
	"context"
	"time"

	"holaclaw/internal/event"
	"holaclaw/internal/provider"
)

// Decision is a policy verdict. Deny always wins.
type Decision string

const (
	Allow Decision = "allow"
	Ask   Decision = "ask"
	Deny  Decision = "deny"
	// Guarded hands the call to the guard: it runs at or above
	// Policy.GuardThreshold and is denied below it, or on a guard error.
	// Without a guard it is a Deny.
	Guarded Decision = "guard"
)

// Classes holds one decision per risk class.
type Classes struct {
	Read, Write, External, Exec Decision
}

// For returns the decision for a risk class (Deny for an unknown class).
func (c Classes) For(r Risk) Decision {
	switch r {
	case RiskRead:
		return c.Read
	case RiskWrite:
		return c.Write
	case RiskExternal:
		return c.External
	case RiskExec:
		return c.Exec
	}
	return Deny
}

// Policy is the static policy of one agent, from agent.toml (docs/security.md).
type Policy struct {
	Default Classes             // owner / admin / user on interactive runs
	Guest   Classes             // origin role guest
	Task    Classes             // detached runs; Ask is treated as Deny without a grant
	Tools   map[string]Decision // per-tool override; can tighten or loosen, but a class Deny still wins
	// ExecAllow lists command prefixes that turn an exec Ask into Allow.
	ExecAllow []string
	// TaintEscalates moves exec / external from Allow to Ask once untrusted
	// content entered the turn.
	TaintEscalates bool
	// GuardMode says what the guard does with an Ask class; "" means
	// GuardRecommend.
	//
	// Deprecated: DEP001, set Guarded on the class instead.
	GuardMode GuardMode
	// GuardThreshold is the score at or above which a call counts as safe;
	// 0 means DefaultGuardThreshold.
	GuardThreshold float64
	// TaintDecayCalls is how many tool calls after untrusted content entered
	// the turn still count as tainted; 0 means DefaultTaintDecayCalls.
	TaintDecayCalls int
}

// GuardMode is the `guard_mode` key: what the guard does with an Ask class.
//
// Deprecated: DEP001, set Guarded on the class instead.
type GuardMode string

// Deprecated: DEP001, set Guarded on the class instead.
const (
	// GuardRecommend: an Ask stays Ask, and the approval carries the verdict.
	GuardRecommend GuardMode = "recommend"
	// GuardAuto: an Ask class of an interactive run is judged as Guarded. A
	// detached run keeps its Ask: only a person's grant answers it.
	GuardAuto GuardMode = "auto"
)

// DefaultGuardThreshold is the score a call needs to count as safe. Measured on
// the 28 synthetic guard cases (2026-09-19, typesafe/jev): risky calls scored
// at most 0.31, benign ones at least 0.74; a non-benign label caps at 0.5.
const DefaultGuardThreshold = 0.7

// DefaultTaintDecayCalls is how many tool calls after untrusted content
// enters the turn still count as tainted, when unconfigured.
const DefaultTaintDecayCalls = 3

// GrantScope is how long an approval lasts.
type GrantScope string

const (
	GrantOnce    GrantScope = "once"    // not persisted
	GrantSession GrantScope = "session" // this session only, for one person
	GrantAlways  GrantScope = "always"  // this agent, any session, for one person
	GrantTask    GrantScope = "task"    // set at task creation, scoped to that task
)

// Grant is a persisted rule that turns Ask into Allow. It never lifts a Deny.
type Grant struct {
	ID        event.ID
	Agent     string
	Tool      string // exact tool name
	Pattern   string // optional argument pattern: for exec, a command prefix; "" = any
	Scope     GrantScope
	SessionID event.ID // GrantSession
	TaskID    event.ID // GrantTask
	UserID    event.ID // GrantSession, GrantAlways: the person it covers
	CreatedBy event.ID
	CreatedAt time.Time
}

// ApprovalStatus of a request. Timeout = deny.
type ApprovalStatus string

const (
	ApprovalPending  ApprovalStatus = "pending"
	ApprovalApproved ApprovalStatus = "approved"
	ApprovalDenied   ApprovalStatus = "denied"
	ApprovalExpired  ApprovalStatus = "expired"
)

// ApprovalKind is what an approval is about: a whole tool call, or one step
// of a running call (Stepper).
type ApprovalKind string

const (
	ApprovalTool ApprovalKind = "tool"
	ApprovalStep ApprovalKind = "step"
)

// AnswerDeny is the answer that denies an approval, beside the grant scopes
// that approve it.
const AnswerDeny = "deny"

// Answers lists the answers an approval of kind k takes. A step never
// becomes a grant, so it takes only once or deny.
func (k ApprovalKind) Answers() []string {
	if k == ApprovalStep {
		return []string{string(GrantOnce), AnswerDeny}
	}
	return []string{string(GrantOnce), string(GrantSession), string(GrantAlways), AnswerDeny}
}

// Approval is a pending or resolved human decision on a tool call, or on one
// step of a running call, persisted in the DB.
type Approval struct {
	ID        event.ID
	Status    ApprovalStatus
	Kind      ApprovalKind // "" reads as ApprovalTool
	TraceID   event.ID
	SessionID event.ID
	Agent     string
	// The call; for a step, the parent call.
	Tool    string
	CallID  string // step only
	Summary string // short, human-readable, secrets-free description of the call
	Args    string // raw JSON, capped; empty for a step
	// StepKind is the step's kind, from its tool's closed set; step only.
	StepKind string
	// Answers are the answers this approval takes (ApprovalKind.Answers),
	// filled in by the store.
	Answers []string
	// The guard's verdict on the call, when it gave one: GuardScore is nil
	// without one.
	GuardScore *float64
	GuardLabel GuardLabel
	// Requesters are the people who asked, the only ones who may answer.
	Requesters []event.ID
	// Resolution.
	Choice     GrantScope // once | session | always (approved only)
	ResolvedBy event.ID
	CreatedAt  time.Time
	ExpiresAt  time.Time
	ResolvedAt *time.Time
}

// Verdict is what a guard says about one call.
type Verdict struct {
	// Score is how safe the call is to run unasked, 0..1. A guard that only
	// knows allow / ask reports 1 / 0.
	Score float64
	// Label is what kind of call it is; "" when the guard gives none.
	Label GuardLabel
	// Usage is what the classifier call cost; nil when no call was answered
	// — a verdict replayed from a cache was not paid for again. A guard that
	// fails after its reply arrived returns the error with a Verdict holding
	// only the Usage.
	Usage *provider.Usage
}

// GuardLabel says what kind of call a guard found. It is a closed set, never
// model text: a label reaches traces, approval prompts and the API, and model
// text could carry injected instructions.
type GuardLabel string

const (
	LabelBenign       GuardLabel = "benign"
	LabelDestructive  GuardLabel = "destructive"
	LabelExfiltration GuardLabel = "exfiltration"
	LabelEscape       GuardLabel = "escape"
	LabelInjection    GuardLabel = "injection"
	// LabelUnparseable is an answer the guard could not read; it scores 0.
	LabelUnparseable GuardLabel = "unparseable"
)

// Valid reports whether l is "" or one of the labels above.
func (l GuardLabel) Valid() bool {
	switch l {
	case "", LabelBenign, LabelDestructive, LabelExfiltration, LabelEscape, LabelInjection, LabelUnparseable:
		return true
	}
	return false
}

// Guard is the optional classifier model. It never sees a Deny; what its
// verdict may change is decided by the gate from the policy, never by the
// guard itself.
type Guard interface {
	Classify(ctx context.Context, c Call, t Tool) (Verdict, error)
}

// Approver requests a human decision and blocks until it is resolved, expires
// or ctx ends. Only the calling session suspends.
type Approver interface {
	Request(ctx context.Context, a Approval) (Approval, error)
}
