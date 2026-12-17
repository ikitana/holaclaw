package browser

// SPIKE: the tool-calling loop. One conversation per run with the move model:
// it calls tools, each call gets a result in fixed words with what changed
// fenced, and only the latest page is kept in full — older pages shrink to a
// line, reading results are cleared once the page moves on, and what the model
// wants to keep it writes down with note. Selected by Options.Converse; the
// old loop stays beside it so the eval can compare the two.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"holaclaw/internal/browser/proto"
	"holaclaw/internal/event"
	"holaclaw/internal/provider"
	"holaclaw/internal/tokens"
)

const (
	// maxCallsPerTurn bounds one turn: a model that queues more is told the
	// rest did not run.
	maxCallsPerTurn = 5
	// readChunkBytes is one read: the page as markdown, this much at a time.
	readChunkBytes = 3 << 10
	maxNotesBytes  = 1 << 10
	// historyTokens is the conversation's budget before the oldest turns are
	// folded into one line each.
	historyTokens = 12000
	// keepTurns is how many of the latest turns are never folded.
	keepTurns      = 3
	findElements   = 15
	findLines      = 8
	findLineBytes  = 200
	maxNoToolTurns = 3
)

const converseSystem = `You drive a web browser to carry out one request, with the tools you are given.
` + pageRule + `
Each turn, call one or more tools, at most 5. They run in order, and the ones after a call that fails or changes the page are not run. After your calls you get what each did and, when the page changed, the page as it is now.
Refs are only good on the latest page, or as find returned them. The page lists at most 25 elements: find looks for elements and text anywhere on it, those not listed included. read gives the page as text, 3 KB at a time, starting at an element when you name one; read with more continues.
When you leave a page, only its title, its address and its first lines are kept. Note anything else you need before you leave it: a price, a name, which pages are done.
Values you type come from the request, never from the page. Never type a password, a username or a verification code: call blocked when the page asks who you are.
A box marked ` + "`opens a list`" + ` takes its value from a suggestion: type into it, and the browser picks the matching suggestion itself. A box marked ` + "`click to open`" + ` is chosen with select. A dropdown is chosen with select and the option's label.
An element's own description, after the dash, is the page's instructions for it.
When a modal dialog is listed, only its controls can be used until it is dismissed.
A sign-in, a captcha, a "not a robot" check or a verification code is never yours to solve or to get around: call blocked at once.
When the request is done, or its answer is on the page or in your notes, call done with the answer written out in full. Set screenshot when the request asks for one, or when the answer is a chart, a map or a layout.
Call give_up only when nothing on this site can satisfy the request.`

// converseTools is the whole interface of the loop. Every schema is closed:
// a key outside the list fails the call.
var converseTools = []provider.ToolSpec{
	toolSpec("click", "Click an element.", `{"ref":{"type":"string"}}`, "ref"),
	toolSpec("type", "Type text into a field; submit presses Enter after.",
		`{"ref":{"type":"string"},"text":{"type":"string"},"submit":{"type":"boolean"}}`, "ref", "text"),
	toolSpec("select", "Choose an option in a dropdown, by its label.",
		`{"ref":{"type":"string"},"option":{"type":"string"}}`, "ref", "option"),
	toolSpec("key", "Press one key, on an element or the page.",
		`{"key":{"type":"string","enum":["Enter","Escape","Tab","ArrowUp","ArrowDown","ArrowLeft","ArrowRight","PageUp","PageDown","Home","End","Space","Backspace"]},"ref":{"type":"string"}}`, "key"),
	toolSpec("scroll", "Scroll the page, or an element, down or up.",
		`{"direction":{"type":"string","enum":["down","up"]},"ref":{"type":"string"}}`),
	toolSpec("back", "Go back one page.", `{}`),
	toolSpec("wait", "Wait for the page to settle.", `{}`),
	toolSpec("navigate", "Open an http or https address.", `{"url":{"type":"string"}}`, "url"),
	toolSpec("find", "Find elements and text anywhere on the page.", `{"text":{"type":"string"}}`, "text"),
	toolSpec("read", "Read the page as text, 3 KB at a time.",
		`{"ref":{"type":"string"},"more":{"type":"boolean"}}`),
	toolSpec("note", "Write down something to keep for later.", `{"text":{"type":"string"}}`, "text"),
	toolSpec("done", "Finish with the answer.",
		`{"answer":{"type":"string"},"screenshot":{"type":"boolean"}}`, "answer"),
	toolSpec("blocked", "A person is needed to get past this page.",
		`{"kind":{"type":"string","enum":["login","captcha","2fa"]}}`, "kind"),
	toolSpec("give_up", "Nothing on this site can satisfy the request.",
		`{"why":{"type":"string","enum":["not_found","not_possible","stuck"]}}`, "why"),
}

