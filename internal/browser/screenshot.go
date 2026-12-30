package browser

import (
	"context"

	"holaclaw/internal/browser/proto"
	"holaclaw/internal/event"
)

// Screenshots: every one a run takes is reported as a browser.screenshot
// event, and a run that ends with done may return one of the page it ended on.
// The image is the page's own pixels. It reaches a model that can look at it,
// and the agent as an attachment; it never reaches a log, a trace or an event.

// What a browser.screenshot event carries as why: what the screenshot was for.
const (
	ShotThin     = "thin"     // a page with no text, read off the screen
	ShotReturn   = "return"   // the picture a run returns with its answer
	ShotLook     = "look"     // what the look tool asked about
	ShotTakeover = "takeover" // the one a chat channel gets with a takeover request
)

// ScreenshotAttrs is a browser.screenshot event: one per screenshot taken,
// whatever took it. URL and Title are the page's, the two page-derived values
// the trace carries anyway; they are absent on a takeover's. Attached says the
// image was returned to the agent.
type ScreenshotAttrs struct {
	Why      string `json:"why"`
	Size     int    `json:"size"`
	TookMS   int64  `json:"took_ms"`
	URL      string `json:"url,omitempty"`
	Title    string `json:"title,omitempty"`
	Attached bool   `json:"attached"`
}

// shotUse is what became of a screenshot once it was taken.
type shotUse int

const (
	shotKept     shotUse = iota // a model looked at it, and that was all
	shotAttached                // it was returned to the agent
)

// shot is one screenshot and what its event says of it.
type shot struct {
	data  []byte
	cut   bool // only part of the element it is of fits the screen
	attrs ScreenshotAttrs
}

// shoot takes one screenshot of the page obs was read off, of the element ref
// alone unless it is "". nil when the sidecar could not take one.
func (e *Executor) shoot(ctx context.Context, r *run, why string, obs proto.Observation, ref string) *shot {
	start := e.now()
	s, err := e.o.Sidecar.Screenshot(ctx, r.task.Agent, proto.ScreenshotRequest{Ref: ref})
	if err != nil || len(s.JPEG) == 0 {
		return nil
	}
	return &shot{data: s.JPEG, cut: s.Cut, attrs: ScreenshotAttrs{
		Why: why, Size: len(s.JPEG), TookMS: e.now().Sub(start).Milliseconds(),
		URL: obs.URL, Title: obs.Title,
	}}
}

// emitShot reports a screenshot and what became of it; nil is none taken.
func (e *Executor) emitShot(ctx context.Context, r *run, s *shot, use shotUse) {
	if s == nil {
		return
	}
	a := s.attrs
	a.Attached = use == shotAttached
	e.emit(ctx, r, event.BrowserScreenshot, a)
}

// returnShot is the screenshot a done run returns with its answer, or nil
// when the sidecar could not take one: the run is done all the same.
func (e *Executor) returnShot(ctx context.Context, r *run, obs proto.Observation) []byte {
	s := e.shoot(ctx, r, ShotReturn, obs, "")
	if s == nil {
		e.log(r).Info("browser: the page could not be photographed for the answer")
		return nil
	}
	e.emitShot(ctx, r, s, shotAttached)
	return s.data
}
