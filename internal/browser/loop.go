package browser

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"holaclaw/internal/browser/proto"
	"holaclaw/internal/event"
	"holaclaw/internal/provider"
	"holaclaw/internal/tokens"
)

// The loop (docs/browser.md §4): one conversation per run with the move
// model. The model is shown the request and the page, and calls tools: up to
// maxCallsPerTurn a turn, carried out in order. Each call gets a result in
// fixed words that says what it did, with what changed fenced, and when the
// page changed the turn ends with the page as it is now. The model ends the run
// itself, with finish, or asks for a person with ask_person.
//
// The conversation grows at its end, so the provider can cache its prefix
// until the first fold, and it stays small: only the latest page is kept in
// full, an older one shrinks to a stub of its title, address and first
// stubBytes of text, what find, read and look returned is dropped once the
// page changes, and past historyTokens the oldest turns fold into one line
// per call and the start of the model's note.

const (
	// maxCallsPerTurn bounds one turn: a model that calls more is told the
	// rest did not run.
	maxCallsPerTurn = 5
	// historyTokens is the conversation's budget before the oldest turns are
	// folded into one line each, and keepTurns how many of the latest turns
	// are never folded.
	historyTokens = 12000
	keepTurns     = 3
	// stubBytes is how much of a page's text stays once the page is left:
	// where a product page says what it is and what it costs.
	stubBytes = 300
	// maxNoToolTurns is how many turns in a row may come back without a tool
	// call: the first is answered with a nudge, the second ends the run.
	maxNoToolTurns = 2
	// maxSuggestions is how many of a box's suggestions a tool result lists.
	maxSuggestions = 10
	// A find lists at most findElements elements and findLines lines of
	// text, each cut at findLineBytes.
	findElements  = 15
	findLines     = 8
	findLineBytes = 200
	// readBytes is one read of the page as markdown.
	readBytes = 3 << 10
)

// Why the calls after one were not run, in fixed words.
const (
	stopFailed  = "a call before it failed"
	stopNothing = "a call before it changed nothing"
	stopPage    = "the page changed"
	stopFront   = "the page put something in front of it"
	stopPick    = "the box is waiting for a suggestion to be clicked"
	stopUnseen  = "the page changed in this turn; look at it before you end the run"
	stopLooked  = "a look before it answered: act on what it says"
)

// maxFoldedNote is how much of what the model wrote in a turn its folded line
// keeps.
const maxFoldedNote = 300

// ends reports whether a tool ends the run, or stops it to ask for a person.
func ends(name string) bool {
	return name == toolFinish || name == toolAskPerson
}

// entry is one message of the conversation as it is kept: the message, and
// the page it carried with what that page shrinks to once a newer one has
// arrived.
type entry struct {
	msg        provider.Message
	page, stub string
	// gen is the page generation the page was shown at.
	gen int
	// pageBound marks a find, read or look result, bound to the page it was
	// made on, and boundGen that page's generation: it is dropped once a
	// newer page has been shown.
	pageBound bool
	boundGen  int
	// left is how many turns the model had left when it was sent this.
	left string
}

// turn is one assistant message and its tool results, and the line per call
// a folded turn becomes.
type turn struct {
	entries []entry
	summary []string
}

// conv is the conversation of one run.
type conv struct {
	// request is the first message without its page, first that page.
	request string
	first   entry
	turns   []turn
	folded  []string
	// gen is the generation of the page the model was last shown: bumped
	// every time the page changed.
	gen int
	// known is every element the model has been shown, by ref: a ref from an
	// older page is found again on the page as it is by role and name.
	known map[string]proto.Candidate
	// ambiguous is the refs whose role and name were not unique on the page
	// they were shown on: one of three "Delete" buttons is not found again by
	// its name, whatever the page holds now.
	ambiguous map[string]bool
	// refs is the refs of the page last shown, in order.
	refs string
	// budget is the conversation's token budget before it folds.
	budget int
	// md is the page at mdURL as markdown, which find searches and read cuts,
	// so the places one gives are the other's. mdOK says it is the page's
	// still: it holds across finds and reads, and any other call ends it. A
	// page with no text has an empty md. mdCut is a document the browser could
	// not read whole.
	md, mdURL   string
	mdOK, mdCut bool
}

// refsOf is a page's refs in order, compared with the ones last shown.
func refsOf(o proto.Observation) string {
	var b strings.Builder
	for _, c := range o.Candidates {
		b.WriteString(c.Ref + " ")
	}
	return b.String()
}

func newConv(intent string, budget int) *conv {
	return &conv{
		request: "request: " + oneLine(intent, 4000), known: map[string]proto.Candidate{},
		ambiguous: map[string]bool{}, budget: budget,
	}
}

// historyBudget is how many tokens the conversation may grow to before it
// folds: historyTokens, or less for a model whose context window is smaller
// than that plus the reply, the brief and the tools. Never under a quarter of
// historyTokens: a run has to hold at least a page.
func historyBudget(m provider.Model, tools []provider.ToolSpec) int {
	if m.Context <= 0 {
		return historyTokens
	}
	fixed := moveReserve + tokens.Estimate(moveSystem)
	for _, t := range tools {
		fixed += tokens.Estimate(t.Name + t.Description + string(t.Parameters))
	}
	return max(min(historyTokens, m.Context-fixed), historyTokens/4)
}

// show books a page as the one the model is shown now, and returns it and its
// stub as the model reads them. screen is what a screen read of it found, ""
// for none.
func (c *conv) show(r *run, o proto.Observation, screen string) (page, stub string) {
	c.learn(o)
	c.refs = refsOf(o)
	block := renderObservation(o)
	if screen != "" {
		block += "read off the screen:\n" + screen + "\n"
	}
	page = fencePage(block)
	if r.track.circling() {
		// What the run knows about where it is going, in fixed words.
		page += "\n" + saysCircling
	}
	stub = fencePage(pageStub(o))
	return page, stub
}

