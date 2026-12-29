package browser

import (
	"context"
	"errors"
	"fmt"
	"hash/fnv"
	"io"
	"sort"
	"strings"
	"time"

	"holaclaw/internal/browser/proto"
	"holaclaw/internal/event"
)

// One step: an action carried out on the page and what it did to it, as facts
// read off the pages either side of it — what changed, a dialog or a panel it
// opened, a box that answered with a list of its own suggestions. The loop
// (loop.go) turns those facts into the tool result the model reads.
//
// Nothing a page says reaches a log line, and nothing but the element the
// action named and the final title and URL reaches a trace event. A typed
// value reaches neither.

// stepAttrs is the browser.step event: one action carried out, as numbers and
// closed-set words. Ref is the sidecar's opaque handle and Role is checked
// against the set below, so no page text rides along.
type stepAttrs struct {
	N      int        `json:"n"`
	Action MoveAction `json:"action"`
	Ref    string     `json:"ref,omitempty"`
	Role   string     `json:"role,omitempty"`
	Risk   RiskKind   `json:"risk,omitempty"`
	Rung   int        `json:"rung"`
	// Target is the element the action named: the ref and the element's own
	// accessible name. A ref alone says nothing to a person reading a trace;
	// the name is page-derived on purpose — the trace has to say what the
	// browser clicked.
	Target string `json:"target,omitempty"`
	// Picked says the box this action typed into answered with a list of its
	// own suggestions and the executor picked one; PickRef is the option it
	// clicked and PickTarget names it the way Target does.
	Picked     bool   `json:"picked,omitempty"`
	PickRef    string `json:"pick_ref,omitempty"`
	PickTarget string `json:"pick_target,omitempty"`
	// Opened says the action was carried out as a click because the element
	// it named takes no characters: a box that only opens a list.
	Opened bool `json:"opened,omitempty"`
	// Panel says the action left controls on the screen the page had not
	// shown before and called nothing at all — a calendar of day cells, a
	// filter drawer.
	Panel bool `json:"panel,omitempty"`
	// URL is the page's own address, carried only when it changed since the
	// previous browser.step event: repeating it on every step of one page would
	// say nothing new.
	URL    string `json:"url,omitempty"`
	TookMS int64  `json:"took_ms"`
}

// waitAttrs is the browser.step event of a wait the executor made for a page
// that said it was still loading. It carries no target, and says instead what
// was waited for and whether the page got there before the bound. It is the
// same event type as an action: what a person reading a trace wants is one
// timeline of what the browser did, and a wait that took four seconds is the
// most interesting line on it.
type waitAttrs struct {
	N      int    `json:"n"`
	Action string `json:"action"`
	Until  string `json:"until"`
	Quiet  bool   `json:"quiet"`
	TookMS int64  `json:"took_ms"`
}

// fingerprint is the page as the loop sees it: where the browser is, what the
// page calls itself, and a hash of the shortlist's role, name and value tuples
// — a ref lasts only as long as its document, and a page loaded again is the
// same page. Everything in it is page-derived, so it is compared and never
// rendered or emitted.
type fingerprint struct {
	url, title string
	cands      uint64
}

func fingerprintOf(o proto.Observation) fingerprint {
	h := fnv.New64a()
	for _, c := range o.Candidates {
		// Write never fails on a hash.
		_, _ = io.WriteString(h, candidateMark(c))
	}
	// What the page is saying is part of what the page is: a submit the site
	// rejected changes no address, no title and no control, and an error
	// message beside the field is the whole of what it did produce.
	for _, a := range o.Alerts {
		_, _ = io.WriteString(h, "alert\x00"+a+"\n")
	}
	// A dialog is a page of its own laid over this one: a click that opened a
	// calendar changed no address, no title and often no control on the
	// shortlist, and the dialog is the whole of what it did.
	for _, d := range o.Dialogs {
		_, _ = io.WriteString(h, "dialog\x00"+d+"\n")
	}
	return fingerprint{url: o.URL, title: o.Title, cands: h.Sum64()}
}

// candidateMark is one element as the fingerprint has it: its role, name,
// value and states.
func candidateMark(c proto.Candidate) string {
	return c.Role + "\x00" + c.Name + "\x00" + c.Value + "\x00" + invalidMark(c) + "\x00" + toggleMark(c) + "\n"
}

func invalidMark(c proto.Candidate) string {
	if c.Invalid {
		return "invalid"
	}
	return ""
}

// toggleMark is the element's toggle states as the shortlist words them:
// ticking a box changes no name and no value, and the state is all it did.
func toggleMark(c proto.Candidate) string {
	return strings.Join(toggleFlags(c), ", ")
}

// maxDiffItems caps each list of a diff. What an action did shows in the
// first few changes; a page that replaced two hundred rows has said "it
// changed" after ten of them.
const maxDiffItems = 10