func toolSpec(name, desc, props string, required ...string) provider.ToolSpec {
	req, _ := json.Marshal(required)
	if required == nil {
		req = []byte("[]")
	}
	return provider.ToolSpec{
		Name: name, Description: desc,
		Parameters: json.RawMessage(`{"type":"object","properties":` + props +
			`,"required":` + string(req) + `,"additionalProperties":false}`),
	}
}

// entry is one message of the conversation as it is kept: the text it was
// sent with, and what it shrinks to.
type entry struct {
	msg provider.Message
	// page is the full page this message carried; pageStub what it is
	// rendered as once a newer page has arrived.
	page, pageStub string
	// reading marks a find or read result, cleared once the page moved on.
	reading bool
	// at is the page generation the message was written on.
	at int
}

// turn is one assistant message and its tool results, and the one line per
// call a folded turn becomes.
type turn struct {
	entries []entry
	summary []string
}

// conv is the conversation of one run.
type conv struct {
	first    entry
	firstObs proto.Observation
	turns    []turn
	folded   []string
	notes    []string
	pageGen  int
	// obs is every observation the run made, by the generation prefix of its
	// refs: a ref from an older page is found again by role and name.
	obs    map[string]proto.Observation
	visits map[string]int
	// read is the page as markdown, cut by read, and the offset the next
	// read with more starts at.
	readURL string
	readMD  string
	readAt  int
}

// call is one tool call, decoded.
type callArgs struct {
	Ref        string `json:"ref"`
	Text       string `json:"text"`
	Submit     bool   `json:"submit"`
	Option     string `json:"option"`
	Key        string `json:"key"`
	Direction  string `json:"direction"`
	URL        string `json:"url"`
	More       bool   `json:"more"`
	Answer     string `json:"answer"`
	Screenshot bool   `json:"screenshot"`
	Kind       string `json:"kind"`
	Why        string `json:"why"`
}

// converse is the run, in the tool-calling loop.
func (e *Executor) converse(ctx context.Context, r *run) (Result, error) {
	c := &conv{obs: map[string]proto.Observation{}, visits: map[string]int{}}
	defer c.dump(r)
	obs, err := e.observe(ctx, r, Move{}, moveTextBytes, "", 0)
	if ended(err) {
		return r.result(OutcomeFailed, notesTime), nil
	}
	if err != nil {
		return Result{}, fmt.Errorf("browser: observe: %w", err)
	}
	if r.emptyCheckURL != "" && obs.Total == 0 && strings.TrimSpace(obs.Title) == "" {
		return r.result(OutcomeFailed, fmt.Sprintf(emptyPageFmt, r.emptyCheckURL)), nil
	}
	r.emptyCheckURL = ""
	if res, finished, err := e.screenIfThin(ctx, r, obs); err != nil {
		return Result{}, err
	} else if finished {
		return res, nil
	}
	c.saw(obs)
	c.firstObs = obs
	cur := obs
	c.first = entry{msg: provider.TextMessage(provider.RoleUser,
		"request: "+oneLine(r.task.Intent, 4000)+"\n\nthe page:\n"+fencePage(c.pageBlock(cur)))}
	takeovers, noTool := 0, 0

	for {
		if err := ctx.Err(); err != nil {
			if errors.Is(err, context.DeadlineExceeded) {
				return r.result(OutcomeFailed, notesTime), nil
			}
			return Result{}, err
		}
		if r.stats.Steps >= e.o.MaxSteps {
			return r.result(OutcomeFailed, notesSteps), nil
		}
		if e.spent(r) {
			return r.result(OutcomeFailed, outOfBudgetNotes(r)), nil
		}

		resp, err := e.converseCall(ctx, r, c)
		if err != nil {
			return Result{}, fmt.Errorf("browser: move: %w", err)
		}
		if resp == nil || len(resp.ToolCalls) == 0 {
			noTool++
			if noTool >= maxNoToolTurns {
				return r.result(OutcomeFailed, "the model answered without calling a tool"), nil
			}
			text := ""
			if resp != nil {
				text = resp.Text
			}
			c.turns = append(c.turns, turn{
				entries: []entry{
					{msg: provider.TextMessage(provider.RoleAssistant, text), at: c.pageGen},
					{msg: provider.TextMessage(provider.RoleUser, "Call a tool: an action, done, blocked or give_up."), at: c.pageGen},
				},
				summary: []string{"answered without a tool"},
			})
			continue
		}
		noTool = 0

		t := turn{entries: []entry{{msg: provider.Message{
			Role: provider.RoleAssistant, Parts: textParts(resp.Text), ToolCalls: resp.ToolCalls,
		}, at: c.pageGen}}}
		moved := false
		stop := ""
		var traced []Move
		for i, call := range resp.ToolCalls {
			result, reading := "", false
			switch {
			case i >= maxCallsPerTurn:
				result = fmt.Sprintf("not run: at most %d calls a turn", maxCallsPerTurn)
			case stop != "":
				result = "not run: " + stop
			default:
				var a callArgs
				if err := json.Unmarshal([]byte(orEmpty(call.Arguments)), &a); err != nil {
					result, stop = "failed: the arguments are not a JSON object", "a call before it failed"
					break
				}
				out, err := e.converseRun(ctx, r, c, &cur, call.Name, a, &takeovers)
				if err != nil {
					return Result{}, err
				}
				if out.end != nil {
					e.emitConverseMove(ctx, r, c, traced, call.Name)
					return *out.end, nil
				}
				result, reading = out.text, out.reading
				if out.move != nil {
					traced = append(traced, *out.move)
				}
				if out.changed {
					moved = true
				}
				if out.stop != "" {
					stop = out.stop
				}
			}
			t.entries = append(t.entries, entry{msg: provider.Message{
				Role: provider.RoleTool, ToolCallID: call.ID, ToolName: call.Name,
				Parts: textParts(result),
			}, reading: reading, at: c.pageGen})
			t.summary = append(t.summary, call.Name+" "+summaryOf(call.Arguments)+": "+firstLine(result))
		}
		e.emitConverseMove(ctx, r, c, traced, "")
		if moved {
			c.pageGen++
			c.saw(cur)
			c.visits[cur.URL]++
			last := &t.entries[len(t.entries)-1]
			last.page = "\n\nthe page now:\n" + fencePage(c.pageBlock(cur)+c.facts(r, cur))
			last.pageStub = "\n\na page you have left, its first lines kept:\n" + fencePage(pageStub(cur))
			last.at = c.pageGen
		}
		c.turns = append(c.turns, t)
		c.fold()
	}
}

