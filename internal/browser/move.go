package browser

import (
	"context"
	"encoding/json"
	"errors"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"holaclaw/internal/browser/proto"
	"holaclaw/internal/event"
	"holaclaw/internal/provider"
)

// The tools the move model calls, and what a call is checked against before
// anything reaches the browser. Every schema is closed: a key outside the list
// fails the call. A ref must be one the run has shown the model, a key one of
// moveKeys, a navigate http or https; the allow-list is the sidecar's.

// Tool names. The action tools are the MoveActions; find, read and look look
// at the page without touching it, finish ends the run, and ask_person hands
// the browser to a person.
const (
	toolFind      = "find"
	toolRead      = "read"
	toolLook      = "look"
	toolFinish    = "finish"
	toolAskPerson = "ask_person"
)

// How a finish call says the run went. What is not on the site is an answer
// too: only a run that could not go on failed.
const (
	finishDone     = "done"
	finishNotFound = "not_found"
	finishStuck    = "stuck"
)

var finishOutcomes = []string{finishDone, finishNotFound, finishStuck}

// moveTools is the whole interface of the loop.
var moveTools = []provider.ToolSpec{
	toolSpec(string(MoveClick), "Click an element.", `{"ref":{"type":"string"}}`, "ref"),
	toolSpec(string(MoveType), "Type text into a field, replacing what it holds.",
		`{"ref":{"type":"string"},"text":{"type":"string"},"submit":`+described("boolean", "Press Enter after typing.")+`}`, "ref", "text"),
	toolSpec(string(MoveKey), "Press one key, on an element or on the page.",
		`{"key":{"type":"string","enum":`+jsonList(moveKeys)+`},"ref":{"type":"string"}}`, "key"),
	toolSpec(string(MoveSelect), "Choose an option in a list box. If the element is not a standard list box, it is clicked instead, "+
		"so that you can pick the option from the page in your next turn.",
		`{"ref":{"type":"string"},"option":`+described("string", "The text of the option, as shown on the page.")+`}`, "ref", "option"),
	toolSpec(string(MoveScroll), "Scroll the page, or an element, down or up.",
		`{"direction":{"type":"string","enum":["down","up"]},"ref":{"type":"string"}}`),
	toolSpec(string(MoveBack), "Go back one page.", `{}`),
	toolSpec(string(MoveWait), "Wait for the page to settle.", `{}`),
	toolSpec(string(MoveNavigate), "Open an http or https address.", `{"url":{"type":"string"}}`, "url"),
	toolSpec(toolFind, "Search the whole current page for text and elements. The page you are shown only has a shortlist of its elements "+
		"and part of its text, so use this tool when what you need is not there. Each element found comes with its `ref`, "+
		"which you can use in other tools, such as `click`. Each text match comes with its position. "+
		"To read more text around it, call the `read` tool with that position as `from`.",
		`{"query":`+described("string", "One or more words, written as they would appear on the page. Synonyms are not found. "+
			"Results that match more of the words come first.")+`}`, "query"),
	toolSpec(toolRead, "Read the full text of the current page, 3 KB at a time. Use it when the text you are shown is cut and you need the rest, "+
		"or to read around a text match of the `find` tool. Each result says which part of the text it is, and the position to continue from.",
		"{\"from\":{\"type\":\"integer\",\"minimum\":0,\"description\":\"The position to start reading from. Use one given by the `find` tool "+
			"or by a previous `read` result. Without it, reading starts at the top of the page.\"}}"),
	toolSpec(toolFinish, "End the run and give your answer. Call it when you have what the request asks for, or when you can't get any further. "+
		"A partial answer is better than none.",
		`{"outcome":`+described("string", "`done` when the request is carried out, or when what the pages show is enough to reach a conclusion. "+
			"`not_found` when you looked and what the request asks for is not on the site. `stuck` when you cannot go on.", finishOutcomes...)+
			`,"answer":`+described("string", "The answer, written out in full. If it is partial or a conclusion of yours, "+
			"say what you saw and what you could not find or do. For `not_found`, say where you looked. For `stuck`, say what stopped you.")+
			`,"screenshot":`+described("boolean", "Set it when the request asks for one, or when the answer is a chart, a map or a layout.")+`}`,
		"outcome", "answer"),
	toolSpec(toolAskPerson, "Ask a person to take over the browser when the page needs a sign-in, a captcha or a verification code. "+
		"If they solve it, you continue from the page they leave.",
		`{"kind":`+described("string", "`login` for a sign-in, `captcha` for a captcha or a \"not a robot\" check, `2fa` for a verification code.",
			"login", "captcha", "2fa")+`}`, "kind"),
}