// diff is what changed between the page an action was taken on and the page
// after it.
type diff struct {
	URLFrom, URLTo     string
	TitleFrom, TitleTo string
	Added, Removed     []string
	Changed            []string
	// Said and Unsaid are what the page started and stopped telling the user,
	// and Invalidated and Accepted the fields whose own verdict on what they
	// hold changed. A form the site rejected changes nothing else.
	Said, Unsaid          []string
	Invalidated, Accepted []string
	// Toggled are the toggle states that changed, each as the line that says
	// what the element is now: `checkbox "Terms" is now checked`.
	Toggled []string
	// Opened and Closed are the dialogs the page put over itself and took away
	// again, by name.
	Opened, Closed []string
	// New is how many controls the page put on the screen with this action,
	// as the sidecar marks them. The names are in Added already.
	New int
	// Pictures are the elements in view that show another picture now, each
	// as the model names it. They are not in Nothing: a carousel changes its
	// own, whatever the action did.
	Pictures []string
	// Text says the page's text is not what it was: a counter a stepper shows
	// as plain text, a message that only appears as text.
	Text bool
	// Nothing is true when url, title, shortlist and text are all identical:
	// the page did not move, whatever the action's own result said.
	Nothing bool
}

// diffOf compares two observations by role, name and value: a ref lasts only
// as long as the document, and a move may lead to another.
func diffOf(before, after proto.Observation) diff {
	d := diff{Pictures: otherPictures(before.Candidates, after.Candidates)}
	before.Candidates, after.Candidates = stillListed(before, after), arrivedOn(before, after)
	if before.URL != after.URL {
		d.URLFrom, d.URLTo = before.URL, after.URL
	}
	if before.Title != after.Title {
		d.TitleFrom, d.TitleTo = before.Title, after.Title
	}
	d.Said, d.Unsaid = newIn(after.Alerts, before.Alerts), newIn(before.Alerts, after.Alerts)
	d.Opened, d.Closed = newIn(after.Dialogs, before.Dialogs), newIn(before.Dialogs, after.Dialogs)
	wasBad, nowBad := invalidByName(before.Candidates), invalidByName(after.Candidates)
	for _, k := range sortedNames(nowBad) {
		switch {
		case nowBad[k] == "invalid" && wasBad[k] != "invalid":
			d.Invalidated = append(d.Invalidated, k)
		case nowBad[k] != "invalid" && wasBad[k] == "invalid":
			d.Accepted = append(d.Accepted, k)
		}
	}
	// Elements that share a role and a name are compared in page order, so a
	// tick on one row's box out of several still shows. When their number
	// changed there is no telling which is which, and nothing is said.
	wasOn, nowOn := toggleByName(before.Candidates), toggleByName(after.Candidates)
	for _, k := range sortedNames(nowOn) {
		old := wasOn[k]
		if len(old) != len(nowOn[k]) {
			continue
		}
		for i, c := range nowOn[k] {
			for _, s := range toggled(old[i], c) {
				d.Toggled = append(d.Toggled, k+" "+s)
			}
		}
	}
	was, now := byName(before.Candidates), byName(after.Candidates)
	for _, k := range sortedNames(now) {
		old, had := was[k]
		switch {
		case !had:
			d.Added = append(d.Added, k)
		case old != now[k]:
			d.Changed = append(d.Changed, k)
		}
	}
	for _, k := range sortedNames(was) {
		if _, still := now[k]; !still {
			d.Removed = append(d.Removed, k)
		}
	}
	d.New = countNew(after.Candidates)
	// The text counts only when both observations hold the whole of it: a
	// cut one is a window that moves with the element acted on, and two
	// windows of the same page differ though nothing changed.
	d.Text = !before.Truncated && !after.Truncated && before.Text != after.Text
	if backInPlace(before.Candidates, after.Candidates) {
		before.Candidates = after.Candidates
	}
	d.Nothing = fingerprintOf(before) == fingerprintOf(after) && !d.Text
	return d
}

// cut reports whether a page may have had more elements than its shortlist
// holds. A list shorter than the smallest cap left nothing out. Total counts the
// whole page, so a longer list of a modal counts as cut even when it is whole.
func cut(o proto.Observation) bool {
	return len(o.Candidates) >= proto.DefaultMaxCandidates && o.Total > len(o.Candidates)
}

// arrivedOn is after's shortlist without what cannot be told from an element
// that was on the page all along: when before's list was cut, one it does not
// have and the sidecar does not mark new was left out of it. One it has under
// the same ref was not: the page renamed it. On a new address nothing is
// marked, and all of the list counts.
func arrivedOn(before, after proto.Observation) []proto.Candidate {
	if before.URL != after.URL || !cut(before) {
		return after.Candidates
	}
	left := marksOf(before.Candidates)
	out := make([]proto.Candidate, 0, len(after.Candidates))
	for _, c := range after.Candidates {
		k := elementKey(c)
		if _, had := candidateByRef(before.Candidates, c.Ref); c.New || had || left[k] > 0 {
			out = append(out, c)
			left[k]--
		}
	}
	return out
}

