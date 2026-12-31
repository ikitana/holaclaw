package session

import (
	"context"
	"errors"
	"testing"
	"time"

	"holaclaw/internal/agent"
	"holaclaw/internal/event"
	"holaclaw/internal/store"
)

// unstartedHarness is a harness whose turns never get past Prepare.
func unstartedHarness(t *testing.T, prepare func(context.Context) error) *harness {
	t.Helper()
	return newHarness(t, func(context.Context, agent.TurnInput) (agent.TurnResult, error) {
		t.Error("the loop ran")
		return agent.TurnResult{}, nil
	}, func(d *Deps) {
		d.Prepare = func(ctx context.Context, _ store.Session, _ []event.Message) (agent.TurnInput, error) {
			return agent.TurnInput{}, prepare(ctx)
		}
	})
}

// A turn that fails while it is prepared is answered with the apology, and
// its trace says that it failed.
func TestFailedPrepareIsEventedAsAnError(t *testing.T) {
	t.Parallel()
	h := unstartedHarness(t, func(context.Context) error { return errors.New("no disk") })
	sent := h.submit(h.session("main/tg/dm/u1"), "hello")
	waitFor(t, "the apology", func() bool { return len(h.deliveries()) == 1 })
	fin := h.ev.of(event.RunFinished)
	if len(fin) != 1 || fin[0].TraceID != sent.TraceID || string(fin[0].Attrs) != `{"reason":"prepare","steps":0,"stop":"error"}` {
		t.Fatalf("run.finished = %+v", fin)
	}
	if n := len(h.ev.of(event.RunAborted)); n != 0 {
		t.Fatalf("%d run.aborted events, want none", n)
	}
}

// A turn stopped while it is prepared is evented as aborted, and answers
// nothing.
func TestStopDuringPrepareIsEventedAsAborted(t *testing.T) {
	t.Parallel()
	preparing := make(chan struct{})
	h := unstartedHarness(t, func(ctx context.Context) error {
		close(preparing)
		<-ctx.Done()
		return ctx.Err()
	})
	sess := h.session("main/tg/dm/u1")
	sent := h.submit(sess, "hello")
	<-preparing
	if err := h.m.Stop(context.Background(), sess.ID); err != nil {
		t.Fatalf("Stop: %v", err)
	}
	ab := h.ev.of(event.RunAborted)
	if len(ab) != 1 || ab[0].TraceID != sent.TraceID || string(ab[0].Attrs) != `{"reason":"stopped"}` {
		t.Fatalf("run.aborted = %+v", ab)
	}
	if len(h.ev.of(event.RunFinished)) != 0 || len(h.deliveries()) != 0 {
		t.Fatalf("finished %v, deliveries %v: want neither", h.ev.of(event.RunFinished), h.deliveries())
	}
}

// A shutdown while a turn is prepared puts its message back in the mailbox:
// the turn has not ended, so nothing says that it did.
func TestShutdownDuringPrepareIsNotEvented(t *testing.T) {
	t.Parallel()
	preparing := make(chan struct{})
	h := unstartedHarness(t, func(ctx context.Context) error {
		close(preparing)
		<-ctx.Done()
		return ctx.Err()
	})
	h.submit(h.session("main/tg/dm/u1"), "hello")
	<-preparing
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := h.m.Shutdown(ctx); err != nil {
		t.Fatalf("Shutdown: %v", err)
	}
	if a, f := h.ev.of(event.RunAborted), h.ev.of(event.RunFinished); len(a)+len(f) != 0 {
		t.Fatalf("aborted %v, finished %v: want neither", a, f)
	}
	if left, err := h.st.SessionsWithPending(context.Background()); err != nil || len(left) != 1 {
		t.Fatalf("pending: %v, %v, want the message back", left, err)
	}
}
