package tools

import (
	"net/url"
	"strconv"
	"strings"

	"golang.org/x/net/html"
	"golang.org/x/net/html/atom"
)

// htmlToMarkdown reduces an HTML document to markdown that keeps the structure
// a model can use: headings, links, lists, tables and preformatted text. It
// reads the document with a real parser, where htmlToText does not, because a
// link or a table cell is a subtree and not a tag. Like htmlToText its output
// is untrusted content shown to the model. Links resolve against base, and
// only http and https ones are kept as links.
func htmlToMarkdown(doc string, base *url.URL) string {
	root, err := html.Parse(strings.NewReader(doc))
	if err != nil {
		// The parser accepts any input; only its reader can fail.
		return htmlToText(doc)
	}
	w := &mdWriter{base: base}
	w.node(root)
	return tidyMarkdown(w.b.String())
}

// mdDropped are the elements whose content is never readable text.
var mdDropped = map[atom.Atom]bool{
	atom.Script: true, atom.Style: true, atom.Head: true, atom.Noscript: true,
	atom.Svg: true, atom.Template: true, atom.Iframe: true,
}

// mdBlocks start and end a paragraph of their own.
var mdBlocks = map[atom.Atom]bool{
	atom.P: true, atom.Blockquote: true, atom.Figure: true, atom.Dl: true,
	atom.Article: true, atom.Section: true, atom.Main: true, atom.Header: true,
	atom.Footer: true, atom.Nav: true, atom.Aside: true, atom.Form: true,
}

// mdLines start and end a line of their own.
var mdLines = map[atom.Atom]bool{
	atom.Div: true, atom.Dt: true, atom.Dd: true, atom.Figcaption: true,
	atom.Caption: true, atom.Summary: true, atom.Details: true, atom.Address: true,
}

var mdHeadings = map[atom.Atom]int{
	atom.H1: 1, atom.H2: 2, atom.H3: 3, atom.H4: 4, atom.H5: 5, atom.H6: 6,
}

type mdWriter struct {
	b    strings.Builder
	base *url.URL
	// lists is the open lists, innermost last: 0 for a bulleted one, else the
	// number of its next item.
	lists []int
}

// line ends the current line, if there is one.
func (w *mdWriter) line() {
	if s := w.b.String(); s != "" && !strings.HasSuffix(s, "\n") {
		w.b.WriteByte('\n')
	}
}

// block leaves a blank line before what comes next.
func (w *mdWriter) block() {
	w.line()
	if s := w.b.String(); s != "" && !strings.HasSuffix(s, "\n\n") {
		w.b.WriteByte('\n')
	}
}

// text writes running text, its whitespace collapsed.
func (w *mdWriter) text(s string) {
	f := strings.Join(strings.Fields(s), " ")
	if f == "" {
		if s != "" {
			w.space()
		}
		return
	}
	if isSpace(s[0]) {
		w.space()
	}
	w.b.WriteString(f)
	if isSpace(s[len(s)-1]) {
		w.b.WriteByte(' ')
	}
}

// space writes one space between two words, never at the start of a line.
func (w *mdWriter) space() {
	if s := w.b.String(); s != "" && !strings.HasSuffix(s, "\n") && !strings.HasSuffix(s, " ") {
		w.b.WriteByte(' ')
	}
}

func isSpace(c byte) bool { return c == ' ' || c == '\n' || c == '\t' || c == '\r' || c == '\f' }

// inline renders n's children on one line: the text of a link, a table cell.
func (w *mdWriter) inline(n *html.Node) string {
	sub := &mdWriter{base: w.base}
	sub.children(n)
	return strings.Join(strings.Fields(sub.b.String()), " ")
}

func (w *mdWriter) children(n *html.Node) {
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		w.node(c)
	}
}

func (w *mdWriter) node(n *html.Node) {
	switch n.Type {
	case html.TextNode:
		w.text(n.Data)
		return
	case html.ElementNode:
	default:
		w.children(n)
		return
	}
	a := n.DataAtom
	if level, ok := mdHeadings[a]; ok {
		if t := w.inline(n); t != "" {
			w.block()
			w.b.WriteString(strings.Repeat("#", level) + " " + t)
			w.block()
		}
		return
	}
	switch {
	case mdDropped[a]:
	case mdBlocks[a]:
		w.block()
		w.children(n)
		w.block()
	case mdLines[a]:
		w.line()
		w.children(n)
		w.line()
	case a == atom.Br:
		w.b.WriteByte('\n')
	case a == atom.A:
		w.link(n)
	case a == atom.Ul, a == atom.Ol:
		w.list(n)
	case a == atom.Li:
		w.item(n)
	case a == atom.Table:
		w.table(n)
	case a == atom.Pre:
		w.block()
		w.b.WriteString("```\n" + strings.Trim(rawText(n), "\n") + "\n```")
		w.block()
	case a == atom.Code:
		if t := w.inline(n); t != "" {
			w.b.WriteString("`" + t + "`")
		}
	default:
		w.children(n)
	}
}