// stillListed is before's shortlist without what after's left out: when that
// one is cut, an element it does not have did not have to go away. The page's
// own count tells whether any did. When one did there is no telling which, and
// only what is past the end of a shorter list is taken to be there still.
func stillListed(before, after proto.Observation) []proto.Candidate {
	if !cut(after) {
		return before.Candidates
	}
	n := len(after.Candidates)
	if before.URL == after.URL && after.Total >= before.Total+countNew(after.Candidates) {
		n = 0
	} else if len(before.Candidates) <= n {
		return before.Candidates
	}
	left := marksOf(after.Candidates)
	out := make([]proto.Candidate, 0, len(before.Candidates))
	for i, c := range before.Candidates {
		k := elementKey(c)
		// One that after has under the same ref was renamed, not left out.
		if _, has := candidateByRef(after.Candidates, c.Ref); i < n || has || left[k] > 0 {
			out = append(out, c)
			left[k]--
		}
	}
	return out
}

// marksOf counts the elements of a shortlist by role and name.
func marksOf(cands []proto.Candidate) map[string]int {
	out := make(map[string]int, len(cands))
	for _, c := range cands {
		out[elementKey(c)]++
	}
	return out
}

// backInPlace reports whether after is before with nothing changed but the place
// of its new elements: they are listed first on the read that finds them, and
// among the others on the next. The new ones and the rest each keep their own
// order, so a list the page sorted is not one.
func backInPlace(before, after []proto.Candidate) bool {
	if len(before) != len(after) {
		return false
	}
	var fresh, rest []string
	for _, c := range before {
		if c.New {
			fresh = append(fresh, candidateMark(c))
		} else {
			rest = append(rest, candidateMark(c))
		}
	}
	// fits[i] says the first i of fresh and the others of rest make up after as
	// far as it was read. Elements can look the same, so every split is kept.
	fits := make([]bool, len(fresh)+1)
	fits[0] = true
	for n, c := range after {
		mark := candidateMark(c)
		for i := len(fresh); i >= 0; i-- {
			j := n - i // how many of rest came before this one
			fits[i] = fits[i] && j >= 0 && j < len(rest) && rest[j] == mark ||
				i > 0 && fits[i-1] && fresh[i-1] == mark
		}
	}
	return fits[len(fresh)]
}

// otherPictures is the elements in view on both lists that show another
// picture on the second. An image that only now loaded is not another one.
func otherPictures(before, after []proto.Candidate) []string {
	var out []string
	for _, c := range after {
		was, ok := candidateByRef(before, c.Ref)
		if ok && !was.Offscreen && !c.Offscreen && was.Picture != "" && c.Picture != "" && was.Picture != c.Picture {
			out = append(out, c.Ref+" "+oneLine(c.Role, 40)+" "+quote(c.Name))
		}
	}
	return out
}

// countNew is how many of a shortlist the sidecar says were not on the
// previous observation of the same tab. It is a count and never a rendering:
// the names of those elements are page content and go through the diff.
func countNew(cands []proto.Candidate) int {
	n := 0
	for _, c := range cands {
		if c.New {
			n++
		}
	}
	return n
}

// byName keys the shortlist by role and name, with the value as the payload:
// what a diff is about is which controls came and went and what is in them.
func byName(cands []proto.Candidate) map[string]string {
	out := make(map[string]string, len(cands))
	for _, c := range cands {
		out[oneLine(c.Role, 40)+" "+quote(c.Name)] = c.Value
	}
	return out
}

// invalidByName keys the shortlist the way byName does, with the page's own
// verdict on each field as the payload.
func invalidByName(cands []proto.Candidate) map[string]string {
	out := make(map[string]string, len(cands))
	for _, c := range cands {
		out[oneLine(c.Role, 40)+" "+quote(c.Name)] = invalidMark(c)
	}
	return out
}

// toggleByName keys the shortlist the way byName does, with every element of
// that role and name as the payload, in page order: rows of boxes that are
// all called the same are common, and each has a state of its own.
func toggleByName(cands []proto.Candidate) map[string][]proto.Candidate {
	out := make(map[string][]proto.Candidate, len(cands))
	for _, c := range cands {
		k := oneLine(c.Role, 40) + " " + quote(c.Name)
		out[k] = append(out[k], c)
	}
	return out
}

// toggled is what changed in an element's toggle states, one phrase for each
// state that did: an element that stays checked and loses its selection has
// only lost its selection.
func toggled(old, now proto.Candidate) []string {
	var out []string
	if s := stateChange(old.Checked, now.Checked, "checked", "unchecked"); s != "" {
		out = append(out, s)
	}
	if s := stateChange(old.Pressed, now.Pressed, "pressed", "not pressed"); s != "" {
		out = append(out, s)
	}
	// "not selected" is no state the shortlist shows, so it is none here.
	was, is := old.Selected != nil && *old.Selected, now.Selected != nil && *now.Selected
	switch {
	case is && !was:
		out = append(out, "is now selected")
	case was && !is:
		out = append(out, "is no longer selected")
	}
	return out
}

// stateChange is how one toggle state changed, "" when it did not. A state
// that went away, a box that is now half ticked say, is neither on nor off.
func stateChange(old, now *bool, on, off string) string {
	switch {
	case old == nil && now == nil, old != nil && now != nil && *old == *now:
		return ""
	case now == nil:
		return "is now neither " + on + " nor " + off
	case *now:
		return "is now " + on
	}
	return "is now " + off
}

