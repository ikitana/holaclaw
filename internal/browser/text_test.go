package browser

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"unicode/utf8"

	"holaclaw/internal/browser/proto"
	"holaclaw/internal/event"
	"holaclaw/internal/markdown"
	"holaclaw/internal/provider"
)

// longList is a page with more links than the shortlist holds, and the one the
// request is after last of all: a coupon field and the line that names the
// code, far down the page.
func (r *rig) longList() {
	var cands []proto.Candidate
	for i := 1; i <= 30; i++ {
		cands = append(cands, candidate(fmt.Sprintf("r%d", i), "link", fmt.Sprintf("Product %d", i)))
	}
	cands = append(cands, candidate("r31", "textbox", "Coupon code"))
	r.side.pages["https://search.example/"] = page{
		title: "Shop", cands: cands,
		text: strings.Repeat("A product of the shop.\n", 20) + "This week's coupon: SAVE10\n",
	}
}

// TestFindListsAnElementOutsideTheShortlist: the field is not on the page the
// model was shown, find lists it with its ref and the line of text that
// matches, and the page is not shown again for it. The model types into the
// field: the read after the type is not ranked by the find's words, it keeps
// the field, and the field's new value is all that changed.
func TestFindListsAnElementOutsideTheShortlist(t *testing.T) {
	r := newRig(t, nil)
	r.longList()
	r.chat.turns = []fakeTurn{
		calls(call(t, "find", map[string]any{"query": "the coupon"})),
		calls(typeIn(t, "r31", "SAVE10", false)),
		calls(doneWith(t, "applied")),
	}

	if res := r.run(Task{}); res.Outcome != OutcomeDone {
		t.Fatalf("outcome %q / %q", res.Outcome, res.Notes)
	}
	reqs := r.chat.moveRequests()
	if strings.Contains(reqs[0].Messages[0].Text(), "Coupon code") {
		t.Fatalf("the field was on the shortlist already: the test proves nothing")
	}
	found := toolResults(reqs[1])[0]
	if !strings.HasPrefix(found, "found 1 element(s) and 1 line(s) of text:\n"+pageOpen) ||
		!strings.Contains(found, `r31: textbox "Coupon code"`) || !strings.Contains(found, "This week's coupon: SAVE10") {
		t.Errorf("find result %q", found)
	}
	if strings.Contains(found, "the page now:") {
		t.Errorf("find showed the page again: %q", found)
	}
	if acts := acted(r); len(acts) != 1 || acts[0].Ref != "r31" {
		t.Fatalf("actions %+v", acts)
	}
	typed := toolResults(reqs[2])[1]
	if !strings.HasPrefix(typed, "type r31: the text was typed") || !strings.Contains(typed, "1 elements hold something else now") ||
		strings.Contains(typed, "went away") || strings.Contains(typed, "appeared") {
		t.Errorf("the type's result is not the field changed, and only that: %q", typed)
	}
	// The find's words ranked its own read, and no other.
	for i, h := range r.side.hints {
		if want := i == 1; (strings.Join(h, " ") == "coupon") != want || !want && h != nil {
			t.Errorf("observation %d had hints %q", i, h)
		}
	}
}

// TestFindSearchesTheSectionToo: a button that says only "Add" is found by the
// product it is for, after what says so itself, and only when every word
// matches.
func TestFindSearchesTheSectionToo(t *testing.T) {
	r := newRig(t, nil)
	r.searchSite()
	add := func(ref, section string) proto.Candidate {
		c := candidate(ref, "button", "Add")
		c.Section, c.SectionID = section, ref
		return c
	}
	pg := r.side.pages["https://search.example/"]
	pg.cands = append([]proto.Candidate{add("r30", "Chicken wings"), add("r31", "Chicken skewers"), candidate("r32", "link", "Chicken wings recipe")}, pg.cands...)
	r.side.pages["https://search.example/"] = pg
	r.chat.turns = []fakeTurn{calls(call(t, "find", map[string]any{"query": "chicken wings"})), calls(doneWith(t, "found"))}

	if res := r.run(Task{}); res.Outcome != OutcomeDone {
		t.Fatalf("outcome %q / %q", res.Outcome, res.Notes)
	}
	found := toolResults(r.chat.moveRequests()[1])[0]
	want := "elements:\n  r32: link \"Chicken wings recipe\"\n  section \"Chicken wings\":\n    r30: button \"Add\"\n"
	if !strings.Contains(found, want) || strings.Contains(found, "r31") {
		t.Errorf("find result %q, want it to hold %q and not r31", found, want)
	}
}