// link writes [text](url). A link with no text is dropped, and one that does
// not lead to a web address keeps its text only.
func (w *mdWriter) link(n *html.Node) {
	t := w.inline(n)
	if t == "" {
		return
	}
	if href := absURL(w.base, attr(n, "href")); href != "" {
		t = "[" + mdLinkText.Replace(t) + "](" + mdLinkURL.Replace(href) + ")"
	}
	w.b.WriteString(t)
}

// What would end a link early: a bracket in its text, a parenthesis in its
// address.
var (
	mdLinkText = strings.NewReplacer("[", `\[`, "]", `\]`)
	mdLinkURL  = strings.NewReplacer("(", "%28", ")", "%29")
)

func (w *mdWriter) list(n *html.Node) {
	// A list inside an item continues the item; one on its own is a block.
	if len(w.lists) == 0 {
		w.block()
	} else {
		w.line()
	}
	first := 0
	if n.DataAtom == atom.Ol {
		first = 1
	}
	w.lists = append(w.lists, first)
	w.children(n)
	w.lists = w.lists[:len(w.lists)-1]
	if len(w.lists) == 0 {
		w.block()
	} else {
		w.line()
	}
}

func (w *mdWriter) item(n *html.Node) {
	w.line()
	depth := len(w.lists)
	marker := "- "
	if depth > 0 {
		if next := &w.lists[depth-1]; *next > 0 {
			marker = strconv.Itoa(*next) + ". "
			*next++
		}
		w.b.WriteString(strings.Repeat("  ", depth-1))
	}
	w.b.WriteString(marker)
	w.children(n)
	w.line()
}

// table writes one row per <tr>, and the rule markdown wants under the first.
func (w *mdWriter) table(n *html.Node) {
	w.block()
	rows := 0
	walk(n, func(tr *html.Node) bool {
		if tr.DataAtom != atom.Tr {
			// A table inside a cell is flattened into that cell.
			return tr == n || tr.DataAtom != atom.Table
		}
		var cells []string
		for c := tr.FirstChild; c != nil; c = c.NextSibling {
			if c.DataAtom == atom.Td || c.DataAtom == atom.Th {
				cells = append(cells, strings.ReplaceAll(w.inline(c), "|", `\|`))
			}
		}
		if len(cells) == 0 {
			return false
		}
		w.b.WriteString("| " + strings.Join(cells, " | ") + " |\n")
		if rows++; rows == 1 {
			w.b.WriteString("|" + strings.Repeat(" --- |", len(cells)) + "\n")
		}
		return false
	})
	w.block()
}

// tidyMarkdown trims every line's end and squeezes runs of blank lines.
func tidyMarkdown(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	blank := 0
	for _, l := range strings.Split(s, "\n") {
		l = strings.TrimRight(l, " \t")
		if l == "" {
			blank++
			continue
		}
		if b.Len() > 0 {
			b.WriteByte('\n')
			if blank > 0 {
				b.WriteByte('\n')
			}
		}
		blank = 0
		b.WriteString(l)
	}
	return b.String()
}

// --- the parsed document -------------------------------------------------------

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

// rawText is the text under n as written, for preformatted content.
func rawText(n *html.Node) string {
	var b strings.Builder
	walk(n, func(c *html.Node) bool {
		if c.Type == html.TextNode {
			b.WriteString(c.Data)
		}
		return true
	})
	return b.String()
}

// mdBreaks are the elements that separate words without a space in the text.
var mdBreaks = map[atom.Atom]bool{
	atom.Br: true, atom.Div: true, atom.P: true, atom.Li: true, atom.Td: true, atom.Th: true, atom.Tr: true,
}

// nodeText is the readable text under n on one line, markup left out.
func nodeText(n *html.Node) string {
	var b strings.Builder
	walk(n, func(c *html.Node) bool {
		if c.Type == html.ElementNode && mdDropped[c.DataAtom] {
			return false
		}
		switch {
		case c.Type == html.TextNode:
			b.WriteString(c.Data)
		case c.Type == html.ElementNode && mdBreaks[c.DataAtom]:
			b.WriteByte(' ') // or two cells, two lines, read as one word
		}
		return true
	})
	return strings.Join(strings.Fields(b.String()), " ")
}

// absURL resolves href against base and returns it when it is a web address,
// "" otherwise: a fragment, a script, a mail link.
func absURL(base *url.URL, href string) string {
	href = strings.TrimSpace(href)
	if href == "" || strings.HasPrefix(href, "#") {
		return ""
	}
	u, err := url.Parse(href)
	if err != nil {
		return ""
	}
	if base != nil {
		u = base.ResolveReference(u)
	}
	if (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return ""
	}
	return u.String()
}

// HTMLToMarkdown is htmlToMarkdown for the browser executor's read tool.
// SPIKE: the converter moves to a package both can import.
func HTMLToMarkdown(doc string, base *url.URL) string { return htmlToMarkdown(doc, base) }
