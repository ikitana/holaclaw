package browser

import (
	"errors"
	"strings"
	"testing"

	"holaclaw/internal/event"
	"holaclaw/internal/provider"
)

// shotBytes stands for a JPEG. It is distinctive so a test can look for it
// where no image may ever be.
const shotBytes = "QQJPEGQQ-bytes"

// pictureRun is the ordinary run — one click, then done on the result page —
// with done asking for a screenshot or not.
func pictureRun(t *testing.T, screenshot bool) (*rig, Result) {
	t.Helper()
	r := newRig(t, nil)
	r.searchSite()
	r.side.shot = []byte(shotBytes)
	r.chat.turns = []fakeTurn{
		calls(clickOn(t, "r2")),
		calls(call(t, "finish", map[string]any{"outcome": finishDone, "answer": "12 EUR", "screenshot": screenshot})),
	}
	return r, r.run(Task{Intent: "find the widget and send me a screenshot of the results"})
}

// shotEvents is the attributes of every browser.screenshot the run emitted.
func (r *rig) shotEvents() []map[string]any {
	var out []map[string]any
	for _, e := range r.typed(event.BrowserScreenshot) {
		out = append(out, r.attrs(e))
	}
	return out
}

// finishedScreenshot is the screenshot attribute of browser.task.finished,
// which is always there.
func (r *rig) finishedScreenshot() bool {
	r.t.Helper()
	v, ok := r.attrs(r.typed(event.BrowserTaskFinished)[0])["screenshot"].(bool)
	if !ok {
		r.t.Fatalf("browser.task.finished carries no screenshot bool")
	}
	return v
}

// TestDoneWithAScreenshotReturnsOne: the model asks for a screenshot with done,
// and the run ends with one JPEG of the page it ended on.
func TestDoneWithAScreenshotReturnsOne(t *testing.T) {
	r, res := pictureRun(t, true)
	if res.Outcome != OutcomeDone || res.Answer != "12 EUR" {
		t.Fatalf("outcome %q / %q, answer %q", res.Outcome, res.Notes, res.Answer)
	}
	if string(res.Screenshot) != shotBytes {
		t.Fatalf("screenshot %q, want the page's", res.Screenshot)
	}
	if !r.finishedScreenshot() {
		t.Error("browser.task.finished says no screenshot was returned")
	}
	evs := r.shotEvents()
	if len(evs) != 1 {
		t.Fatalf("%d browser.screenshot events, want 1: %v", len(evs), evs)
	}
	e := evs[0]
	if e["why"] != ShotReturn || e["attached"] != true || e["size"] != float64(len(shotBytes)) {
		t.Errorf("event %v", e)
	}
	if e["url"] != "https://search.example/results" || e["title"] != "Results" {
		t.Errorf("event names the page %v / %v", e["url"], e["title"])
	}
	// The screenshot is the model's call alone: no decision is asked about it.
	if r.dec.callCount() != 1 {
		t.Errorf("%d decision calls, want only the click's risk", r.dec.callCount())
	}
}

// TestDoneWithoutAScreenshotReturnsNone: the page is never photographed.
func TestDoneWithoutAScreenshotReturnsNone(t *testing.T) {
	r, res := pictureRun(t, false)
	if res.Outcome != OutcomeDone || res.Screenshot != nil || r.finishedScreenshot() {
		t.Fatalf("outcome %q, screenshot %q", res.Outcome, res.Screenshot)
	}
	if n := r.side.screenshots(); n != 0 {
		t.Errorf("%d screenshots, want none", n)
	}
}

// TestAFailingScreenshotKeepsTheOutcome: the model wants a picture and the
// sidecar cannot take one. The run is done all the same, without one.
func TestAFailingScreenshotKeepsTheOutcome(t *testing.T) {
	r := newRig(t, nil)
	r.searchSite()
	r.side.shotErr = errors.New("the tab is gone")
	r.chat.turns = []fakeTurn{calls(call(t, "finish", map[string]any{"outcome": finishDone, "answer": "12 EUR", "screenshot": true}))}

	res := r.run(Task{})
	if res.Outcome != OutcomeDone || res.Answer != "12 EUR" {
		t.Fatalf("outcome %q / %q, answer %q", res.Outcome, res.Notes, res.Answer)
	}
	if res.Screenshot != nil || r.finishedScreenshot() {
		t.Error("a screenshot was returned though none could be taken")
	}
	if evs := r.shotEvents(); len(evs) != 0 {
		t.Errorf("a screenshot that was not taken was logged: %v", evs)
	}
}

// TestAScreenReadIsLoggedNotAttached: the screenshot a page with no text was
// read off is on the trace, and not returned unless done asks for one.
func TestAScreenReadIsLoggedNotAttached(t *testing.T) {
	r := newRig(t, func(o *Options) { o.ChatModel = provider.Model{Name: "chat", Vision: true, Tools: true} })
	r.searchSite()
	p := r.side.pages["https://search.example/results"]
	p.text = ""
	r.side.pages["https://search.example/results"] = p
	r.side.shot = []byte(shotBytes)
	r.chat.turns = []fakeTurn{calls(clickOn(t, "r2")), calls(doneWith(t, "12 EUR"))}
	r.chat.replies = []string{"12 EUR"}

	res := r.run(Task{})
	if res.Outcome != OutcomeDone || res.Screenshot != nil {
		t.Fatalf("outcome %q / %q", res.Outcome, res.Notes)
	}
	evs := r.shotEvents()
	if len(evs) != 1 || evs[0]["why"] != ShotThin || evs[0]["attached"] != false {
		t.Fatalf("events %v, want one thin screenshot, not attached", evs)
	}
	if got := toolResults(r.chat.moveRequests()[1]); !strings.Contains(got[0], "read off the screen:\n12 EUR") {
		t.Errorf("the screen read is not shown with the page it was read off: %q", got[0])
	}
}

// TestNoImageBytesReachATraceOrALog: the image is returned to the agent and
// shown to a model that can look at it. No event and no log line carries it.
func TestNoImageBytesReachATraceOrALog(t *testing.T) {
	r, res := pictureRun(t, true)
	if string(res.Screenshot) != shotBytes {
		t.Fatalf("no screenshot to look for: %q", res.Screenshot)
	}
	if strings.Contains(r.every(), "QQJPEGQQ") || strings.Contains(r.logs.String(), "QQJPEGQQ") {
		t.Error("an event or a log line carries the image")
	}
	for _, req := range r.chat.requests() {
		for _, m := range req.Messages {
			if strings.Contains(m.Text(), "QQJPEGQQ") {
				t.Error("a move call carries the image")
			}
		}
	}
}