// TestFindIsDroppedOnceThePageChanges: a find made before a click that leaves
// the page is the old page's, and is dropped; a find made after a change in
// the same turn is a look at the new page, and is kept.
func TestFindIsDroppedOnceThePageChanges(t *testing.T) {
	r := newRig(t, nil)
	r.searchSite()
	r.chat.turns = []fakeTurn{
		calls(call(t, "find", map[string]any{"query": "search"}), clickOn(t, "r2")),
		calls(typeIn(t, "r5", "x", false), call(t, "find", map[string]any{"query": "widget"})),
		calls(doneWith(t, "12 EUR")),
	}
	r.side.pages["https://search.example/results"] = page{
		title: "Results",
		cands: []proto.Candidate{candidate("r5", "textbox", "Refine"), candidate("r6", "link", "Widget 3000")},
		text:  "Widget 3000\n12 EUR",
	}

	if res := r.run(Task{}); res.Outcome != OutcomeDone {
		t.Fatalf("outcome %q / %q", res.Outcome, res.Notes)
	}
	results := toolResults(r.chat.moveRequests()[2])
	if results[0] != "removed: the page has changed since you called the `find` tool" {
		t.Errorf("the first page's find: %q", results[0])
	}
	if !strings.HasPrefix(results[3], "found 1 element(s)") || !strings.Contains(results[3], "Widget 3000") {
		t.Errorf("the find after the type was not kept: %q", results[3])
	}
}

// TestFindRanksItsOwnReadOnly: on the same page, the read after a find is
// ranked by nothing, and the page shown after it is the page's own order.
func TestFindRanksItsOwnReadOnly(t *testing.T) {
	r := newRig(t, nil)
	r.longList()
	r.chat.turns = []fakeTurn{
		calls(call(t, "find", map[string]any{"query": "coupon"}), call(t, "scroll", map[string]any{"direction": "down"})),
		calls(doneWith(t, "x")),
	}

	if res := r.run(Task{}); res.Outcome != OutcomeDone {
		t.Fatalf("outcome %q / %q", res.Outcome, res.Notes)
	}
	if hints := r.side.hints; len(hints) != 3 || hints[2] != nil {
		t.Errorf("hints %q: the find's words outlived its read", hints)
	}
	if page := toolResults(r.chat.moveRequests()[1])[1]; strings.Contains(page, `r31: textbox "Coupon code"`) {
		t.Errorf("the page shown after the scroll is ranked by the find: %q", page)
	}
}

// TestFindWithNoMatchSaysSo, and the run goes on.
func TestFindWithNoMatchSaysSo(t *testing.T) {
	r := newRig(t, nil)
	r.searchSite()
	r.chat.turns = []fakeTurn{
		calls(call(t, "find", map[string]any{"query": "zebra"})),
		calls(call(t, "find", map[string]any{"query": "  "})),
		calls(doneWith(t, "none")),
	}

	if res := r.run(Task{}); res.Outcome != OutcomeDone {
		t.Fatalf("outcome %q / %q", res.Outcome, res.Notes)
	}
	results := toolResults(r.chat.moveRequests()[2])
	if !strings.HasPrefix(results[0], "nothing on the page matches") {
		t.Errorf("no match: %q", results[0])
	}
	if results[1] != "failed: there is nothing to find" {
		t.Errorf("empty query: %q", results[1])
	}
}

// TestFindIsCapped: at most findElements elements and findLines lines.
func TestFindIsCapped(t *testing.T) {
	r := newRig(t, nil)
	var cands []proto.Candidate
	for i := 1; i <= 30; i++ {
		cands = append(cands, candidate(fmt.Sprintf("r%d", i), "link", fmt.Sprintf("Shoe %d", i)))
	}
	r.side.pages["https://search.example/"] = page{title: "Shoes", cands: cands, text: strings.Repeat("a shoe\n", 30)}
	r.chat.turns = []fakeTurn{calls(call(t, "find", map[string]any{"query": "shoe"})), calls(doneWith(t, "x"))}

	_ = r.run(Task{})
	found := toolResults(r.chat.moveRequests()[1])[0]
	if !strings.HasPrefix(found, fmt.Sprintf("found %d element(s) and %d line(s)", findElements, findLines)) {
		t.Errorf("find result %q", firstLine(found))
	}
}

