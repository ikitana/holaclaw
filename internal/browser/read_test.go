package browser

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"holaclaw/internal/browser/proto"
	"holaclaw/internal/event"
)

const readURL = "https://shop.example/list"

func readTask() Task {
	return Task{Agent: "muse", URL: readURL, TraceID: event.NewID(), Allow: []string{"shop.example"}}
}

// A read is one navigation on a page of its own, one wait for the page to go
// quiet and one read of the document: no model is asked anything.
func TestReadReturnsTheRenderedDocument(t *testing.T) {
	r := newRig(t, nil)
	r.side.pages[readURL] = page{title: "Widgets"}
	r.side.html = map[string]string{readURL: "<html><body><h1>Widgets</h1></body></html>"}

	doc, err := r.exec.Read(context.Background(), readTask())
	if err != nil {
		t.Fatalf("Read: %v", err)
	}
	if doc.URL != readURL || doc.Title != "Widgets" || doc.HTML != r.side.html[readURL] {
		t.Fatalf("doc = %+v", doc)
	}
	if opens, freshes := r.side.openCounts(); opens != 1 || freshes != 1 {
		t.Errorf("opens = %d, fresh = %d; want one fresh open", opens, freshes)
	}
	var kinds []proto.ActionKind
	for _, a := range r.side.actions() {
		kinds = append(kinds, a.Kind)
	}
	if !slices.Equal(kinds, []proto.ActionKind{proto.ActNavigate, proto.ActWait}) {
		t.Errorf("actions = %v, want a navigate then a wait", kinds)
	}
	if r.side.observeCount() != 0 || len(r.chat.reqs) != 0 || r.dec.calls != 0 {
		t.Errorf("observes = %d, chat calls = %d, decide calls = %d; a read asks no model and reads no shortlist",
			r.side.observeCount(), len(r.chat.reqs), r.dec.calls)
	}
	if n := len(r.typed(event.BrowserTaskStarted)) + len(r.typed(event.BrowserTaskFinished)); n != 0 {
		t.Errorf("%d task events: a read is not a run", n)
	}
}

func TestReadRefusals(t *testing.T) {
	ctx := context.Background()
	r := newRig(t, nil)
	if _, err := r.exec.Read(ctx, Task{URL: readURL}); err == nil {
		t.Error("a read without an agent was accepted")
	}
	for _, u := range []string{"", "file:///etc/passwd", "shop.example"} {
		if _, err := r.exec.Read(ctx, Task{Agent: "muse", URL: u}); err == nil {
			t.Errorf("a read of %q was accepted", u)
		}
	}
	if opens, _ := r.side.openCounts(); opens != 0 {
		t.Errorf("a refused read opened the browser %d times", opens)
	}
}

// An address off the allow-list is ErrNotAllowed and a browser.blocked event;
// any other failed navigation is ErrNoPage. Neither reads the document.
func TestReadNavigationFailures(t *testing.T) {
	for _, tc := range []struct {
		code    proto.ErrorCode
		want    error
		blocked int
	}{
		{proto.ErrNotAllowed, ErrNotAllowed, 1},
		{proto.ErrTimeout, ErrNoPage, 0},
		{proto.ErrBrowser, ErrNoPage, 0},
	} {
		r := newRig(t, nil)
		r.side.on[string(proto.ActNavigate)] = &behaviour{code: tc.code}
		_, err := r.exec.Read(context.Background(), readTask())
		if !errors.Is(err, tc.want) {
			t.Errorf("%s: err = %v, want %v", tc.code, err, tc.want)
		}
		if n := len(r.typed(event.BrowserBlocked)); n != tc.blocked {
			t.Errorf("%s: %d browser.blocked events, want %d", tc.code, n, tc.blocked)
		}
		if r.side.reads != 0 {
			t.Errorf("%s: the document was read after a failed navigation", tc.code)
		}
	}
}