// learn books the elements of an observation whose refs the model is given:
// once the page has moved on, a ref of one is found again by role and name.
func (c *conv) learn(o proto.Observation) {
	seen := map[string]int{}
	for _, cand := range o.Candidates {
		seen[elementKey(cand)]++
	}
	for _, cand := range o.Candidates {
		c.known[cand.Ref] = cand
		if seen[elementKey(cand)] > 1 {
			c.ambiguous[cand.Ref] = true
		}
	}
}

// The run's own facts about itself, as the model is told them.
const (
	saysCircling    = "the browser says: you keep coming back to the same pages; try something different, or call `finish`."
	saysMoreTurns   = "turns left: 1, and more after it while you keep getting somewhere"
	saysLastTurn    = "turns left: 1. This is the last turn, call `finish` now and nothing else, with what you have."
	saysFailedTwice = "the browser says: this element has failed twice; do not try it again."
)

// pageStub is what a page left behind shrinks to. Page content: the caller
// fences it.
func pageStub(o proto.Observation) string {
	return "url: " + oneLine(o.URL, 300) + "\ntitle: " + oneLine(o.Title, proto.MaxNameBytes) +
		"\nit began: " + capAnswer(oneLine(o.Text, stubBytes), stubBytes) + "\n"
}

// messages is the conversation as it is sent: older pages as stubs, folded
// turns as one line per call in the first message.
func (c *conv) messages() []provider.Message {
	first := c.request + "\n\n"
	if c.first.gen == c.gen {
		first += "the page:\n" + c.first.page
	} else {
		first += "the first page, its first lines kept:\n" + c.first.stub
	}
	if len(c.folded) > 0 {
		first += "\n\nearlier turns, one line per call:\n" + fencePage(strings.Join(c.folded, "\n"))
	}
	first += "\n\n" + c.first.left
	out := []provider.Message{provider.TextMessage(provider.RoleUser, first)}
	for _, t := range c.turns {
		for _, en := range t.entries {
			m := en.msg
			if en.pageBound && en.boundGen != c.gen {
				// What a find, read or look returned is the page's as it was.
				m.Parts = textParts("dropped: the page has changed since this " + m.ToolName)
			}
			if en.page != "" {
				text := m.Text()
				if en.gen == c.gen {
					text += "\n\nthe page now:\n" + en.page
				} else {
					text += "\n\na page you have left, its first lines kept:\n" + en.stub
				}
				m.Parts = textParts(text)
			}
			if en.left != "" {
				m.Parts = textParts(m.Text() + "\n\n" + en.left)
			}
			out = append(out, m)
		}
	}
	return out
}

// fold folds the oldest turns into one line per call while the conversation
// is over its budget, keeping the latest keepTurns whole. The turn that
// carries the page as it is now is never folded: it is the page the model
// acts on.
func (c *conv) fold() {
	for len(c.turns) > keepTurns && c.size() > c.budget {
		if c.holdsPage(c.turns[0]) {
			return
		}
		c.folded = append(c.folded, c.turns[0].summary...)
		c.turns = c.turns[1:]
	}
}

// tell puts how many turns are left at the end of the conversation. It stays
// there when newer messages follow, so that a prompt cache holds.
func (c *conv) tell(left string) {
	last := &c.first
	if n := len(c.turns); n > 0 {
		last = &c.turns[n-1].entries[len(c.turns[n-1].entries)-1]
	}
	last.left = left
}

func (c *conv) holdsPage(t turn) bool {
	for _, en := range t.entries {
		if en.page != "" && en.gen == c.gen {
			return true
		}
	}
	return false
}

// size is the conversation's estimated tokens, tool calls included.
func (c *conv) size() int {
	n := 0
	for _, m := range c.messages() {
		n += tokens.Estimate(m.Text())
		for _, tc := range m.ToolCalls {
			n += tokens.Estimate(tc.Name + tc.Arguments)
		}
	}
	return n
}

func textParts(s string) []provider.Part {
	if s == "" {
		return nil
	}
	return []provider.Part{{Text: s}}
}