// TestFindRanksByTheWordsMatched: what holds more of the query's words comes
// first, and the page's own order breaks ties.
func TestFindRanksByTheWordsMatched(t *testing.T) {
	r := newRig(t, nil)
	r.side.pages["https://search.example/"] = page{
		title: "Shoes",
		cands: []proto.Candidate{
			candidate("r1", "link", "Red hats"), candidate("r2", "link", "Blue shoes"), candidate("r3", "link", "Red shoes"),
		},
		text: "red hats on sale\nblue shoes on sale\nred shoes on sale\nred socks",
	}
	r.chat.turns = []fakeTurn{calls(call(t, "find", map[string]any{"query": "red shoes"})), calls(doneWith(t, "x"))}

	_ = r.run(Task{})
	found := toolResults(r.chat.moveRequests()[1])[0]
	for _, order := range [][]string{
		{`r3: link "Red shoes"`, `r1: link "Red hats"`, `r2: link "Blue shoes"`},
		{"red shoes on sale", "red hats on sale", "blue shoes on sale", "red socks"},
	} {
		at := -1
		for _, s := range order {
			i := strings.Index(found, s)
			if i <= at {
				t.Fatalf("%q is not ranked as %q", found, order)
			}
			at = i
		}
	}
}

// longDoc is a document of n paragraphs, numbered, each about 100 bytes.
func longDoc(n int, word string) string {
	var b strings.Builder
	b.WriteString("<html><body>")
	for i := range n {
		fmt.Fprintf(&b, "<p>%s paragraph %03d %s</p>", word, i, strings.Repeat("x", 80))
	}
	b.WriteString("</body></html>")
	return b.String()
}

// TestReadPagesThroughALongDocument: read gives the page as markdown, 3 KB at
// a time from the place it is given, each part says where the next starts,
// the end of the page says so, a place past it says how long the page is, and
// a place given on a page that changed says it may have moved.
func TestReadPagesThroughALongDocument(t *testing.T) {
	r := newRig(t, nil)
	r.searchSite()
	r.side.html = map[string]string{
		"https://search.example/":        longDoc(70, "first"),
		"https://search.example/results": longDoc(5, "second"),
	}
	md, err := markdown.FromHTML(longDoc(70, "first"), nil)
	if err != nil || len(md) <= 2*readBytes || len(md) > 3*readBytes {
		t.Fatalf("the document is %d bytes (%v): it should take three reads", len(md), err)
	}
	from := func(n int) provider.ToolCall { return call(t, "read", map[string]any{"from": n}) }
	r.chat.turns = []fakeTurn{
		calls(call(t, "read", nil)),
		calls(from(readBytes), from(2*readBytes)),
		calls(from(len(md)), call(t, "read", nil)),
		calls(clickOn(t, "r2")),
		calls(from(100)),
		calls(doneWith(t, "read")),
	}

	if res := r.run(Task{}); res.Outcome != OutcomeDone {
		t.Fatalf("outcome %q / %q", res.Outcome, res.Notes)
	}
	reqs := r.chat.moveRequests()
	reads := toolResults(reqs[3])
	var got strings.Builder
	for i, s := range reads[:3] {
		head, body, ok := strings.Cut(s, ":\n")
		if !ok || !strings.HasPrefix(body, pageOpen+"\n") {
			t.Fatalf("read %d is not fenced: %q", i, s)
		}
		got.WriteString(strings.TrimSuffix(strings.TrimPrefix(body, pageOpen+"\n"), "\n"+pageClose))
		want := fmt.Sprintf("text from position %d to %d of %d. To continue, call the `read` tool with `from` %d", i*readBytes, (i+1)*readBytes, len(md), (i+1)*readBytes)
		if i < 2 && head != want {
			t.Errorf("read %d: %q, want %q", i, head, want)
		}
	}
	if got.String() != md {
		t.Errorf("the reads do not add up to the page")
	}
	if !strings.HasSuffix(strings.SplitN(reads[2], ":\n", 2)[0], "; the page ends there") {
		t.Errorf("the last read does not say it is the end: %q", firstLine(reads[2]))
	}
	if want := fmt.Sprintf("nothing to read from position %d: the page's text ends at %d", len(md), len(md)); reads[3] != want {
		t.Errorf("a read past the end: %q", reads[3])
	}
	if !strings.HasPrefix(reads[4], "text from position 0 to ") {
		t.Errorf("a read with no place did not start from the top: %q", firstLine(reads[4]))
	}
	all := toolResults(reqs[5])
	newPage := all[len(all)-1]
	if !strings.HasPrefix(newPage, "the page's text changed since it was last read, so this position may have moved; text from position 100 to ") {
		t.Errorf("a place on a page that changed: %q", firstLine(newPage))
	}
	// A page is fetched once while it does not change.
	if n := r.side.reads; n != 2 {
		t.Errorf("the documents were fetched %d times, want 2", n)
	}
	if all[0] != "removed: the page has changed since you called the `read` tool" {
		t.Errorf("a read of a page left behind is kept: %q", all[0])
	}
}

