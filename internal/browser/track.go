package browser

import (
	"strings"

	"holaclaw/internal/browser/proto"
)

// The trajectory of one run, as facts rather than as the model's own account
// of itself. Progress is something that happened to the page or to the run — a
// page never seen before, an alert or an invalid mark a move cleared, a field
// holding something new, a suggestion taken, a file saved — and never what the
// model says about its moves. Going nowhere is the same kind of fact: the page
// keeps coming back, an element keeps failing. The model is told both in fixed
// words (loop.go): with the page, and in the result of the call that failed.
//
// Nothing in here is rendered or emitted. The names it keys elements by are
// the page's own words and reach no log line and no trace event.

const (
	// failedTwice is how often a move on one element may fail before that
	// element is one to stop trying.
	failedTwice = 2
	// trackedPages is how far back the fingerprints go: enough to see an
	// A,B,A,B toggle and the three readings of one page that never moves.
	trackedPages = 6
	// circleCalls is how many move calls a loop has to have cost before it is
	// worth calling one. A page read twice inside a single turn — settled,
	// picked from — is not a run in circles.
	circleCalls = 2
)

// track is what the run has actually done, as distinct from what it says it
// has done.
type track struct {
	fps []fingerprint // last trackedPages observed page fingerprints, oldest first
	// at is the move call each of those fingerprints was observed on, kept
	// alongside fps: the same page twice inside one turn is not a circle.
	at []int
	// failed counts, by element key (role and name), the moves on it that
	// failed or changed nothing.
	failed map[string]int
	seen   map[string]bool // URLs visited
	// pictures is every picture the run has seen an element show.
	pictures map[string]bool
	// calls is the last move call the tracker was told about.
	calls int
}

func newTrack() *track {
	return &track{failed: map[string]int{}, seen: map[string]bool{}, pictures: map[string]bool{}}
}

// observed books one reading of the page and reports whether its address is
// one the run has never been at — the plainest progress there is.
func (t *track) observed(o proto.Observation, movesCall int) bool {
	t.calls = movesCall
	fp := fingerprintOf(o)
	if n := len(t.fps); n > 0 && t.fps[n-1] == fp && t.at[n-1] == movesCall {
		// The same page read again on the same call, a page waited on that
		// did not move: one reading, or the pattern of a circle is hidden.
		return false
	}
	t.fps = append(t.fps, fp)
	t.at = append(t.at, movesCall)
	if len(t.fps) > trackedPages {
		t.fps, t.at = t.fps[len(t.fps)-trackedPages:], t.at[len(t.at)-trackedPages:]
	}
	if o.URL == "" || t.seen[o.URL] {
		return false
	}
	t.seen[o.URL] = true
	return true
}

// pictured books the pictures of a page, and reports whether one was new to
// the run. A gallery gone back and forth in shows nothing new.
func (t *track) pictured(o proto.Observation) bool {
	news := false
	for _, c := range o.Candidates {
		if c.Picture != "" && !t.pictures[c.Picture] {
			t.pictures[c.Picture], news = true, true
		}
	}
	return news
}

// failedOn books a move that did not do what it was for, against the element
// it was aimed at, and returns how often that element has failed.
func (t *track) failedOn(c proto.Candidate) int {
	t.failed[elementKey(c)]++
	return t.failed[elementKey(c)]
}

// cleared reports whether the move took something off the page that the page
// was saying before it: a complaint, or a field the site had marked invalid.
// A form that stops objecting is a run getting somewhere, whatever else the
// move did or did not change.
func (t *track) cleared(d diff) bool {
	return len(d.Unsaid) > 0 || len(d.Accepted) > 0
}

// circling reports the page coming back to where it was: the last four
// readings alternating between two pages, or the last three being the same
// page — and either way more than one move call spent on them.
func (t *track) circling() bool {
	n := len(t.fps)
	if n < 3 {
		return false
	}
	window := 0
	switch {
	case n >= 4 && t.fps[n-1] == t.fps[n-3] && t.fps[n-2] == t.fps[n-4] && t.fps[n-1] != t.fps[n-2]:
		window = 4
	case t.fps[n-1] == t.fps[n-2] && t.fps[n-2] == t.fps[n-3]:
		window = 3
	default:
		return false
	}
	return t.calls-t.at[n-window] >= circleCalls
}

// elementKey is what identifies an element across observations: its role and
// its accessible name, the same pair a stale ref is found again by. A ref
// lasts only as long as its document and is no use for it.
func elementKey(c proto.Candidate) string {
	return strings.ToLower(strings.TrimSpace(c.Role)) + "\x00" + c.Name
}
