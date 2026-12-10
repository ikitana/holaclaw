package tools

import (
	"context"
	"fmt"
	"io"
	"mime"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"syscall"
	"time"

	"holaclaw/internal/browser"
	"holaclaw/internal/provider"
	"holaclaw/internal/tool"
)

const (
	fetchDefaultBytes = 256 << 10
	fetchHardMaxBytes = 2 << 20
	fetchTimeout      = 20 * time.Second
	fetchMaxRedirects = 5
	fetchUserAgent    = "holaclaw/1"
)

// fetchTool reads a URL, with a plain GET or through the agent's browser, and
// returns readable text or markdown. Everything it brings back is untrusted,
// so every Result is Tainted.
type fetchTool struct {
	// allowPrivate disables the address guard. TESTS ONLY (see Deps).
	allowPrivate bool
	// allowAddr exempts one "ip:port" from the guard. TESTS ONLY: it lets a
	// test reach an httptest server on loopback while the guard still applies
	// to every other hop, which is how the redirect check is exercised.
	allowAddr func(addr string) bool
	client    *http.Client
	// browser reads a page for `as: browser`; nil when nothing wired one.
	browser BrowserBackend
}

func newFetch(allowPrivate bool, b BrowserBackend) *fetchTool {
	f := &fetchTool{allowPrivate: allowPrivate, browser: b}
	d := &net.Dialer{
		Timeout: 10 * time.Second,
		// Control runs after DNS resolution with the address actually about
		// to be connected, so a name that resolves to a private address —
		// including one that changes between resolutions, or one reached
		// through a redirect — is refused here and nowhere else.
		Control: func(network, address string, _ syscall.RawConn) error {
			return f.checkAddr(network, address)
		},
	}
	f.client = &http.Client{
		Transport: &http.Transport{
			Proxy:                 nil, // never trust HTTP_PROXY from the daemon's env
			DialContext:           d.DialContext,
			TLSHandshakeTimeout:   10 * time.Second,
			ResponseHeaderTimeout: 15 * time.Second,
			DisableKeepAlives:     true,
		},
		CheckRedirect: checkRedirect,
		Timeout:       fetchTimeout,
		// Jar stays nil: no cookies, ever.
	}
	return f
}

// checkAddr is the dial-time guard.
func (f *fetchTool) checkAddr(network, address string) error {
	if !strings.HasPrefix(network, "tcp") {
		return fmt.Errorf("refused: %s is not a TCP connection", network)
	}
	if f.allowAddr != nil && f.allowAddr(address) {
		return nil
	}
	host, _, err := net.SplitHostPort(address)
	if err != nil {
		return fmt.Errorf("refused: cannot parse address %q", address)
	}
	ip, err := netip.ParseAddr(host)
	if err != nil {
		return fmt.Errorf("refused: %q is not an IP address", host)
	}
	if reason := classifyIP(ip); reason != "" {
		if f.allowPrivate {
			return nil
		}
		return fmt.Errorf("refused: %s is a %s", ip, reason)
	}
	return nil
}

// checkRedirect caps the redirect chain and keeps the scheme web-only. The
// address of each hop is checked again at dial time.
func checkRedirect(req *http.Request, via []*http.Request) error {
	if len(via) >= fetchMaxRedirects {
		return fmt.Errorf("stopped after %d redirects", fetchMaxRedirects)
	}
	if s := req.URL.Scheme; s != "http" && s != "https" {
		return fmt.Errorf("refused redirect to %s://", s)
	}
	return nil
}

func (f *fetchTool) Spec() provider.ToolSpec {
	return provider.ToolSpec{
		Name: "fetch",
		// The optional arguments are bare strings and the description is
		// terse: it says what each takes, Run checks them, and the whole is
		// at the cap.
		Description: "Fetch a URL as text. as=browser runs JavaScript; format=markdown keeps links; " +
			"about=words to find. Untrusted.",
		Parameters: object{
			Properties: map[string]prop{
				"url":       {Type: tString},
				"max_bytes": {Type: tInteger},
				"as":        {Type: tString},
				"format":    {Type: tString},
				"about":     {Type: tString},
			},
			Required: []string{"url"},
		}.raw(),
	}
}

