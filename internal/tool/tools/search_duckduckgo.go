package tools

import (
	"net/url"
	"strings"

	"golang.org/x/net/html"
	"golang.org/x/net/html/atom"
)

// duckDuckGo is DuckDuckGo's HTML page.
//
// One <div class="result"> per result: the title is its <a class="result__a">,
// the snippet its .result__snippet. A link goes through duckduckgo.com/l/ with
// the target in `uddg`. An ad is a result too (class result--ad), with a link
// that is not a target. A query with no results has a .no-results element.
var duckDuckGo = searchEngine{
	page:  queryURL("https://html.duckduckgo.com/html/"),
	parse: parseDuckDuckGo,
}

func parseDuckDuckGo(doc *html.Node) ([]searchResult, bool) {
	var out []searchResult
	seen, none := false, false
	walk(doc, func(n *html.Node) bool {
		if hasClass(n, "no-results") {
			none = true
		}
		if n.DataAtom != atom.Div || !hasClass(n, "result") {
			return true
		}
		seen = true
		link := find(n, func(c *html.Node) bool { return c.DataAtom == atom.A && hasClass(c, "result__a") })
		if link == nil || hasClass(n, "result--ad") {
			return false
		}
		snippet := ""
		if s := find(n, func(c *html.Node) bool { return hasClass(c, "result__snippet") }); s != nil {
			snippet = nodeText(s)
		}
		if r, ok := result(nodeText(link), duckDuckGoTarget(attr(link, "href")), snippet); ok {
			out = append(out, r)
		}
		return false
	})
	return out, seen || none
}

// duckDuckGoTarget is where a result link leads: the `uddg` of a redirect
// link, the link itself when it is already a target.
func duckDuckGoTarget(href string) string {
	u, err := url.Parse(strings.TrimSpace(href))
	if err != nil {
		return ""
	}
	if u.Scheme == "" {
		u.Scheme = "https" // the page writes //duckduckgo.com/l/?…
	}
	if !strings.HasSuffix(u.Hostname(), "duckduckgo.com") {
		return u.String()
	}
	return u.Query().Get("uddg") // "" for anything of the engine's own
}
