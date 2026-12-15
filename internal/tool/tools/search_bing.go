package tools

import (
	"encoding/base64"
	"net/url"
	"strings"

	"golang.org/x/net/html"
	"golang.org/x/net/html/atom"
)

// bing is Bing's results page.
//
// One <li class="b_algo"> per result: the title is the link in its <h2>, the
// snippet its first paragraph, which ends in a "read more" link that is not
// part of it. A link goes through bing.com/ck/a with the target in `u`, as
// "a1" and then base64url. A query with no results has a <li class="b_no">.
var bing = searchEngine{
	page:  queryURL("https://www.bing.com/search"),
	parse: parseBing,
}

func parseBing(doc *html.Node) ([]searchResult, bool) {
	var out []searchResult
	seen, none := false, false
	walk(doc, func(n *html.Node) bool {
		if n.DataAtom == atom.Li && hasClass(n, "b_no") {
			none = true
		}
		if n.DataAtom != atom.Li || !hasClass(n, "b_algo") {
			return true
		}
		seen = true
		h2 := find(n, func(c *html.Node) bool { return c.DataAtom == atom.H2 })
		if h2 == nil {
			return false
		}
		link := find(h2, func(c *html.Node) bool { return c.DataAtom == atom.A })
		if link == nil {
			return false
		}
		snippet := ""
		if p := find(n, func(c *html.Node) bool { return c.DataAtom == atom.P }); p != nil {
			if more := find(p, func(c *html.Node) bool { return hasClass(c, "b_algoReadMore") }); more != nil {
				more.Parent.RemoveChild(more)
			}
			snippet = nodeText(p)
		}
		if r, ok := result(nodeText(link), bingTarget(attr(link, "href")), snippet); ok {
			out = append(out, r)
		}
		return false
	})
	return out, seen || none
}

// bingTarget is where a result link leads: the decoded `u` of a redirect
// link, the link itself when it is already a target.
func bingTarget(href string) string {
	u, err := url.Parse(strings.TrimSpace(href))
	if err != nil {
		return ""
	}
	if !strings.HasSuffix(u.Hostname(), "bing.com") || !strings.HasPrefix(u.Path, "/ck/") {
		return u.String()
	}
	enc, ok := strings.CutPrefix(u.Query().Get("u"), "a1")
	if !ok {
		return ""
	}
	target, err := base64.RawURLEncoding.DecodeString(strings.TrimRight(enc, "="))
	if err != nil {
		return ""
	}
	return string(target)
}