// newIn is the entries of a that are not in b, in order.
func newIn(a, b []string) []string {
	had := make(map[string]bool, len(b))
	for _, s := range b {
		had[s] = true
	}
	var out []string
	for _, s := range a {
		if !had[s] {
			out = append(out, s)
		}
	}
	return out
}

func sortedNames[V any](m map[string]V) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// render is the diff as the tool result shows it: page-derived throughout, so
// the caller fences it.
func (d diff) render() string {
	var b strings.Builder
	if d.URLTo != "" {
		fmt.Fprintf(&b, "  the address changed to %s\n", oneLine(d.URLTo, 300))
	}
	if d.TitleTo != "" {
		fmt.Fprintf(&b, "  the page is now called %s\n", quote(d.TitleTo))
	}
	for _, n := range capItems(d.Opened) {
		fmt.Fprintf(&b, "  a dialog opened: %s\n", quote(n))
	}
	for _, n := range capItems(d.Closed) {
		fmt.Fprintf(&b, "  a dialog closed: %s\n", quote(n))
	}
	for _, a := range capItems(d.Said) {
		fmt.Fprintf(&b, "  the page now says: %s\n", quote(a))
	}
	for _, a := range capItems(d.Unsaid) {
		fmt.Fprintf(&b, "  the page no longer says: %s\n", quote(a))
	}
	for _, k := range capItems(d.Invalidated) {
		fmt.Fprintf(&b, "  the field %s is marked invalid\n", k)
	}
	for _, k := range capItems(d.Accepted) {
		fmt.Fprintf(&b, "  the field %s is no longer marked invalid\n", k)
	}
	for _, t := range capItems(d.Toggled) {
		fmt.Fprintf(&b, "  %s\n", t)
	}
	if d.New > 0 {
		fmt.Fprintf(&b, "  %d new controls appeared\n", d.New)
	}
	writeList(&b, "appeared", d.Added)
	writeList(&b, "went away", d.Removed)
	writeList(&b, "hold something else now", d.Changed)
	for _, p := range capItems(d.Pictures) {
		fmt.Fprintf(&b, "  another picture is shown in %s\n", p)
	}
	if b.Len() == 0 && d.Text {
		b.WriteString("  only the page's text changed\n")
	}
	if b.Len() == 0 {
		return "  nothing: the address, the title and every element are as they were.\n"
	}
	return b.String()
}

// capItems is maxDiffItems of a list: a page that marked forty fields invalid
// has said what it has to say in the first few of them.
func capItems(items []string) []string {
	if len(items) > maxDiffItems {
		return items[:maxDiffItems]
	}
	return items
}

func writeList(b *strings.Builder, what string, items []string) {
	if len(items) == 0 {
		return
	}
	shown := capItems(items)
	fmt.Fprintf(b, "  %d elements %s: %s", len(items), what, strings.Join(shown, ", "))
	if len(items) > len(shown) {
		fmt.Fprintf(b, ", and %d more", len(items)-len(shown))
	}
	b.WriteString("\n")
}

// sameElement finds the one candidate of a fresh observation that is the
// element an older one named, by role and name. Exactly one: a page with two
// buttons of the same name is a page whose stale ref is not worth guessing at.
func sameElement(cands []proto.Candidate, want proto.Candidate) (proto.Candidate, bool) {
	var hit proto.Candidate
	n := 0
	for _, c := range cands {
		if strings.EqualFold(c.Role, want.Role) && c.Name == want.Name {
			hit, n = c, n+1
		}
	}
	return hit, n == 1
}

// listBox is the trigger of the type-and-pick step: the box a type just went
// into, as the page reports it afterwards, when the page is waiting for one of
// its own suggestions to be chosen. The page's own words are what decides —
// the box says it is expanded, or it says it opens a list and options have
// appeared under it. Nothing here guesses from the shape of the shortlist
// alone: a page that grew a list of its own accord is not a box that has to be
// picked from.
//
// A native <select> never reports itself expanded after being typed into, so
// the step does not trigger for one: typing already committed the option.
func listBox(m Move, ref string, before, after proto.Observation) (proto.Candidate, bool) {
	if ref == "" || m.Action != MoveType {
		return proto.Candidate{}, false
	}
	was, ok := candidateByRef(before.Candidates, ref)
	if !ok {
		return proto.Candidate{}, false
	}
	box, ok := sameElement(after.Candidates, was)
	if !ok {
		return proto.Candidate{}, false
	}
	if box.Expanded != nil && *box.Expanded {
		return box, true
	}
	// Options that say themselves which box they came out of: the page has
	// named the list, so nothing has to be inferred from what grew.
	if len(optionsIn(after.Candidates, box.Ref)) > len(optionsIn(before.Candidates, ref)) {
		return box, true
	}
	// Counted rather than compared by name: the names in such a list are the
	// page's own words about what was typed and change with every character.
	if box.HasPopup != "" && len(optionsOf(after.Candidates)) > len(optionsOf(before.Candidates)) {
		return box, true
	}
	return proto.Candidate{}, false
}

