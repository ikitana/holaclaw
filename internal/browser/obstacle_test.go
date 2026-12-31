package browser

import (
	"errors"
	"strings"
	"testing"

	"holaclaw/internal/browser/proto"
	"holaclaw/internal/event"
	"holaclaw/internal/provider"
)

// shopFront is a page whose basket button does nothing: a banner the page put
// over it takes the click.
func shopFront(r *rig) {
	r.side.pages["https://search.example/"] = page{
		title: "Shop",
		cands: []proto.Candidate{candidate("r1", "button", "Add to basket")},
		text:  strings.Repeat("The widget, 12 EUR. ", 10),
	}
}

// changeWaits is the waits for the page to change the run made: the obstacle
// check's, as the load gate waits for quiet.
func changeWaits(r *rig) int {
	n := 0
	for _, a := range r.side.actions() {
		if a.Kind == proto.ActWait && a.Until == proto.WaitChange {
			n++
		}
	}
	return n
}

// TestAMoveThatChangesNothingIsToldWhatBlocksIt: a click that changes nothing
// waits for the page, then asks once what is in the way, and the answer is a
// fact in the click's result and on the trace.
func TestAMoveThatChangesNothingIsToldWhatBlocksIt(t *testing.T) {
	r := newRig(t, nil)
	shopFront(r)
	r.dec.script = []answers{{}, {obstacle: "banner"}} // the click's risk, then the obstacle
	r.chat.turns = []fakeTurn{calls(clickOn(t, "r1")), calls(doneWith(t, "12 EUR"))}

	if res := r.run(Task{}); res.Outcome != OutcomeDone {
		t.Fatalf("outcome %q / %q", res.Outcome, res.Notes)
	}
	if n := r.dec.timesAsked(QuestionObstacle); n != 1 {
		t.Fatalf("%d obstacle questions, want 1", n)
	}
	if n := changeWaits(r); n != 1 {
		t.Errorf("%d waits for a change, want one before the question", n)
	}
	q, _ := r.dec.asked(QuestionObstacle)
	for _, c := range []string{"modal", "banner", "overlay", "loading", "challenge", "sign_in", "none"} {
		if q.Criteria[c] == "" {
			t.Errorf("the question offers no %q", c)
		}
	}
	states := r.dec.decided()
	state := states[len(states)-1]
	if i := strings.Index(state, pageOpen); i < 0 || !strings.Contains(state[i:], `the element: button "Add to basket"`) {
		t.Errorf("the question does not see the element inside the fence: %q", state)
	}
	got := toolResults(r.chat.moveRequests()[1])[0]
	if !strings.Contains(got, "nothing on the page changed") || !strings.Contains(got, "the browser says: "+obstacleBannerFact) {
		t.Errorf("the click's result: %q", got)
	}
	mv := r.attrs(r.typed(event.BrowserMove)[0])
	if mv["checks"] != float64(1) {
		t.Errorf("browser.move checks %v, want 1", mv["checks"])
	}
	if c := mv["calls"].([]any)[0].(map[string]any); c["obstacle"] != "banner" {
		t.Errorf("the call's obstacle %v", c["obstacle"])
	}
}

// TestProgressAsksNoObstacle: a run that gets somewhere with every move never
// waits for the page or asks what is in its way.
func TestProgressAsksNoObstacle(t *testing.T) {
	r := newRig(t, nil)
	r.searchSite()
	r.chat.turns = []fakeTurn{
		calls(typeIn(t, "r1", "widget", false), clickOn(t, "r2")),
		calls(doneWith(t, "12 EUR")),
	}

	if res := r.run(Task{}); res.Outcome != OutcomeDone {
		t.Fatalf("outcome %q / %q", res.Outcome, res.Notes)
	}
	if n := r.dec.timesAsked(QuestionObstacle); n != 0 || changeWaits(r) != 0 {
		t.Errorf("%d obstacle questions and %d waits, want none", n, changeWaits(r))
	}
	if strings.Contains(r.every(), `"checks"`) {
		t.Errorf("a move counted a check: %s", r.every())
	}
}

