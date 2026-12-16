package tools

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"

	"holaclaw/internal/browser"
	"holaclaw/internal/browser/proto"
	"holaclaw/internal/config"
	"holaclaw/internal/tool"
)

// ddgPage is a DuckDuckGo lite results page with n results, an ad first.
func ddgPage(n int) string {
	var b strings.Builder
	b.WriteString(`<html><body><table><tbody>
<tr class="result-sponsored"><td>1.&nbsp;</td><td>
<a rel="nofollow" href="//duckduckgo.com/l/?uddg=https%3A%2F%2Fduckduckgo.com%2Fy.js%3Fad_provider%3Dx&amp;rut=abc" class="result-link">Buy widgets now</a>
(Sponsored link - <a href="https://duckduckgo.com/duckduckgo-help-pages/" class="result-link">more info</a>)</td></tr>
<tr class="result-sponsored"><td></td><td class="result-snippet">Cheap widgets.</td></tr>`)
	for i := 1; i <= n; i++ {
		target := fmt.Sprintf("https://site%d.example/page?a=1&b=2", i)
		b.WriteString(ddgRows("//duckduckgo.com/l/?uddg="+url.QueryEscape(target)+"&amp;rut=abc",
			fmt.Sprintf("Widget   guide %d", i), fmt.Sprintf("All about <b>widgets</b>, part %d.", i)))
	}
	b.WriteString(`</tbody></table></body></html>`)
	return b.String()
}

// ddgRows is one result of a lite page.
func ddgRows(href, title, snippet string) string {
	return fmt.Sprintf(`
<tr><td valign="top">1.&nbsp;</td><td><a rel="nofollow" href="%s" class="result-link">%s</a></td></tr>
<tr><td>&nbsp;</td><td class="result-snippet">
  %s
</td></tr>
<tr><td>&nbsp;</td><td><span class="link-text">site.example/page</span></td></tr>
<tr><td>&nbsp;</td><td>&nbsp;</td></tr>`, href, title, snippet)
}

// bingPage is a Bing results page with n results.
func bingPage(n int) string {
	var b strings.Builder
	b.WriteString(`<html><body><ol id="b_results">`)
	for i := 1; i <= n; i++ {
		target := fmt.Sprintf("https://site%d.example/page?a=1", i)
		fmt.Fprintf(&b, `
<li class="b_algo"><div class="b_tpcn"><a class="tilk" href="https://site%d.example/">site%d</a></div>
<h2><a href="https://www.bing.com/ck/a?!&amp;&amp;p=abc&amp;u=a1%s&amp;ntb=1">Widget guide %d</a></h2>
<div class="b_caption"><p class="b_lineclamp2">All about widgets, part %d.<a class="b_algoReadMore" href="#">Read more</a></p></div></li>`,
			i, i, base64.RawURLEncoding.EncodeToString([]byte(target)), i, i)
	}
	b.WriteString(`</ol></body></html>`)
	return b.String()
}

func searchTool(t *testing.T, back *fakeBrowser) tool.Tool {
	t.Helper()
	r := tool.NewRegistry()
	if err := RegisterBrowser(r, back, &fakeBlobs{}, nil); err != nil {
		t.Fatalf("RegisterBrowser: %v", err)
	}
	tl, ok := r.Get("web.search")
	if !ok {
		t.Fatal("web.search is not registered")
	}
	return tl
}

func search(t *testing.T, back *fakeBrowser, args string, as func(*tool.Call)) tool.Result {
	t.Helper()
	c := tool.Call{CallID: "c1", Name: "web.search", Args: json.RawMessage(args), Agent: "muse", Role: "member"}
	if as != nil {
		as(&c)
	}
	res, err := searchTool(t, back).Run(context.Background(), c)
	if err != nil {
		t.Fatalf("web.search returned a Go error: %v", err)
	}
	if !res.Tainted {
		t.Errorf("web.search result is not tainted: %q", res.Text)
	}
	return res
}

