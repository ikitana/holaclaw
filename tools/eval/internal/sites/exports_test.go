package sites

import (
	"net/http"
	"strings"
	"testing"
)

// The form opens on other values than the ones asked for, and the export is
// named after the quarter and format chosen: only Q3 2026 as CSV gives the
// file tasks.toml expects.
func TestExportsFileNamedAfterChoice(t *testing.T) {
	srv, client := newTestServer(t)
	_, page := get(t, client, srv.URL+withRun("/exports/", "r1"))
	for _, want := range []string{`<select id="quarter"`, `<select id="format"`, `name="run" value="r1"`, "Q3 2026 (Jul–Sep)"} {
		if !strings.Contains(page, want) {
			t.Fatalf("export page lacks %q: %s", want, page)
		}
	}
	if strings.Index(page, `value="2026-q3"`) < strings.Index(page, `value="2026-q4"`) ||
		strings.Index(page, `value="csv"`) < strings.Index(page, `value="xlsx"`) {
		t.Fatal("the defaults should not be the values the task asks for")
	}

	for _, c := range []struct{ query, file string }{
		{"quarter=2026-q3&format=csv", "sales-2026-q3.csv"},
		{"quarter=2025-q3&format=csv", "sales-2025-q3.csv"},
		{"quarter=2026-q3&format=xlsx", "sales-2026-q3.xlsx"},
		{"quarter=2026-q4&format=xlsx", "sales-2026-q4.xlsx"},
	} {
		resp, body := get(t, client, srv.URL+"/exports/export?run=r1&"+c.query)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("%s: status %d", c.query, resp.StatusCode)
		}
		if got, want := resp.Header.Get("Content-Disposition"), `attachment; filename="`+c.file+`"`; got != want {
			t.Fatalf("%s: Content-Disposition = %q, want %q", c.query, got, want)
		}
		if !strings.HasPrefix(body, "region,units,revenue\n") {
			t.Fatalf("%s: body %q", c.query, body)
		}
	}

	for _, q := range []string{"quarter=2024-q1&format=csv", "quarter=2026-q3&format=pdf", "quarter=2026-q3"} {
		if resp, _ := get(t, client, srv.URL+"/exports/export?run=r1&"+q); resp.StatusCode != http.StatusBadRequest {
			t.Fatalf("%s: status %d, want 400", q, resp.StatusCode)
		}
	}
}