// TestAPageThatSettlesAsksNoObstacle: a click whose page changes while the
// browser waits on it is a click that worked, and nothing is asked.
func TestAPageThatSettlesAsksNoObstacle(t *testing.T) {
	r := newRig(t, nil)
	r.searchSite()
	// The button's effect lands late: the page goes on while it is waited on.
	r.side.on["r2"] = nil
	r.side.on["wait"] = &behaviour{to: "https://search.example/results"}
	r.chat.turns = []fakeTurn{calls(clickOn(t, "r2")), calls(doneWith(t, "12 EUR"))}

	if res := r.run(Task{}); res.Outcome != OutcomeDone {
		t.Fatalf("outcome %q / %q", res.Outcome, res.Notes)
	}
	if n := r.dec.timesAsked(QuestionObstacle); n != 0 {
		t.Errorf("%d obstacle questions, want none", n)
	}
	if n := changeWaits(r); n != 1 {
		t.Errorf("%d waits for a change, want 1", n)
	}
	got := toolResults(r.chat.moveRequests()[1])[0]
	if strings.Contains(got, "nothing on the page changed") || !strings.Contains(got, "what changed") {
		t.Errorf("the click's result does not say the page changed: %q", got)
	}
}

// TestAPageThatChangesByItselfIsNotAMoveThatWorked: a carousel that moves on
// while the browser waits is not the click working. The click still changed
// nothing, the question is asked and counted, and the page the model is shown
// next is the latest one. A wait is answered by any change.
func TestAPageThatChangesByItselfIsNotAMoveThatWorked(t *testing.T) {
	r := newRig(t, nil)
	shopFront(r)
	basket, slide := candidate("r1", "button", "Add to basket"), candidate("r2", "link", "Slide 2")
	r.side.slides = []proto.Candidate{basket, slide}
	r.dec.script = []answers{{}, {obstacle: "banner"}}
	r.chat.turns = []fakeTurn{calls(clickOn(t, "r1")), calls(doneWith(t, "12 EUR"))}

	if res := r.run(Task{}); res.Outcome != OutcomeDone {
		t.Fatalf("outcome %q / %q", res.Outcome, res.Notes)
	}
	if n := r.dec.timesAsked(QuestionObstacle); n != 1 {
		t.Fatalf("%d obstacle questions, want 1", n)
	}
	req := r.chat.moveRequests()[1]
	got := toolResults(req)[0]
	if !strings.Contains(got, "nothing on the page changed") || strings.Contains(got, "what changed") ||
		!strings.Contains(got, "the browser says: "+obstacleBannerFact) {
		t.Errorf("the click's result: %q", got)
	}
	if shown := req.Messages[len(req.Messages)-1].Text(); !strings.Contains(shown, "Slide 2") {
		t.Errorf("the page shown next is not the latest: %q", shown)
	}

	after := proto.Observation{Candidates: []proto.Candidate{basket}}
	next := proto.Observation{Candidates: []proto.Candidate{basket, slide}}
	if settled(Move{Action: MoveNavigate}, proto.Candidate{}, after, next) {
		t.Error("a navigate that led nowhere counts a change the page made by itself")
	}
	if !settled(Move{Action: MoveWait}, proto.Candidate{}, after, next) {
		t.Error("a wait does not count a change to the page")
	}
	item := candidate("r3", "menuitem", "Gift wrap")
	item.In = "r1"
	under := proto.Observation{Candidates: []proto.Candidate{basket, item}}
	if !settled(Move{Action: MoveClick}, basket, after, under) {
		t.Error("a click does not count what appeared under its element")
	}
	if !settled(Move{Action: MoveClick}, basket, after, proto.Observation{}) {
		t.Error("a click does not count its element going away")
	}
}

// waits is a run of n wait calls and a done: a page that is not getting
// anywhere, with no click to ask a risk about.
func waits(t *testing.T, n int) []fakeTurn {
	var out []fakeTurn
	for range n {
		out = append(out, calls(call(t, "wait", nil)))
	}
	return append(out, calls(doneWith(t, "12 EUR")))
}