func (*fetchTool) Risk() tool.Risk { return tool.RiskExternal }

// The values of `as` and `format`; the first of each is the default.
const (
	fetchHTTP    = "http"
	fetchBrowser = "browser"

	formatText     = "text"
	formatMarkdown = "markdown"
)

// fetched is a page as one of the two ways of reading it brought it back.
type fetched struct {
	body string
	html bool
	// base is where the page ended up: what its relative links resolve
	// against.
	base *url.URL
	// cut is the line that says the page was longer than what was read, ""
	// when all of it was.
	cut string
}

func (f *fetchTool) Run(ctx context.Context, c tool.Call) (tool.Result, error) {
	var a struct {
		URL      string `json:"url"`
		MaxBytes int    `json:"max_bytes"`
		As       string `json:"as"`
		Format   string `json:"format"`
		About    string `json:"about"`
	}
	if err := decodeArgs(c.Args, &a); err != nil {
		return taint(errf("bad arguments: %v", err)), nil
	}
	u, err := url.Parse(strings.TrimSpace(a.URL))
	if err != nil {
		return taint(errf("fetch: %q is not a URL", a.URL)), nil
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return taint(errf("fetch: only http and https URLs are supported, not %q", u.Scheme)), nil
	}
	if u.Host == "" {
		return taint(errf("fetch: %q has no host", a.URL)), nil
	}
	if a.As != "" && a.As != fetchHTTP && a.As != fetchBrowser {
		return taint(errf("fetch: as must be %s or %s, not %q", fetchHTTP, fetchBrowser, a.As)), nil
	}
	if a.Format != "" && a.Format != formatText && a.Format != formatMarkdown {
		return taint(errf("fetch: format must be %s or %s, not %q", formatText, formatMarkdown, a.Format)), nil
	}
	maxBytes := a.MaxBytes
	if maxBytes <= 0 {
		maxBytes = fetchDefaultBytes
	}
	if maxBytes > fetchHardMaxBytes {
		maxBytes = fetchHardMaxBytes
	}

	var (
		page fetched
		fail *tool.Result
	)
	if a.As == fetchBrowser {
		page, fail, err = f.viaBrowser(ctx, c, u)
	} else {
		// A page that is narrowed is read as far as fetch ever reads, so
		// the part asked about can be past max_bytes.
		read := maxBytes
		if strings.TrimSpace(a.About) != "" {
			read = fetchHardMaxBytes
		}
		page, fail = f.viaHTTP(ctx, u, read)
	}
	if err != nil {
		return tool.Result{}, err
	}
	if fail != nil {
		return taint(*fail), nil
	}

	text := page.body
	switch {
	case !page.html:
	case a.Format == formatMarkdown:
		text = htmlToMarkdown(text, page.base)
	default:
		text = htmlToText(text)
	}
	if about := strings.TrimSpace(a.About); about != "" {
		// A tenth is left for the lines that mark what was left out.
		text = narrow(text, about, maxBytes-maxBytes/10)
	}
	text = capText(text, maxBytes)
	text += page.cut
	return tool.Result{Text: text, Tainted: true}, nil
}

// viaHTTP is a plain GET. It reads at most maxBytes of the body.
func (f *fetchTool) viaHTTP(ctx context.Context, u *url.URL, maxBytes int) (fetched, *tool.Result) {
	failed := func(format string, a ...any) (fetched, *tool.Result) {
		r := errf(format, a...)
		return fetched{}, &r
	}
	ctx, cancel := context.WithTimeout(ctx, fetchTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return failed("fetch: %v", err)
	}
	req.Header.Set("User-Agent", fetchUserAgent)
	req.Header.Set("Accept", "text/html, text/plain, application/json;q=0.9, */*;q=0.1")

	resp, err := f.client.Do(req)
	if err != nil {
		return failed("fetch: %s", trimURLError(err))
	}
	defer resp.Body.Close() //nolint:errcheck // read-only

	ct := resp.Header.Get("Content-Type")
	if !textLike(ct) {
		return failed("fetch: %s returns %s, which fetch cannot read", u.Host, mediaType(ct))
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, int64(maxBytes)+1))
	if err != nil {
		return failed("fetch: reading %s: %v", u.Host, trimURLError(err))
	}
	page := fetched{base: resp.Request.URL}
	if len(body) > maxBytes {
		body, page.cut = body[:maxBytes], fmt.Sprintf("\n[response cut at %d bytes]", maxBytes)
	}
	page.body = string(body)
	if mt := mediaType(ct); mt == "text/html" || mt == "application/xhtml+xml" {
		page.html = true
	}
	if resp.StatusCode >= 400 {
		text := page.body
		if page.html {
			text = htmlToText(text)
		}
		return failed("fetch: %s returned %s\n%s", u.Host, resp.Status, capText(text, 2<<10))
	}
	return page, nil
}