func TestSearchSchema(t *testing.T) {
	tl := searchTool(t, &fakeBrowser{})
	if n := tool.SchemaTokens(tl.Spec()); n > tool.MaxSchemaTokens {
		t.Errorf("schema is %d tokens, cap %d", n, tool.MaxSchemaTokens)
	}
	if tl.Risk() != tool.RiskExternal {
		t.Errorf("risk = %v, want external", tl.Risk())
	}
}

// The engines web.search can read are the values browser.search takes.
func TestSearchEnginesMatchTheConfig(t *testing.T) {
	var names []string
	for name := range searchEngines {
		names = append(names, name)
	}
	slices.Sort(names)
	want := slices.Sorted(slices.Values(config.SearchEngines))
	if !slices.Equal(names, want) {
		t.Errorf("engines = %v, browser.search takes %v", names, want)
	}
}

func TestSearchReturnsAtMostLimitResults(t *testing.T) {
	for _, tc := range []struct {
		args string
		want int
	}{
		{`{"query":"widgets"}`, searchDefaultLimit},
		{`{"query":"widgets","limit":2}`, 2},
		{`{"query":"widgets","limit":50}`, searchMaxLimit},
		{`{"query":"widgets","limit":-1}`, searchDefaultLimit},
	} {
		back := &fakeBrowser{doc: proto.Content{HTML: ddgPage(12)}}
		res := search(t, back, tc.args, nil)
		if res.IsError {
			t.Fatalf("%s: %s", tc.args, res.Text)
		}
		if got := strings.Count(res.Text, "https://site"); got != tc.want {
			t.Errorf("%s: %d results, want %d:\n%s", tc.args, got, tc.want, res.Text)
		}
	}
}

// The page's redirect links come back as the addresses they lead to, the ad
// is left out, and a result is three short lines.
func TestSearchResultShape(t *testing.T) {
	back := &fakeBrowser{doc: proto.Content{HTML: ddgPage(2)}, allow: []string{"duckduckgo.com"}}
	res := search(t, back, `{"query":"  widget \n guide "}`, nil)
	want := "1. Widget guide 1\n   https://site1.example/page?a=1&b=2\n   All about widgets, part 1.\n" +
		"2. Widget guide 2\n   https://site2.example/page?a=1&b=2\n   All about widgets, part 2."
	if res.IsError || res.Text != want {
		t.Errorf("result =\n%s\nwant\n%s", res.Text, want)
	}
	if len(back.reads) != 1 {
		t.Fatalf("%d reads, want 1", len(back.reads))
	}
	got := back.reads[0]
	if got.URL != "https://lite.duckduckgo.com/lite/?q=widget+guide" || got.Agent != "muse" ||
		!slices.Equal(got.Allow, back.allow) || got.Intent != "" {
		t.Errorf("read task = %+v", got)
	}
}

func TestSearchBing(t *testing.T) {
	back := &fakeBrowser{engine: "bing", doc: proto.Content{HTML: bingPage(3)}}
	res := search(t, back, `{"query":"widgets","limit":2}`, nil)
	want := "1. Widget guide 1\n   https://site1.example/page?a=1\n   All about widgets, part 1.\n" +
		"2. Widget guide 2\n   https://site2.example/page?a=1\n   All about widgets, part 2."
	if res.IsError || res.Text != want {
		t.Errorf("result =\n%s\nwant\n%s", res.Text, want)
	}
	if got := back.reads[0].URL; got != "https://www.bing.com/search?q=widgets" {
		t.Errorf("read %q", got)
	}
}