// opensRatherThanTakes reports whether a type named a box that takes no
// characters at all: the page says it is not editable, and that it opens
// something or is one of the roles a site builds out of a div and a list.
// Typing into one of those puts the characters nowhere and leaves the form
// empty; clicking it is what a person does, and the pick step finishes the
// job.
func opensRatherThanTakes(m Move, ref string, obs proto.Observation) bool {
	if ref == "" || m.Action != MoveType {
		return false
	}
	c, ok := candidateByRef(obs.Candidates, ref)
	if !ok || c.Editable {
		return false
	}
	if c.HasPopup != "" {
		return true
	}
	// The roles a site builds a value out of a div and a list with, and a
	// readonly input the accessibility tree still calls a textbox.
	// Characters go nowhere in any of them — which is exactly what the
	// rendering already tells the model as `click to open`.
	switch strings.ToLower(strings.TrimSpace(c.Role)) {
	case "combobox", "listbox", "textbox", "searchbox":
		return true
	}
	return false
}

// afterEffects is what a page did with an action beyond the action's own
// result: a dialog it named, a list it opened to be picked from, a panel of
// controls it put up without calling it anything.
type afterEffects struct {
	dialog bool
	panel  bool
	// box is the box a pick is due from, and picking says there is one.
	box     proto.Candidate
	picking bool
}

// busy reports whether the page put something in front of the action. Nothing
// else is worth trying until it has been dealt with.
func (fx afterEffects) busy() bool { return fx.dialog || fx.panel || fx.picking }

// effectsOf reads the three off the pages either side of an action. opened
// says the executor carried a type out as a click that opens — an
// open-and-pick, or a type the box took nothing of — which is what makes a
// panel behind it the action's own doing.
func effectsOf(m Move, ref string, before, after proto.Observation, opened bool) afterEffects {
	fx := afterEffects{dialog: len(newIn(after.Dialogs, before.Dialogs)) > 0}
	if box, ok := listBox(m, ref, before, after); ok && !fx.dialog {
		fx.box, fx.picking = box, true
	}
	fx.panel = openedAPanel(m, ref, before, after, opened, fx)
	return fx
}

// openedAPanel is the dialog guard for what a page opens without admitting to
// a dialog at all: a calendar that is a div of day cells with no role and no
// name. Nothing is announced, no list of options appears, the address does
// not change, and the whole of what happened is that controls the page did not
// have are on it now.
//
// It fires on an action that left the address alone and was aimed at
// something that opens rather than takes — an element the page says is not
// editable, one that admits to a popup, a click on a control, or a type the
// executor itself turned into a click — after which the page grew controls
// that are not a list to pick from and named no dialog.
func openedAPanel(m Move, ref string, before, after proto.Observation, opened bool, fx afterEffects) bool {
	if fx.dialog || fx.picking || ref == "" || before.URL != after.URL {
		return false
	}
	if countNew(after.Candidates) == 0 {
		return false
	}
	c, ok := candidateByRef(before.Candidates, ref)
	if !ok {
		return false
	}
	if opened || !c.Editable || c.HasPopup != "" {
		return true
	}
	// A box characters do go into, clicked rather than typed into: the click
	// is what opens the panel beside it.
	if m.Action != MoveClick {
		return false
	}
	switch strings.ToLower(strings.TrimSpace(c.Role)) {
	case "button", "textbox", "combobox":
		return true
	}
	return false
}

// wideAfter is the shortlist bound the observation right after an action asks
// for. An action on something that opens rather than takes — an element the
// page says is not editable, one that admits to a popup — is the one whose
// result is a screenful of controls that were not there before, and a month
// of day cells is forty of them: the default 25 would cut it in half.
// Everywhere else the default stands, because the model is billed for every
// candidate it is shown — a navigation included, where the page that arrives
// is all new and none of it was opened.
func wideAfter(ref string, before proto.Observation, res proto.ActResult) int {
	if ref == "" || res.Navigated {
		return 0
	}
	c, ok := candidateByRef(before.Candidates, ref)
	if !ok {
		return 0
	}
	if !c.Editable || c.HasPopup != "" {
		return proto.MaxCandidates
	}
	return 0
}

// retypeAsClick reports whether a type left the box exactly as it found it —
// the characters went nowhere — and names the box as the page holds it now, to
// be clicked instead. A readonly field Chromium still calls editable is the
// case it was written for: the value does not move, the form stays empty, and
// what a person does is click the field and use what it puts on the screen.
//
// A secret field is not one of these: its value is never populated, so
// "unchanged" says nothing about it. Nor is a type that navigated — the box is
// on another page now.
func retypeAsClick(m Move, ref string, before, after proto.Observation, res proto.ActResult) (proto.Candidate, bool) {
	if m.Action != MoveType || ref == "" || res.Navigated {
		return proto.Candidate{}, false
	}
	was, ok := candidateByRef(before.Candidates, ref)
	if !ok || was.Secret {
		return proto.Candidate{}, false
	}
	now, ok := sameElement(after.Candidates, was)
	if !ok || now.Value != was.Value {
		return proto.Candidate{}, false
	}
	return now, true
}

// answersWithAList reports whether a type is aimed at a box the page says
// opens a list — the autocomplete whose value is one of its own suggestions
// and not the characters typed.
func answersWithAList(m Move, ref string, obs proto.Observation) bool {
	if ref == "" || m.Action != MoveType {
		return false
	}
	c, ok := candidateByRef(obs.Candidates, ref)
	if !ok {
		return false
	}
	return c.HasPopup != "" || (c.Expanded != nil && *c.Expanded)
}