// loop is the run, from the first observation to the call that ends it.
func (e *Executor) loop(ctx context.Context, r *run) (Result, error) {
	cur, err := e.observe(ctx, r, "", 0)
	if ended(err) {
		return r.result(OutcomeFailed, notesTime), nil
	}
	if err != nil {
		return Result{}, fmt.Errorf("browser: observe: %w", err)
	}
	// A start URL — one the agent may well have constructed — that rendered
	// nothing at all is a fail-fast, not a page to spend a budget on.
	if r.emptyCheckURL != "" && cur.Total == 0 && strings.TrimSpace(cur.Title) == "" {
		return r.result(OutcomeFailed, fmt.Sprintf(emptyPageFmt, r.emptyCheckURL)), nil
	}
	r.emptyCheckURL = ""

	model, _ := e.movePair()
	c := newConv(r.task.Intent, historyBudget(model, e.tools()))
	c.first.page, c.first.stub = c.show(r, cur, e.screenRead(ctx, r, cur))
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
		c.tell(e.turnsLeft(r))

		start := e.now()
		resp, err := e.moveCall(ctx, r, c)
		if err != nil {
			if errors.Is(ctx.Err(), context.DeadlineExceeded) {
				return r.result(OutcomeFailed, notesTime), nil
			}
			return Result{}, fmt.Errorf("browser: move: %w", err)
		}
		ev := moveAttrs{N: r.moveCalls, TookMS: e.now().Sub(start).Milliseconds()}
		if resp != nil {
			ev.UsageAttrs = event.Call(resp.Usage).Attrs()
		}
		// A turn cut off at the reply limit is not carried out: its last call
		// may be half an answer or half a message, repaired into valid JSON.
		cut := resp != nil && resp.Finish == provider.FinishLength
		if resp == nil || len(resp.ToolCalls) == 0 || cut {
			// A turn without a tool call is answered once with a nudge; a
			// second in a row is a model that will not drive the browser, or
			// one that does not answer in time.
			e.emit(ctx, r, event.BrowserMove, ev)
			noTool++
			if noTool >= maxNoToolTurns {
				if resp == nil {
					return r.result(OutcomeFailed, notesNoAnswer), nil
				}
				return r.result(OutcomeFailed, notesNoTool), nil
			}
			var t turn
			nudge := noToolNudge
			if cut {
				nudge = cutNudge
			} else if resp != nil && strings.TrimSpace(resp.Text) != "" {
				t.entries = append(t.entries, entry{msg: provider.TextMessage(provider.RoleAssistant, resp.Text)})
			}
			t.entries = append(t.entries, entry{msg: provider.TextMessage(provider.RoleUser, nudge)})
			t.summary = []string{"called no tool"}
			c.turns = append(c.turns, t)
			continue
		}
		noTool = 0

		t := turn{entries: []entry{{msg: provider.Message{
			Role: provider.RoleAssistant, Parts: textParts(resp.Text), ToolCalls: resp.ToolCalls,
		}}}}
		moved, stop := false, ""
		// changedAt is the entry of the last call that changed the page, -1 for none.
		changedAt := -1
		for i, tc := range resp.ToolCalls {
			var out callOut
			switch {
			case i >= maxCallsPerTurn:
				out.text = fmt.Sprintf("not run: at most %d calls a turn", maxCallsPerTurn)
				ev.NotRun++
			case stop != "":
				out.text = "not run: " + stop
				ev.NotRun++
			case moved && ends(tc.Name):
				// The run is not ended on a page the model has not seen: an
				// error the click put on it, a field it marked invalid.
				out.text = "not run: " + stopUnseen
				ev.NotRun++
			default:
				out, err = e.call(ctx, r, c, &cur, tc, &takeovers)
				if err != nil {
					e.emit(ctx, r, event.BrowserMove, ev)
					if errors.Is(ctx.Err(), context.DeadlineExceeded) {
						return r.result(OutcomeFailed, notesTime), nil
					}
					return Result{}, err
				}
				ev.Calls = append(ev.Calls, out.traced)
				if out.checked {
					ev.Checks++
				}
				if out.end != nil {
					switch tc.Name {
					case toolFinish:
						ev.Done = out.end.Outcome == OutcomeDone
						ev.GaveUp = !ev.Done
					case toolAskPerson:
						ev.Blocked = string(blockerOf(out.args.Kind))
					}
					e.emit(ctx, r, event.BrowserMove, ev)
					return *out.end, nil
				}
				moved = moved || out.changed
				if out.stop != "" {
					stop = out.stop
				}
			}
			t.entries = append(t.entries, entry{msg: provider.Message{
				Role: provider.RoleTool, ToolCallID: tc.ID, ToolName: tc.Name, Parts: textParts(out.text),
			}, pageBound: out.pageBound, boundGen: c.gen})
			if out.changed {
				changedAt = len(t.entries) - 1
			}
			if tc.Name != toolFind && tc.Name != toolRead && tc.Name != toolLook {
				// An action can change far down the page what the shortlist
				// and its excerpt do not show: the next find or read reads
				// the page as it is now.
				c.mdOK = false
			}
			t.summary = append(t.summary, e.summaryOf(tc.Name, out)+": "+firstLine(out.text))
		}
		if note := oneLine(resp.Text, maxFoldedNote); note != "" {
			// What the model wrote down is what it was told to keep: a folded
			// turn keeps it too.
			t.summary = append(t.summary, "your note: "+note)
		}
		e.emit(ctx, r, event.BrowserMove, ev)
		// The page is shown again when it changed, and when the refs the
		// model holds are not the page's any more: an element the page drew
		// again has a new one, and a ref that cannot be matched by name is one
		// the model can only replace from a fresh page. The page shown is the
		// latest read no hints ranked: a find's read gave the model its refs
		// in the find's result, and its order is the find's, not the page's.
		shown := cur
		if r.ranked {
			shown = r.plain
		}
		if moved || refsOf(shown) != c.refs {
			old := c.gen
			c.gen++
			last := &t.entries[len(t.entries)-1]
			last.page, last.stub = c.show(r, shown, e.screenRead(ctx, r, shown))
			last.gen = c.gen
			// What this turn found or read after its last change is a look at
			// the page it ends on, and is kept with it. When nothing changed,
			// so is what earlier turns found or read on it.
			for i := changedAt + 1; i < len(t.entries); i++ {
				if t.entries[i].pageBound {
					t.entries[i].boundGen = c.gen
				}
			}
			for i := range c.turns {
				for j := range c.turns[i].entries {
					if en := &c.turns[i].entries[j]; !moved && en.pageBound && en.boundGen == old {
						en.boundGen = c.gen
					}
				}
			}
		}
		c.turns = append(c.turns, t)
		c.fold()
	}
}

