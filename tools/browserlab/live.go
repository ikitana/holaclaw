package main

import (
	"context"
	"net/http"
	"strconv"
	"sync"
	"time"

	"holaclaw/internal/browser/proto"
	"holaclaw/internal/browser/sidecar"
)

// streamer is the browser's screencast.
type streamer interface {
	Stream(ctx context.Context, agent string, in <-chan proto.StreamMessage, v sidecar.Viewer) error
}

const (
	// liveRetry is how often a run whose browser is not up yet is tried again.
	liveRetry = 200 * time.Millisecond
	// livePoll is how long a page's request waits for the next picture, and
	// liveGone how long after its last one a page counts as gone.
	livePoll = 10 * time.Second
	liveGone = 2 * time.Second
)

// live hands the screencast of the run in flight to the pages watching, one
// picture a request. Nobody watching means no screencast: it costs the
// browser something, and a batch should not pay for it.
type live struct {
	src   streamer
	agent func() string // the browser of the run in flight, "" for none

	mu      sync.Mutex
	frame   []byte
	n       int           // the number of frame, 0 for none yet
	next    chan struct{} // closed when a newer frame arrives
	waiting int
	seen    time.Time
}

func newLive(src streamer, agent func() string) *live {
	return &live{src: src, agent: agent, next: make(chan struct{})}
}

// run follows the run in flight until ctx ends.
func (l *live) run(ctx context.Context) {
	t := time.NewTicker(liveRetry)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		if agent := l.agent(); agent != "" && l.watched() {
			l.follow(ctx, agent)
		}
	}
}

// follow is one screencast. It ends with the last page watching, or the run.
func (l *live) follow(ctx context.Context, agent string) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	go func() {
		t := time.NewTicker(liveRetry)
		defer t.Stop()
		for l.watched() && l.agent() == agent {
			select {
			case <-t.C:
			case <-ctx.Done():
				return
			}
		}
		cancel()
	}()
	// An error is a browser that is not up yet or just went: tried again.
	_ = l.src.Stream(ctx, agent, make(chan proto.StreamMessage), l)
}

func (l *live) watched() bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.waiting > 0 || time.Since(l.seen) < liveGone
}

// Frame is the screencast's: the page as it moves.
func (l *live) Frame(_ context.Context, jpeg []byte, _, _ int) error {
	l.show(append([]byte(nil), jpeg...))
	return nil
}

func (l *live) Meta(context.Context, proto.StreamMessage) error { return nil }

// show makes jpeg the latest picture. Every turn's screenshot comes here too:
// the screencast sends one painted frame in three, which for a page that
// stands still can be none.
func (l *live) show(jpeg []byte) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.frame = jpeg
	l.n++
	close(l.next)
	l.next = make(chan struct{})
}

// ServeHTTP answers with the latest picture once there is one newer than
// ?after, and with 204 when none came. X-Frame is its number.
func (l *live) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	after, _ := strconv.Atoi(r.URL.Query().Get("after"))
	l.mu.Lock()
	l.waiting++
	defer func() {
		l.waiting--
		l.seen = time.Now()
		l.mu.Unlock()
	}()
	// A number the lab never gave is a page left open since the last one.
	if l.n == 0 || l.n == after {
		next := l.next
		l.mu.Unlock()
		t := time.NewTimer(livePoll)
		select {
		case <-next:
		case <-t.C:
		case <-r.Context().Done():
		}
		t.Stop()
		l.mu.Lock()
	}
	if l.n == 0 || l.n == after {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	frame, n := l.frame, l.n
	// Not written under the lock: a slow page must not hold the browser up.
	l.mu.Unlock()
	defer l.mu.Lock()
	w.Header().Set("Content-Type", "image/jpeg")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Frame", strconv.Itoa(n))
	_, _ = w.Write(frame)
}