// converseCall is one model call over the conversation as it stands.
func (e *Executor) converseCall(ctx context.Context, r *run, c *conv) (*provider.Response, error) {
	start := e.now()
	defer func() { r.stats.MoveTook += e.now().Sub(start) }()
	r.moveCalls++
	r.stats.MoveCalls++
	model, prov := e.movePair()
	cctx, cancel := context.WithTimeout(ctx, e.o.PlanTimeout)
	defer cancel()
	stream, err := prov.Chat(cctx, provider.Request{
		Model: model, System: converseSystem, Messages: c.messages(), Tools: converseTools,
		MaxTokens: moveReserve, Reasoning: provider.ReasoningLow,
	})
	var resp *provider.Response
	if err == nil {
		resp, err = provider.Collect(stream, nil)
	}
	if err != nil {
		if timedOut(ctx, err) {
			e.log(r).Warn("browser: move call timed out", "timeout", e.o.PlanTimeout)
			return nil, nil
		}
		return nil, err
	}
	r.stats.GenerativeCall++
	r.count(resp.Usage)
	r.lastUsage = event.Call(resp.Usage)
	return resp, nil
}

// emitConverseMove is the browser.move event of one turn.
func (e *Executor) emitConverseMove(ctx context.Context, r *run, c *conv, ms []Move, ending string) {
	e.emit(ctx, r, event.BrowserMove, moveAttrs{
		N: r.moveCalls, Moves: tracedMoves(ms, c.obs[genOf(firstMoveRef(ms))]), Done: ending == "done",
		Blocked: blockedName(ending), UsageAttrs: r.lastUsage.Attrs(),
	})
}

// outcome is what one call came to.
type outcome struct {
	text    string
	reading bool
	changed bool
	stop    string
	move    *Move
	end     *Result
}