// TestReadStartsWhereFindSays: a line find lists carries the place it starts
// at in the text read cuts, read from there starts with it, both work on one
// fetch of the page, and a place below 0 fails the call.
func TestReadStartsWhereFindSays(t *testing.T) {
	r := newRig(t, nil)
	r.searchSite()
	doc := strings.Replace(longDoc(70, "first"), "</body>", "<p>Returns within 30 days.</p></body>", 1)
	r.side.html = map[string]string{"https://search.example/": doc}
	md, err := markdown.FromHTML(doc, nil)
	at := strings.Index(md, "Returns within")
	if err != nil || at < 2*readBytes {
		t.Fatalf("the line is at %d (%v): it should be past the first reads", at, err)
	}
	r.chat.turns = []fakeTurn{
		calls(call(t, "find", map[string]any{"query": "returns"})),
		calls(call(t, "read", map[string]any{"from": at})),
		calls(call(t, "read", map[string]any{"from": -1})),
		calls(doneWith(t, "30 days")),
	}

	if res := r.run(Task{}); res.Outcome != OutcomeDone {
		t.Fatalf("outcome %q / %q", res.Outcome, res.Notes)
	}
	results := toolResults(r.chat.moveRequests()[3])
	if want := fmt.Sprintf("[position %d] Returns within 30 days.", at); !strings.Contains(results[0], want) {
		t.Errorf("find result %q, want %q in it", results[0], want)
	}
	if _, body, _ := strings.Cut(results[1], ":\n"); !strings.HasPrefix(body, pageOpen+"\nReturns within 30 days.") {
		t.Errorf("read from the find's place: %q", results[1])
	}
	if results[2] != "failed: `from` is a position in the page's text, 0 or more" {
		t.Errorf("a place below 0: %q", results[2])
	}
	if n := r.side.reads; n != 1 {
		t.Errorf("the document was fetched %d times, want 1", n)
	}
}

// TestReadDoesNotSplitMultiByteText: a cut at readBytes that falls inside a
// character moves back to its start, and so does a place given inside one.
func TestReadDoesNotSplitMultiByteText(t *testing.T) {
	r := newRig(t, nil)
	r.searchSite()
	r.side.html = map[string]string{"https://search.example/": "<p>a" + strings.Repeat("é", readBytes) + "</p>"}
	r.chat.turns = []fakeTurn{
		calls(call(t, "read", nil), call(t, "read", map[string]any{"from": readBytes})),
		calls(doneWith(t, "read")),
	}

	_ = r.run(Task{})
	results := toolResults(r.chat.moveRequests()[1])
	for i, s := range results {
		if !utf8.ValidString(s) {
			t.Errorf("read %d split a character: %q", i, firstLine(s))
		}
	}
	if first := firstLine(results[0]); !strings.HasPrefix(first, fmt.Sprintf("text from position 0 to %d of", readBytes-1)) {
		t.Errorf("the first read: %q", first)
	}
	if second := firstLine(results[1]); !strings.HasPrefix(second, fmt.Sprintf("text from position %d to ", readBytes-1)) {
		t.Errorf("a place inside a character: %q", second)
	}
}

// TestReadOfADocumentTooLong: read and find both say the page goes on past
// what could be read.
func TestReadOfADocumentTooLong(t *testing.T) {
	r := newRig(t, nil)
	r.searchSite()
	r.side.cut = true
	r.side.html = map[string]string{"https://search.example/": "<p>start of a huge page</p>"}
	r.chat.turns = []fakeTurn{
		calls(call(t, "read", nil), call(t, "find", map[string]any{"query": "zebra"})),
		calls(doneWith(t, "x")),
	}

	_ = r.run(Task{})
	results := toolResults(r.chat.moveRequests()[1])
	if got := firstLine(results[0]); !strings.HasSuffix(got, "; the page is longer than the browser could read:") {
		t.Errorf("read %q", got)
	}
	if want := "nothing on the page matches; the page is longer than the browser could read, and only what it read was searched"; results[1] != want {
		t.Errorf("find %q", results[1])
	}
}

// TestReadOfAPageThatCannotBeReadFails: a sidecar that fails, or a document
// nested too deep to parse, fails the call, and the run goes on.
func TestReadOfAPageThatCannotBeReadFails(t *testing.T) {
	for name, tweak := range map[string]func(*fakeSidecar){
		"sidecar":  func(f *fakeSidecar) { f.contentErr = errTest },
		"too deep": func(f *fakeSidecar) { f.html = map[string]string{f.url: strings.Repeat("<div>", 600)} },
	} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t, nil)
			r.searchSite()
			tweak(r.side)
			r.chat.turns = []fakeTurn{
				calls(call(t, "read", nil), clickOn(t, "r2")),
				calls(doneWith(t, "x")),
			}

			if res := r.run(Task{}); res.Outcome != OutcomeDone {
				t.Fatalf("outcome %q / %q", res.Outcome, res.Notes)
			}
			results := toolResults(r.chat.moveRequests()[1])
			if results[0] != "failed: the page could not be read" || !strings.HasPrefix(results[1], "not run: ") {
				t.Errorf("results %q", results)
			}
		})
	}
}

