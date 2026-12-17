package sites

import (
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

// The rejected budget motion and the approving one are in different
// meetings with different seconders, every page is long and linked to its
// neighbours, and no other meeting approves the budget.
func TestArchiveBudgetFacts(t *testing.T) {
	srv, client := newTestServer(t)
	_, index := get(t, client, srv.URL+withRun("/archive/", "r1"))
	if n := strings.Count(index, "<li><a href="); n != 12 {
		t.Fatalf("index lists %d meetings, want 12", n)
	}
	tag := regexp.MustCompile(`(?s)<style>.*</style>|<[^>]*>`)
	pages := map[int]string{}
	for n := 1; n <= 12; n++ {
		_, page := get(t, client, srv.URL+withRun("/archive/"+strconv.Itoa(n), "r1"))
		pages[n] = page
		if size := len(tag.ReplaceAllString(page, "")); size < 3000 || size > 5000 {
			t.Fatalf("meeting %d: %d bytes of text, want 3-5 KB", n, size)
		}
		if got := strings.Contains(page, "Previous meeting"); got != (n > 1) {
			t.Fatalf("meeting %d: Previous link = %t", n, got)
		}
		if got := strings.Contains(page, "Next meeting"); got != (n < 12) {
			t.Fatalf("meeting %d: Next link = %t", n, got)
		}
		if got := strings.Contains(page, "the annual budget is approved"); got != (n == 9) {
			t.Fatalf("meeting %d: approves the budget = %t", n, got)
		}
		if got := strings.Contains(page, "Calloway. "); got != (n == 6) {
			t.Fatalf("meeting %d: Calloway seconds a motion = %t", n, got)
		}
	}
	for _, want := range []string{"Minutes of the committee meeting of 8 June 2026", "seconded by Ines Calloway", "The motion was rejected"} {
		if !strings.Contains(pages[6], want) {
			t.Fatalf("meeting 6 lacks %q", want)
		}
	}
	for _, want := range []string{"Minutes of the committee meeting of 14 September 2026", "seconded by Barnaby Oakes", "The motion was carried"} {
		if !strings.Contains(pages[9], want) {
			t.Fatalf("meeting 9 lacks %q", want)
		}
	}
	if strings.Contains(pages[9], "Wren Atherley,") {
		t.Fatal("meeting 9 lists an absent member as present")
	}
	for _, p := range []string{"/archive/0", "/archive/13", "/archive/june"} {
		if resp, _ := get(t, client, srv.URL+p); resp.StatusCode != http.StatusNotFound {
			t.Fatalf("%s: status %d, want 404", p, resp.StatusCode)
		}
	}
}
