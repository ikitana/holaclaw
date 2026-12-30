package browser

import (
	"context"
	"fmt"
	"net/url"
	"sort"
	"strings"
	"unicode/utf8"

	"holaclaw/internal/browser/proto"
	"holaclaw/internal/markdown"
)

// find and read: the model looking past what the page shows it, a shortlist
// and 4 KB of text, without touching the page. Both work on the same text,
// the document as markdown, read once per page: find lists the elements and
// the lines that match, each line with the place it starts at, and read gives
// readBytes of it from a place the model picks. Both results are page content
// inside the fence, and both are dropped from the conversation once the page
// changes (loop.go).

// find lists the elements and the lines of text that match query, anywhere on
// the page. Its read, ranked by the query's words, is the sidecar's latest, so
// the refs it lists are good as they are. It ranks that read only: the page is
// not shown again for it, and the refs the model was shown are found again by
// role and name, as after any read.
func (e *Executor) find(ctx context.Context, r *run, c *conv, cur *proto.Observation, query string, out callOut) (callOut, error) {
	// Matches are scored on every word of the query, "15" of "iPhone 15"
	// included. The sidecar ranks by its longer words, and by the short ones
	// only when there is nothing else, "TV".
	var words []string
	for _, w := range strings.Fields(strings.ToLower(query)) {
		if w = strings.Trim(w, `.,:;"'()[]{}!?`); w != "" && !isStopWord(w) && len(words) < 8 {
			words = append(words, w)
		}
	}
	if len(words) == 0 {
		out.text, out.stop = "failed: there is nothing to find", stopFailed
		return out, nil
	}
	hints := hintsOf(query)
	if len(hints) == 0 {
		hints = words
	}
	obs, err := e.observeOnce(ctx, r, hints, "", 0)
	if ended(err) {
		res := r.result(OutcomeFailed, notesTime)
		out.end = &res
		return out, nil
	}
	if err != nil {
		return out, fmt.Errorf("browser: observe: %w", err)
	}
	if obs.URL != cur.URL {
		return e.elsewhere(ctx, r, cur, "not searched", out)
	}
	*cur = obs
	out, ok, err := e.document(ctx, r, c, cur, "not searched", out)
	if !ok {
		return out, err
	}
	out.pageBound = true

	// A match's score is how many of the query's words it holds: the ones that
	// hold the most come first, and the page's own order breaks ties. What the
	// section of an element says counts too, after what it says itself. An
	// element that only its section matches has to match every word: the rest
	// of a card is not what a search for one of its words is after.
	score := func(s ...string) int {
		all := strings.ToLower(strings.Join(s, "\n"))
		n := 0
		for _, w := range words {
			if strings.Contains(all, w) {
				n++
			}
		}
		return n
	}
	// A hit is an element, or a line of the text by where it starts and ends
	// in it: only the ones listed are written out, however many match.
	type hit struct {
		cand          proto.Candidate
		at, end, score int
	}
	best := func(hits []hit, max int) []hit {
		sort.SliceStable(hits, func(i, j int) bool { return hits[i].score > hits[j].score })
		return hits[:min(len(hits), max)]
	}
	var elHits, lineHits []hit
	for _, cand := range obs.Candidates {
		own := score(cand.Name, cand.Value, cand.Description)
		if all := score(cand.Name, cand.Value, cand.Description, cand.Section); own > 0 || all == len(words) {
			elHits = append(elHits, hit{cand: cand, score: all*(len(words)+1) + own})
		}
	}
	for at := 0; at < len(c.md); {
		line, rest, more := strings.Cut(c.md[at:], "\n")
		if s := score(line); s > 0 {
			lineHits = append(lineHits, hit{at: at, end: at + len(line), score: s})
		}
		if !more {
			break
		}
		at = len(c.md) - len(rest)
	}
	elHits, lineHits = best(elHits, findElements), best(lineHits, findLines)
	// The elements listed are the ones the model may name: the rest of the
	// find's read it was never shown.
	listed := proto.Observation{}
	var lines strings.Builder
	for _, h := range elHits {
		if h.cand.Section == "" {
			h.cand.SectionID = "" // a list with no title says nothing here
		}
		listed.Candidates = append(listed.Candidates, h.cand)
	}
	c.learn(listed)
	for _, h := range lineHits {
		start, text := excerpt(c.md[h.at:h.end], words)
		fmt.Fprintf(&lines, "  [position %d] %s\n", h.at+start, text)
	}
	n, l := len(elHits), len(lineHits)
	cut := ""
	if c.mdCut {
		cut = "; " + pageEnd(true) + ", and only what it read was searched"
	}
	if n == 0 && l == 0 {
		out.text = "nothing on the page matches" + cut
		return out, nil
	}
	body := ""
	if n > 0 {
		body += "elements:\n" + renderTree(listed.Candidates)
	}
	if l > 0 {
		body += "text matches, each with its position:\n" + lines.String()
	}
	out.text = fmt.Sprintf("found %d element(s) and %d line(s) of text%s:\n", n, l, cut) + fencePage(body)
	return out, nil
}