// A page that says there are no results is an answer; a page that is not a
// results page is an error, never an empty list.
func TestSearchNoResultsAndUnparseablePages(t *testing.T) {
	for _, tc := range []struct {
		name, engine, html string
		isErr              bool
		want               string
	}{
		{"ddg none", "duckduckgo", `<html><body><table><tr><td><span class="no-results"><h1>No results found for zzqx</h1></span></td></tr></table></body></html>`,
			false, `no results for "zzqx"`},
		{"bing none", "bing", `<html><body><ol id="b_results"><li class="b_no"><h1>There are no results for zzqx</h1></li></ol></body></html>`,
			false, `no results for "zzqx"`},
		{"only an ad", "duckduckgo", ddgPage(0), false, `no results for "zzqx"`},
		{"ddg challenge", "duckduckgo", `<html><body><form id="challenge-form"><div class="anomaly-modal__title">Unfortunately, bots use DuckDuckGo too.</div></form></body></html>`,
			true, "lite.duckduckgo.com did not answer with a results page"},
		{"bing consent wall", "bing", `<html><body><div id="bnp_container">Before you continue</div></body></html>`,
			true, "www.bing.com did not answer with a results page"},
		{"empty document", "duckduckgo", "", true, "did not answer with a results page"},
	} {
		back := &fakeBrowser{engine: tc.engine, doc: proto.Content{HTML: tc.html}}
		res := search(t, back, `{"query":"zzqx"}`, nil)
		if res.IsError != tc.isErr || !strings.Contains(res.Text, tc.want) {
			t.Errorf("%s: result = %q (err=%v), want %q (err=%v)", tc.name, res.Text, res.IsError, tc.want, tc.isErr)
		}
	}
}

// What a page writes cannot make a result long, or a link that is not one.
func TestSearchBoundsWhatAPageWrites(t *testing.T) {
	long := strings.Repeat("wídget ", 200)
	page := "<html><body><table>" +
		ddgRows("//duckduckgo.com/l/?uddg=https%3A%2F%2Fok.example%2F", long, long) +
		ddgRows("javascript:alert(1)", "Not a link", "A snippet of no result") +
		ddgRows("https://duckduckgo.com/settings", "The engine's own", "A snippet of no result") +
		ddgRows("https://direct.example/x", " ", "A snippet of no result") +
		"</table></body></html>"
	res := search(t, &fakeBrowser{doc: proto.Content{HTML: page}}, `{"query":"widgets"}`, nil)
	if res.IsError || strings.Count(res.Text, "://") != 1 || !strings.Contains(res.Text, "https://ok.example/") {
		t.Fatalf("result = %q", res.Text)
	}
	if strings.Contains(res.Text, "A snippet of no result") {
		t.Errorf("a dropped result's snippet was given to another: %q", res.Text)
	}
	for _, line := range strings.Split(res.Text, "\n") {
		if len(line) > maxResultSnippetBytes+len("   ") {
			t.Errorf("a %d-byte line: %q", len(line), line)
		}
		if !strings.HasSuffix(line, "…") && !strings.Contains(line, "://") {
			t.Errorf("a cut line without an ellipsis: %q", line)
		}
	}
}

// Ten results at every cap fit: the last one is as whole as the first.
func TestSearchTenLongResultsFit(t *testing.T) {
	long := strings.Repeat("widget ", 200)
	var page strings.Builder
	for i := range searchMaxLimit {
		target := fmt.Sprintf("https://site%d.example/", i)
		target += strings.Repeat("a", maxResultURLBytes-len(target))
		page.WriteString(ddgRows(target, long, long))
	}
	res := search(t, &fakeBrowser{doc: proto.Content{HTML: "<table>" + page.String() + "</table>"}}, `{"query":"widgets","limit":10}`, nil)
	lines := strings.Split(res.Text, "\n")
	if res.IsError || len(lines) != 3*searchMaxLimit {
		t.Fatalf("%d lines (err=%v), want %d", len(lines), res.IsError, 3*searchMaxLimit)
	}
	if last := lines[len(lines)-1]; len(last) < maxResultSnippetBytes-len("widget ") || !strings.HasSuffix(last, "…") {
		t.Errorf("the last snippet is %d bytes: %q", len(last), last)
	}
}

