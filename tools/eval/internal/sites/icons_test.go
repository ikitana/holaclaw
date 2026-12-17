package sites

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
)

// The toolbar's buttons carry no name, the page holds no version, and only
// the gear's panel, the third, gives 4.17.2.
func TestIconsSettingsPanel(t *testing.T) {
	srv, client := newTestServer(t)
	_, page := get(t, client, srv.URL+withRun("/icons/", "r1"))
	for _, leak := range []string{"4.17.2", "3.9.0", "Settings", "aria-label", "<text"} {
		if strings.Contains(page, leak) {
			t.Fatalf("the page gives away %q before a click", leak)
		}
	}
	if n := strings.Count(page, "<title"); n != 1 {
		t.Fatalf("the page has %d <title>s, want only the document's", n)
	}
	if n := strings.Count(page, "<button"); n != len(iconPanels) {
		t.Fatalf("toolbar has %d buttons, want %d", n, len(iconPanels))
	}
	if !strings.Contains(page, "/icons/panel/3?run=r1") {
		t.Fatalf("the gear's panel URL lacks the run: %s", page)
	}

	panel := func(n string) iconPanel {
		t.Helper()
		resp, body := get(t, client, srv.URL+withRun("/icons/panel/"+n, "r1"))
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("panel %s: status %d", n, resp.StatusCode)
		}
		var p iconPanel
		if err := json.Unmarshal([]byte(body), &p); err != nil {
			t.Fatalf("panel %s: %v", n, err)
		}
		return p
	}
	if p := panel("3"); p.Title != "Settings" || !strings.Contains(strings.Join(p.Lines, "\n"), "App version 4.17.2") {
		t.Fatalf("the gear's panel = %+v", p)
	}
	if p := panel("2"); strings.Contains(strings.Join(p.Lines, "\n"), "4.17.2") {
		t.Fatalf("the help panel gives the settings' version: %+v", p)
	}
	if resp, _ := get(t, client, srv.URL+"/icons/panel/9"); resp.StatusCode != http.StatusNotFound {
		t.Fatalf("unknown panel: status %d, want 404", resp.StatusCode)
	}
}