// optionsIn is the options that belong to one box: those whose In chain leads
// to it, whether directly or through the listbox the box owns.
func optionsIn(cands []proto.Candidate, ref string) []proto.Candidate {
	if ref == "" {
		return nil
	}
	var out []proto.Candidate
	for _, c := range optionsOf(cands) {
		if belongsTo(cands, c, ref) {
			out = append(out, c)
		}
	}
	return out
}

// maxInDepth bounds the walk up an In chain: a page that made one a cycle, or
// nested its lists twenty deep, is not worth following.
const maxInDepth = 8

// belongsTo walks one candidate's In chain upwards and reports whether it
// reaches ref.
func belongsTo(cands []proto.Candidate, c proto.Candidate, ref string) bool {
	for i := 0; i < maxInDepth && c.In != ""; i++ {
		if c.In == ref {
			return true
		}
		next, ok := candidateByRef(cands, c.In)
		if !ok {
			return false
		}
		c = next
	}
	return false
}

// optionsOf is the candidates of a shortlist that are things to choose from.
func optionsOf(cands []proto.Candidate) []proto.Candidate {
	var out []proto.Candidate
	for _, c := range cands {
		switch strings.ToLower(strings.TrimSpace(c.Role)) {
		case "option", "menuitem", "treeitem":
			out = append(out, c)
		}
	}
	return out
}

// newOptions is the option-like candidates of after that before did not have,
// by role and name — the list a box just opened, as distinct from the menus
// the page always had.
func newOptions(before, after []proto.Candidate) []proto.Candidate {
	had := make(map[string]bool, len(before))
	for _, c := range optionsOf(before) {
		had[strings.ToLower(c.Role)+"\x00"+c.Name] = true
	}
	var out []proto.Candidate
	for _, c := range optionsOf(after) {
		if !had[strings.ToLower(c.Role)+"\x00"+c.Name] {
			out = append(out, c)
		}
	}
	return out
}

// pickResult is what the type-and-pick step came to.
type pickResult struct {
	// obs is the page to carry on from.
	obs proto.Observation
	// opts is the suggestions the box offered, for the model to choose from
	// when nothing was picked for it.
	opts []proto.Candidate
	// ref and target are the option clicked, for the trace; worked says the
	// box took its value.
	ref, target string
	worked      bool
	// end is set when the click ended the run: an address off the
	// allow-list, or the run out of time.
	end *Result
}

// pickFrom carries out the pick: let the list finish drawing itself, ask the
// decision model which of the page's own suggestions the request means, click
// it, and read the page again. Without a decision model nothing is picked: the
// suggestions go back to the move model, which clicks one itself.
//
// before is the page the box was typed into, obs the page as it stands with
// the list open, and box the box on it. Every observation it makes is read
// around the box, so what the site says about the field arrives next to the
// field.
func (e *Executor) pickFrom(ctx context.Context, r *run, box proto.Candidate, before, obs proto.Observation) (pickResult, error) {
	next, err := e.settle(ctx, r, obs, box.Ref)
	if err != nil {
		return pickResult{obs: obs}, err
	}
	if b, ok := sameElement(next.Candidates, box); ok {
		box = b
	}
	// What is offered is the list this box opened, not every menu item on the
	// page: a site's navigation is made of options too. Best of all is the
	// page saying which box each option came out of; failing that the
	// suggestions are the option-like elements that were not there before; a
	// page whose list was already drawn — empty, waiting — is offered them
	// all.
	opts := optionsIn(next.Candidates, box.Ref)
	if len(opts) == 0 {
		opts = newOptions(before.Candidates, next.Candidates)
	}
	if len(opts) == 0 {
		opts = optionsOf(next.Candidates)
	}
	out := pickResult{obs: next, opts: opts}
	if len(opts) == 0 || e.o.Decider == nil {
		// The list went away while it was being waited for, or there is no
		// decision model to choose: the model is told, and chooses itself.
		return out, nil
	}

	choice, err := e.pick(ctx, r, next, box, opts)
	if err != nil {
		return out, fmt.Errorf("browser: decide: %w", err)
	}
	opt, ok := candidateByRef(opts, choice)
	if !ok {
		return out, nil
	}
	res, end, err := e.send(ctx, r, proto.Action{Kind: proto.ActClick, Ref: opt.Ref})
	if err != nil {
		return out, err
	}
	if end != nil {
		out.end = end
		return out, nil
	}
	if !res.OK {
		return out, nil
	}
	after, err := e.reobserve(ctx, r, box.Ref, 0)
	if err != nil {
		return out, err
	}
	return pickResult{
		obs: after, ref: opt.Ref, target: moveTarget(Move{Action: MoveClick, Ref: opt.Ref}, next),
		worked: tookTheValue(box, next, after),
	}, nil
}