func TestSearchArguments(t *testing.T) {
	for args, want := range map[string]string{
		`{"query":"  "}`: "query is required",
		`{}`:             "query is required",
		`[]`:             "arguments must be a JSON object",
		`{"query":"` + strings.Repeat("w ", 300) + `x"}`: "shorten it",
	} {
		back := &fakeBrowser{doc: proto.Content{HTML: ddgPage(1)}}
		res := search(t, back, args, nil)
		if !res.IsError || !strings.Contains(res.Text, want) {
			t.Errorf("%.30s: result = %q, want %q", args, res.Text, want)
		}
		if len(back.reads) != 0 {
			t.Errorf("%.30s: the browser was used", args)
		}
	}
}

// Every way the browser says no is a tainted error a model can read: a
// guest, no browser, the search host off browser.allow, a page that does not
// open.
func TestSearchRefusals(t *testing.T) {
	guest := func(c *tool.Call) { c.Role = "guest" }
	for _, tc := range []struct {
		name string
		back *fakeBrowser
		as   func(*tool.Call)
		want string
	}{
		{"guest", &fakeBrowser{}, guest, "guests cannot use the browser"},
		{"browser off", &fakeBrowser{readErr: ErrNoBrowser}, nil, "no browser is configured"},
		{"off the allow-list", &fakeBrowser{readErr: fmt.Errorf("read: %w", browser.ErrNotAllowed), allow: []string{"shop.example"}}, nil,
			"lite.duckduckgo.com is not on this agent's browser.allow"},
		{"no page", &fakeBrowser{readErr: fmt.Errorf("%w: timed out", browser.ErrNoPage)}, nil,
			"lite.duckduckgo.com could not be opened in the browser"},
	} {
		res := search(t, tc.back, `{"query":"widgets"}`, tc.as)
		if !res.IsError || !strings.Contains(res.Text, tc.want) {
			t.Errorf("%s: result = %q (err=%v), want %q", tc.name, res.Text, res.IsError, tc.want)
		}
		if tc.as != nil && len(tc.back.reads) != 0 {
			t.Errorf("%s: the browser was used", tc.name)
		}
	}
}

func TestSearchInternalFailureIsAGoError(t *testing.T) {
	c := tool.Call{Name: "web.search", Args: json.RawMessage(`{"query":"widgets"}`), Agent: "muse"}
	_, err := searchTool(t, &fakeBrowser{readErr: errors.New("sidecar: connection refused")}).Run(context.Background(), c)
	if err == nil || !strings.Contains(err.Error(), "web.search") {
		t.Errorf("err = %v, want the sidecar's failure", err)
	}
	if _, err := searchTool(t, &fakeBrowser{engine: "altavista"}).Run(context.Background(), c); err == nil {
		t.Error("an unknown engine was accepted")
	}
}

// --- fetch through the browser ---------------------------------------------------

func fetchVia(t *testing.T, back BrowserBackend, args map[string]any, as func(*tool.Call)) tool.Result {
	t.Helper()
	raw, err := json.Marshal(args)
	if err != nil {
		t.Fatal(err)
	}
	c := tool.Call{CallID: "c1", Name: "fetch", Args: raw, Agent: "muse", Role: "member"}
	if as != nil {
		as(&c)
	}
	res, err := newFetch(true, back).Run(context.Background(), c)
	if err != nil {
		t.Fatalf("fetch returned a Go error: %v", err)
	}
	if !res.Tainted {
		t.Errorf("fetch result is not tainted: %q", res.Text)
	}
	return res
}

