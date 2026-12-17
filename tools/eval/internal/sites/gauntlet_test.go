package sites

import (
	"net/http"
	"strings"
	"testing"
)

// The page opens on the cookie banner, with the dismissable sign-in dialog
// behind it, and holds neither 45 days nor the details: those come from the
// details endpoint and, the return window, only from "Show more"'s.
func TestGauntletFactBehindShowMore(t *testing.T) {
	srv, client := newTestServer(t)
	_, page := get(t, client, srv.URL+withRun("/gauntlet/", "r1"))
	for _, want := range []string{"Accept all", "Sign in for a better experience", "Not now", `<main id="main" inert>`, "Standard returns: 30 days", "/gauntlet/more?run=r1"} {
		if !strings.Contains(page, want) {
			t.Fatalf("the page lacks %q: %s", want, page)
		}
	}
	for _, leak := range []string{"45 days", "Waterproof"} {
		if strings.Contains(page, leak) {
			t.Fatalf("the page holds %q before it loads", leak)
		}
	}

	_, details := get(t, client, srv.URL+withRun("/gauntlet/details", "r1"))
	if !strings.Contains(details, "Waterproof") || strings.Contains(details, "45 days") {
		t.Fatalf("details should load without the return window: %s", details)
	}
	_, more := get(t, client, srv.URL+withRun("/gauntlet/more", "r1"))
	if !strings.Contains(more, "returned within 45 days of delivery") {
		t.Fatalf("Show more lacks the return window: %s", more)
	}

	resp, signin := get(t, client, srv.URL+withRun("/gauntlet/signin", "r1"))
	if resp.StatusCode != http.StatusOK || strings.Contains(signin, "45 days") {
		t.Fatalf("sign-in page: status %d, %s", resp.StatusCode, signin)
	}
}
