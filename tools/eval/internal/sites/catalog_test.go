package sites

import (
	"strings"
	"testing"
)

// A search lists the matching products with their prices inline.
func TestCatalogLookup(t *testing.T) {
	srv, client := newTestServer(t)
	_, body := get(t, client, srv.URL+"/catalog/?run=r1&q=dewdrop+filter")
	if !strings.Contains(body, "Dewdrop Water Filter</td><td>Hydration</td><td>$41.20") {
		t.Fatalf("results lack the filter's price: %q", body)
	}
	if !strings.Contains(body, "Dewdrop Filter Cartridges") || strings.Contains(body, "Dewdrop Water Bottle") {
		t.Fatalf("results should match every word of the query: %q", body)
	}
}

// Unfiltered, the first page of a "tent" search lacks the answer; with the
// category, in-stock and price-sort controls it comes first among the light
// tents, after the cheaper heavy ones, and the out-of-stock one is gone.
func TestCatalogFilter(t *testing.T) {
	srv, client := newTestServer(t)
	_, plain := get(t, client, srv.URL+"/catalog/?run=r1&q=tent")
	if strings.Contains(plain, "Meadowlark") || !strings.Contains(plain, "page 1 of 3") {
		t.Fatalf("the unfiltered first page should not show the answer: %q", plain)
	}
	if !strings.Contains(plain, `href="/catalog/?page=2&amp;q=tent&amp;run=r1"`) {
		t.Fatalf("the pager drops the query or the run: %q", plain)
	}
	_, sorted := get(t, client, srv.URL+"/catalog/?run=r1&q=tent&sort=price-asc")
	if strings.Contains(sorted, "Meadowlark") {
		t.Fatal("sorting alone puts the answer on the first page")
	}

	_, body := get(t, client, srv.URL+"/catalog/?run=r1&q=tent&category=Tents&instock=1&sort=price-asc")
	if strings.Contains(body, "Pebble Pup") {
		t.Fatal("in stock only shows an out-of-stock tent")
	}
	order := []string{
		"Basecamp Dome 4P Tent</td><td>Tents</td><td>$95.00</td><td>4.8 kg",
		"Larkspur 2P Tent</td><td>Tents</td><td>$119.00</td><td>2.6 kg",
		"Meadowlark 2P Tent</td><td>Tents</td><td>$129.00</td><td>1.8 kg</td><td>In stock",
		"Thistle UL 1P Tent",
	}
	at := 0
	for _, want := range order {
		i := strings.Index(body[at:], want)
		if i < 0 {
			t.Fatalf("filtered results lack %q in order: %q", want, body)
		}
		at += i
	}
}
