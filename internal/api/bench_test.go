package api

import (
	"context"
	"math"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"
)

// latencySamples is how many calls one measurement of TestAPILatencyBudget
// takes its p99 over.
const latencySamples = 2000

// latencyAttempts is how many measurements TestAPILatencyBudget may take
// before it fails.
const latencyAttempts = 5

// latencyBudget is the p99 the API may add on localhost.
const latencyBudget = time.Millisecond

// BenchmarkStatus measures the cheapest operation over a real unix socket,
// through the whole stack: listener, middlewares, handler, client.
func BenchmarkStatus(b *testing.B) {
	h := newHarness(b)
	opts, _ := h.serve(b, ServeOptions{})
	c, err := Dial(opts.Socket, "")
	if err != nil {
		b.Fatalf("dial: %v", err)
	}
	ctx := context.Background()
	if _, err := c.Status(ctx); err != nil {
		b.Fatalf("warm-up: %v", err)
	}
	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		if _, err := c.Status(ctx); err != nil {
			b.Fatalf("status: %v", err)
		}
	}
}

// TestAPILatencyBudget guards the API's performance budget: p99 of the
// API-added latency under 1 ms. It measures the handler in process, with no
// network in the way, so what it reports is the API's own cost:
// authentication, scope, routing, the handler and the JSON.
//
// The clock is the wall clock, so on a machine busy with other packages' tests
// the p99 measures the scheduler as much as the API. The best of a few
// measurements is kept: contention comes and goes between them, and an API
// that got slower is slow in every one.
func TestAPILatencyBudget(t *testing.T) {
	if testing.Short() {
		t.Skip("latency budget: skipped in short mode")
	}
	if raceEnabled {
		t.Skip("latency budget: the race detector makes the number meaningless")
	}
	h := newHarness(t)

	best := time.Duration(math.MaxInt64)
	for range latencyAttempts {
		p50, p99, slowest := measureStatus(t, h)
		t.Logf("GET /v1/status over %d calls: p50 %v, p99 %v, max %v", latencySamples, p50, p99, slowest)
		best = min(best, p99)
		if best < latencyBudget {
			return
		}
	}
	t.Fatalf("best p99 of %d measurements = %v, budget is %v", latencyAttempts, best, latencyBudget)
}

// measureStatus times latencySamples in-process GET /v1/status calls.
func measureStatus(t *testing.T, h *harness) (p50, p99, slowest time.Duration) {
	t.Helper()
	samples := make([]time.Duration, 0, latencySamples)
	for range latencySamples {
		req := httptest.NewRequest(http.MethodGet, BaseURL+"/status", nil)
		req.Header.Set("Authorization", "Bearer "+h.ownerToken)
		rec := httptest.NewRecorder()
		start := time.Now()
		h.h.ServeHTTP(rec, req)
		samples = append(samples, time.Since(start))
		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d", rec.Code)
		}
	}
	slices.Sort(samples)
	return samples[len(samples)/2], samples[(len(samples)*99)/100], samples[len(samples)-1]
}
