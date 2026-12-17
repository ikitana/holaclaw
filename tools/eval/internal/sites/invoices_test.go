package sites

import (
	"net/http"
	"strings"
	"testing"
)

// The asked-for invoice is on the last page among its decoys, and only its
// own page links the PDF tasks.toml expects.
func TestInvoicesTargetAndDecoys(t *testing.T) {
	srv, client := newTestServer(t)
	_, page1 := get(t, client, srv.URL+withRun("/invoices/", "r1"))
	if !strings.Contains(page1, "Page 1 of 4") || strings.Contains(page1, "INV-0334") {
		t.Fatalf("page 1 should not list the target: %s", page1)
	}
	if !strings.Contains(page1, "INV-0306") || !strings.Contains(page1, "12 March 2025") {
		t.Fatalf("page 1 lacks the year-before decoy: %s", page1)
	}
	_, page4 := get(t, client, srv.URL+"/invoices/?page=4&run=r1")
	for _, want := range []string{
		"Page 4 of 4", "INV-0334", "8 March 2026", "INV-0333", "Fernwood Joiners Ltd", "26 March 2026",
		"INV-0336", "Previous", `href="/invoices/INV-0334?run=r1"`,
	} {
		if !strings.Contains(page4, want) {
			t.Fatalf("page 4 lacks %q: %s", want, page4)
		}
	}
	if strings.Contains(page4, ">Next<") {
		t.Fatal("the last page should have no Next")
	}

	_, item := get(t, client, srv.URL+withRun("/invoices/INV-0334", "r1"))
	if !strings.Contains(item, "Fernwood Joinery") || !strings.Contains(item, "8 March 2026") ||
		!strings.Contains(item, `href="/invoices/INV-0334.pdf?run=r1"`) {
		t.Fatalf("the target's page is wrong: %s", item)
	}

	for _, c := range []struct{ number, customer string }{
		{"INV-0334", "Fernwood Joinery 8 March 2026"},
		{"INV-0333", "Fernwood Joiners Ltd 26 March 2026"},
	} {
		resp, body := get(t, client, srv.URL+withRun("/invoices/"+c.number+".pdf", "r1"))
		if got, want := resp.Header.Get("Content-Disposition"), `attachment; filename="`+c.number+`.pdf"`; got != want {
			t.Fatalf("Content-Disposition = %q, want %q", got, want)
		}
		if resp.Header.Get("Content-Type") != "application/pdf" || !strings.HasPrefix(body, "%PDF-1.4") ||
			!strings.HasSuffix(body, "%%EOF\n") || !strings.Contains(body, c.number+" "+c.customer) {
			t.Fatalf("%s: not its PDF: %q", c.number, body)
		}
	}

	for _, p := range []string{"/invoices/INV-0999", "/invoices/INV-0999.pdf"} {
		if resp, _ := get(t, client, srv.URL+p); resp.StatusCode != http.StatusNotFound {
			t.Fatalf("%s: status %d, want 404", p, resp.StatusCode)
		}
	}
}