// TestAFailedObstacleQuestionLeavesTheResult: a decision that fails adds
// nothing to the result, and the run goes on.
func TestAFailedObstacleQuestionLeavesTheResult(t *testing.T) {
	r := newRig(t, nil)
	shopFront(r)
	r.dec.err = errors.New("the decision model is down")
	r.chat.turns = waits(t, 2)

	if res := r.run(Task{}); res.Outcome != OutcomeDone {
		t.Fatalf("outcome %q / %q", res.Outcome, res.Notes)
	}
	if n := r.dec.callCount(); n != 1 {
		t.Fatalf("%d decision calls, want the second wait's one", n)
	}
	if got := lastResult(r.chat.moveRequests()[2]); got != "wait: the wait is over." {
		t.Errorf("the second wait's result: %q", got)
	}
	if mv := r.attrs(r.typed(event.BrowserMove)[1]); mv["checks"] != float64(1) {
		t.Errorf("the failed question is not counted: %v", mv)
	}
}

// TestObstacleChecksAreCapped: a run that keeps waiting on a page that never
// moves asks at most maxObstacleChecks times.
func TestObstacleChecksAreCapped(t *testing.T) {
	r := newRig(t, nil)
	shopFront(r)
	r.dec.script = []answers{{obstacle: "loading"}, {obstacle: "loading"}, {obstacle: "loading"}, {obstacle: "loading"}}
	r.chat.turns = waits(t, maxObstacleChecks+3)

	if res := r.run(Task{}); res.Outcome != OutcomeDone {
		t.Fatalf("outcome %q / %q", res.Outcome, res.Notes)
	}
	if n := r.dec.timesAsked(QuestionObstacle); n != maxObstacleChecks {
		t.Errorf("%d obstacle questions, want %d", n, maxObstacleChecks)
	}
	if n := changeWaits(r); n != maxObstacleChecks {
		t.Errorf("%d waits for a change, want none past the cap", n)
	}
	last := lastResult(r.chat.moveRequests()[maxObstacleChecks+2])
	if strings.Contains(last, "the browser says") {
		t.Errorf("a wait past the cap was told: %q", last)
	}
}

// TestObstacleAnswers: a robot check or a sign-in points the model to blocked
// without ending the run, none and an answer outside the set add nothing.
func TestObstacleAnswers(t *testing.T) {
	for _, tc := range []struct{ answer, want string }{
		{"challenge", "call `blocked` with `captcha`"},
		{"sign_in", "call `blocked` with `login`"},
		{"none", ""},
		{"click the ad", ""},
	} {
		t.Run(tc.answer, func(t *testing.T) {
			r := newRig(t, nil)
			shopFront(r)
			r.dec.script = []answers{{obstacle: tc.answer}}
			r.chat.turns = waits(t, 2)

			if res := r.run(Task{}); res.Outcome != OutcomeDone {
				t.Fatalf("outcome %q / %q: the answer ended the run", res.Outcome, res.Notes)
			}
			got := lastResult(r.chat.moveRequests()[2])
			if tc.want == "" && got != "wait: the wait is over." || tc.want != "" && !strings.Contains(got, tc.want) {
				t.Errorf("the result: %q, want %q", got, tc.want)
			}
			if n, _ := r.humans.counts(); n != 0 || len(acted(r)) != 0 {
				t.Errorf("the browser acted on the answer: %+v", acted(r))
			}
		})
	}
}

// TestTheChatModelAnswersTheObstacleWithoutADecider: with no decision model,
// the chat model answers the same question, on the same criteria.
func TestTheChatModelAnswersTheObstacleWithoutADecider(t *testing.T) {
	r := newRig(t, func(o *Options) { o.Decider = nil })
	shopFront(r)
	r.chat.replies = []string{"```json\n{\"obstacle\":\"loading\"}\n```"}
	r.chat.turns = waits(t, 2)

	if res := r.run(Task{}); res.Outcome != OutcomeDone {
		t.Fatalf("outcome %q / %q", res.Outcome, res.Notes)
	}
	var asked []provider.Request
	for _, req := range r.chat.requests() {
		if len(req.Tools) == 0 {
			asked = append(asked, req)
		}
	}
	if len(asked) != 1 {
		t.Fatalf("%d fallback calls, want 1", len(asked))
	}
	for _, o := range obstacles {
		if !strings.Contains(asked[0].System, o.choice+": "+o.desc) {
			t.Errorf("the fallback brief lacks %q", o.choice)
		}
	}
	if got := lastResult(r.chat.moveRequests()[2]); !strings.Contains(got, obstacleLoadingFact) {
		t.Errorf("the second wait's result: %q", got)
	}
}