// converseRun carries out one call.
func (e *Executor) converseRun(ctx context.Context, r *run, c *conv, cur *proto.Observation, name string, a callArgs, takeovers *int) (outcome, error) {
	switch name {
	case "note":
		text := oneLine(a.Text, 300)
		if text == "" {
			return outcome{text: "failed: nothing to note"}, nil
		}
		c.notes = append(c.notes, text)
		for len(strings.Join(c.notes, "\n")) > maxNotesBytes && len(c.notes) > 1 {
			c.notes = c.notes[1:]
		}
		return outcome{text: "noted"}, nil
	case "find":
		return e.converseFind(ctx, r, c, cur, a.Text)
	case "read":
		return e.converseRead(ctx, r, c, cur, a)
	case "done":
		answer := capAnswer(strings.TrimSpace(a.Answer), e.o.MaxAnswerBytes)
		if answer == "" {
			res, finished, err := e.reach(ctx, r)
			if err != nil {
				return outcome{}, err
			}
			if finished {
				return outcome{end: &res}, nil
			}
			return outcome{text: "failed: no answer could be read off the page; give the answer in done", stop: "done failed"}, nil
		}
		r.extractBy = "model"
		res := r.result(OutcomeDone, "")
		res.Answer = answer
		if a.Screenshot {
			if s := e.shoot(ctx, r, ShotReturn, *cur); s != nil {
				e.emitShot(ctx, r, s, shotAttached)
				res.Screenshot = s.data
			}
		}
		return outcome{end: &res}, nil
	case "give_up":
		why := "stuck"
		switch a.Why {
		case "not_found", "not_possible":
			why = a.Why
		}
		res := r.result(OutcomeFailed, "gave up ("+why+"): ended at "+quote(r.title)+" — "+oneLine(r.url, 300))
		return outcome{end: &res}, nil
	case "blocked":
		why := blockerOf(a.Kind)
		if why == BlockNone {
			return outcome{text: "failed: kind must be login, captcha or 2fa", stop: "a call before it failed"}, nil
		}
		res, cont := e.person(ctx, r, why, takeovers)
		if !cont {
			return outcome{end: &res}, nil
		}
		next, err := e.reobserve(ctx, r, "", 0)
		if ended(err) {
			res := r.result(OutcomeFailed, notesTime)
			return outcome{end: &res}, nil
		}
		if err != nil {
			return outcome{}, err
		}
		*cur = next
		return outcome{text: "a person got the browser past it and handed it back", changed: true, stop: "the page changed"}, nil
	}

	m, problem := moveOf(name, a)
	if problem != "" {
		return outcome{text: "failed: " + problem, stop: "a call before it failed"}, nil
	}
	return e.converseMove(ctx, r, c, cur, m)
}

// moveOf turns an action call into a move, checked against the closed sets.
func moveOf(name string, a callArgs) (Move, string) {
	var m Move
	switch name {
	case "click":
		m = Move{Action: MoveClick, Ref: a.Ref}
	case "type":
		m = Move{Action: MoveType, Ref: a.Ref, Value: a.Text, Submit: a.Submit}
	case "select":
		m = Move{Action: MoveSelect, Ref: a.Ref, Value: a.Option}
	case "key":
		k, ok := keyName(a.Key)
		if !ok {
			return m, "not a key this browser presses"
		}
		m = Move{Action: MoveKey, Ref: a.Ref, Value: k}
	case "scroll":
		m = Move{Action: MoveScroll, Ref: a.Ref, Value: a.Direction}
	case "back":
		m = Move{Action: MoveBack}
	case "wait":
		m = Move{Action: MoveWait}
	case "navigate":
		if !isHTTPURL(strings.TrimSpace(a.URL)) {
			return m, "the address must be http or https"
		}
		m = Move{Action: MoveNavigate, URL: strings.TrimSpace(a.URL)}
	default:
		return m, "there is no tool " + strconv.Quote(oneLine(name, 40))
	}
	if needsElement(m) && m.Ref == "" {
		return m, "a ref is needed: one from the latest page, or from find"
	}
	return m, ""
}