// A sidecar that fails is the executor's own failure, not a page that is not
// there.
func TestReadSidecarError(t *testing.T) {
	r := newRig(t, nil)
	r.side.contentErr = &proto.Error{Code: proto.ErrBrowser, Detail: "crashed"}
	_, err := r.exec.Read(context.Background(), readTask())
	if err == nil || errors.Is(err, ErrNoPage) || errors.Is(err, ErrNotAllowed) {
		t.Fatalf("err = %v, want the sidecar's error", err)
	}
}

// A read waits its turn behind the agent's other browser work, and says so
// on the trace; a person who is driving keeps the browser until they hand it
// back.
func TestReadQueuesBehindARunAndAPerson(t *testing.T) {
	r := newRig(t, nil)
	r.side.html = map[string]string{readURL: "<p>ok</p>"}
	release, err := r.exec.acquire(context.Background(), "muse", nil)
	if err != nil {
		t.Fatal(err)
	}
	hold := make(chan struct{})
	r.humans.hold = hold

	done := make(chan error, 1)
	go func() {
		_, err := r.exec.Read(context.Background(), readTask())
		done <- err
	}()
	waitFor(t, "the queued step", func() bool { return len(r.typed(event.BrowserStep)) == 1 })
	if a := r.attrs(r.typed(event.BrowserStep)[0]); a["held"] != heldQueued {
		t.Errorf("step = %v, want held: %s", a, heldQueued)
	}
	if opens, _ := r.side.openCounts(); opens != 0 {
		t.Fatal("a queued read opened the browser")
	}
	release()
	// It has the browser now, and a person holds the takeover lock.
	waitFor(t, "the read to ask whether a person is driving", func() bool {
		r.humans.mu.Lock()
		defer r.humans.mu.Unlock()
		return r.humans.waits > 0
	})
	if opens, _ := r.side.openCounts(); opens != 0 {
		t.Fatal("the read opened the browser under a person")
	}
	close(hold)
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Read: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the read never finished")
	}
}

// A caller that gives up while queued gets its own context's error, not a
// page that could not be opened.
func TestReadCancelledWhileQueued(t *testing.T) {
	r := newRig(t, nil)
	release, err := r.exec.acquire(context.Background(), "muse", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := r.exec.Read(ctx, readTask()); !errors.Is(err, context.Canceled) || errors.Is(err, ErrNoPage) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
}

func TestNarrow(t *testing.T) {
	spans := make([]string, 40)
	for i := range spans {
		spans[i] = "filler line"
	}
	spans[20] = "Opening hours"
	spans[21] = "Monday to Friday, 9 to 5"
	spans[35] = "Our opening party was in 2019; hours of fun"

	// The spans the words appear in, with two before and eight after, in
	// page order.
	got := Narrow(spans, "what are the opening hours?", 1<<20)
	want := []int{18, 19, 20, 21, 22, 23, 24, 25, 26, 27, 28, 33, 34, 35, 36, 37, 38, 39}
	if !slices.Equal(got, want) {
		t.Errorf("Narrow = %v\nwant     %v", got, want)
	}
	// A tight budget keeps the best matches and stops, never over it.
	tight := Narrow(spans, "opening hours", len(spans[20])+len(spans[35])+2)
	if !slices.Equal(tight, []int{20, 35}) {
		t.Errorf("tight budget = %v, want the two spans that match", tight)
	}
	// A match is never dropped for being larger than the budget.
	if one := Narrow(spans, "opening hours", 1); !slices.Equal(one, []int{20}) {
		t.Errorf("budget of 1 = %v, want the first match", one)
	}
	// Accents and case fold.
	if got := Narrow([]string{"Horário de ABERTURA", "closed"}, "horario abertura", len("Horário de ABERTURA")); !slices.Equal(got, []int{0}) {
		t.Errorf("folded match = %v, want [0]", got)
	}
	for _, about := range []string{"zebra", "the and for", ""} {
		if got := Narrow(spans, about, 1<<20); got != nil {
			t.Errorf("Narrow(%q) = %v, want nil", about, got)
		}
	}
	if got := Narrow(nil, "opening", 100); got != nil {
		t.Errorf("no spans = %v, want nil", got)
	}
}
