package main

import (
	"regexp"
	"strconv"
	"strings"
)

// Part is a piece of a message, taken apart so a page can draw it. It is made
// when a run is shown and never saved: the message's text is what the model
// got. A line that is not understood goes to Other, so nothing is left out.
type Part struct {
	// Kind is text (the loop's own words), page, stub (a page that was left),
	// changes, found, read, or other (anything else copied from a page).
	Kind string `json:"kind"`
	Text string `json:"text,omitempty"` // text, read, other; a page's text; how a stub began

	URL      string    `json:"url,omitempty"`
	Title    string    `json:"title,omitempty"`
	Notes    []string  `json:"notes,omitempty"` // the dialogs of a page
	Alerts   []string  `json:"alerts,omitempty"`
	Elements []Element `json:"elements,omitempty"`
	Lines    []Line    `json:"lines,omitempty"` // found
	Changes  []string  `json:"changes,omitempty"`
	More     bool      `json:"more,omitempty"` // the page has more text than this
	Other    []string  `json:"other,omitempty"`
}

// Element is one line of a page's elements. A section is one with no ref.
type Element struct {
	Ref   string   `json:"ref"`
	Role  string   `json:"role"`
	Name  string   `json:"name"`
	Value string   `json:"value,omitempty"`
	Flags []string `json:"flags,omitempty"`
	About string   `json:"about,omitempty"`
	Depth int      `json:"depth,omitempty"` // in the element above it
}

// Line is a line of text a find lists, and where a read starts it from.
type Line struct {
	From int    `json:"from"`
	Text string `json:"text"`
}

const (
	fenceOpen  = "<<page>>\n"
	fenceClose = "\n<</page>>"
	cutText    = "text (only part of the page):"
	// moreText is how older runs say it, after the text.
	moreText = "(the page has more text than this)"
)

var (
	elementLine = regexp.MustCompile(`^( +)(\S+): (.+?) "([^"]*)"(?: = (?:"([^"]*)"|(\(hidden\))))?(?: \(([^)]*)\))?(?: — (.*))?$`)
	sectionLine = regexp.MustCompile(`^( +)section (?:"([^"]*)"|\(no title\)):$`)
	foundLine   = regexp.MustCompile(`^  \[(?:from|position) (\d+)\] (.*)$`)
	readHead    = regexp.MustCompile(`(?:bytes|text from position) \d+ to \d+ of \d+[^\n]*:$`)
)

// partsOf takes a message apart. What is between fences was copied from the
// page, and the words before it say what it is.
func partsOf(s string) []Part {
	var out []Part
	for s != "" {
		before, rest, ok := strings.Cut(s, fenceOpen)
		body, after, closed := strings.Cut(rest, fenceClose)
		if !ok || !closed {
			return append(out, textPart(s)...)
		}
		out = append(out, textPart(before)...)
		label := strings.TrimSpace(before)
		switch {
		case strings.HasSuffix(label, "what changed:"):
			out = append(out, changesPart(body))
		case readHead.MatchString(label):
			out = append(out, Part{Kind: "read", Text: body})
		case strings.HasSuffix(label, "the page:"), strings.HasSuffix(label, "the page now:"):
			out = append(out, pagePart("page", body))
		case strings.HasSuffix(label, "its first lines kept:"), strings.HasSuffix(label, "its first lines are kept:"):
			out = append(out, pagePart("stub", body))
		case strings.Contains(label, "found ") && strings.HasSuffix(label, ":"):
			out = append(out, pagePart("found", body))
		default:
			out = append(out, Part{Kind: "other", Text: body})
		}
		s = after
	}
	return out
}

func textPart(s string) []Part {
	if s = strings.TrimSpace(s); s == "" {
		return nil
	}
	return []Part{{Kind: "text", Text: s}}
}

func changesPart(body string) Part {
	p := Part{Kind: "changes"}
	for _, l := range strings.Split(body, "\n") {
		if l = strings.TrimSpace(l); l != "" {
			p.Changes = append(p.Changes, l)
		}
	}
	return p
}

func pagePart(kind, body string) Part {
	p := Part{Kind: kind}
	section := ""
	lines := strings.Split(body, "\n")
	for i, l := range lines {
		switch {
		case strings.HasPrefix(l, "shortlist of elements"), strings.HasPrefix(l, "the rest of the shortlist"),
			l == "elements:", l == "elements of the open dialog:", l == "elements of the rest of the page:":
			section = "elements:"
			continue
		case l == "the page says:":
			section = l
			continue
		case strings.HasPrefix(l, "text matches,"), strings.HasPrefix(l, "text, each line with the place"):
			section = "lines"
			continue
		case l == "text:", l == cutText:
			p.More = l == cutText
			// The rest is the page's own, whatever it looks like.
			p.Text = strings.TrimRight(strings.Join(lines[i+1:], "\n"), "\n")
			if t, ok := strings.CutSuffix(p.Text, moreText); ok {
				p.Text, p.More = strings.TrimRight(t, "\n"), true
			}
			return p
		case l == moreText:
			p.More = true
			continue
		case strings.TrimSpace(l) == "", l == "elements: none", strings.HasSuffix(l, " more elements than these)"):
			continue
		}
		if strings.HasPrefix(l, "  ") {
			if e, ok := element(l); ok && section == "elements:" {
				p.Elements = append(p.Elements, e)
				continue
			}
			if m := foundLine.FindStringSubmatch(l); m != nil && section == "lines" {
				from, _ := strconv.Atoi(m[1])
				p.Lines = append(p.Lines, Line{From: from, Text: m[2]})
				continue
			}
			if section == "the page says:" {
				p.Alerts = append(p.Alerts, unquote(strings.TrimSpace(l)))
				continue
			}
		}
		key, v, _ := strings.Cut(l, ": ")
		switch key {
		case "url":
			p.URL = v
		case "title":
			p.Title = v
		case "it began":
			p.Text = v
		case "dialog", "dialogs", "modal":
			p.Notes = append(p.Notes, l)
		default:
			p.Other = append(p.Other, l)
		}
	}
	return p
}

func element(l string) (Element, bool) {
	if m := sectionLine.FindStringSubmatch(l); m != nil {
		return Element{Depth: len(m[1])/2 - 1, Role: "section", Name: m[2]}, true
	}
	m := elementLine.FindStringSubmatch(l)
	if m == nil {
		return Element{}, false
	}
	e := Element{Depth: len(m[1])/2 - 1, Ref: m[2], Role: m[3], Name: m[4], Value: m[5] + m[6], About: m[8]}
	if m[7] != "" {
		e.Flags = strings.Split(m[7], ", ")
	}
	return e, true
}

func unquote(s string) string {
	return strings.TrimSuffix(strings.TrimPrefix(s, `"`), `"`)
}

// readable takes the messages of a run's turns apart, and returns the elements
// the model was shown by the ref it calls them by. A ref is of one page only.
func readable(turns []*Turn) map[string]Element {
	refs := map[string]Element{}
	for _, t := range turns {
		for i := range t.Messages {
			m := &t.Messages[i]
			if m.Role == "assistant" {
				continue
			}
			m.Parts = partsOf(m.Text)
			for _, p := range m.Parts {
				for _, e := range p.Elements {
					if e.Ref != "" {
						refs[e.Ref] = e
					}
				}
			}
		}
	}
	return refs
}