// tookTheValue reports whether the box ended up holding one of the page's own
// values. The box itself is the evidence when it can be found again: the list
// is closed and it holds something. A page that replaced the box outright — a
// chip, a tag, a row in place of the field — is read off the list instead: the
// suggestions are gone and the browser is still on the same page, which is
// what choosing one looks like from outside.
func tookTheValue(box proto.Candidate, before, after proto.Observation) bool {
	if b, ok := sameElement(after.Candidates, box); ok {
		return (b.Expanded == nil || !*b.Expanded) && b.Value != ""
	}
	return len(optionsOf(after.Candidates)) == 0 && after.URL == before.URL
}

// person is the takeover a blocked call asked for: a page that cannot be
// passed without somebody signing in, answering a captcha or reading a code.
// Detached runs fail fast: nobody watching, no waiting.
func (e *Executor) person(ctx context.Context, r *run, why Blocker, takeovers *int) (Result, bool) {
	e.emitBlocked(ctx, r, string(why))
	if r.task.Detached {
		return r.result(OutcomeBlocked, notesNeedsPerson(why, endDetached)), false
	}
	*takeovers++
	if *takeovers > maxTakeovers {
		return r.result(OutcomeBlocked, notesNeedsPerson(why, endNobody)), false
	}
	ok, err := e.o.Humans.Takeover(ctx, r.task, why)
	if errors.Is(err, ErrNoDriver) {
		return r.result(OutcomeBlocked, notesNeedsPerson(why, endNoDriver)), false
	}
	if err != nil || !ok {
		return r.result(OutcomeBlocked, notesNeedsPerson(why, endNobody)), false
	}
	r.stats.Rungs[rungPerson]++
	return Result{}, true
}

// offerStuck is what a stuck finish does before the run ends: a run that
// somebody is watching offers them the keyboard, once a takeover is left.
// The daemon asks only while somebody watches the live view. A detached run
// has nobody to offer it to.
func (e *Executor) offerStuck(ctx context.Context, r *run, takeovers *int) bool {
	if r.task.Detached || *takeovers >= maxTakeovers {
		return false
	}
	*takeovers++
	e.emitBlocked(ctx, r, string(BlockError))
	if ok, err := e.o.Humans.Takeover(ctx, r.task, BlockError); err != nil || !ok {
		return false
	}
	r.stats.Rungs[rungPerson]++
	return true
}

// waitReleased suspends the run while a person holds the agent's takeover lock
// (docs/browser.md: the executor makes no observation while a person is driving). It guards
// every observation and every action, so neither the page a person navigated to
// nor an action of ours can cross a takeover. An error only ever means the run
// is over, which is a Result, not a Go error.
func (e *Executor) waitReleased(ctx context.Context, r *run) error {
	if err := e.o.Humans.WaitReleased(ctx, r.task); err != nil {
		return fmt.Errorf("%w: %w", errRunEnded, err)
	}
	return nil
}

// reobserve is the observation after an action. around is the ref of the
// element the action was done to, so a page too long to read whole is read
// where the action happened rather than from the top; "" when there was no
// element. max is the shortlist bound, 0 for the default: the one observation
// that asks for more is the one right after an action that opened something.
func (e *Executor) reobserve(ctx context.Context, r *run, around string, max int) (proto.Observation, error) {
	obs, err := e.observe(ctx, r, around, max)
	if err != nil && !ended(err) {
		return proto.Observation{}, fmt.Errorf("browser: observe: %w", err)
	}
	return obs, err
}

// settle lets a page that has arrived catch up with an action — a list still
// filling in — and reads it again. A page that never changes costs settleWait
// once and is then decided on as it stands.
func (e *Executor) settle(ctx context.Context, r *run, obs proto.Observation, around string) (proto.Observation, error) {
	if _, err := e.waitQuiet(ctx, r, proto.WaitChange, settleWait); err != nil {
		return obs, nil // the run is over; the caller's ctx check ends it
	}
	next, err := e.observeOnce(ctx, r, nil, around, 0)
	if ended(err) {
		return obs, nil
	}
	if err != nil {
		return proto.Observation{}, err
	}
	if next.URL == obs.URL {
		next = keepNew(obs, next)
	}
	return next, nil
}

// waitQuiet hands the waiting to the browser: one proto.ActWait, which returns
// when Chromium's lifecycle events and the document's own quiescence say the
// page has stopped, or when the bound has passed.
//
// It does not count against MaxSteps — nothing was done to the page — but it
// is on the timeline like any other step, because a wait is the thing a
// person reading a slow run most needs to see.
func (e *Executor) waitQuiet(ctx context.Context, r *run, until proto.WaitUntil, bound time.Duration) (bool, error) {
	if err := e.waitReleased(ctx, r); err != nil {
		return false, err
	}
	if until == "" {
		until = proto.WaitQuiet
	}
	start := e.now()
	r.stats.Waits++
	res, err := e.o.Sidecar.Act(ctx, r.task.Agent, proto.Action{
		Kind: proto.ActWait, Until: until, TimeoutMS: int(bound.Milliseconds()),
	})
	if err != nil {
		return false, err
	}
	if res.URL != "" {
		r.url = res.URL
	}
	e.emit(ctx, r, event.BrowserStep, waitAttrs{
		N: r.stats.Steps, Action: string(MoveWait), Until: string(until),
		Quiet: res.Quiet, TookMS: e.now().Sub(start).Milliseconds(),
	})
	return res.Quiet, nil
}

