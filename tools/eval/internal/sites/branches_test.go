package sites

import (
	"net/http"
	"regexp"
	"strings"
	"testing"
)

// Every branch page is long and carries its own count; Elm Cross has the
// most staff, and the decoy numbers are on the pages tasks.toml says.
func TestBranchesCounts(t *testing.T) {
	srv, client := newTestServer(t)
	_, index := get(t, client, srv.URL+withRun("/branches/", "r1"))
	if n := strings.Count(index, "<li><a href="); n != 6 {
		t.Fatalf("index lists %d branches, want 6", n)
	}
	if regexp.MustCompile(`\b52\b`).MatchString(index) {
		t.Fatal("the index gives the count away")
	}
	tag := regexp.MustCompile(`(?s)<style>.*</style>|<[^>]*>`)
	want := map[string]string{
		"northgate":     "employs 41 people",
		"saltmarsh":     "A team of 38 staff",
		"elm-cross":     "Altogether 52 members of staff",
		"quayside":      "headcount stands at 47",
		"hollin-bridge": "has 29 paid staff",
		"ashby-vale":    "currently has 50 employees",
	}
	decoys := map[string]string{
		"quayside":      "grow to 70 staff by 2028",
		"hollin-bridge": "61 volunteers",
		"ashby-vale":    "had 55 staff",
	}
	for slug, sentence := range want {
		_, page := get(t, client, srv.URL+withRun("/branches/"+slug, "r1"))
		if !strings.Contains(page, sentence) {
			t.Fatalf("%s lacks %q", slug, sentence)
		}
		if d := decoys[slug]; d != "" && !strings.Contains(page, d) {
			t.Fatalf("%s lacks its decoy %q", slug, d)
		}
		if n := len(tag.ReplaceAllString(page, "")); n < 3000 || n > 5000 {
			t.Fatalf("%s: %d bytes of text, want 3-5 KB", slug, n)
		}
		if strings.Contains(page, "{name}") {
			t.Fatalf("%s: unfilled placeholder", slug)
		}
	}
	if resp, _ := get(t, client, srv.URL+"/branches/nowhere"); resp.StatusCode != http.StatusNotFound {
		t.Fatalf("unknown branch: status %d, want 404", resp.StatusCode)
	}
}
