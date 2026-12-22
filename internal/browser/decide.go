package browser

import (
	"context"
	"encoding/json"
	"strings"

	"holaclaw/internal/browser/proto"
	"holaclaw/internal/provider"
)

// The decision model's three jobs (docs/browser.md): before a move that
// commits something, what it would commit; when a box answers what was typed
// with a list of its own suggestions, which of them the request means; and
// when a run stops getting anywhere, what is in its way (obstacle.go). All are
// answered against closed sets, with the guard's discipline
// (internal/guard/decide.go): an answer that is not a member of the set the
// executor sent is not an answer, and nothing is acted on it.

// Question names.
const (
	QuestionRisk     = "risk"
	QuestionPick     = "pick"
	QuestionObstacle = "obstacle"
)

// RefNone is the pick answer that means "none of the suggestions fits". It is
// offered as a choice so a model that sees nothing usable can say so instead
// of picking the nearest thing.
const RefNone = "none"

// bound is what the pre-move call answers: what carrying the move out would
// commit.
type bound struct {
	Risk RiskKind
	// Invalid marks a risk answer the executor could not read against its own
	// closed set. It is not a weak answer but no answer at all: nothing is
	// carried out on it, because an unreadable reply must never be the thing
	// that decides a purchase is not one.
	Invalid bool
}

// riskQuestion is asked before every move that commits something, on the
// move's own words and the page it is about to act on.
func riskQuestion() provider.Question {
	return provider.Question{
		Type:         provider.QuestionChoice,
		Instructions: riskInstructions,
		Criteria: map[string]string{
			string(RiskNone):     riskNoneDesc,
			string(RiskPurchase): riskPurchaseDesc,
			string(RiskSend):     riskSendDesc,
			string(RiskDelete):   riskDeleteDesc,
			string(RiskAccount):  riskAccountDesc,
		},
	}
}

// bind is the pre-move call: the risk of this move. It is asked only of a move
// that commits something, because a move that scrolls, reads or types into a
// box commits nothing by definition and asking costs a round trip that would
// otherwise not happen at all.
func (e *Executor) bind(ctx context.Context, r *run, m Move, obs proto.Observation) (bound, error) {
	if !commits(m) {
		return bound{Risk: RiskNone}, nil
	}
	var page strings.Builder
	page.WriteString(renderRefs(obs))
	// What a modal asks is what its "Yes" commits.
	page.WriteString(renderDialogs(obs, ""))
	page.WriteString(renderAlerts(obs, ""))
	page.WriteString("the move: " + describeMove(m) + "\n")
	if c, ok := target(m, obs); ok {
		// What the step acts on is what it commits: a "Pay" button on a page
		// whose address and title say nothing is told apart by its name.
		page.WriteString("the element: " + candidateCriteria(c, obs.Candidates) + "\n")
	}
	state := pageRule + "\n\nrequest: " + oneLine(r.task.Intent, 4000) + "\n\n" + fencePage(page.String())

	a, err := e.ask(ctx, r, state, QuestionRisk, riskQuestion())
	if err != nil {
		return bound{}, err
	}
	// An unreadable answer to a question that was asked is no answer at all:
	// nothing is carried out on it.
	if a.Choice == "" {
		return bound{Risk: RiskNone, Invalid: true}, nil
	}
	k, valid := riskOf(a.Choice)
	return bound{Risk: k, Invalid: !valid}, nil
}

// commits reports whether a move is one that hands something over: the point
// past which what was filled in cannot be taken back. A click is included
// wholesale — the button a run is about to press is a submit far more often
// than not, and the risk question is what stands between that and an approval
// nobody was asked for. Everything else — a scroll, a read, characters going
// into a box — commits nothing by definition and is not worth a round trip.
func commits(m Move) bool {
	switch m.Action {
	case MoveClick:
		return true
	case MoveType:
		return m.Submit
	case MoveKey:
		// Enter is a submit by another name, and Space presses a button like
		// a click: the two keys a step can commit anything with. Without a
		// ref they go to whatever has the focus, which may be the "Pay"
		// button a few Tabs got to.
		return m.Value == "Enter" || m.Value == "Space"
	}
	return false
}

// target is the element a step acts on: the one its ref names, or for a key
// pressed on the page, the one that has the focus.
func target(m Move, obs proto.Observation) (proto.Candidate, bool) {
	if m.Ref != "" {
		return candidateByRef(obs.Candidates, m.Ref)
	}
	if m.Action == MoveKey {
		for _, c := range obs.Candidates {
			if c.Focused {
				return c, true
			}
		}
	}
	return proto.Candidate{}, false
}