// moveCall is one turn of the conversation, bounded by its own timeout: a route
// that hangs costs the turn and not the whole run. A nil response is a turn
// that timed out.
func (e *Executor) moveCall(ctx context.Context, r *run, c *conv) (*provider.Response, error) {
	start := e.now()
	defer func() { r.stats.MoveTook += e.now().Sub(start) }()
	r.moveCalls++
	r.stats.MoveCalls++
	model, prov := e.movePair()
	cctx, cancel := context.WithTimeout(ctx, e.o.PlanTimeout)
	defer cancel()
	stream, err := prov.Chat(cctx, provider.Request{
		Model: model, System: moveSystem, Messages: c.messages(), Tools: e.tools(),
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
	return resp, nil
}

// callOut is what one tool call came to.
type callOut struct {
	// text is the tool result the model reads.
	text string
	// changed says the page changed: it is shown again at the end of the turn.
	changed bool
	// stop is why the calls after this one are not run, "" when they are.
	stop string
	// pageBound says the result is a find's, a read's or a look's: page
	// content that is dropped once the page changes.
	pageBound bool
	// end is the run's result when the call ended it.
	end *Result
	// traced is the call as the browser.move event carries it, args the
	// arguments it was made with, and move the action it was, if any.
	traced calledAttr
	args   callArgs
	move   Move
	// checked says the call asked the obstacle question.
	checked bool
}

// call carries out one tool call.
func (e *Executor) call(ctx context.Context, r *run, c *conv, cur *proto.Observation, tc provider.ToolCall, takeovers *int) (callOut, error) {
	out := callOut{traced: calledAttr{Tool: e.toolWord(tc.Name)}}
	a, err := argsOf(tc.Arguments)
	if err != nil {
		out.text, out.stop = "failed: the arguments are not a JSON object of this tool's parameters", stopFailed
		return out, nil
	}
	out.args = a
	switch tc.Name {
	case toolFinish:
		outcome := strings.TrimSpace(a.Outcome)
		if !slices.Contains(finishOutcomes, outcome) {
			out.text, out.stop = "failed: outcome must be "+strings.Join(finishOutcomes, ", "), stopFailed
			return out, nil
		}
		answer := strings.TrimSpace(a.Answer)
		if answer == "" {
			out.text, out.stop = "failed: finish needs the answer written out in full", stopFailed
			return out, nil
		}
		res := r.result(OutcomeDone, "")
		if outcome == finishStuck {
			if e.offerStuck(ctx, r, takeovers) {
				return e.handedBack(ctx, r, cur, out)
			}
			res = r.result(OutcomeFailed, fmt.Sprintf("gave up: ended at %q — %s", r.title, r.url))
		}
		res.Answer = capAnswer(answer, e.o.MaxAnswerBytes)
		if a.Screenshot && res.Outcome == OutcomeDone {
			res.Screenshot = e.returnShot(ctx, r, *cur)
		}
		out.end = &res
		return out, nil

	case toolAskPerson:
		why := blockerOf(a.Kind)
		if why == BlockNone {
			out.text, out.stop = "failed: kind must be login, captcha or 2fa", stopFailed
			return out, nil
		}
		if why == BlockCaptcha {
			if cleared, err := e.challengeCleared(ctx, r, cur, &out); err != nil || cleared || out.end != nil {
				return out, err
			}
		}
		res, cont := e.person(ctx, r, why, takeovers)
		if !cont {
			out.end = &res
			return out, nil
		}
		return e.handedBack(ctx, r, cur, out)

	case toolFind:
		return e.find(ctx, r, c, cur, a.Query, out)

	case toolRead:
		return e.readPage(ctx, r, c, cur, a.From, out)

	case toolLook:
		// Not offered without a model to look with: then it is a tool the
		// model made up, like any other.
		if _, _, ok := e.reader(); ok {
			return e.look(ctx, r, c, cur, a.Question, a.Ref, out)
		}
	}

	m, problem := moveOf(tc.Name, a)
	if problem != "" {
		out.text, out.stop = "failed: "+problem, stopFailed
		return out, nil
	}
	out.move = m
	return e.move(ctx, r, c, cur, m, out)
}

// challengeCleared waits on a captcha the model reported, before the run ends
// or asks a person: a "checking your browser" page clears by itself in a few
// seconds. Nothing on the challenge is acted on. The browser waits for the
// page to change, up to challengeWaits times, and the page has moved on when
// its address or title is no longer the challenge's. Then the model is shown
// it, and cleared is true. A challenge that wants an answer never moves on, and
// the run goes on to blocked.
func (e *Executor) challengeCleared(ctx context.Context, r *run, cur *proto.Observation, out *callOut) (bool, error) {
	e.log(r).Info("browser: waiting for the challenge to clear by itself")
	for range challengeWaits {
		_, err := e.waitQuiet(ctx, r, proto.WaitChange, challengeWait)
		if err == nil {
			err = ctx.Err()
		}
		if ended(err) {
			res := r.result(OutcomeFailed, notesTime)
			out.end = &res
			return false, nil
		}
		if err != nil {
			return false, fmt.Errorf("browser: wait: %w", err)
		}
		next, err := e.reobserve(ctx, r, "", 0)
		if ended(err) {
			res := r.result(OutcomeFailed, notesTime)
			out.end = &res
			return false, nil
		}
		if err != nil {
			return false, err
		}
		if next.URL != cur.URL || next.Title != cur.Title {
			*cur = next
			out.text, out.changed, out.stop = "not run: the challenge cleared by itself; look at the page it led to", true, stopPage
			return true, nil
		}
	}
	return false, nil
}

// carriedOut says what the browser did for a move, and not what came of it: that
// is what changed on the page. enter is whether Enter followed what was typed.
func carriedOut(m Move, enter bool) string {
	switch m.Action {
	case MoveClick:
		return "the element was clicked"
	case MoveType:
		if enter {
			return "the text was typed and Enter was pressed"
		}
		return "the text was typed"
	case MoveSelect:
		return "the option was chosen"
	case MoveKey:
		return "the key was pressed"
	case MoveScroll:
		return "the page was scrolled"
	case MoveNavigate:
		return "the address was opened"
	case MoveBack:
		return "the browser went back"
	case MoveWait:
		return "the wait is over"
	}
	return "done"
}

// stillOpen reports whether a step left a dialog of the page open.
func stillOpen(was, after proto.Observation) bool {
	return dialogInView(after) && len(newIn(after.Dialogs, was.Dialogs)) == 0
}

// dialogInView reports whether a dialog of the page shows any of its controls.
func dialogInView(o proto.Observation) bool {
	return slices.ContainsFunc(o.Candidates, func(c proto.Candidate) bool { return c.InDialog && !c.Offscreen })
}

// handedBack is the page after a person got the browser past something and
// handed it back.
func (e *Executor) handedBack(ctx context.Context, r *run, cur *proto.Observation, out callOut) (callOut, error) {
	next, err := e.reobserve(ctx, r, "", 0)
	if ended(err) {
		res := r.result(OutcomeFailed, notesTime)
		out.end = &res
		return out, nil
	}
	if err != nil {
		return out, err
	}
	*cur = next
	out.text, out.changed, out.stop = "a person took the browser and handed it back", true, stopPage
	return out, nil
}

// move carries out one action: the ref found on the page as it is, the risk
// asked and approved, the action, the page read again, a list picked from, and
// what changed, in fixed words around the page's own.
func (e *Executor) move(ctx context.Context, r *run, c *conv, cur *proto.Observation, m Move, out callOut) (callOut, error) {
	start := e.now()
	progresses := r.progresses
	if r.stats.Steps >= e.o.MaxSteps {
		res := r.result(OutcomeFailed, notesSteps)
		out.end = &res
		return out, nil
	}
	ref := ""
	if m.Ref != "" {
		got, why, err := e.resolve(ctx, r, c, cur, m.Ref)
		if ended(err) {
			res := r.result(OutcomeFailed, notesTime)
			out.end = &res
			return out, nil
		}
		if err != nil {
			return out, fmt.Errorf("browser: observe: %w", err)
		}
		if got == "" {
			out.text, out.stop = "failed: "+why, stopFailed
			if !r.ranked {
				return out, nil
			}
			// The latest read was ranked, by this lookup or by a find, so the
			// page the model holds is not the sidecar's. It is read again as
			// it is, to be shown with refs the model can use; a page that
			// went on by itself meanwhile is a page that changed.
			was := r.plain
			next, err := e.reobserve(ctx, r, "", 0)
			if ended(err) {
				res := r.result(OutcomeFailed, notesTime)
				out.end = &res
				return out, nil
			}
			if err != nil {
				return out, err
			}
			*cur = next
			out.changed = !diffOf(was, next).Nothing
			return out, nil
		}
		ref, m.Ref = got, got
	}
	before := *cur
	out.traced.Target = moveTarget(m, before)
	// What the action did is read off was, the page as no hints ranked it:
	// the element acted on, the options and the controls it had.
	was, wasRef := unranked(r, before, ref)

	// Open-and-pick. A box the page says takes no characters is opened rather
	// than typed into, and the pick below fills it in. Enter in a box that
	// answers what is typed with a list of its own is not a submit but a
	// guess: the pick comes first.
	action := actionFor(m, ref)
	opened := opensRatherThanTakes(m, ref, before)
	held := false // Enter was asked for and held back
	if opened {
		action = proto.Action{Kind: proto.ActClick, Ref: ref}
		e.log(r).Info("browser: a box that only opens a list is clicked, not typed into")
	} else if action.Submit && answersWithAList(m, ref, before) {
		action.Submit, m.Submit, held = false, false, true
		e.log(r).Info("browser: Enter is not pressed in a box that opens a list; the pick comes first")
	}
	// The risk is judged on what the browser will do: a type carried out as
	// a click is a click.
	judged := m
	if opened {
		judged = Move{Action: MoveClick, Ref: ref}
	}
	risk, end, problem, err := e.allow(ctx, r, judged, before, ref)
	if err != nil || end != nil || problem != "" {
		out.end = end
		if problem != "" {
			out.text, out.stop = describeMove(m)+": "+problem, stopFailed
		}
		return out, err
	}
	res, end, err := e.send(ctx, r, action)
	if err != nil {
		return out, fmt.Errorf("browser: act: %w", err)
	}
	if end != nil {
		out.end = end
		return out, nil
	}
	// A list the page built out of other elements is no native select: it is
	// clicked open, as a person would, and what it puts on the screen is
	// chosen from next.
	clickedOpen := false
	if m.Action == MoveSelect && !res.OK && res.Code == proto.ErrBadAction && res.Detail == proto.DetailNotSelect {
		e.log(r).Info("browser: the list is not a native select; clicking it open instead")
		click := Move{Action: MoveClick, Ref: ref}
		if _, end, problem, err := e.allow(ctx, r, click, before, ref); err != nil || end != nil || problem != "" {
			out.end = end
			if problem != "" {
				out.text, out.stop = describeMove(m)+": "+problem, stopFailed
			}
			return out, err
		}
		res, end, err = e.send(ctx, r, proto.Action{Kind: proto.ActClick, Ref: ref})
		if err != nil {
			return out, fmt.Errorf("browser: act: %w", err)
		}
		if end != nil {
			out.end = end
			return out, nil
		}
		clickedOpen, opened = true, true
	}
	if !res.OK {
		out.text, out.stop = describeMove(m)+": failed: "+actFailed(res.Code)+failedAgain(r, before, ref), stopFailed
		// The page is read again all the same: a stale ref is replaced by the
		// page's own, and a click that timed out may well have gone through.
		next, err := e.reobserve(ctx, r, "", 0)
		if ended(err) {
			res := r.result(OutcomeFailed, notesTime)
			out.end = &res
			return out, nil
		}
		if err != nil {
			return out, err
		}
		*cur = next
		out.changed = !diffOf(was, next).Nothing
		return out, nil
	}

	wide := wideAfter(ref, before, res)
	after, err := e.reobserve(ctx, r, ref, wide)
	if ended(err) {
		res := r.result(OutcomeFailed, notesTime)
		out.end = &res
		return out, nil
	}
	if err != nil {
		return out, err
	}
	fx := effectsOf(m, wasRef, was, after, opened)

	// A box that took none of what was typed: a readonly input driven by
	// something else. It is clicked once, and whatever that puts on the screen
	// is what the model decides on next.
	// Not after Enter: a chat box is as empty after a message was sent as it
	// was before anything was typed.
	clicked := false
	if !fx.busy() && !opened && !action.Submit {
		if box, retry := retypeAsClick(m, wasRef, was, after, res); retry {
			e.log(r).Info("browser: the box did not take what was typed; clicking it instead")
			click := Move{Action: MoveClick, Ref: box.Ref}
			_, end, problem, err := e.allow(ctx, r, click, after, box.Ref)
			if err != nil || end != nil {
				out.end = end
				return out, err
			}
			var cres proto.ActResult
			if problem == "" {
				cres, end, err = e.send(ctx, r, proto.Action{Kind: proto.ActClick, Ref: box.Ref})
				if err != nil {
					return out, fmt.Errorf("browser: act: %w", err)
				}
				if end != nil {
					out.end = end
					return out, nil
				}
			}
			if cres.OK {
				clicked, opened, wide = true, true, proto.MaxCandidates
				next, err := e.reobserve(ctx, r, box.Ref, wide)
				if ended(err) {
					res := r.result(OutcomeFailed, notesTime)
					out.end = &res
					return out, nil
				}
				if err != nil {
					return out, err
				}
				after = keepNew(after, next)
				fx = effectsOf(m, wasRef, was, after, opened)
			}
		}
	}

	// Type-and-pick. A box that answers what is typed with its own list of
	// suggestions is not filled in until one of them is chosen.
	var pk pickResult
	if fx.picking {
		pk, err = e.pickFrom(ctx, r, fx.box, was, after)
		if ended(err) {
			res := r.result(OutcomeFailed, notesTime)
			out.end = &res
			return out, nil
		}
		if err != nil {
			return out, err
		}
		if pk.end != nil {
			out.end = pk.end
			return out, nil
		}
		after = pk.obs
		if pk.worked {
			r.progress()
		}
	}

	d := diffOf(was, after)
	target, _ := candidateByRef(before.Candidates, ref)
	r.track.pictured(was)
	// A picture that changed is what a click did, unless a dialog lies between
	// the two: then the page behind it is changing by itself.
	pictured := func() bool {
		return m.Action == MoveClick && len(d.Pictures) > 0 && (target.InDialog || !dialogInView(was))
	}
	// A step that changed nothing failed, except a wait, a scroll or a key,
	// which may only move the view or the focus, a click that saved a file,
	// and characters typed into a secret field, whose value is never read
	// back.
	secret := false
	if c, ok := candidateByRef(before.Candidates, ref); ok && m.Action == MoveType {
		secret = c.Secret
	}
	// A select may choose the option already chosen.
	quiet := m.Action == MoveWait || m.Action == MoveScroll || m.Action == MoveKey ||
		m.Action == MoveSelect && !clickedOpen
	nothing := func() bool {
		return clicked && d.Nothing || d.Nothing && !pictured() && len(res.Downloads) == 0 && !quiet && !secret
	}
	// A field holding something new or a box ticked is a form getting filled
	// in, and a file saved is what a download was for: all of them are
	// progress. So is a picture the run had not seen, for a click that opened
	// it.
	newPicture := pictured() && r.track.pictured(after)
	progressed := func() bool {
		return newPicture || r.track.cleared(d) || len(d.Changed) > 0 || len(d.Toggled) > 0 || len(res.Downloads) > 0
	}
	// A move that got the run nowhere: one that changed nothing, or a wait
	// that changed nothing after another wait or on pages the run keeps
	// coming back to. A scroll or a key may move only the view or the focus,
	// and never counts; a move the page answered in any way does not either.
	// The page is given time to settle, and what is in the way asked about if
	// it did not (obstacle.go).
	waitedAgain := m.Action == MoveWait && r.waited
	r.waited = m.Action == MoveWait
	stalled := m.Action == MoveWait && d.Nothing && (waitedAgain || r.track.circling())
	var check checked
	if r.progresses == progresses && !progressed() && !fx.busy() && (nothing() || stalled) {
		var next proto.Observation
		next, check, err = e.obstacle(ctx, r, m, target, wide, after)
		if ended(err) {
			res := r.result(OutcomeFailed, notesTime)
			out.end = &res
			return out, nil
		}
		if err != nil {
			return out, err
		}
		// What the page changed by itself meanwhile is on the page the model
		// is shown next, and is not what the move did.
		after = next
		if check.moved {
			d = diffOf(was, next)
		}
	}
	*cur = after
	if progressed() {
		r.progress()
	}
	failed := nothing()
	again := ""
	if failed {
		again = failedAgain(r, before, ref)
	}
	if check.fact != "" {
		// What is in the way, as the decision model sees it: a fact for the
		// move model to act on, never an action of the browser's own.
		again += "\nthe browser says: " + check.fact
	}

	var effect, extra string
	switch {
	case pk.worked:
		effect = "the box offered suggestions and the browser picked the one the request means"
	case pk.ref != "":
		// A tag box empties itself when a suggestion becomes a chip: the
		// click is said, not asked for again.
		effect = "the box offered suggestions and the browser clicked the one the request means; the box shows no value, so check the page before you pick again"
	case fx.picking:
		effect = "the box offers suggestions: click the one the request means"
		extra = "\nthe suggestions:\n" + fencePage(renderSuggestions(pk.opts))
		out.stop = stopPick
	case clicked && d.Nothing:
		effect = "failed: the box did not take what was typed, and clicking it opened nothing"
	case len(res.Downloads) > 0:
		effect = fmt.Sprintf("it saved %d file(s); they come back with your answer", len(res.Downloads))
	case failed:
		effect = "nothing on the page changed"
	case fx.dialog:
		effect = "the page opened a dialog: what it asks for has to be chosen or confirmed in it before anything else"
	case fx.panel:
		effect = "the page put new controls on the screen: what it asks for has to be chosen among them before anything else"
	case d.Nothing && pictured():
		effect = carriedOut(m, false) + ", and nothing but a picture changed"
	case clickedOpen:
		effect = carriedOut(Move{Action: MoveClick}, false)
	default:
		effect = carriedOut(m, m.Submit && !held)
	}
	if held && !pk.worked && pk.ref == "" && !fx.picking {
		effect += ". Enter was not pressed, since the box offers a list: press it now if the request needs it"
	}
	if !failed && !target.InDialog && m.Action != MoveScroll && m.Action != MoveWait && stillOpen(was, after) {
		effect += ". The dialog is still open"
	}
	if !failed {
		effect += "."
	}
	switch {
	case out.stop != "":
	case failed:
		out.stop = stopNothing
	case d.URLTo != "" || d.TitleTo != "":
		out.stop = stopPage
	case fx.dialog || fx.panel:
		// A list the browser picked from is dealt with: the calls behind the
		// typing still stand.
		out.stop = stopFront
	}
	if len(res.Downloads) > 0 {
		names := make([]string, 0, len(res.Downloads))
		for _, dl := range res.Downloads {
			names = append(names, oneLine(dl.Name, 120))
		}
		extra += "\nsaved:\n" + fencePage(strings.Join(names, "\n"))
	}
	changed := !d.Nothing || pictured()
	if changed {
		extra += "\nwhat changed:\n" + fencePage(d.render())
	}
	if clickedOpen {
		effect = "it is not a list to choose from, so the browser clicked it: " + effect
	}
	out.text = describeMove(m) + ": " + effect + again + extra
	out.checked, out.traced.Obstacle = check.asked, check.choice
	out.changed = changed

	r.stats.Rungs[rungMove]++
	role := ""
	if c, ok := candidateByRef(before.Candidates, ref); ok {
		role = safeRole(c.Role)
	}
	e.emit(ctx, r, event.BrowserStep, stepAttrs{
		N: r.stats.Steps, Action: m.Action, Ref: ref, Role: role, Risk: risk, Rung: rungMove,
		Target: out.traced.Target, Picked: pk.worked, PickRef: pk.ref, PickTarget: pk.target,
		Opened: opened, Panel: fx.panel, URL: r.stepURL(after.URL), TookMS: e.now().Sub(start).Milliseconds(),
	})
	return out, nil
}

// allow is the gate before a step: what it would commit, and an approval for
// anything but nothing. end is set when a refused approval ends the run, and
// problem, in fixed words, when the step is not carried out.
func (e *Executor) allow(ctx context.Context, r *run, m Move, obs proto.Observation, ref string) (RiskKind, *Result, string, error) {
	if commits(m) && ref == "" {
		// Enter or Space with no ref goes to whatever has the focus. When
		// that is not on the shortlist, nothing says what the key would
		// commit: a few Tabs may have reached a "Pay" button.
		// After a find the latest read is ranked by its words, and the
		// page the model was shown is the read before it.
		c, ok := target(m, obs)
		if ok && r.ranked {
			ok = slices.ContainsFunc(r.plain.Candidates, func(p proto.Candidate) bool { return elementKey(p) == elementKey(c) })
		}
		if !ok {
			return RiskNone, nil, "not carried out: the element with the focus is not on the page as you were shown it; give the ref of the element to press", nil
		}
		ref = c.Ref
	}
	b, err := e.bind(ctx, r, m, obs)
	if err != nil {
		return RiskNone, nil, "", fmt.Errorf("browser: decide: %w", err)
	}
	if b.Invalid {
		e.log(r).Info("browser: what a move would commit could not be judged; it is not carried out", "action", string(m.Action))
		return RiskNone, nil, "not carried out: what it would commit could not be judged", nil
	}
	if b.Risk == RiskNone {
		return RiskNone, nil, "", nil
	}
	if ok, err := e.o.Humans.Approve(ctx, r.task, b.Risk, riskSummary(m, b.Risk, ref)); err != nil || !ok {
		e.emitBlocked(ctx, r, whyApproval)
		res := r.result(OutcomeBlocked, notesApprovalRefused)
		return b.Risk, &res, "", nil
	}
	return b.Risk, nil, "", nil
}

// failedAgain books a step that failed against the element it was aimed at,
// and says so when that element has now failed twice.
func failedAgain(r *run, obs proto.Observation, ref string) string {
	c, ok := candidateByRef(obs.Candidates, ref)
	if !ok || r.track.failedOn(c) < failedTwice {
		return ""
	}
	return "\n" + saysFailedTwice
}

// renderSuggestions is a box's suggestions as the model is shown them, to
// click one. Page content: the caller fences it.
func renderSuggestions(opts []proto.Candidate) string {
	var b strings.Builder
	for i, o := range opts {
		if i == maxSuggestions {
			fmt.Fprintf(&b, "  and %d more\n", len(opts)-i)
			break
		}
		b.WriteString("  " + renderCandidate(o) + "\n")
	}
	if b.Len() == 0 {
		return "  none: the list closed before it could be read\n"
	}
	return b.String()
}

// resolve finds the element a ref named on the page as it is now: the same
// ref when the element is still there, on the latest read or on a fresh one
// ranked by its name, else the one element of that role and name on the fresh
// one. Another element of that name on the latest read is not taken for it
// before the page is read again. Only a ref the model was shown is looked for:
// one of a read it was never shown, a find's elements it did not list, is not.
// "" and why, in fixed words around the ref, when there is none or more than
// one.
func (e *Executor) resolve(ctx context.Context, r *run, c *conv, cur *proto.Observation, ref string) (string, string, error) {
	want, ok := c.known[ref]
	if !ok {
		return "", "there is no element " + oneLine(ref, 40) + " on any page you were shown: use a ref from the latest page", nil
	}
	if _, ok := candidateByRef(cur.Candidates, ref); ok {
		return ref, "", nil
	}
	most := 0
	if c.ambiguous[ref] {
		// Only its own ref tells it from the others, so all of them have to
		// be on the list.
		most = proto.MaxCandidates
	}
	next, err := e.observeOnce(ctx, r, hintsOf(want.Name), "", most)
	if err != nil {
		return "", "", err
	}
	*cur = next
	if _, ok := candidateByRef(next.Candidates, ref); ok {
		return ref, "", nil
	}
	if c.ambiguous[ref] {
		return "", oneLine(ref, 40) + " is not on the page any more, and it was one of several elements of the same name: use a ref from the latest page", nil
	}
	if hit, ok := sameElement(next.Candidates, want); ok {
		return hit.Ref, "", nil
	}
	return "", oneLine(ref, 40) + " is not on the page any more, or more than one element matches it: use a ref from the latest page", nil
}

// unranked is the page an action on ref is compared with: before, unless hints
// ranked it. Then it is the latest read no hints ranked, so the elements a
// find's words put on before did not go away, with the element the action is
// aimed at as before had it, so what the action did to it shows. The element
// a read kept past its cap for the action before is left out, unless this
// action is aimed at it too: the next read does not keep it, and it did not go
// away.
//
// wasRef is the element's ref on was: on the latest unranked read it has a
// ref of its own, which the options it opened name as theirs.
func unranked(r *run, before proto.Observation, ref string) (was proto.Observation, wasRef string) {
	was, wasRef = before, ref
	if r.ranked {
		was = r.plain
	}
	target, aimed := candidateByRef(before.Candidates, ref)
	if r.extra != "" && (!aimed || elementKey(target) != r.extra) {
		was.Candidates = slices.DeleteFunc(slices.Clone(was.Candidates), func(c proto.Candidate) bool {
			return elementKey(c) == r.extra
		})
	}
	if !r.ranked || !aimed {
		return was, wasRef
	}
	if c, ok := sameElement(was.Candidates, target); ok {
		return was, c.Ref
	}
	was.Candidates = append(slices.Clone(was.Candidates), target)
	return was, wasRef
}

// send sends one action. end is set when the failure ends the run: a refused
// address, or the run out of time. A person holding the browser is waited
// for, and the action sent again.
func (e *Executor) send(ctx context.Context, r *run, a proto.Action) (proto.ActResult, *Result, error) {
	for {
		res, err := e.act(ctx, r, a)
		if ended(err) {
			end := r.result(OutcomeFailed, notesTime)
			return res, &end, nil
		}
		if err != nil {
			return res, nil, err
		}
		switch {
		case res.OK:
			return res, nil, nil
		case res.Code == proto.ErrNotAllowed:
			e.emitBlocked(ctx, r, whyNotAllowed)
			end := r.result(OutcomeBlocked, notesNotAllowed)
			return res, &end, nil
		case res.Code == proto.ErrHeld:
			// Somebody is driving. Wait for the browser back and send the
			// same action again; nothing is observed meanwhile.
			if e.sleep(ctx, heldPoll) != nil {
				end := r.result(OutcomeFailed, notesTime)
				return res, &end, nil
			}
			continue
		}
		return res, nil, nil
	}
}

// actFailed is why the browser could not carry an action out, in fixed words.
func actFailed(code proto.ErrorCode) string {
	switch code {
	case proto.ErrStaleRef:
		return "the element is gone from the page; use a ref from the latest page"
	case proto.ErrBadAction:
		return "the browser refused it: not an action this element takes"
	case proto.ErrTimeout:
		return "it timed out"
	}
	return "the browser could not carry it out"
}

// toolWord is a tool's name as the trace carries it: one of the tools the run
// is offered, or "unknown" for a name the model made up.
func (e *Executor) toolWord(name string) string {
	for _, t := range e.tools() {
		if t.Name == name {
			return name
		}
	}
	return "unknown"
}

// summaryOf is a call as its folded line names it: the tool, and the ref or
// the address it acted on. Never a typed value.
func (e *Executor) summaryOf(name string, out callOut) string {
	s := e.toolWord(name)
	switch {
	case out.move.Ref != "":
		s += " " + oneLine(out.move.Ref, 40)
	case out.move.URL != "":
		s += " " + oneLine(out.move.URL, 120)
	}
	return s
}

func firstLine(s string) string {
	return oneLine(strings.SplitN(s, "\n", 2)[0], 160)
}