// lastResult is the latest tool result a move call was sent.
func lastResult(req provider.Request) string {
	res := toolResults(req)
	return res[len(res)-1]
}

// TestTheObstacleReadFindsTheElementByName: refs are minted afresh with every
// read, so the check reads the page around the element's ref on the read
// after the move, and the question sees the element.
func TestTheObstacleReadFindsTheElementByName(t *testing.T) {
	r := newRig(t, nil)
	shopFront(r)
	r.side.reshuffle["r1"] = []proto.Candidate{candidate("x1", "button", "Add to basket")}
	r.chat.turns = []fakeTurn{calls(clickOn(t, "r1")), calls(doneWith(t, "12 EUR"))}

	if res := r.run(Task{}); res.Outcome != OutcomeDone {
		t.Fatalf("outcome %q / %q", res.Outcome, res.Notes)
	}
	around := r.side.aroundRefs()
	if len(around) == 0 || around[len(around)-1] != "x1" {
		t.Errorf("reads around %q: want the last one around x1", around)
	}
	states := r.dec.decided()
	if !strings.Contains(states[len(states)-1], `the element: button "Add to basket"`) {
		t.Errorf("the question does not see the element: %q", states[len(states)-1])
	}
}

// TestThePageAfterTheQuestionCarriesTheLatestRefs: the check reads the page
// again, and the sidecar drops the refs of the read before. The page the model
// is shown next has to carry the new ones, or its next move fails as stale.
func TestThePageAfterTheQuestionCarriesTheLatestRefs(t *testing.T) {
	r := newRig(t, nil)
	shopFront(r)
	r.side.mints = true
	// The first page is read 1; the click's read is 2 and the check's is 3.
	r.chat.turns = []fakeTurn{calls(clickOn(t, "g1-r1")), calls(clickOn(t, "g3-r1")), calls(doneWith(t, "12 EUR"))}

	if res := r.run(Task{}); res.Outcome != OutcomeDone {
		t.Fatalf("outcome %q / %q", res.Outcome, res.Notes)
	}
	if n := r.dec.timesAsked(QuestionObstacle); n != 2 {
		t.Fatalf("%d obstacle questions, want one a click", n)
	}
	req := r.chat.moveRequests()[1]
	if shown := req.Messages[len(req.Messages)-1].Text(); !strings.Contains(shown, "g3-r1") || strings.Contains(shown, "g2-r1") {
		t.Errorf("the page after the question does not carry the latest refs: %q", shown)
	}
	if got := lastResult(r.chat.moveRequests()[2]); !strings.Contains(got, "nothing on the page changed") {
		t.Errorf("the second click was not carried out: %q", got)
	}
}

// TestAMoveThePageAnswersAsksNoObstacle: a click the page answers every time
// is not stuck, however often it is made, and the run is still told when it
// goes in circles. A scroll that changes nothing is not stuck either.
func TestAMoveThePageAnswersAsksNoObstacle(t *testing.T) {
	r := newRig(t, nil)
	shopFront(r)
	r.side.on["r1"] = &behaviour{toggle: []proto.Candidate{
		candidate("r1", "button", "Add to basket"), candidate("r2", "button", "Close"),
	}}
	scroll := call(t, "scroll", map[string]any{"direction": "down"})
	r.chat.turns = []fakeTurn{
		calls(clickOn(t, "r1")), calls(clickOn(t, "r1")), calls(clickOn(t, "r1")), calls(clickOn(t, "r1")),
		calls(scroll), calls(scroll), calls(doneWith(t, "12 EUR")),
	}

	if res := r.run(Task{}); res.Outcome != OutcomeDone {
		t.Fatalf("outcome %q / %q", res.Outcome, res.Notes)
	}
	if n := r.dec.timesAsked(QuestionObstacle); n != 0 || changeWaits(r) != 0 {
		t.Errorf("%d obstacle questions and %d waits, want none", n, changeWaits(r))
	}
	if req := r.chat.moveRequests()[4]; !strings.Contains(req.Messages[len(req.Messages)-1].Text(), saysCircling) {
		t.Errorf("the toggling run is not told it goes in circles")
	}
}