// TestFindAndReadOnAPageThatMovedOn: the browser is not where the model was
// shown it, after a redirect of the page's own or a person's takeover. The
// call says so, the turn stops, and the page is shown as it is now.
func TestFindAndReadOnAPageThatMovedOn(t *testing.T) {
	for _, tool := range []string{"find", "read"} {
		t.Run(tool, func(t *testing.T) {
			r := newRig(t, nil)
			r.searchSite()
			r.side.html = map[string]string{"https://search.example/results": "<p>results</p>"}
			r.side.drift, r.side.driftAt = "https://search.example/results", 1
			r.chat.turns = []fakeTurn{
				calls(call(t, tool, map[string]any{"query": "widget"}), clickOn(t, "r1")),
				calls(doneWith(t, "x")),
			}
			if tool == "read" {
				r.chat.turns[0] = calls(call(t, tool, nil), clickOn(t, "r1"))
			}

			if res := r.run(Task{}); res.Outcome != OutcomeDone {
				t.Fatalf("outcome %q / %q", res.Outcome, res.Notes)
			}
			results := toolResults(r.chat.moveRequests()[1])
			if !strings.Contains(results[0], ": the browser is on another page now") ||
				!strings.Contains(results[1], "not run: "+stopPage) || !strings.Contains(results[1], "title: Results") {
				t.Errorf("results %q", results)
			}
			if len(acted(r)) != 0 {
				t.Errorf("a call after the page moved on ran: %+v", acted(r))
			}
		})
	}
}

// TestFindAndReadReachNoTraceAndNoLog: neither the query nor the page's words a
// find or a read returns reach a log line or an event.
func TestFindAndReadReachNoTraceAndNoLog(t *testing.T) {
	const marker, query = "QQPAGEQQ", "QQASKEDQQ"
	r := newRig(t, nil)
	r.side.pages["https://search.example/"] = page{
		title: "Search",
		cands: []proto.Candidate{candidate("r1", "button", "Go "+marker)},
		text:  marker + " " + strings.Repeat("more text ", 20),
	}
	r.side.html = map[string]string{"https://search.example/": "<p>" + marker + "</p>"}
	r.chat.turns = []fakeTurn{
		calls(call(t, "find", map[string]any{"query": marker + " " + query}), call(t, "read", nil)),
		calls(finishWith(t, finishStuck, "no way on")),
	}

	_ = r.run(Task{Detached: true})
	for _, s := range []string{marker, query} {
		if strings.Contains(r.logs.String(), s) {
			t.Errorf("%s reached a log line", s)
		}
		if strings.Contains(r.every(), s) {
			t.Errorf("%s reached an event", s)
		}
	}
	var calls []string
	for _, e := range r.typed(event.BrowserMove) {
		var a moveAttrs
		_ = json.Unmarshal(e.Attrs, &a)
		for _, c := range a.Calls {
			calls = append(calls, c.Tool)
		}
	}
	if strings.Join(calls, " ") != "find read finish" {
		t.Errorf("traced calls %q", calls)
	}
}

// TestAFailedLookupAfterAFindReadsThePageAgain: the page went on by itself
// after a find, and a ref the model was shown before it is looked for in vain.
// The page is read again as it is: the call's turn ends on it, the find is
// dropped, and a read is the new page's.
func TestAFailedLookupAfterAFindReadsThePageAgain(t *testing.T) {
	r := newRig(t, nil)
	r.longList()
	r.side.pages["https://search.example/results"] = page{
		title: "Results", cands: []proto.Candidate{candidate("r90", "link", "Widget 3000")}, text: "Widget 3000\n12 EUR",
	}
	// The start, the find's read and its document come first; the lookup's
	// read finds the page gone on.
	r.side.drift, r.side.driftAt = "https://search.example/results", 3
	r.chat.turns = []fakeTurn{
		calls(call(t, "find", map[string]any{"query": "coupon"})),
		calls(clickOn(t, "r25")),
		calls(call(t, "read", nil)),
		calls(doneWith(t, "x")),
	}

	if res := r.run(Task{}); res.Outcome != OutcomeDone {
		t.Fatalf("outcome %q / %q", res.Outcome, res.Notes)
	}
	results := toolResults(r.chat.moveRequests()[3])
	if results[0] != "removed: the page has changed since you called the `find` tool" {
		t.Errorf("the find on the page that went on: %q", results[0])
	}
	if !strings.HasPrefix(results[1], "failed: r25 is not on the page any more") || !strings.Contains(results[1], "title: Results") {
		t.Errorf("the failed lookup did not end on the page as it is: %q", results[1])
	}
	if !strings.Contains(results[2], "Widget 3000") || strings.Contains(results[2], "coupon") {
		t.Errorf("the read is not the new page's: %q", results[2])
	}
}

