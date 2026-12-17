package sites

import (
	"encoding/json"
	"strings"
	"testing"
)

// The page holds no workshop until its script fetches them: the endpoint
// gives Saturday's pottery at 14:30, the Sunday one at another time, and the
// page has the newsletter modal with its "Close" button.
func TestSpinnerScheduleLoadsLate(t *testing.T) {
	srv, client := newTestServer(t)
	_, page := get(t, client, srv.URL+withRun("/spinner/", "r1"))
	for _, leak := range []string{"14:30", "Pottery"} {
		if strings.Contains(page, leak) {
			t.Fatalf("the page holds %q before the fetch", leak)
		}
	}
	for _, want := range []string{"Loading workshops", `aria-label="Close"`, `aria-modal="true"`, "/spinner/workshops?run=r1", "setTimeout"} {
		if !strings.Contains(page, want) {
			t.Fatalf("the page lacks %q: %s", want, page)
		}
	}

	_, body := get(t, client, srv.URL+withRun("/spinner/workshops", "r1"))
	var list []workshop
	if err := json.Unmarshal([]byte(body), &list); err != nil {
		t.Fatalf("workshops: %v", err)
	}
	var sat, sun string
	for _, w := range list {
		if w.Name == "Pottery for beginners" {
			switch w.Day {
			case "Saturday":
				sat = w.Start
			case "Sunday":
				sun = w.Start
			}
		}
	}
	if sat != "14:30" || sun == "" || sun == sat {
		t.Fatalf("pottery starts Saturday %q, Sunday %q: want 14:30 and another time", sat, sun)
	}
}