// lookTool is offered only to a run with a model that can look at a
// screenshot (Executor.reader).
var lookTool = toolSpec(toolLook, "Take a screenshot of the current page and ask a question about it. Use it for what the elements and the text "+
	"can't tell you, such as a chart, an icon without a name or text inside an image. You get a short written answer, not the image. "+
	"Call it last in your turn, because any calls after it are not run.",
	`{"question":`+described("string", "What you want to know from the screenshot.")+
		`,"ref":`+described("string", "An element to zoom in on. The screenshot then shows only that element, enlarged. Use it for small text or details.")+`}`,
	"question")

// described is the schema of an argument that needs more than its name: a
// description, and the values it takes when they are a closed set.
func described(kind, desc string, values ...string) string {
	b, _ := json.Marshal(struct {
		Type string   `json:"type"`
		Desc string   `json:"description"`
		Enum []string `json:"enum,omitempty"`
	}{kind, desc, values}) // strings always marshal
	return string(b)
}

// tools is the interface of one executor's loop: moveTools, and look when
// there is a model to look with.
func (e *Executor) tools() []provider.ToolSpec {
	if _, _, ok := e.reader(); !ok {
		return moveTools
	}
	return append(slices.Clone(moveTools), lookTool)
}

// system is the brief that goes with tools.
func (e *Executor) system() string {
	if _, _, ok := e.reader(); !ok {
		return moveSystem
	}
	return moveSystemLook
}

func toolSpec(name, desc, props string, required ...string) provider.ToolSpec {
	return provider.ToolSpec{
		Name: name, Description: desc,
		Parameters: json.RawMessage(`{"type":"object","properties":` + props +
			`,"required":` + jsonList(required) + `,"additionalProperties":false}`),
	}
}

func jsonList(s []string) string {
	if len(s) == 0 {
		return "[]"
	}
	b, _ := json.Marshal(s) // a []string always marshals
	return string(b)
}

// callArgs is every argument a tool takes, decoded from one call.
type callArgs struct {
	Ref        string `json:"ref"`
	Text       string `json:"text"`
	Submit     bool   `json:"submit"`
	Option     string `json:"option"`
	Key        string `json:"key"`
	Direction  string `json:"direction"`
	URL        string `json:"url"`
	Query      string `json:"query"`
	Question   string `json:"question"`
	From       int    `json:"from"`
	Outcome    string `json:"outcome"`
	Answer     string `json:"answer"`
	Screenshot bool   `json:"screenshot"`
	Kind       string `json:"kind"`
}

// argsOf decodes a call's arguments. An empty string is an empty object: a
// tool without parameters is often called with none. A key no tool has fails
// the call, as the closed schemas say. A key of another tool is ignored.
func argsOf(raw string) (callArgs, error) {
	var a callArgs
	if strings.TrimSpace(raw) == "" {
		return a, nil
	}
	dec := json.NewDecoder(strings.NewReader(raw))
	dec.DisallowUnknownFields()
	return a, dec.Decode(&a)
}