// TestTheTouchedFieldDoesNotGoAwayOnTheNextAction: a field only a find listed
// is kept on the read after typing into it, and not on the read after the
// next action: that is not the field going away.
func TestTheTouchedFieldDoesNotGoAwayOnTheNextAction(t *testing.T) {
	r := newRig(t, nil)
	r.longList()
	r.chat.turns = []fakeTurn{
		calls(call(t, "find", map[string]any{"query": "coupon"})),
		calls(typeIn(t, "r31", "SAVE10", false)),
		calls(typeIn(t, "r1", "x", false)),
		calls(doneWith(t, "x")),
	}

	if res := r.run(Task{}); res.Outcome != OutcomeDone {
		t.Fatalf("outcome %q / %q", res.Outcome, res.Notes)
	}
	results := toolResults(r.chat.moveRequests()[3])
	if typed := results[2]; !strings.Contains(typed, `1 elements hold something else now: link "Product 1"`) || strings.Contains(typed, "went away") {
		t.Errorf("the next action's result: %q", typed)
	}
}

// TestFindAndReadShareADocumentOnlyUntilAnAction: a find and a read in a row
// read the page once; any action reads it again, a wait that changes nothing
// included. The first read from a place says nothing about the page changing.
func TestFindAndReadShareADocumentOnlyUntilAnAction(t *testing.T) {
	r := newRig(t, nil)
	r.longList()
	r.chat.turns = []fakeTurn{
		calls(call(t, "read", map[string]any{"from": 40}), call(t, "find", map[string]any{"query": "coupon"})),
		calls(call(t, "wait", nil)),
		calls(call(t, "read", nil)),
		calls(doneWith(t, "x")),
	}

	if res := r.run(Task{}); res.Outcome != OutcomeDone {
		t.Fatalf("outcome %q / %q", res.Outcome, res.Notes)
	}
	if first := toolResults(r.chat.moveRequests()[1])[0]; !strings.HasPrefix(first, "text from position 40 to ") {
		t.Errorf("the first read from a place: %q", firstLine(first))
	}
	if n := r.side.reads; n != 2 {
		t.Errorf("the document was fetched %d times, want 2: once before the wait, once after", n)
	}
}

// TestFindIsKeptWhenNothingChanged: a click that changes nothing, on a page
// whose refs were minted afresh, shows the page again; what the model found
// on it before is the page's still.
func TestFindIsKeptWhenNothingChanged(t *testing.T) {
	r := newRig(t, nil)
	r.searchSite()
	r.side.reshuffle["r1"] = []proto.Candidate{candidate("s1", "textbox", "Search"), candidate("s2", "button", "Go")}
	r.chat.turns = []fakeTurn{
		calls(call(t, "find", map[string]any{"query": "search"})),
		calls(clickOn(t, "r1")),
		calls(doneWith(t, "x")),
	}

	if res := r.run(Task{}); res.Outcome != OutcomeDone {
		t.Fatalf("outcome %q / %q", res.Outcome, res.Notes)
	}
	results := toolResults(r.chat.moveRequests()[2])
	if !strings.HasPrefix(results[0], "found ") {
		t.Errorf("the find was dropped though nothing changed: %q", results[0])
	}
	if !strings.Contains(results[1], "the page now:") {
		t.Fatalf("the page was not shown again: the test proves nothing: %q", results[1])
	}
}

// TestFindScoresEveryWordOfTheQuery: a short word of the query, "15", ranks
// what holds it above what holds only the long one.
func TestFindScoresEveryWordOfTheQuery(t *testing.T) {
	r := newRig(t, nil)
	r.side.pages["https://search.example/"] = page{title: "Phones", text: "iPhone 14 case\niPhone 15 case"}
	r.chat.turns = []fakeTurn{calls(call(t, "find", map[string]any{"query": "iPhone 15"})), calls(doneWith(t, "x"))}

	_ = r.run(Task{})
	found := toolResults(r.chat.moveRequests()[1])[0]
	if i, j := strings.Index(found, "iPhone 15 case"), strings.Index(found, "iPhone 14 case"); i < 0 || j < 0 || i > j {
		t.Errorf("find result %q", found)
	}
	if h := r.side.hints[1]; strings.Join(h, " ") != "iphone" {
		t.Errorf("the sidecar was given %q, want its long words only", h)
	}
}

