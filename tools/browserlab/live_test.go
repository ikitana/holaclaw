package main

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"regexp"
	"testing"
	"time"

	"holaclaw/internal/browser/proto"
	"holaclaw/internal/browser/sidecar"
)

// oneFrame is a browser that is not up at first, then sends one frame.
type oneFrame struct {
	tries int
	ended chan struct{}
}

func (s *oneFrame) Stream(ctx context.Context, _ string, _ <-chan proto.StreamMessage, v sidecar.Viewer) error {
	if s.tries++; s.tries == 1 {
		return &proto.Error{Code: proto.ErrNoSession}
	}
	_ = v.Frame(ctx, []byte("moving"), 1, 1)
	<-ctx.Done()
	close(s.ended)
	return nil
}

func TestLive(t *testing.T) {
	src := &oneFrame{ended: make(chan struct{})}
	l := newLive(src, func() string { return "lab-1" })
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); l.run(ctx) }()
	srv := httptest.NewServer(l)
	defer func() { srv.Close(); cancel(); <-done }()
	get := func(after string) (string, string) {
		resp, err := http.Get(srv.URL + "?after=" + after)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = resp.Body.Close() }()
		b, _ := io.ReadAll(resp.Body)
		return string(b), resp.Header.Get("X-Frame")
	}

	// A page that stands still sends no frame: the turn's picture shows it.
	l.show([]byte("still"))
	if b, n := get("0"); b != "still" || n != "1" {
		t.Fatalf("got %q, number %s", b, n)
	}
	if b, n := get("1"); b != "moving" || n != "2" {
		t.Fatalf("then %q, number %s", b, n)
	}
	// A page of a lab before this one is not left waiting.
	if b, _ := get("90"); b != "moving" {
		t.Fatalf("an old page got %q", b)
	}
	select {
	case <-src.ended:
	case <-time.After(3 * liveGone):
		t.Fatal("the screencast goes on with nobody watching")
	}
}

func TestThePageBringsItsOwnLook(t *testing.T) {
	b := newBench(t, &scripted{hang: true})
	refs := regexp.MustCompile(`/assets/[a-z0-9.-]+`).FindAllString(string(pageHTML), -1)
	if len(refs) < 5 {
		t.Fatalf("assets = %v", refs)
	}
	for _, ref := range append(refs, "/assets/none.css") {
		resp, err := http.Get(b.srv.URL + ref)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		if ok := resp.StatusCode == http.StatusOK; ok == (ref == "/assets/none.css") {
			t.Errorf("%s: %s", ref, resp.Status)
		}
	}
	if m := regexp.MustCompile(`(src|href)="?https?:|url\(https?:`).Find(pageHTML); m != nil {
		t.Errorf("the page loads something from outside: %s", m)
	}
}