// moveOf turns an action call into a move, checked against the closed sets.
// The problem is quoted back to the model, in fixed words.
func moveOf(name string, a callArgs) (Move, string) {
	var m Move
	switch MoveAction(name) {
	case MoveClick:
		m = Move{Action: MoveClick, Ref: strings.TrimSpace(a.Ref)}
	case MoveType:
		m = Move{Action: MoveType, Ref: strings.TrimSpace(a.Ref), Value: a.Text, Submit: a.Submit}
	case MoveSelect:
		m = Move{Action: MoveSelect, Ref: strings.TrimSpace(a.Ref), Value: strings.TrimSpace(a.Option)}
	case MoveKey:
		// A key press is a word of a closed set, not text: the canonical
		// spelling is what survives, so nothing the page or the model wrote
		// reaches the browser as it was written.
		k, ok := keyName(a.Key)
		if !ok {
			return m, "not a key this browser presses"
		}
		m = Move{Action: MoveKey, Ref: strings.TrimSpace(a.Ref), Value: k}
	case MoveScroll:
		m = Move{Action: MoveScroll, Ref: strings.TrimSpace(a.Ref), Value: "down"}
		if a.Direction == "up" {
			m.Value = "up"
		}
	case MoveBack:
		m = Move{Action: MoveBack}
	case MoveWait:
		m = Move{Action: MoveWait}
	case MoveNavigate:
		// The allow-list itself is the sidecar's, enforced on every navigation
		// and redirect; the scheme is the only thing checked here.
		u := strings.TrimSpace(a.URL)
		if !isHTTPURL(u) {
			return m, "the address must be http or https"
		}
		m = Move{Action: MoveNavigate, URL: u}
	default:
		return m, "there is no tool " + strconv.Quote(oneLine(name, 40))
	}
	if needsElement(m) && m.Ref == "" {
		return m, "a ref from the latest page is needed"
	}
	if m.Action == MoveType && m.Value == "" {
		return m, "there is nothing to type"
	}
	if m.Action == MoveSelect && m.Value == "" {
		return m, "an option to choose is needed"
	}
	return m, ""
}

// moveKeys is the closed set of keys a move may press: the ones a page's own
// instructions ever name — a date field that says to use the arrow keys, a
// panel that closes on Escape. A key move carries no text and never a typed
// value, which is what makes the key itself safe to write down.
var moveKeys = []string{
	"Enter", "Escape", "Tab", "ArrowUp", "ArrowDown", "ArrowLeft", "ArrowRight",
	"PageUp", "PageDown", "Home", "End", "Space", "Backspace",
}

// keyName maps what a call wrote onto one of the set, ignoring case. Anything
// outside it is no key at all.
func keyName(s string) (string, bool) {
	s = strings.TrimSpace(s)
	for _, k := range moveKeys {
		if strings.EqualFold(k, s) {
			return k, true
		}
	}
	return "", false
}

// blockerOf reads an ask_person call's kind: anything outside the set is no
// blocker, which the call is told.
func blockerOf(s string) Blocker {
	switch Blocker(strings.ToLower(strings.TrimSpace(s))) {
	case BlockLogin:
		return BlockLogin
	case BlockCaptcha:
		return BlockCaptcha
	case Block2FA:
		return Block2FA
	}
	return BlockNone
}

// needsElement reports whether a move acts on one element and cannot be
// carried out without it.
func needsElement(m Move) bool {
	return m.Action == MoveClick || m.Action == MoveType || m.Action == MoveSelect
}

// actionFor maps one move and the ref it was resolved to onto the closed
// action set of the sidecar.
func actionFor(m Move, ref string) proto.Action {
	switch m.Action {
	case MoveNavigate:
		return proto.Action{Kind: proto.ActNavigate, URL: m.URL}
	case MoveType:
		return proto.Action{Kind: proto.ActType, Ref: ref, Text: m.Value, Clear: true, Submit: m.Submit}
	case MoveKey:
		// The value of a key move is the key's name, already checked against
		// moveKeys: it is a key press and never characters.
		return proto.Action{Kind: proto.ActKey, Ref: ref, Key: m.Value}
	case MoveScroll:
		dy := scrollDelta
		if m.Value == "up" {
			dy = -scrollDelta
		}
		return proto.Action{Kind: proto.ActScroll, Ref: ref, DeltaY: dy}
	case MoveSelect:
		return proto.Action{Kind: proto.ActSelect, Ref: ref, Text: m.Value}
	case MoveBack:
		return proto.Action{Kind: proto.ActBack}
	case MoveWait:
		return proto.Action{Kind: proto.ActWait}
	}
	return proto.Action{Kind: proto.ActClick, Ref: ref}
}