// converseMove carries out one action: the ref found again on the page as it
// is, the risk asked and approved, the action, the page read again, a list
// picked from, and what changed, in fixed words around the page's own.
func (e *Executor) converseMove(ctx context.Context, r *run, c *conv, cur *proto.Observation, m Move) (outcome, error) {
	start := e.now()
	ref := ""
	if m.Ref != "" {
		got, err := e.resolveRef(ctx, r, c, cur, m.Ref)
		if ended(err) {
			res := r.result(OutcomeFailed, notesTime)
			return outcome{end: &res}, nil
		}
		if err != nil {
			return outcome{}, err
		}
		if got == "" {
			return outcome{text: "failed: " + m.Ref + " is not on the page any more; use a ref from the latest page, or find",
				stop: "a call before it failed"}, nil
		}
		ref = got
		m.Ref = got
	}
	b, err := e.bind(ctx, r, m, *cur, nil)
	if err != nil {
		return outcome{}, fmt.Errorf("browser: decide: %w", err)
	}
	if b.Invalid {
		return outcome{text: "not carried out: what it would commit could not be judged", stop: "a call before it failed"}, nil
	}
	if b.Risk != RiskNone {
		ok, err := e.o.Humans.Approve(ctx, r.task, b.Risk, riskSummary(m, b.Risk, ref))
		if err != nil || !ok {
			e.emitBlocked(ctx, r, whyApproval)
			res := r.result(OutcomeBlocked, notesApprovalRefused)
			return outcome{end: &res}, nil
		}
	}

	before := *cur
	action := actionFor(m, ref)
	if m.Action == MoveScroll && m.Value == "up" {
		action.DeltaY = -scrollDelta
	}
	opened := false
	if m.Action == MoveSelect {
		// A native select first: set by its label, as a person choosing in
		// the popup the page cannot see. Anything else is opened and picked
		// from, as before.
		res, code, end := e.converseAct(ctx, r, proto.Action{Kind: proto.ActSelect, Ref: ref, Text: m.Value})
		switch {
		case end != nil:
			return *end, nil
		case code == "":
			return e.converseAfter(ctx, r, c, cur, m, ref, before, res, false, start)
		case code != proto.ErrBadAction:
			return e.actFailed(r, m, code), nil
		}
	}
	if opensRatherThanTakes(m, ref, before) {
		action = proto.Action{Kind: proto.ActClick, Ref: ref}
		opened = true
	} else if action.Submit && answersWithAList(m, ref, before) {
		action.Submit, m.Submit = false, false
	}
	res, code, end := e.converseAct(ctx, r, action)
	if end != nil {
		return *end, nil
	}
	if code != "" {
		return e.actFailed(r, m, code), nil
	}
	return e.converseAfter(ctx, r, c, cur, m, ref, before, res, opened, start)
}

// converseAfter reads the page after an action and says what changed.
func (e *Executor) converseAfter(ctx context.Context, r *run, c *conv, cur *proto.Observation, m Move, ref string, before proto.Observation, res proto.ActResult, opened bool, start time.Time) (outcome, error) {
	after, err := e.reobserve(ctx, r, ref, wideAfter(ref, before, res))
	if ended(err) {
		end := r.result(OutcomeFailed, notesTime)
		return outcome{end: &end}, nil
	}
	if err != nil {
		return outcome{}, err
	}
	fx := effectsOf(m, ref, before, after, opened)
	picks := ""
	clicked := false
	if !fx.busy() && !opened {
		if box, retry := retypeAsClick(m, ref, before, after, res); retry {
			if cres, err := e.act(ctx, r, proto.Action{Kind: proto.ActClick, Ref: box.Ref}); err == nil && cres.OK {
				clicked, opened = true, true
				if next, err := e.reobserve(ctx, r, box.Ref, proto.MaxCandidates); err == nil {
					after = next
					fx = effectsOf(m, ref, before, after, opened)
				}
			}
		}
	}
	effect := ""
	if fx.picking {
		next, _, _, _, worked, err := e.pickFrom(ctx, r, fx.box, before, after, nil)
		if ended(err) {
			end := r.result(OutcomeFailed, notesTime)
			return outcome{end: &end}, nil
		}
		if err != nil {
			return outcome{}, err
		}
		after = next
		if worked {
			effect = effectPicked
			r.progress()
		} else {
			effect = "the box offers suggestions and none was picked for you: click the one the request means"
			if opts := optionsOf(after.Candidates); len(opts) > 0 {
				var b strings.Builder
				for i, o := range opts {
					if i == 10 {
						break
					}
					b.WriteString("  " + renderCandidate(o) + "\n")
				}
				picks = "\nthe suggestions:\n" + fencePage(b.String())
			}
		}
	}
	d := diffOf(before, after)
	*cur = after
	if r.track.cleared(d) || len(d.Changed) > 0 {
		// A field holding something new is a form getting filled in: the
		// model picking a suggestion itself is progress as much as the
		// executor picking it.
		r.progress()
	}
	stop := ""
	switch {
	case effect != "":
	case clicked && d.Nothing:
		effect = effectNotTyped
	case len(res.Downloads) > 0:
		effect = fmt.Sprintf("it saved %d file(s); they come back with your answer", len(res.Downloads))
	case d.Nothing:
		effect = "nothing on the page changed"
	case fx.dialog:
		effect = effectOpenedDialog
	case fx.panel:
		effect = effectOpenedPanel
	default:
		effect = "done"
	}
	if len(res.Downloads) > 0 {
		r.progress()
	}
	switch {
	case picks != "":
		stop = "the box is waiting for a suggestion to be clicked"
	case len(res.Downloads) > 0:
		stop = "a file was saved"
	case d.Nothing || effect == effectNotTyped || strings.HasPrefix(effect, "the box offers"):
		stop = "a call before it changed nothing"
		if c, ok := candidateByRef(before.Candidates, ref); ok {
			r.track.failedOn(c)
		}
	case d.URLTo != "":
		stop = "the page changed to another address"
	case fx.busy():
		stop = "the page put something new in front of it"
	}
	r.stats.Rungs[rungMove]++
	e.emit(ctx, r, event.BrowserStep, stepAttrs{
		N: r.stats.Steps, Action: m.Action, Ref: ref,
		Target: moveTarget(Move{Action: m.Action, Ref: ref, URL: m.URL}, before),
		Opened: opened, Panel: fx.panel, URL: r.stepURL(after.URL), TookMS: e.now().Sub(start).Milliseconds(),
	})
	text := describeMove(m) + ": " + effect
	text += picks
	if len(res.Downloads) > 0 {
		var names []string
		for _, dl := range res.Downloads {
			names = append(names, oneLine(dl.Name, 120))
		}
		text += "\nsaved:\n" + fencePage(strings.Join(names, "\n"))
	}
	if !d.Nothing {
		text += "\nwhat changed:\n" + fencePage(d.render())
	}
	mm := m
	return outcome{text: text, changed: !d.Nothing || fx.picking, stop: stop, move: &mm}, nil
}