// TestARefFindDidNotListIsRefused: the find's read holds elements the model
// was never shown, the ones past the find's cap; a ref of one is not acted on.
func TestARefFindDidNotListIsRefused(t *testing.T) {
	r := newRig(t, nil)
	var cands []proto.Candidate
	for i := 1; i <= 25; i++ {
		cands = append(cands, candidate(fmt.Sprintf("r%d", i), "link", fmt.Sprintf("Link %d", i)))
	}
	for i := 1; i <= 20; i++ {
		cands = append(cands, candidate(fmt.Sprintf("c%d", i), "button", fmt.Sprintf("Coupon %d", i)))
	}
	r.side.pages["https://search.example/"] = page{title: "Shop", cands: cands}
	r.chat.turns = []fakeTurn{
		calls(call(t, "find", map[string]any{"query": "coupon"})),
		calls(clickOn(t, "c18")),
		calls(doneWith(t, "x")),
	}

	_ = r.run(Task{})
	results := toolResults(r.chat.moveRequests()[2])
	if strings.Contains(results[0], "c18:") {
		t.Fatalf("the find listed c18: the test proves nothing")
	}
	if !strings.HasPrefix(results[1], "failed: there is no element c18 on any page you were shown") || len(acted(r)) != 0 {
		t.Errorf("a ref the model was never shown: %q, actions %+v", results[1], acted(r))
	}
}

// TestAKeyAfterAFindNeedsTheFocusOnThePageShown: after a find, the latest read
// is ranked by its words. Enter with no ref, on a focused element that read
// holds but the page the model was shown does not, is not pressed.
func TestAKeyAfterAFindNeedsTheFocusOnThePageShown(t *testing.T) {
	r := newRig(t, nil)
	r.longList()
	p := r.side.pages["https://search.example/"]
	p.cands[len(p.cands)-1].Focused = true
	r.chat.turns = []fakeTurn{
		calls(call(t, "find", map[string]any{"query": "coupon"})),
		calls(call(t, "key", map[string]any{"key": "Enter"})),
		calls(doneWith(t, "x")),
	}

	_ = r.run(Task{})
	if acts := r.side.actions(); len(acts) != 0 {
		t.Fatalf("the key was pressed: %+v", acts)
	}
	if got := toolResults(r.chat.moveRequests()[2])[1]; !strings.HasPrefix(got, "key Enter: not carried out") {
		t.Errorf("the result: %q", got)
	}
}

// TestFindShowsALongLineAroundItsMatch: a line longer than find shows is cut
// around the first of the query's words in it, not at its start, and the
// place it gives is where the excerpt starts.
func TestFindShowsALongLineAroundItsMatch(t *testing.T) {
	r := newRig(t, nil)
	r.searchSite()
	doc := "<p>" + strings.Repeat("filler ", 60) + "Returns within 30 days of delivery. " + strings.Repeat("more ", 60) + "</p>"
	r.side.html = map[string]string{"https://search.example/": doc}
	md, err := markdown.FromHTML(doc, nil)
	match := strings.Index(md, "Returns within")
	if err != nil || strings.Contains(md, "\n") || match < findLineBytes {
		t.Fatalf("the page should be one line with the match past the cut: %q (%v)", md, err)
	}
	// The window starts findLead before the match, on the word it falls in
	// or the next one.
	from := match - findLead
	for md[from] == ' ' {
		from++
	}
	r.chat.turns = []fakeTurn{
		calls(call(t, "find", map[string]any{"query": "returns"})),
		calls(call(t, "read", map[string]any{"from": from})),
		calls(doneWith(t, "30 days")),
	}

	if res := r.run(Task{}); res.Outcome != OutcomeDone {
		t.Fatalf("outcome %q / %q", res.Outcome, res.Notes)
	}
	results := toolResults(r.chat.moveRequests()[2])
	want := fmt.Sprintf("[position %d] …%s", from, md[from:match])
	if !strings.Contains(results[0], want) || !strings.Contains(results[0], "Returns within 30 days of delivery.") {
		t.Errorf("find result %q, want the excerpt %q… around the match", results[0], want)
	}
	if _, body, _ := strings.Cut(results[1], ":\n"); !strings.HasPrefix(body, pageOpen+"\n"+md[from:match]+"Returns") {
		t.Errorf("read from the excerpt's place: %q", firstLine(body))
	}
}