// hintsOf are the words the sidecar ranks candidates by: a find's query, or an
// element's name when a stale ref is looked for on a fresh observation.
func hintsOf(name string) []string {
	out := make([]string, 0, 8)
	for _, w := range strings.Fields(strings.ToLower(name)) {
		w = strings.Trim(w, `.,:;"'()[]{}!?`)
		if len(w) < 3 || isStopWord(w) {
			continue
		}
		out = append(out, w)
		if len(out) == cap(out) {
			break
		}
	}
	return out
}

func isStopWord(w string) bool {
	switch w {
	case "the", "and", "for", "with", "into", "that", "this", "your", "from":
		return true
	}
	return false
}

// moveAttrs is the browser.move event: one turn, the tool calls the model made
// in it and the elements they named. The names are page-derived on purpose,
// like the final title and URL: a person reading a trace has to be able to see
// what the browser did. A typed value and the answer never appear: not here,
// not in a log line, not in an approval.
type moveAttrs struct {
	N       int          `json:"n"`
	Calls   []calledAttr `json:"calls,omitempty"`
	Done    bool         `json:"done"`
	Blocked string       `json:"blocked,omitempty"`
	GaveUp  bool         `json:"gave_up,omitempty"`
	// NotRun counts the calls the turn did not carry out: past the limit, or
	// after one that failed or changed the page.
	NotRun int `json:"not_run,omitempty"`
	// Checks counts the obstacle questions the turn's calls asked.
	Checks int   `json:"checks,omitempty"`
	TookMS int64 `json:"took_ms"`
	// The call's usage, cached tokens included. It is already in the task's
	// browser.task.finished, which is the event a trace's total counts.
	*event.UsageAttrs
}

// calledAttr is one tool call in the trace: the tool, what it acted on, and
// the answer to the obstacle question it asked, one of obstacles. Never what
// it typed.
type calledAttr struct {
	Tool     string `json:"tool"`
	Target   string `json:"target,omitempty"`
	Obstacle string `json:"obstacle,omitempty"`
}

// moveTarget is what a move acts on in one short string: the ref and the
// element's name when the ref is one of the page's, and the URL for a
// navigate.
func moveTarget(m Move, obs proto.Observation) string {
	if m.Action == MoveNavigate {
		return oneLine(m.URL, 300)
	}
	if m.Ref != "" {
		if c, ok := candidateByRef(obs.Candidates, m.Ref); ok && c.Name != "" {
			return m.Ref + " " + quote(c.Name)
		}
	}
	return m.Ref
}

// movePair is the model and provider the move call uses: the `plan` role when
// it is wired, the `chat` role otherwise (docs/browser.md).
func (e *Executor) movePair() (provider.Model, provider.Provider) {
	if e.o.Plan != nil {
		return e.o.PlanModel, e.o.Plan
	}
	return e.o.ChatModel, e.o.Chat
}

// timedOut reports whether err is a call's own timeout firing, as opposed to
// the run's deadline or the caller going away — those are real failures.
func timedOut(ctx context.Context, err error) bool {
	return errors.Is(err, context.DeadlineExceeded) && ctx.Err() == nil
}

// isHTTPURL is the only scheme check the executor makes; the allow-list is
// enforced in the sidecar, on every navigation and redirect.
func isHTTPURL(s string) bool {
	u, err := url.Parse(strings.TrimSpace(s))
	return err == nil && (u.Scheme == "http" || u.Scheme == "https") && u.Host != ""
}