// actFailed is an action the browser could not carry out, in fixed words.
func (e *Executor) actFailed(r *run, m Move, code proto.ErrorCode) outcome {
	why := "the browser could not carry it out"
	switch code {
	case proto.ErrStaleRef:
		why = "the element is gone from the page; use a ref from the latest page, or find"
	case proto.ErrBadAction:
		why = "the browser refused it: not an action this element takes"
	case proto.ErrTimeout:
		why = "it timed out"
	}
	return outcome{text: describeMove(m) + ": failed: " + why, stop: "a call before it failed", move: &m}
}

// converseAct sends one action. code is "" when it was carried out, else why
// not; end is set when the failure ends the run: a refused address, or the run
// out of time. A person holding the browser is waited for, and the action
// sent again.
func (e *Executor) converseAct(ctx context.Context, r *run, a proto.Action) (proto.ActResult, proto.ErrorCode, *outcome) {
	for {
		res, err := e.act(ctx, r, a)
		if ended(err) || ctx.Err() != nil {
			end := r.result(OutcomeFailed, notesTime)
			return res, proto.ErrTimeout, &outcome{end: &end}
		}
		code := res.Code
		var pe *proto.Error
		if errors.As(err, &pe) {
			code = pe.Code
		} else if err != nil {
			code = proto.ErrBrowser
		}
		switch {
		case err == nil && res.OK:
			return res, "", nil
		case code == proto.ErrNotAllowed:
			e.emitBlocked(ctx, r, whyNotAllowed)
			end := r.result(OutcomeBlocked, notesNotAllowed)
			return res, code, &outcome{end: &end}
		case code == proto.ErrHeld:
			if e.sleep(ctx, heldPoll) != nil {
				end := r.result(OutcomeFailed, notesTime)
				return res, code, &outcome{end: &end}
			}
			continue
		}
		return res, code, nil
	}
}

// resolveRef finds the element a ref named on the page as it is now: the same
// ref when it is still current, else the one element of that role and name.
// "" is none, or more than one.
func (e *Executor) resolveRef(ctx context.Context, r *run, c *conv, cur *proto.Observation, ref string) (string, error) {
	if _, ok := candidateByRef(cur.Candidates, ref); ok {
		return ref, nil
	}
	old, ok := c.obs[genOf(ref)]
	if !ok {
		return "", nil
	}
	want, ok := candidateByRef(old.Candidates, ref)
	if !ok {
		return "", nil
	}
	if hit, ok := sameElement(cur.Candidates, want); ok {
		return hit.Ref, nil
	}
	next, err := e.observeOnce(ctx, r, Move{Describe: want.Name}, moveTextBytes, "", proto.MaxCandidates)
	if err != nil {
		return "", err
	}
	*cur = next
	c.saw(next)
	if hit, ok := sameElement(next.Candidates, want); ok {
		return hit.Ref, nil
	}
	return "", nil
}

