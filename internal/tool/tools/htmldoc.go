package tools

import (
	"strings"

	"golang.org/x/net/html"
	"golang.org/x/net/html/atom"
)

// The parsed document, as the search parsers read a results page.

// walk visits n and its descendants in document order. visit returns whether
// to go into the node's children.
func walk(n *html.Node, visit func(*html.Node) bool) {
	if !visit(n) {
		return
	}
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		walk(c, visit)
	}
}

// find returns the first descendant of n, n included, that match accepts.
func find(n *html.Node, match func(*html.Node) bool) *html.Node {
	var out *html.Node
	walk(n, func(c *html.Node) bool {
		if out == nil && match(c) {
			out = c
		}
		return out == nil
	})
	return out
}

func attr(n *html.Node, key string) string {
	for _, a := range n.Attr {
		if a.Key == key {
			return a.Val
		}
	}
	return ""
}

// hasClass reports whether an element carries class among its classes.
func hasClass(n *html.Node, class string) bool {
	if n.Type != html.ElementNode {
		return false
	}
	for _, c := range strings.Fields(attr(n, "class")) {
		if c == class {
			return true
		}
	}
	return false
}

// nodeDropped are the elements whose content is never readable text.
var nodeDropped = map[atom.Atom]bool{
	atom.Script: true, atom.Style: true, atom.Head: true, atom.Noscript: true,
	atom.Svg: true, atom.Template: true, atom.Iframe: true,
}

// nodeBreaks are the elements that separate words without a space in the text.
var nodeBreaks = map[atom.Atom]bool{
	atom.Br: true, atom.Div: true, atom.P: true, atom.Li: true, atom.Td: true, atom.Th: true, atom.Tr: true,
}

// nodeText is the readable text under n on one line, markup left out.
func nodeText(n *html.Node) string {
	var b strings.Builder
	walk(n, func(c *html.Node) bool {
		if c.Type == html.ElementNode && nodeDropped[c.DataAtom] {
			return false
		}
		switch {
		case c.Type == html.TextNode:
			b.WriteString(c.Data)
		case c.Type == html.ElementNode && nodeBreaks[c.DataAtom]:
			b.WriteByte(' ') // or two cells, two lines, read as one word
		}
		return true
	})
	return strings.Join(strings.Fields(b.String()), " ")
}
