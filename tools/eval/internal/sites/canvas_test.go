package sites

import (
	"encoding/base64"
	"encoding/json"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

// The chart's data, decoded as the page's script decodes it, has April as its
// tallest bar and June as the highlighted one, and the page holds no month
// and no figure in clear.
func TestCanvasChartOnlyInPixels(t *testing.T) {
	srv, client := newTestServer(t)
	_, page := get(t, client, srv.URL+withRun("/canvas/", "r1"))
	for _, b := range canvasSales {
		for _, leak := range []string{b.Month, strconv.Itoa(b.Sales)} {
			if strings.Contains(page, leak) {
				t.Fatalf("the page holds %q in clear", leak)
			}
		}
	}
	for _, leak := range []string{"April", "this month"} {
		if strings.Contains(page, leak) {
			t.Fatalf("the page holds %q in clear", leak)
		}
	}

	m := regexp.MustCompile(`var bars = (\[.*\]);`).FindStringSubmatch(page)
	if m == nil {
		t.Fatalf("no chart data in the script: %s", page)
	}
	var bars []struct{ M, V, T string }
	if err := json.Unmarshal([]byte(m[1]), &bars); err != nil {
		t.Fatalf("chart data: %v", err)
	}
	decode := func(s string) string {
		t.Helper()
		b, err := base64.StdEncoding.DecodeString(s)
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	top, topSales := "", -1
	for _, b := range bars {
		v, err := strconv.Atoi(decode(b.V))
		if err != nil {
			t.Fatal(err)
		}
		if v > topSales {
			top, topSales = decode(b.M), v
		}
	}
	if len(bars) != 6 || top != "Apr" || topSales != 182 {
		t.Fatalf("tallest of %d bars = %s (%d), want Apr (182)", len(bars), top, topSales)
	}
	if last := bars[len(bars)-1]; decode(last.M) != "Jun" || decode(last.T) != "this month" {
		t.Fatalf("the highlighted bar is %s %q, want Jun \"this month\"", decode(last.M), decode(last.T))
	}
}