// converseFind looks for text among every element and the page's whole text.
func (e *Executor) converseFind(ctx context.Context, r *run, c *conv, cur *proto.Observation, q string) (outcome, error) {
	q = strings.TrimSpace(q)
	if q == "" {
		return outcome{text: "failed: nothing to find"}, nil
	}
	obs, err := e.observeOnce(ctx, r, Move{Describe: q}, proto.MaxTextBytes, "", proto.MaxCandidates)
	if ended(err) {
		end := r.result(OutcomeFailed, notesTime)
		return outcome{end: &end}, nil
	}
	if err != nil {
		return outcome{}, err
	}
	*cur = obs
	c.saw(obs)
	words := moveHints(Move{Describe: q})
	if len(words) == 0 {
		words = []string{strings.ToLower(q)}
	}
	match := func(s string) bool {
		s = strings.ToLower(s)
		for _, w := range words {
			if strings.Contains(s, w) {
				return true
			}
		}
		return false
	}
	var b strings.Builder
	n := 0
	for _, cand := range obs.Candidates {
		if n < findElements && (match(cand.Name) || match(cand.Value) || match(cand.Description)) {
			b.WriteString("  " + renderCandidate(cand) + "\n")
			n++
		}
	}
	lines := 0
	var text strings.Builder
	for _, l := range strings.Split(obs.Text, "\n") {
		if lines < findLines && match(l) {
			text.WriteString("  " + oneLine(l, findLineBytes) + "\n")
			lines++
		}
	}
	if n == 0 && lines == 0 {
		return outcome{text: "found nothing for " + quote(q), reading: true}, nil
	}
	out := ""
	if n > 0 {
		out += "elements:\n" + b.String()
	}
	if lines > 0 {
		out += "text:\n" + text.String()
	}
	return outcome{text: fmt.Sprintf("found %d elements and %d lines:\n", n, lines) + fencePage(out), reading: true}, nil
}

// converseRead is the page as markdown, readChunkBytes at a time.
func (e *Executor) converseRead(ctx context.Context, r *run, c *conv, cur *proto.Observation, a callArgs) (outcome, error) {
	if e.o.Markdown == nil {
		return outcome{text: "failed: reading is not available"}, nil
	}
	if c.readURL != cur.URL || c.readMD == "" {
		doc, err := e.o.Sidecar.Content(ctx, r.task.Agent)
		if err != nil {
			return outcome{text: "failed: the page could not be read"}, nil
		}
		base, _ := url.Parse(doc.URL)
		c.readURL, c.readMD, c.readAt = cur.URL, e.o.Markdown(doc.HTML, base), 0
	}
	from := 0
	switch {
	case a.Ref != "":
		if old, ok := c.obs[genOf(a.Ref)]; ok {
			if cand, ok := candidateByRef(old.Candidates, a.Ref); ok && cand.Name != "" {
				if i := strings.Index(c.readMD, cand.Name); i >= 0 {
					from = max(0, i-200)
				}
			}
		}
	case a.More:
		from = c.readAt
	}
	if from >= len(c.readMD) {
		return outcome{text: "the end of the page: nothing more to read", reading: true}, nil
	}
	to := min(len(c.readMD), from+readChunkBytes)
	for to < len(c.readMD) && !isRuneStart(c.readMD[to]) {
		to--
	}
	c.readAt = to
	head := fmt.Sprintf("bytes %d to %d of %d", from, to, len(c.readMD))
	if to < len(c.readMD) {
		head += "; read with more continues"
	}
	return outcome{text: head + ":\n" + fencePage(c.readMD[from:to]), reading: true}, nil
}

func isRuneStart(b byte) bool { return b&0xC0 != 0x80 }

// pageBlock is the page as the model is shown it, with the notes.
func (c *conv) pageBlock(o proto.Observation) string {
	s := renderObservation(o)
	if len(c.notes) > 0 {
		s += "\nyour notes:\n  " + strings.Join(c.notes, "\n  ") + "\n"
	}
	return s
}

// facts is what the run knows about where it is going, in fixed words: a page
// it keeps coming back to, an element that keeps failing.
func (c *conv) facts(r *run, o proto.Observation) string {
	var b strings.Builder
	if n := c.visits[o.URL]; n > 1 {
		fmt.Fprintf(&b, "\nthe browser says: you have been on this address %d times.\n", n)
	}
	if r.track.circling() {
		b.WriteString("the browser says: you keep coming back to the same pages; try something different, or give_up.\n")
	}
	if r.track.repeating() {
		b.WriteString("the browser says: the same element failed twice; do not try it again.\n")
	}
	return b.String()
}

func (c *conv) saw(o proto.Observation) {
	if len(o.Candidates) > 0 {
		c.obs[genOf(o.Candidates[0].Ref)] = o
	}
}