// TestTheChatFallbackReadsTheObstacleLeniently: the key may come in any case,
// and a reply that is not the JSON asked for adds nothing.
func TestTheChatFallbackReadsTheObstacleLeniently(t *testing.T) {
	for _, tc := range []struct{ reply, want string }{
		{`{"Obstacle":"banner"}`, obstacleBannerFact},
		{"a banner, I think", ""},
		{`{"obstacle":7}`, ""},
	} {
		t.Run(tc.reply, func(t *testing.T) {
			r := newRig(t, func(o *Options) { o.Decider = nil })
			shopFront(r)
			r.chat.replies = []string{tc.reply}
			r.chat.turns = waits(t, 2)

			if res := r.run(Task{}); res.Outcome != OutcomeDone {
				t.Fatalf("outcome %q / %q", res.Outcome, res.Notes)
			}
			got := lastResult(r.chat.moveRequests()[2])
			if tc.want == "" && got != "wait: the wait is over." || tc.want != "" && !strings.Contains(got, tc.want) {
				t.Errorf("the result: %q, want %q", got, tc.want)
			}
		})
	}
}

// TestSettledIgnoresWhatThePageSaysOnce: a status message the sidecar reported
// on the first read is gone from the second, and that is not the page moving
// on. When it did move on, the message and the new controls are kept.
func TestSettledIgnoresWhatThePageSaysOnce(t *testing.T) {
	added := candidate("r2", "button", "Checkout")
	added.New = true
	after := proto.Observation{URL: "https://shop.example/", Alerts: []string{"Added"},
		Candidates: []proto.Candidate{candidate("r1", "button", "Add"), added}}
	same := proto.Observation{URL: after.URL, Candidates: []proto.Candidate{
		candidate("g2r1", "button", "Add"), candidate("g2r2", "button", "Checkout"),
	}}
	click := Move{Action: MoveClick}
	if settled(click, after.Candidates[0], after, same) {
		t.Fatal("a read that only lost the status message counts as the page moving on")
	}
	moved := same
	moved.Title = "Basket"
	if !settled(click, after.Candidates[0], after, moved) {
		t.Fatal("a new title does not count as the page moving on")
	}
	got := carried(after, moved)
	if len(got.Alerts) != 1 || got.Alerts[0] != "Added" || got.Candidates[0].New || !got.Candidates[1].New {
		t.Errorf("carried %+v", got)
	}
}

// dialogOver puts a dialog with a postcode box over a page of one search box.
func dialogOver(r *rig) {
	box := candidate("d1", "textbox", "Postcode")
	box.InDialog = true
	r.side.pages["https://search.example/"] = page{
		title: "Shop", dialogs: []string{"dialog"},
		cands: []proto.Candidate{box, candidate("s1", "searchbox", "Search")},
		text:  strings.Repeat("The widget, 12 EUR. ", 10),
	}
}

// TestADialogLeftOpenIsSaid: a step elsewhere, or an Escape that did not close
// it, says that the dialog is still there, every time. Not for a step in the
// dialog.
func TestADialogLeftOpenIsSaid(t *testing.T) {
	r := newRig(t, nil)
	dialogOver(r)
	typed := func(ref, text string) fakeTurn {
		return calls(call(t, "type", map[string]any{"ref": ref, "text": text}))
	}
	r.chat.turns = []fakeTurn{
		typed("d1", "46001"), typed("s1", "kebab"), typed("s1", "pizza"),
		calls(call(t, "key", map[string]any{"key": "Escape"})), calls(doneWith(t, "x")),
	}

	_ = r.run(Task{})
	reqs := r.chat.moveRequests()
	for i, want := range []bool{false, true, true, true} {
		first, _, _ := strings.Cut(lastResult(reqs[i+1]), "\n")
		if got := strings.Contains(first, "The dialog is still open."); got != want {
			t.Errorf("step %d: %q, want it said: %t", i+1, first, want)
		}
	}
}