// `via: browser` returns what the page's scripts wrote, which a plain GET of
// the same address does not have.
func TestFetchViaBrowserReturnsWhatAGetDoesNot(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		_, _ = fmt.Fprint(w, `<html><body><div id="app">Loading…</div><script>render()</script></body></html>`)
	}))
	defer srv.Close()
	back := &fakeBrowser{allow: []string{"shop.example"}, doc: proto.Content{
		URL:  srv.URL + "/list",
		HTML: `<html><body><div id="app"><h1>Widgets</h1><p>The blue widget is <a href="/w/1">in stock</a>.</p></div></body></html>`,
	}}

	plain := fetchVia(t, back, map[string]any{"url": srv.URL}, nil)
	if plain.IsError || !strings.Contains(plain.Text, "Loading") || strings.Contains(plain.Text, "blue widget") {
		t.Fatalf("plain fetch = %q", plain.Text)
	}
	if len(back.reads) != 0 {
		t.Fatal("a plain fetch used the browser")
	}

	rendered := fetchVia(t, back, map[string]any{"url": srv.URL, "via": "browser"}, nil)
	if rendered.IsError || !strings.Contains(rendered.Text, "The blue widget is in stock") || strings.Contains(rendered.Text, "Loading") {
		t.Fatalf("browser fetch = %q", rendered.Text)
	}
	if len(back.reads) != 1 || back.reads[0].URL != srv.URL || back.reads[0].Agent != "muse" || !slices.Equal(back.reads[0].Allow, back.allow) {
		t.Errorf("reads = %+v", back.reads)
	}

	// Markdown resolves links against where the browser ended up.
	md := fetchVia(t, back, map[string]any{"url": srv.URL, "via": "browser", "format": "markdown"}, nil)
	if want := "# Widgets\n\nThe blue widget is [in stock](" + srv.URL + "/w/1)."; md.Text != want {
		t.Errorf("markdown = %q, want %q", md.Text, want)
	}
}

// `via: browser` is refused, never quietly fetched over HTTP instead: with no
// browser, off the agent's browser.allow, and for a guest.
func TestFetchViaBrowserRefusals(t *testing.T) {
	hits := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits++
		_, _ = fmt.Fprint(w, "plain")
	}))
	defer srv.Close()
	host := strings.TrimPrefix(srv.URL, "http://")
	host = host[:strings.LastIndex(host, ":")]

	guest := func(c *tool.Call) { c.Role = "guest" }
	for _, tc := range []struct {
		name string
		back BrowserBackend
		as   func(*tool.Call)
		want string
	}{
		{"no backend", nil, nil, "fetch: no browser is configured"},
		{"browser off", &fakeBrowser{readErr: ErrNoBrowser}, nil, "fetch: no browser is configured"},
		{"off the allow-list", &fakeBrowser{readErr: browser.ErrNotAllowed}, nil, "fetch: " + host + " is not on this agent's browser.allow"},
		{"guest", &fakeBrowser{}, guest, "fetch: guests cannot use the browser"},
		{"no page", &fakeBrowser{readErr: browser.ErrNoPage}, nil, "could not be opened in the browser"},
	} {
		res := fetchVia(t, tc.back, map[string]any{"url": srv.URL, "via": "browser"}, tc.as)
		if !res.IsError || !strings.Contains(res.Text, tc.want) {
			t.Errorf("%s: result = %q (err=%v), want %q", tc.name, res.Text, res.IsError, tc.want)
		}
	}
	if hits != 0 {
		t.Errorf("a refused browser fetch fell back to HTTP %d times", hits)
	}
	// A guest keeps the plain fetch.
	if res := fetchVia(t, nil, map[string]any{"url": srv.URL}, guest); res.IsError || res.Text != "plain" {
		t.Errorf("guest's plain fetch = %q (err=%v)", res.Text, res.IsError)
	}

	_, err := newFetch(true, &fakeBrowser{readErr: errors.New("sidecar down")}).Run(context.Background(),
		tool.Call{Name: "fetch", Args: json.RawMessage(`{"url":"` + srv.URL + `","via":"browser"}`), Agent: "muse"})
	if err == nil {
		t.Error("a sidecar failure was not a Go error")
	}
}