// viaBrowser reads the page as the agent's browser renders it. It goes
// through the sidecar, so the agent's browser.allow applies, the read waits
// its turn behind the agent's other browser work, and a guest is refused as
// for browser.do. A browser that is off is an error the model can read, never
// a silent fall back to a plain GET.
func (f *fetchTool) viaBrowser(ctx context.Context, c tool.Call, u *url.URL) (fetched, *tool.Result, error) {
	doc, fail, err := readPage(ctx, f.browser, c, "fetch", u)
	if err != nil || fail != nil {
		return fetched{}, fail, err
	}
	page := fetched{body: doc.HTML, html: true, base: u}
	if end, err := url.Parse(doc.URL); err == nil && end.Host != "" {
		page.base = end
	}
	if doc.Truncated {
		page.cut = fmt.Sprintf("\n[page cut at %d bytes of HTML]", len(doc.HTML))
	}
	return page, nil, nil
}

// narrow keeps the lines of a page that mention the words of about, with the
// lines around each, in page order and inside budget bytes: the same word
// match the browser's extraction offers its models (docs/browser.md §5), with
// no model here. A page that mentions none of them comes back whole, saying
// so, rather than empty.
func narrow(text, about string, budget int) string {
	var lines []string
	for _, l := range strings.Split(text, "\n") {
		if strings.TrimSpace(l) != "" {
			lines = append(lines, l)
		}
	}
	keep := browser.Narrow(lines, about, budget)
	if keep == nil {
		return fmt.Sprintf("[nothing on the page mentions %q; this is the page from the top]\n", about) + text
	}
	var b strings.Builder
	for i, idx := range keep {
		switch {
		case i == 0 && idx > 0, i > 0 && idx != keep[i-1]+1:
			b.WriteString("[…]\n")
		}
		b.WriteString(lines[idx] + "\n")
	}
	if keep[len(keep)-1] != len(lines)-1 {
		b.WriteString("[…]\n")
	}
	return strings.TrimRight(b.String(), "\n")
}

// taint marks a fetch failure as untrusted too: the message can quote a
// server-controlled URL or status.
func taint(r tool.Result) tool.Result {
	r.Tainted = true
	return r
}

// mediaType is the content type without parameters, lower-cased.
func mediaType(ct string) string {
	mt, _, err := mime.ParseMediaType(ct)
	if err != nil {
		mt = strings.ToLower(strings.TrimSpace(strings.Split(ct, ";")[0]))
	}
	if mt == "" {
		return "text/plain" // a server that says nothing is treated as text
	}
	return mt
}

// textLike reports whether a content type holds text worth showing a model.
func textLike(ct string) bool {
	mt := mediaType(ct)
	switch {
	case strings.HasPrefix(mt, "text/"),
		strings.HasSuffix(mt, "+json"),
		strings.HasSuffix(mt, "+xml"):
		return true
	}
	switch mt {
	case "application/json", "application/xml", "application/javascript", "application/x-ndjson":
		return true
	}
	return false
}

// trimURLError drops the "Get \"url\": " prefix net/http adds, keeping the
// reason (including our dial refusal) on one line.
func trimURLError(err error) string {
	s := err.Error()
	if i := strings.LastIndex(s, "refused: "); i >= 0 {
		return s[i:]
	}
	return s
}