// TestAClickThatDoesNothingOnALongPage: the read after a click lists more of
// a long page than the one before it. That is not the click working, and what
// is in its way is still asked about.
func TestAClickThatDoesNothingOnALongPage(t *testing.T) {
	r := newRig(t, nil)
	shopFront(r)
	p := r.side.pages["https://search.example/"]
	p.cands = links(40)
	r.side.pages["https://search.example/"] = p
	r.chat.turns = []fakeTurn{calls(clickOn(t, "r1")), calls(doneWith(t, "12 EUR"))}

	_ = r.run(Task{})
	if got := lastResult(r.chat.moveRequests()[1]); !strings.Contains(got, "nothing on the page changed") {
		t.Errorf("the click's result: %q", got)
	}
	if n := r.dec.timesAsked(QuestionObstacle); n != 1 {
		t.Errorf("%d obstacle questions, want one", n)
	}
}

// TestAClickThatChangesAPicture: the picture is what the click did, it is
// named, and one the run had not seen is progress. Behind an open dialog the
// page changes its pictures by itself, and the click did nothing.
func TestAClickThatChangesAPicture(t *testing.T) {
	shows := func(ref, name, picture string) proto.Candidate {
		c := candidate(ref, "button", name)
		c.Picture = picture
		return c
	}
	gallery := func(r *rig, dialog bool) {
		extra := []proto.Candidate(nil)
		if dialog {
			d := candidate("d1", "textbox", "Postcode")
			d.InDialog = true
			extra = []proto.Candidate{d}
		}
		r.side.pages["https://search.example/"] = page{
			title: "Product", text: strings.Repeat("The widget, 12 EUR. ", 10),
			cands: append([]proto.Candidate{shows("r1", "Photo", "front"), shows("r2", "Thumbnail", "small")}, extra...),
		}
		r.side.reshuffle["r2"] = append([]proto.Candidate{shows("r1", "Photo", "back"), shows("r2", "Thumbnail", "small")}, extra...)
	}

	r := newRig(t, func(o *Options) { o.MaxMoveCalls = 1; o.MoveCallCeiling = 2 })
	gallery(r, false)
	r.chat.turns = []fakeTurn{calls(clickOn(t, "r2")), calls(doneWith(t, "x"))}
	if res := r.run(Task{}); res.Outcome != OutcomeDone {
		t.Fatalf("a picture not seen before is no progress: %q / %q", res.Outcome, res.Notes)
	}
	if got := lastResult(r.chat.moveRequests()[1]); !strings.Contains(got, "nothing but a picture changed") ||
		!strings.Contains(got, `another picture is shown in r1 button "Photo"`) {
		t.Errorf("the click's result: %q", got)
	}
	if n := r.dec.timesAsked(QuestionObstacle); n != 0 {
		t.Errorf("%d obstacle questions after a click that worked", n)
	}

	r = newRig(t, nil)
	gallery(r, true)
	r.chat.turns = []fakeTurn{calls(clickOn(t, "r2")), calls(doneWith(t, "x"))}
	_ = r.run(Task{})
	if got := lastResult(r.chat.moveRequests()[1]); !strings.Contains(got, "nothing on the page changed") {
		t.Errorf("a click behind a dialog: %q", got)
	}
}

// TestAPictureSeenBeforeIsNotNew: a gallery gone through back and forth shows
// nothing new the second time.
func TestAPictureSeenBeforeIsNotNew(t *testing.T) {
	tr := newTrack()
	for i, tc := range []struct {
		picture string
		news    bool
	}{{"front", true}, {"back", true}, {"front", false}, {"", false}} {
		c := candidate("r1", "button", "Photo")
		c.Picture = tc.picture
		if got := tr.pictured(proto.Observation{Candidates: []proto.Candidate{c}}); got != tc.news {
			t.Errorf("picture %d, %q: new %t, want %t", i, tc.picture, got, tc.news)
		}
	}
}