// pickQuestion offers the suggestions a box opened under itself, in the order
// the page lists them, with RefNone for a list that holds nothing the request
// means. all is the whole shortlist, which each option's own "in" line is
// resolved against: the box an option belongs to is not itself an option.
func pickQuestion(opts, all []proto.Candidate) provider.Question {
	crit := map[string]string{RefNone: pickNone}
	for _, c := range opts {
		crit[c.Ref] = candidateCriteria(c, all)
	}
	return provider.Question{
		Type:         provider.QuestionChoice,
		Instructions: pickInstructions,
		Criteria:     crit,
	}
}

// pick is the one decision of the type-and-pick step: the page answered what
// was typed with its own suggestions, and which of them the request means is a
// choice among things offered rather than a fact about the page. It returns
// RefNone when nothing was chosen or the answer was not one of the refs
// offered, which the caller reads as "the list held nothing we asked for".
func (e *Executor) pick(ctx context.Context, r *run, obs proto.Observation, box proto.Candidate, opts []proto.Candidate) (string, error) {
	var page strings.Builder
	page.WriteString(renderRefs(obs))
	page.WriteString("the field: " + oneLine(box.Role, 40) + " " + quote(box.Name) + "\n")
	page.WriteString(renderAlerts(obs, ""))
	state := pageRule + "\n\nrequest: " + oneLine(r.task.Intent, 4000) + "\n\n" + fencePage(page.String())

	a, err := e.ask(ctx, r, state, QuestionPick, pickQuestion(opts, obs.Candidates))
	if err != nil {
		return "", err
	}
	choice := a.Choice
	if _, ok := candidateByRef(opts, choice); !ok {
		return RefNone, nil
	}
	return choice, nil
}

// ask is one decision round trip on one question: the decision model, or —
// with no `decide` role — the chat model through a strict JSON prompt. Either
// way the answer goes through the same validation, because the closed sets are
// what makes a model's text safe to act on and the backend does not change
// that. An unreadable reply is an answer with no choice. Without a decision
// model a box's suggestions are never asked here: they go to the move model
// instead.
func (e *Executor) ask(ctx context.Context, r *run, state, name string, q provider.Question) (provider.Answer, error) {
	if e.o.Decider == nil {
		return e.askByChat(ctx, r, state, name)
	}
	resp, err := e.o.Decider.Decide(ctx, provider.DecisionRequest{
		Model: e.o.DecideModel, State: state, Questions: map[string]provider.Question{name: q},
	})
	r.stats.DecisionCalls++
	if resp != nil {
		r.count(resp.Usage) // an invalid reply comes with its usage too
	}
	if err != nil || resp == nil {
		return provider.Answer{}, err
	}
	return resp.Answers[name], nil
}

// fallbackSystems is the chat model's brief for each question the
// no-decide-role fallback answers.
var fallbackSystems = map[string]string{
	QuestionRisk:     decideFallbackSystem,
	QuestionObstacle: obstacleFallbackSystem,
}

// askByChat is the no-decide-role fallback: one JSON object, whose key named
// after the question holds the choice.
func (e *Executor) askByChat(ctx context.Context, r *run, state, name string) (provider.Answer, error) {
	resp, err := e.chat(ctx, e.o.ChatModel, e.o.Chat, fallbackSystems[name], decideReserve,
		provider.TextMessage(provider.RoleUser, state))
	r.stats.DecisionCalls++
	if err != nil {
		return provider.Answer{}, err
	}
	r.count(resp.Usage)
	var a map[string]any
	if err := json.Unmarshal([]byte(jsonObject(resp.Text)), &a); err != nil {
		return provider.Answer{}, nil
	}
	for k, v := range a {
		if s, ok := v.(string); ok && strings.EqualFold(k, name) {
			return provider.Answer{Type: provider.QuestionChoice, Choice: s}, nil
		}
	}
	return provider.Answer{}, nil
}

// jsonObject extracts the outermost {...} of a model answer, tolerating a
// markdown fence or a sentence around it.
func jsonObject(text string) string {
	s := strings.TrimSpace(text)
	if i := strings.Index(s, "{"); i >= 0 {
		if j := strings.LastIndex(s, "}"); j > i {
			return s[i : j+1]
		}
	}
	return ""
}

func candidateByRef(cands []proto.Candidate, ref string) (proto.Candidate, bool) {
	for _, c := range cands {
		if c.Ref == ref {
			return c, true
		}
	}
	return proto.Candidate{}, false
}

// riskOf reports whether choice is one of this package's risk kinds.
func riskOf(choice string) (RiskKind, bool) {
	switch RiskKind(choice) {
	case RiskNone, RiskPurchase, RiskSend, RiskDelete, RiskAccount:
		return RiskKind(choice), true
	}
	return RiskNone, false
}