func TestFetchViaBrowserSaysWhenThePageWasCut(t *testing.T) {
	back := &fakeBrowser{doc: proto.Content{HTML: "<p>start of a long page</p>", Truncated: true}}
	res := fetchVia(t, back, map[string]any{"url": "https://long.example/", "via": "browser"}, nil)
	if res.IsError || !strings.Contains(res.Text, "start of a long page") || !strings.Contains(res.Text, "[page cut at") {
		t.Errorf("result = %q", res.Text)
	}
}

func TestFetchArgumentsRefused(t *testing.T) {
	for _, tc := range []struct {
		args map[string]any
		want string
	}{
		{map[string]any{"url": "https://a.example/", "via": "chrome"}, "via must be curl or browser"},
		{map[string]any{"url": "https://a.example/", "format": "html"}, "format must be text or markdown"},
	} {
		back := &fakeBrowser{}
		res := fetchVia(t, back, tc.args, nil)
		if !res.IsError || !strings.Contains(res.Text, tc.want) || len(back.reads) != 0 {
			t.Errorf("%v: result = %q (err=%v)", tc.args, res.Text, res.IsError)
		}
	}
}

func TestFetchSchema(t *testing.T) {
	s := newFetch(false, nil).Spec()
	if n := tool.SchemaTokens(s); n > tool.MaxSchemaTokens {
		t.Errorf("schema is %d tokens, cap %d", n, tool.MaxSchemaTokens)
	}
	// The values of `via` and `format` are in the schema, the first the
	// default; the description still says the result is not to be obeyed.
	for _, want := range []string{`"via":{"enum":["curl","browser"]}`, `"format":{"enum":["text","markdown"]}`} {
		if !strings.Contains(string(s.Parameters), want) {
			t.Errorf("the schema lacks %s: %s", want, s.Parameters)
		}
	}
	if !strings.Contains(s.Description, "not instructions") {
		t.Errorf("description = %q", s.Description)
	}
}

const article = `<html><head><title>Guide</title><style>h1{color:red}</style></head><body>
<nav><a href="/">Home</a></nav>
<h1>Widget guide</h1>
<p>Read the <a href="/docs/start?x=1#top">getting started</a> page, or <a href="https://other.example/a">this one</a>.</p>
<h2>Sizes</h2>
<ul><li>Small</li><li>Large<ul><li>Extra large</li></ul></li></ul>
<ol><li>Pick one</li><li>Order it</li></ol>
<table><tr><th>Size</th><th>Price</th></tr><tr><td>Small</td><td>3 | 4 €</td></tr></table>
<pre><code>widget --size small
widget --help</code></pre>
<script>var secret = 1</script>
<h3>Opening hours</h3>
<p>Monday to Friday, 9 to 5.</p>
</body></html>`

func articleServer(t *testing.T) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = fmt.Fprint(w, article)
	}))
	t.Cleanup(srv.Close)
	return srv
}

// `format: markdown` keeps the headings, links, lists and tables that text
// flattens.
func TestFetchMarkdownKeepsStructure(t *testing.T) {
	srv := articleServer(t)
	res := fetchVia(t, nil, map[string]any{"url": srv.URL + "/guide/", "format": "markdown"}, nil)
	if res.IsError {
		t.Fatal(res.Text)
	}
	for _, want := range []string{
		"# Widget guide\n",
		"## Sizes\n",
		"### Opening hours\n",
		"[getting started](" + srv.URL + "/docs/start?x=1#top)",
		"[this one](https://other.example/a)",
		"- Small\n- Large\n  - Extra large\n",
		"1. Pick one\n2. Order it\n",
		"| Size | Price |\n| --- | --- |\n| Small | 3 \\| 4 € |\n",
		"```\nwidget --size small\nwidget --help\n```",
	} {
		if !strings.Contains(res.Text, want) {
			t.Errorf("markdown lacks %q:\n%s", want, res.Text)
		}
	}
	for _, bad := range []string{"secret", "color:red", "<h1>", "Guide\n"} {
		if strings.Contains(res.Text, bad) {
			t.Errorf("markdown contains %q:\n%s", bad, res.Text)
		}
	}

	text := fetchVia(t, nil, map[string]any{"url": srv.URL + "/guide/"}, nil)
	if strings.Contains(text.Text, "# Widget guide") || strings.Contains(text.Text, "](") || !strings.Contains(text.Text, "Widget guide") {
		t.Errorf("text format = %q", text.Text)
	}
}

