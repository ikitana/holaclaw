package main

import (
	"context"
	"sync"
	"time"
)

// clock is the time a run is measured by: it stands still while the run is
// stopped for a person, so thinking about a turn costs the run nothing.
type clock struct {
	mu       sync.Mutex
	stopped  time.Duration // time spent stopped so far
	since    time.Time     // when the current stop began; zero while running
	realTime func() time.Time
}

func newClock() *clock { return &clock{realTime: time.Now} }

// Now is the real time less the time spent stopped.
func (c *clock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	now := c.realTime()
	if !c.since.IsZero() {
		now = c.since
	}
	return now.Add(-c.stopped)
}

func (c *clock) stop() {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.since.IsZero() {
		c.since = c.realTime()
	}
}

func (c *clock) start() {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.since.IsZero() {
		c.stopped += c.realTime().Sub(c.since)
		c.since = time.Time{}
	}
}

// limitTick is how often a run's time limit is looked at.
const limitTick = 50 * time.Millisecond

// limitCtx ends with context.DeadlineExceeded once limit has passed on the
// run's own clock. The executor reads its deadline off the wall clock, which
// a stop would run out, so the lab gives it a distant one and enforces the
// real one here, the way the executor expects to see it.
type limitCtx struct {
	context.Context
	done chan struct{}
	mu   sync.Mutex
	err  error
}

func withLimit(parent context.Context, c *clock, limit time.Duration) (context.Context, context.CancelFunc) {
	inner, cancel := context.WithCancel(parent)
	l := &limitCtx{Context: inner, done: make(chan struct{})}
	end := c.Now().Add(limit)
	go func() {
		t := time.NewTicker(limitTick)
		defer t.Stop()
		for {
			select {
			case <-inner.Done():
				l.end(inner.Err())
				return
			case <-t.C:
				if !c.Now().Before(end) {
					l.end(context.DeadlineExceeded)
					cancel()
					return
				}
			}
		}
	}()
	return l, cancel
}

func (l *limitCtx) end(err error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.err = err
	close(l.done)
}

func (l *limitCtx) Done() <-chan struct{} { return l.done }

func (l *limitCtx) Err() error {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.err
}