// TestATypeAfterAFindIsComparedWithThePageShown: a find's read, ranked by its
// words, leaves out options the page had all along. A type into a box with a
// popup that opens nothing is not taken for a list of suggestions to pick
// from, as it would be if those options counted as new.
func TestATypeAfterAFindIsComparedWithThePageShown(t *testing.T) {
	r := newRig(t, nil)
	box := candidate("r1", "combobox", "City")
	box.HasPopup = "listbox"
	cands := []proto.Candidate{box}
	for i := 1; i <= 20; i++ {
		cands = append(cands, candidate(fmt.Sprintf("r%d", i+1), "link", fmt.Sprintf("Link %d", i)))
	}
	for i, name := range []string{"Help", "Shop", "Blog"} {
		cands = append(cands, candidate(fmt.Sprintf("o%d", i+1), "menuitem", name))
	}
	for i := 1; i <= 5; i++ {
		cands = append(cands, candidate(fmt.Sprintf("c%d", i), "button", fmt.Sprintf("Coupon %d", i)))
	}
	r.side.pages["https://search.example/"] = page{title: "Shop", cands: cands}
	r.chat.turns = []fakeTurn{
		calls(call(t, "find", map[string]any{"query": "coupon"})),
		calls(typeIn(t, "r1", "Madrid", false)),
		calls(doneWith(t, "x")),
	}

	if res := r.run(Task{}); res.Outcome != OutcomeDone {
		t.Fatalf("outcome %q / %q", res.Outcome, res.Notes)
	}
	if found := toolResults(r.chat.moveRequests()[1])[0]; !strings.HasPrefix(found, "found 5 element(s)") {
		t.Fatalf("the find did not rank the coupons first: the test proves nothing: %q", found)
	}
	typed := toolResults(r.chat.moveRequests()[2])[1]
	if strings.Contains(typed, "suggestions") || len(r.dec.decided()) != 0 {
		t.Errorf("the menu the page had all along was taken for suggestions: %q, questions %q", typed, r.dec.decided())
	}
	if acts := acted(r); len(acts) != 1 {
		t.Errorf("actions %+v: want the type only", acts)
	}
}

// TestAFindDoesNotTakeThePagesRefs: a find lists other elements of the page,
// and a ref the model was shown before it still means its element, one of
// several of the same name included.
func TestAFindDoesNotTakeThePagesRefs(t *testing.T) {
	r := newRig(t, nil)
	cands := []proto.Candidate{candidate("t1", "button", "Thumbnail"), candidate("t2", "button", "Thumbnail")}
	for i := 1; i <= 30; i++ {
		cands = append(cands, candidate(fmt.Sprintf("c%d", i), "button", fmt.Sprintf("Coupon %d", i)))
	}
	r.side.pages["https://search.example/"] = page{title: "Shop", cands: cands}
	r.chat.turns = []fakeTurn{
		calls(call(t, "find", map[string]any{"query": "coupon"})),
		calls(clickOn(t, "t2")),
		calls(doneWith(t, "x")),
	}

	_ = r.run(Task{})
	var clicked []string
	for _, a := range r.side.actions() {
		if a.Kind == proto.ActClick {
			clicked = append(clicked, a.Ref)
		}
	}
	if len(clicked) != 1 || clicked[0] != "t2" {
		t.Errorf("clicked %q, want t2: %q", clicked, lastResult(r.chat.moveRequests()[2]))
	}
}

// TestARefIsNotTakenForAnotherOfItsName: an element the latest read left out is
// looked for on the page before another one of the same name is clicked for it,
// and that one is clicked only when the first is gone.
func TestARefIsNotTakenForAnotherOfItsName(t *testing.T) {
	for _, tc := range []struct {
		name string
		last []proto.Candidate // what the page lists past the cut
		want string
	}{
		{"still on the page", []proto.Candidate{candidate("r1", "button", "Remove")}, "r1"},
		{"gone", nil, "p1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newRig(t, nil)
			r.side.pages["https://search.example/"] = page{title: "Cart", cands: []proto.Candidate{
				candidate("r1", "button", "Remove"), candidate("r2", "button", "Show coupons"),
			}}
			// The panel's own button goes first, and the rest fills the list.
			panel := []proto.Candidate{candidate("p1", "button", "Remove")}
			for i := 1; i <= proto.MaxCandidates; i++ {
				panel = append(panel, candidate(fmt.Sprintf("c%d", i), "button", fmt.Sprintf("Coupon %d", i)))
			}
			r.side.reshuffle["r2"] = append(panel, tc.last...)
			r.chat.turns = []fakeTurn{
				calls(clickOn(t, "r2")),
				calls(clickOn(t, "r1")),
				calls(doneWith(t, "x")),
			}

			_ = r.run(Task{})
			var clicked []string
			for _, a := range r.side.actions() {
				if a.Kind == proto.ActClick {
					clicked = append(clicked, a.Ref)
				}
			}
			if len(clicked) < 2 || clicked[1] != tc.want {
				t.Errorf("clicked %q, want r2 and then %s", clicked, tc.want)
			}
		})
	}
}