// observe asks the sidecar for the page: the shortlist (25 candidates, where
// recall stops improving — measured on real pages) and 4 KB of the text,
// because the model reads the page and not only its controls.
//
// A page that says it is still loading is given up to maxLoadWaits waits to
// finish before it is handed to the model: a half-rendered page is where a
// move is chosen from controls that are about to move.
func (e *Executor) observe(ctx context.Context, r *run, around string, max int) (proto.Observation, error) {
	var last proto.Observation
	for waits := 0; ; waits++ {
		obs, err := e.observeOnce(ctx, r, nil, around, max)
		if waits > 0 && last.URL == obs.URL {
			obs = keepNew(last, obs)
		}
		last = obs
		if err != nil || !obs.Loading || waits == maxLoadWaits {
			return obs, err
		}
		if waits == 0 {
			e.log(r).Info("browser: the page says it is still loading; waiting for it")
		}
		if _, err := e.waitQuiet(ctx, r, proto.WaitQuiet, loadWait); err != nil {
			// The run is over. The page as it stands is still a valid
			// observation; the caller's own ctx check ends the run.
			return obs, nil
		}
	}
}

// observeOnce is one read of the page, with no waiting of its own. hints rank
// this read only.
func (e *Executor) observeOnce(ctx context.Context, r *run, hints []string, around string, max int) (proto.Observation, error) {
	if err := e.waitReleased(ctx, r); err != nil {
		return proto.Observation{}, err
	}
	if max <= 0 {
		max = proto.DefaultMaxCandidates
	}
	obs, err := e.o.Sidecar.Observe(ctx, r.task.Agent, proto.ObserveRequest{
		Hints:         hints,
		MaxCandidates: max,
		TextBytes:     moveTextBytes,
		TextAround:    around,
	})
	if err != nil {
		return proto.Observation{}, err
	}
	if obs.URL != "" {
		r.url = obs.URL
	}
	if obs.Title != "" {
		r.title = obs.Title
	}
	if len(obs.Candidates) > proto.MaxCandidates {
		obs.Candidates = obs.Candidates[:proto.MaxCandidates]
	}
	r.ranked = len(hints) > 0
	if !r.ranked {
		r.plain, r.extra = obs, ""
		if around != "" && len(obs.Candidates) > max {
			// The sidecar kept the element acted on past the cap.
			r.extra = elementKey(obs.Candidates[len(obs.Candidates)-1])
		}
	}
	// Every read of the page goes through here, so this is where the run's own
	// trajectory is booked: a page it has never been at is progress, and the
	// fingerprints are what say it keeps coming back to the same one. A read
	// ranked by hints lists other elements of the same page, and is not booked.
	if !r.ranked && r.track.observed(obs, r.moveCalls) {
		r.progress()
	}
	return obs, nil
}

// act sends one action and books what it did: the step count, where the
// browser ended up, and any file it saved.
func (e *Executor) act(ctx context.Context, r *run, a proto.Action) (proto.ActResult, error) {
	if err := e.waitReleased(ctx, r); err != nil {
		return proto.ActResult{}, err
	}
	res, err := e.o.Sidecar.Act(ctx, r.task.Agent, a)
	r.stats.Steps++
	if err != nil {
		return proto.ActResult{}, err
	}
	if res.URL != "" {
		r.url = res.URL
	}
	if a.Kind != proto.ActWait {
		// The fingerprint does not see the picture: a click may redraw a
		// chart and leave everything else as it was. What was read off the
		// screen holds only until the next thing done to the page.
		r.screenedAt = fingerprint{}
	}
	r.downloads = append(r.downloads, res.Downloads...)
	return res, nil
}

// roles is the closed set a candidate's role is reported as in the trace.
// A role comes off the page like everything else, so anything outside the set
// is reported as "other" rather than passed through.
var roles = map[string]bool{
	"button": true, "link": true, "textbox": true, "searchbox": true, "combobox": true,
	"checkbox": true, "radio": true, "listbox": true, "option": true, "menuitem": true,
	"tab": true, "switch": true, "slider": true, "spinbutton": true, "textarea": true,
	"canvas": true, "image": true, "heading": true, "cell": true, "gridcell": true,
	"row": true, "dialog": true, "form": true, "generic": true,
}

func safeRole(role string) string {
	if role == "" {
		return ""
	}
	r := strings.ToLower(strings.TrimSpace(role))
	if roles[r] {
		return r
	}
	return "other"
}

// How a run that needed a person ended, for the notes.
const (
	endDetached = "this run has nobody watching"
	endNobody   = "nobody took over in time"
	endNoDriver = "it can't be done from this channel"
)

// notesNeedsPerson is the one line a blocked task reports. Fixed words only.
func notesNeedsPerson(b Blocker, end string) string {
	what := map[Blocker]string{
		BlockLogin:   "a sign-in",
		BlockCaptcha: "a captcha",
		Block2FA:     "a verification code",
	}[b]
	if what == "" {
		what = "a person"
	}
	return "the site asked for " + what + " and " + end
}