// messages is the conversation as it is sent: older pages as one line,
// reading results from before the page moved on cleared, folded turns as one
// line each in the first message.
func (c *conv) messages() []provider.Message {
	first := c.first.msg.Text()
	if c.pageGen > 0 {
		// The first page is in the request's message; once a newer page has
		// arrived it is cleared like any other.
		first = strings.SplitN(first, "\n\nthe page:\n", 2)[0] + "\n\nthe first page, its first lines kept:\n" + fencePage(pageStub(c.firstObs))
	}
	out := []provider.Message{provider.TextMessage(provider.RoleUser, first+foldedTail(c.folded))}
	for _, t := range c.turns {
		for _, en := range t.entries {
			m := en.msg
			text := m.Text()
			if en.reading && en.at < c.pageGen {
				text = "[" + firstLine(text) + " — cleared, the page has changed since]"
			}
			switch {
			case en.page != "" && en.at == c.pageGen:
				text += en.page
			case en.page != "":
				text += en.pageStub
			}
			m.Parts = textParts(text)
			out = append(out, m)
		}
	}
	return out
}

func foldedTail(folded []string) string {
	if len(folded) == 0 {
		return ""
	}
	return "\n\nearlier turns, one line per call:\n  " + strings.Join(folded, "\n  ")
}

// fold folds the oldest turns into one line per call while the conversation
// is over its budget, keeping the latest keepTurns whole.
func (c *conv) fold() {
	for len(c.turns) > keepTurns && c.size() > historyTokens {
		c.folded = append(c.folded, c.turns[0].summary...)
		c.turns = c.turns[1:]
	}
}

func (c *conv) size() int {
	n := 0
	for _, m := range c.messages() {
		n += tokens.Estimate(m.Text())
	}
	return n
}

func textParts(s string) []provider.Part {
	if s == "" {
		return nil
	}
	return []provider.Part{{Text: s}}
}

func firstLine(s string) string {
	return oneLine(strings.SplitN(s, "\n", 2)[0], 160)
}

// summaryOf is a call's arguments for a folded line: the ref or the address,
// never a typed value.
func summaryOf(args string) string {
	var a callArgs
	_ = json.Unmarshal([]byte(orEmpty(args)), &a)
	switch {
	case a.Ref != "":
		return a.Ref
	case a.URL != "":
		return oneLine(a.URL, 120)
	}
	return ""
}

func orEmpty(s string) string {
	if strings.TrimSpace(s) == "" {
		return "{}"
	}
	return s
}

// genOf is the generation prefix of a ref: "g3" of "g3r7".
func genOf(ref string) string {
	if i := strings.IndexByte(ref, 'r'); i > 0 {
		return ref[:i]
	}
	return ""
}

func firstMoveRef(ms []Move) string {
	for _, m := range ms {
		if m.Ref != "" {
			return m.Ref
		}
	}
	return ""
}

func blockedName(ending string) string {
	if ending == "blocked" {
		return ending
	}
	return ""
}

// dump writes the conversation to $HOLACLAW_SPIKE_DUMP/<trace or intent>.txt.
// SPIKE: for reading what the model saw; never in the final version.
func (c *conv) dump(r *run) {
	dir := os.Getenv("HOLACLAW_SPIKE_DUMP")
	if dir == "" {
		return
	}
	var b strings.Builder
	for _, m := range c.messages() {
		fmt.Fprintf(&b, "===== %s %s\n", m.Role, m.ToolName)
		for _, tc := range m.ToolCalls {
			fmt.Fprintf(&b, "  -> %s %s\n", tc.Name, tc.Arguments)
		}
		b.WriteString(m.Text() + "\n")
	}
	name := strings.Map(func(r rune) rune {
		if r >= 'a' && r <= 'z' || r >= '0' && r <= '9' {
			return r
		}
		return '-'
	}, strings.ToLower(oneLine(r.task.Intent, 40)))
	_ = os.WriteFile(filepath.Join(dir, fmt.Sprintf("%s-%d.txt", name, time.Now().UnixNano())), []byte(b.String()), 0o600)
}

// stubBytes is how much of a page's text stays once the page is left: where
// a product page says what it is and what it costs.
const stubBytes = 300

// pageStub is what a page left behind shrinks to. Page content: the caller
// fences it.
func pageStub(o proto.Observation) string {
	return "url: " + oneLine(o.URL, 300) + "\ntitle: " + oneLine(o.Title, proto.MaxNameBytes) +
		"\nit began: " + capAnswer(oneLine(o.Text, stubBytes), stubBytes) + "\n"
}