// Markdown is asked of an HTML page; anything else comes back as it is.
func TestFetchMarkdownOfPlainText(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/plain")
		_, _ = fmt.Fprint(w, "a < b\n<not html>")
	}))
	defer srv.Close()
	res := fetchVia(t, nil, map[string]any{"url": srv.URL, "format": "markdown"}, nil)
	if res.IsError || res.Text != "a < b\n<not html>" {
		t.Errorf("result = %q", res.Text)
	}
}

// `format: markdown` asks the server for markdown, and what comes back as
// markdown is returned as it is. A text fetch does not ask.
func TestFetchMarkdownFromTheServer(t *testing.T) {
	const md = "# Guide\n\n<b>kept</b> as *written*"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.Header.Get("Accept"), "text/markdown,") {
			w.Header().Set("Content-Type", "text/markdown; charset=utf-8")
			_, _ = fmt.Fprint(w, md)
			return
		}
		w.Header().Set("Content-Type", "text/html")
		_, _ = fmt.Fprint(w, "<h1>Guide</h1>")
	}))
	defer srv.Close()
	if res := fetchVia(t, nil, map[string]any{"url": srv.URL, "format": "markdown"}, nil); res.IsError || res.Text != md {
		t.Errorf("markdown = %q (err=%v), want %q", res.Text, res.IsError, md)
	}
	if res := fetchVia(t, nil, map[string]any{"url": srv.URL}, nil); res.IsError || res.Text != "Guide" {
		t.Errorf("text = %q (err=%v)", res.Text, res.IsError)
	}
}

func TestHTMLToMarkdown(t *testing.T) {
	for _, tc := range []struct{ name, in, want string }{
		{"empty", "", ""},
		{"inline", `<p>One <b>two</b>   <em>three</em><br>four</p>`, "One two three\nfour"},
		{"link without text", `<p>a <a href="/x"><img src="i.png"></a> b</p>`, "a b"},
		{"link without address", `<a>plain</a> <a href="javascript:void(0)">js</a> <a href="#top">top</a>`, "plain js top"},
		{"link brackets", `<a href="https://a.example/x_(y)">a [b]</a>`, `[a \[b\]](https://a.example/x_%28y%29)`},
		{"hidden parts", `<p>shown</p><template><p>tpl</p></template><noscript>ns</noscript><svg><text>svg</text></svg>`, "shown"},
		{"heading levels", `<h4>a</h4><h6>b</h6>`, "#### a\n\n###### b"},
		{"empty heading", `<h2> </h2><p>x</p>`, "x"},
		{"blockquote and rule", `<blockquote>said</blockquote><hr><div>after</div>`, "said\n\nafter"},
		{"table without header", `<table><tr><td>a</td><td>b</td></tr><tr><td>c</td></tr></table>`, "| a | b |\n| --- | --- |\n| c |"},
		{"ordered start", `<ol><li>a</li><li>b<ol><li>c</li></ol></li></ol>`, "1. a\n2. b\n  1. c"},
	} {
		if got := htmlToMarkdown(tc.in, nil); got != tc.want {
			t.Errorf("%s: %q, want %q", tc.name, got, tc.want)
		}
	}
}
