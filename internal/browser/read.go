package browser

import (
	"context"
	"errors"
	"fmt"
	"time"

	"holaclaw/internal/browser/proto"
	"holaclaw/internal/event"
)

// Reading a page without running a task (docs/browser.md §10): `web.search`
// and `fetch` with `via: browser` want the document Chromium rendered, not an
// answer. There is no loop, no model call and no step that commits anything:
// one navigation, one wait for the page to go quiet, one read. Everything else
// is a run's: the agent's one-at-a-time queue, a page of its own, the
// allow-list, and a person who is driving keeps the browser until they hand it
// back.

// What Read reports when the page is not there to be read. Anything else is
// the executor's own failure.
var (
	// ErrNotAllowed is an address, or the one it redirected to, off the
	// agent's allow-list.
	ErrNotAllowed = errors.New("browser: the address is off the allow-list")
	// ErrNoPage is a page that could not be opened, or not in time.
	ErrNoPage = errors.New("browser: the page could not be opened")
)

const (
	// readDeadline bounds one Read once it has the browser.
	readDeadline = 60 * time.Second
	// readSettle is how long a page gets to go quiet after its load before
	// it is read as it stands.
	readSettle = 10 * time.Second
)

// Read opens t.URL in the agent's browser and returns the document as
// rendered. t.Intent is not used.
func (e *Executor) Read(ctx context.Context, t Task) (proto.Content, error) {
	switch {
	case t.Agent == "":
		return proto.Content{}, errors.New("browser: read without an agent")
	case !isHTTPURL(t.URL):
		return proto.Content{}, errors.New("browser: read URL is not http(s)")
	}
	r := &run{task: t, track: newTrack()}
	release, err := e.acquire(ctx, t.Agent, func() {
		e.log(r).Info("browser: waiting for another run of this agent to give the browser back")
		e.emit(ctx, r, event.BrowserStep, queuedAttrs{Held: heldQueued, Why: whyBusyRun})
	})
	if err != nil {
		return proto.Content{}, err
	}
	defer release()

	parent := ctx
	ctx, cancel := context.WithTimeout(ctx, readDeadline)
	defer cancel()
	c, err := e.read(ctx, r)
	// The read's own deadline is a page that did not open in time; the
	// caller's context ending is the caller's.
	if err != nil && ctx.Err() != nil && parent.Err() == nil {
		return proto.Content{}, fmt.Errorf("%w: timed out", ErrNoPage)
	}
	return c, err
}

func (e *Executor) read(ctx context.Context, r *run) (proto.Content, error) {
	if err := e.waitReleased(ctx, r); err != nil {
		return proto.Content{}, err
	}
	if _, err := e.o.Sidecar.Open(ctx, r.task.Agent, proto.OpenRequest{Allow: r.task.Allow, Fresh: true}); err != nil {
		return proto.Content{}, fmt.Errorf("browser: open: %w", err)
	}
	res, err := e.act(ctx, r, proto.Action{Kind: proto.ActNavigate, URL: r.task.URL})
	if err != nil {
		return proto.Content{}, fmt.Errorf("browser: open url: %w", err)
	}
	if !res.OK {
		if res.Code == proto.ErrNotAllowed {
			e.emitBlocked(ctx, r, whyNotAllowed)
			return proto.Content{}, ErrNotAllowed
		}
		return proto.Content{}, ErrNoPage
	}
	if _, err := e.waitQuiet(ctx, r, proto.WaitQuiet, readSettle); err != nil {
		return proto.Content{}, fmt.Errorf("browser: wait: %w", err)
	}
	if err := e.waitReleased(ctx, r); err != nil {
		return proto.Content{}, err
	}
	c, err := e.o.Sidecar.Content(ctx, r.task.Agent)
	if err != nil {
		return proto.Content{}, fmt.Errorf("browser: content: %w", err)
	}
	return c, nil
}
