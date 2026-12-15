package tools

import (
	"net/url"
	"strings"

	"golang.org/x/net/html"
	"golang.org/x/net/html/atom"
)

// duckDuckGo is DuckDuckGo's lite page.
//
// One table lists the results, a few rows each: the title is the
// <a class="result-link"> of the first, the snippet the
// <td class="result-snippet"> of the next. A link goes through
// duckduckgo.com/l/ with the target in `uddg`. An ad is laid out the same, in
// rows of class result-sponsored. A query with no results has a .no-results
// element.
var duckDuckGo = searchEngine{
	page:  queryURL("https://lite.duckduckgo.com/lite/"),
	parse: parseDuckDuckGo,
}

func parseDuckDuckGo(doc *html.Node) ([]searchResult, bool) {
	var out []searchResult
	seen, none := false, false
	// open is whether the last link read is the last of out: a snippet
	// after a link that was no use is not the previous result's.
	open := false
	walk(doc, func(n *html.Node) bool {
		switch {
		case hasClass(n, "no-results"):
			none = true
		case n.DataAtom == atom.Tr && hasClass(n, "result-sponsored"):
			seen, open = true, false
			return false
		case n.DataAtom == atom.A && hasClass(n, "result-link"):
			seen = true
			var r searchResult
			if r, open = result(nodeText(n), duckDuckGoTarget(attr(n, "href")), ""); open {
				out = append(out, r)
			}
			return false
		case n.DataAtom == atom.Td && hasClass(n, "result-snippet"):
			if open {
				out[len(out)-1].snippet = nodeText(n)
			}
			return false
		}
		return true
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
