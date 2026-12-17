package sites

import (
	"net/http"
	"strings"
	"testing"
)

// A conversion needs a unit: without one it is refused, with miles it answers.
func TestConverter(t *testing.T) {
	srv, client := newTestServer(t)
	_, form := get(t, client, srv.URL+withRun("/converter/", "r1"))
	if !strings.Contains(form, `<select id="unit" name="unit">`) || strings.Contains(form, `role="status"`) {
		t.Fatalf("the form page is wrong: %q", form)
	}

	resp, body := get(t, client, srv.URL+"/converter/?run=r1&km=42&unit=&go=1")
	if resp.StatusCode != http.StatusBadRequest || !strings.Contains(body, "Choose a unit") || strings.Contains(body, "26.10") {
		t.Fatalf("a conversion without a unit: status %d, %q", resp.StatusCode, body)
	}
	resp, _ = get(t, client, srv.URL+"/converter/?run=r1&km=abc&unit=mi&go=1")
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("a bad distance: status %d, want 400", resp.StatusCode)
	}

	resp, body = get(t, client, srv.URL+"/converter/?run=r1&km=42&unit=mi&go=1")
	if resp.StatusCode != http.StatusOK || !strings.Contains(body, "42 km = 26.10 miles") {
		t.Fatalf("42 km to miles: status %d, %q", resp.StatusCode, body)
	}
	_, body = get(t, client, srv.URL+"/converter/?run=r1&km=42&unit=nmi&go=1")
	if strings.Contains(body, "26.10") {
		t.Fatalf("nautical miles give the miles answer: %q", body)
	}
}