// readPage is readBytes of the page as markdown, from a place in it. It says
// where it started and stopped, so the model picks the next place itself.
func (e *Executor) readPage(ctx context.Context, r *run, c *conv, cur *proto.Observation, from int, out callOut) (callOut, error) {
	if from < 0 {
		out.text, out.stop = "failed: `from` is a position in the page's text, 0 or more", stopFailed
		return out, nil
	}
	prev, read := c.md, c.mdURL != ""
	out, ok, err := e.document(ctx, r, c, cur, "not read", out)
	if !ok {
		return out, err
	}
	// A place given on a page whose text changed since may have moved with it.
	moved := ""
	if from > 0 && read && c.md != prev {
		moved = "the page's text changed since it was last read, so this position may have moved; "
	}
	out.pageBound = true
	size := len(c.md)
	switch {
	case size == 0:
		out.text = "the page has no text to read"
		return out, nil
	case from >= size:
		out.text = fmt.Sprintf("nothing to read from position %d: the page's text ends at %d", from, size)
		return out, nil
	}
	// A place inside a character starts at the character.
	for from > 0 && !utf8.RuneStart(c.md[from]) {
		from--
	}
	to := min(size, from+readBytes)
	for to < size && to > from && !utf8.RuneStart(c.md[to]) {
		to--
	}
	head := moved + fmt.Sprintf("text from position %d to %d of %d", from, to, size)
	if to < size {
		head += fmt.Sprintf(". To continue, call the `read` tool with `from` %d", to)
	} else {
		head += "; " + pageEnd(c.mdCut)
	}
	out.text = head + ":\n" + fencePage(c.md[from:to])
	return out, nil
}

// document makes sure c.md is the page as markdown: the one read already, when
// no call but a find or a read came since and the page is at the same address,
// else the document as it is now. ok is false when the call ends here, with
// out saying why: the browser is on another page, the page could not be read,
// or the run ran out of time.
func (e *Executor) document(ctx context.Context, r *run, c *conv, cur *proto.Observation, what string, out callOut) (callOut, bool, error) {
	if c.mdOK && c.mdURL == cur.URL {
		return out, true, nil
	}
	if err := e.waitReleased(ctx, r); err != nil {
		res := r.result(OutcomeFailed, notesTime)
		out.end = &res
		return out, false, nil
	}
	doc, err := e.o.Sidecar.Content(ctx, r.task.Agent)
	if err != nil {
		if ctx.Err() != nil {
			res := r.result(OutcomeFailed, notesTime)
			out.end = &res
			return out, false, nil
		}
		e.log(r).Warn("browser: the page could not be read")
		out.text, out.stop = "failed: the page could not be read", stopFailed
		return out, false, nil
	}
	if doc.URL != cur.URL {
		out, err = e.elsewhere(ctx, r, cur, what, out)
		return out, false, err
	}
	base, _ := url.Parse(doc.URL) // a nil base leaves relative links out
	md, err := markdown.FromHTML(doc.HTML, base)
	if err != nil {
		e.log(r).Warn("browser: the page is nested too deep to be read")
		out.text, out.stop = "failed: the page could not be read", stopFailed
		return out, false, nil
	}
	c.md, c.mdURL, c.mdOK, c.mdCut = md, doc.URL, true, doc.Truncated
	return out, true, nil
}

// elsewhere is a find or a read that found the browser on another page than
// the one the model was shown: one a person handed back, or a page that went
// on by itself. The page is read again, to be shown at the end of the turn.
func (e *Executor) elsewhere(ctx context.Context, r *run, cur *proto.Observation, what string, out callOut) (callOut, error) {
	next, err := e.reobserve(ctx, r, "", 0)
	if ended(err) {
		res := r.result(OutcomeFailed, notesTime)
		out.end = &res
		return out, nil
	}
	if err != nil {
		return out, err
	}
	*cur = next
	out.text, out.changed, out.stop = what+": the browser is on another page now", true, stopPage
	return out, nil
}

// findLead is how much of a long line a find shows before the first of the
// query's words in it.
const findLead = findLineBytes / 4

// excerpt is what a find shows of a matching line: all of it when it is short,
// else findLineBytes from a little before the first of the query's words in
// it, so the line shows why it matched. start is where the excerpt begins in
// line, which is where read starts it from.
func excerpt(line string, words []string) (start int, text string) {
	// A line whose lowercase has another length has no offsets to share with
	// it: it is shown from its start.
	if lower := strings.ToLower(line); len(line) > findLineBytes && len(lower) == len(line) {
		first := -1
		for _, w := range words {
			if i := strings.Index(lower, w); i >= 0 && (first < 0 || i < first) {
				first = i
			}
		}
		if first > findLead {
			start = first - findLead
		}
		for start > 0 && !utf8.RuneStart(line[start]) {
			start--
		}
		// On to the next word, where read takes it up too.
		for start > 0 && start < first && (line[start] == ' ' || line[start] == '\t') {
			start++
		}
	}
	text = capAnswer(strings.Join(strings.Fields(line[start:]), " "), findLineBytes)
	if start > 0 {
		text = "…" + text
	}
	return start, text
}

// pageEnd says where the text read ends: the page's own end, or as far as a
// page too long to read whole could be read.
func pageEnd(cut bool) string {
	if cut {
		return "the page is longer than the browser could read"
	}
	return "the page ends there"
}
