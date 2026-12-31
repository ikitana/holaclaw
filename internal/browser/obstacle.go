package browser

import (
	"context"
	"slices"
	"strings"
	"time"

	"holaclaw/internal/browser/proto"
	"holaclaw/internal/provider"
)

// The obstacle check (docs/browser.md §4): when a move gets the run nowhere,
// the move model is told what is in its way. The trigger is a page fact, never
// every move: a move that changed nothing, or a wait that changed nothing
// after another wait or while the run keeps coming back to the same pages, and
// neither on a move that made progress. The browser first waits for the page
// to settle, and asks only if it is still as it was. The answer is one fact in
// the move's result, in fixed words: it never ends the run, acts by itself or
// overrides done.

const (
	// maxObstacleChecks is how many questions one run may ask.
	maxObstacleChecks = 3
	// obstacleWait bounds the wait for a page to change and go quiet before
	// the question is asked.
	obstacleWait = 3 * time.Second
)

// obstacles is the closed set of answers, with each one's criterion and the
// fact the move model is told, "" for none.
var obstacles = []struct{ choice, desc, fact string }{
	{"modal", obstacleModalDesc, obstacleModalFact},
	{"banner", obstacleBannerDesc, obstacleBannerFact},
	{"overlay", obstacleOverlayDesc, obstacleOverlayFact},
	{"loading", obstacleLoadingDesc, obstacleLoadingFact},
	{"challenge", obstacleChallengeDesc, obstacleChallengeFact},
	{"sign_in", obstacleSignInDesc, obstacleSignInFact},
	{"none", obstacleNoneDesc, ""},
}

func obstacleQuestion() provider.Question {
	crit := make(map[string]string, len(obstacles))
	for _, o := range obstacles {
		crit[o.choice] = o.desc
	}
	return provider.Question{Type: provider.QuestionChoice, Instructions: obstacleInstructions, Criteria: crit}
}

// checked is what an obstacle check came to: whether the page went on while
// it was waited on, whether the question was asked, its answer, "" for none it
// could read, and the fact the move model is told, "" for nothing.
type checked struct {
	moved, asked bool
	choice, fact string
}

// obstacle is the check after a move that got the run nowhere. target is the
// element the move acted on, the zero Candidate for none. The page is given up
// to obstacleWait to change and go quiet, and read again around target with a
// shortlist of max. A page that went on meanwhile is returned with no question
// asked. Otherwise the page is returned under the refs of the new read, with
// what after reported, and while the run has checks left the decision model is
// asked what is in the way. A decision that fails leaves the result as it was.
func (e *Executor) obstacle(ctx context.Context, r *run, m Move, target proto.Candidate, max int, after proto.Observation) (proto.Observation, checked, error) {
	if r.obstacleChecks >= maxObstacleChecks {
		return after, checked{}, nil
	}
	if _, err := e.waitQuiet(ctx, r, proto.WaitChange, obstacleWait); err != nil {
		return after, checked{}, nil // the run is over; the caller's ctx check ends it
	}
	// Refs are minted afresh with every read: the element is found on after
	// by role and name, and read around by the ref after gave it.
	around := ""
	if c, ok := sameElement(after.Candidates, target); ok && target.Ref != "" {
		around = c.Ref
	}
	next, err := e.reobserve(ctx, r, around, max)
	if err != nil {
		return after, checked{}, err
	}
	// The sidecar serves the refs of its latest read only: from here on the
	// page is next, with what only after reported.
	moved := settled(m, target, after, next)
	after = carried(after, next)
	if moved {
		return after, checked{moved: true}, nil
	}

	r.obstacleChecks++
	var page strings.Builder
	page.WriteString(renderObservation(after))
	page.WriteString("the move: " + describeMove(m) + "\n")
	if c, ok := sameElement(after.Candidates, target); ok && target.Ref != "" {
		page.WriteString("the element: " + candidateCriteria(c, after.Candidates) + "\n")
	}
	state := pageRule + "\n\nrequest: " + oneLine(r.task.Intent, 4000) + "\n\n" + fencePage(page.String())
	a, err := e.ask(ctx, r, state, QuestionObstacle, obstacleQuestion())
	if err != nil {
		e.log(r).Warn("browser: the obstacle question failed; the result stands as it was")
		return after, checked{asked: true}, nil
	}
	for _, o := range obstacles {
		if o.choice == a.Choice {
			return after, checked{asked: true, choice: o.choice, fact: o.fact}, nil
		}
	}
	return after, checked{asked: true}, nil
}

// settled reports whether the page went on between two reads: a new address,
// title or dialog, or a change to the element the move acted on or to what
// belongs to it. A change anywhere else is not the move working: a carousel
// or a clock changes by itself. A wait acts on no element, and any change to
// the page's elements counts for it. Not what the page says: the sidecar
// reports a status message once, on the read after it appeared, so the second
// read of a page that did nothing says less than the first.
func settled(m Move, target proto.Candidate, after, next proto.Observation) bool {
	if after.URL != next.URL || after.Title != next.Title || !slices.Equal(after.Dialogs, next.Dialogs) {
		return true
	}
	if m.Action != MoveWait {
		return near(after.Candidates, target) != near(next.Candidates, target)
	}
	after.Alerts, next.Alerts = nil, nil
	return fingerprintOf(after) != fingerprintOf(next)
}

// near is the element target on a read, with the elements that belong to it,
// as the fingerprint words them. "" when the read does not have exactly one
// such element, or there is no target.
func near(cands []proto.Candidate, target proto.Candidate) string {
	el, ok := sameElement(cands, target)
	if !ok || target.Ref == "" {
		return ""
	}
	var b strings.Builder
	for _, c := range cands {
		if c.Ref == el.Ref || c.In == el.Ref {
			b.WriteString(candidateMark(c))
		}
	}
	return b.String()
}

// carried is next with what only the first read after the move reported: the
// page's status messages, and the controls the move put on the screen.
func carried(after, next proto.Observation) proto.Observation {
	alerts := slices.Clone(next.Alerts)
	for _, a := range after.Alerts {
		if !slices.Contains(alerts, a) {
			alerts = append(alerts, a)
		}
	}
	next.Alerts = alerts
	return keepNew(after, next)
}

// keepNew is next with what an earlier read after the same move marked new:
// the sidecar says it once.
func keepNew(after, next proto.Observation) proto.Observation {
	fresh := map[string]bool{}
	for _, c := range after.Candidates {
		if c.New {
			fresh[elementKey(c)] = true
		}
	}
	next.Candidates = slices.Clone(next.Candidates)
	for i, c := range next.Candidates {
		if fresh[elementKey(c)] {
			next.Candidates[i].New = true
		}
	}
	return next
}
