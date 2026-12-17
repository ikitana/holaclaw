package sites

import (
	"net/http"
	"strings"
	"testing"
)

// The home page's menu reaches Installation in one click, and the page has the
// minimum RAM next to the recommended one.
func TestDocsInstallation(t *testing.T) {
	srv, client := newTestServer(t)
	_, home := get(t, client, srv.URL+withRun("/docs/", "r1"))
	if !strings.Contains(home, `href="/docs/getting-started/installation?run=r1"`) {
		t.Fatalf("home menu lacks Installation: %q", home)
	}
	_, page := get(t, client, srv.URL+withRun("/docs/getting-started/installation", "r1"))
	for _, want := range []string{"4 GB of RAM", "8 GB of RAM"} {
		if !strings.Contains(page, want) {
			t.Fatalf("installation page lacks %q: %q", want, page)
		}
	}
}

// Reference › Network › Retries has the limit, Backoff has the first wait and is
// linked only from Retries' "see also", and Storage's Retries has other values.
func TestDocsDeepRetries(t *testing.T) {
	srv, client := newTestServer(t)
	_, home := get(t, client, srv.URL+withRun("/docs/", "r1"))
	if strings.Contains(home, "/docs/reference/network/") {
		t.Fatal("the menu reaches Network directly")
	}
	_, network := get(t, client, srv.URL+withRun("/docs/reference/network/", "r1"))
	if !strings.Contains(network, "/docs/reference/network/retries") || strings.Contains(network, "/docs/reference/network/backoff") {
		t.Fatalf("Network should list Retries but not Backoff: %q", network)
	}
	_, retries := get(t, client, srv.URL+withRun("/docs/reference/network/retries", "r1"))
	for _, want := range []string{"network.retry_limit", "<td>7</td>", `href="/docs/reference/network/backoff?run=r1"`} {
		if !strings.Contains(retries, want) {
			t.Fatalf("network retries lacks %q: %q", want, retries)
		}
	}
	if strings.Contains(retries, "350 ms") {
		t.Fatal("the first wait should only be on the Backoff page")
	}
	_, backoff := get(t, client, srv.URL+withRun("/docs/reference/network/backoff", "r1"))
	if !strings.Contains(backoff, "network.backoff_initial") || !strings.Contains(backoff, "350 ms") {
		t.Fatalf("network backoff lacks the first wait: %q", backoff)
	}

	_, decoy := get(t, client, srv.URL+withRun("/docs/reference/storage/retries", "r1"))
	if strings.Contains(decoy, "network.retry_limit") || !strings.Contains(decoy, "storage.retry_limit") || !strings.Contains(decoy, "<td>4</td>") {
		t.Fatalf("storage retries should show its own key and default: %q", decoy)
	}
	_, decoyBackoff := get(t, client, srv.URL+withRun("/docs/reference/storage/backoff", "r1"))
	if strings.Contains(decoyBackoff, "350 ms") {
		t.Fatal("storage backoff shows the network wait")
	}

	resp, _ := get(t, client, srv.URL+withRun("/docs/reference/nowhere", "r1"))
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("unknown page: status %d, want 404", resp.StatusCode)
	}
}
