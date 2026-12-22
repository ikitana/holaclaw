package page

import (
	"strconv"
	"testing"

	"holaclaw/internal/browser/proto"
)

func (b *domBuilder) inputChecked(i int) {
	b.doc.Nodes.InputChecked.Index = append(b.doc.Nodes.InputChecked.Index, i)
}

// tri renders a toggle state for a failure message.
func tri(p *bool) string {
	if p == nil {
		return "unset"
	}
	return strconv.FormatBool(*p)
}

// The toggle states an element publishes about itself: ARIA on a widget the
// page built, and the live state of a native box, which no attribute says.
func TestDOMToggleStates(t *testing.T) {
	b := newDOM()
	root := b.el(-1, "html")
	body := b.el(root, "body")

	ticked := b.el(body, "input", "type", "checkbox", "aria-label", "Terms")
	b.inputChecked(ticked)
	// The checked attribute is only how the page started the box: the user
	// has unticked it since.
	unticked := b.el(body, "input", "type", "checkbox", "aria-label", "Offers", "checked", "")
	radio := b.el(body, "input", "type", "radio", "aria-label", "Card")
	sw := b.el(body, "div", "role", "switch", "aria-label", "Dark mode", "aria-checked", "true", "tabindex", "0")
	mixed := b.el(body, "div", "role", "checkbox", "aria-label", "All", "aria-checked", "mixed", "tabindex", "0")
	bold := b.el(body, "button", "aria-pressed", "false")
	b.text(bold, "Bold")
	tab := b.el(body, "div", "role", "tab", "aria-label", "Prices", "aria-selected", "true")
	plain := b.el(body, "button")
	b.text(plain, "Go")

	snap, boxes := b.build()
	elems, _ := domInteractables(snap, boxes, pointerCursors(snap))
	got := found(elems)

	for _, tc := range []struct {
		node                       int
		checked, pressed, selected string
	}{
		{ticked, "true", "unset", "unset"},
		{unticked, "false", "unset", "unset"},
		{radio, "false", "unset", "unset"},
		{sw, "true", "unset", "unset"},
		{mixed, "unset", "unset", "unset"},
		{bold, "unset", "false", "unset"},
		{tab, "unset", "unset", "true"},
		{plain, "unset", "unset", "unset"},
	} {
		e, ok := got[backendOf(tc.node)]
		if !ok {
			t.Errorf("node %d is not a candidate", tc.node)
			continue
		}
		if tri(e.checked) != tc.checked || tri(e.pressed) != tc.pressed || tri(e.selected) != tc.selected {
			t.Errorf("%s %q: checked %s pressed %s selected %s, want %s %s %s", e.role, e.name,
				tri(e.checked), tri(e.pressed), tri(e.selected), tc.checked, tc.pressed, tc.selected)
		}
	}
}

// The toggle states the tree publishes, as a bool or as the token, and the
// DOM's word on a native box the tree said nothing about.
func TestCollectReadsToggleStates(t *testing.T) {
	b := newDOM()
	root := b.el(-1, "html")
	body := b.el(root, "body")
	terms := b.el(body, "div", "role", "checkbox", "aria-label", "Terms", "tabindex", "0")
	offers := b.el(body, "div", "role", "checkbox", "aria-label", "Offers", "tabindex", "0")
	all := b.el(body, "div", "role", "checkbox", "aria-label", "All", "tabindex", "0")
	bold := b.el(body, "button", "aria-label", "Bold")
	prices := b.el(body, "div", "role", "tab", "aria-label", "Prices", "tabindex", "0")
	news := b.el(body, "input", "type", "checkbox", "aria-label", "News")
	b.inputChecked(news)
	// A native box the page set half ticked: the tree says so, and the DOM's
	// yes or no on it is not the answer.
	some := b.el(body, "input", "type", "checkbox", "aria-label", "Some")
	b.inputChecked(some)
	snap, _ := b.build()

	nodes := []map[string]any{
		axProp(axNode("checkbox", "Terms", backendOf(terms), nil), "checked", "true"),
		axNode("checkbox", "Offers", backendOf(offers), map[string]bool{"checked": false}),
		axProp(axNode("checkbox", "All", backendOf(all), nil), "checked", "mixed"),
		axProp(axNode("button", "Bold", backendOf(bold), nil), "pressed", "true"),
		axNode("tab", "Prices", backendOf(prices), map[string]bool{"selected": true}),
		axNode("checkbox", "News", backendOf(news), nil),
		axProp(axNode("checkbox", "Some", backendOf(some), nil), "checked", "mixed"),
	}
	got, _, _ := collectOf(t, nodes, snap, 0, 0)
	byN := byName(got)

	for _, tc := range []struct {
		name, checked, pressed, selected string
	}{
		{"Terms", "true", "unset", "unset"},
		{"Offers", "false", "unset", "unset"},
		{"All", "unset", "unset", "unset"},
		{"Bold", "unset", "true", "unset"},
		{"Prices", "unset", "unset", "true"},
		{"News", "true", "unset", "unset"},
		{"Some", "unset", "unset", "unset"},
	} {
		c := byN[tc.name]
		if tri(c.Checked) != tc.checked || tri(c.Pressed) != tc.pressed || tri(c.Selected) != tc.selected {
			t.Errorf("%q: checked %s pressed %s selected %s, want %s %s %s", tc.name,
				tri(c.Checked), tri(c.Pressed), tri(c.Selected), tc.checked, tc.pressed, tc.selected)
		}
	}
}

// The toggle states of a running page: a native checkbox, whose state no
// attribute says, one ticked before anything was clicked, one the page set
// half ticked, an aria-checked checkbox and an aria-pressed button. A click
// flips each, and a second one flips it back.
func TestIntegrationObserveToggles(t *testing.T) {
	e := open(t, "alpha")
	goTo(t, e, "alpha", "/toggles")

	want := func(obs proto.Observation, role, name, field, state string) {
		t.Helper()
		c := candidateNamed(t, obs, role, name)
		got := map[string]*bool{"checked": c.Checked, "pressed": c.Pressed}[field]
		if tri(got) != state {
			t.Fatalf("%s %q: %s is %s, want %s (%+v)", role, name, field, tri(got), state, c)
		}
	}
	obs := observe(t, e, "alpha", proto.ObserveRequest{MaxCandidates: proto.MaxCandidates})
	want(obs, "checkbox", "Send me offers", "checked", "false")
	want(obs, "checkbox", "Accept the terms", "checked", "true")
	want(obs, "checkbox", "Select all", "checked", "unset")
	want(obs, "checkbox", "Newsletter", "checked", "false")
	want(obs, "button", "Bold", "pressed", "false")
	if c := candidateNamed(t, obs, "button", "Bold"); c.Checked != nil {
		t.Fatalf("a toggle button has a checked state: %+v", c)
	}

	for _, flip := range []string{"true", "false"} {
		for _, el := range []struct{ role, name, field string }{
			{"checkbox", "Send me offers", "checked"},
			{"checkbox", "Newsletter", "checked"},
			{"button", "Bold", "pressed"},
		} {
			res, err := e.Act(ctxT(t), "alpha", proto.Action{Kind: proto.ActClick, Ref: refOf(t, obs, el.role, el.name)})
			if err != nil || !res.OK {
				t.Fatalf("click %q: %+v %v", el.name, res, err)
			}
			obs = observe(t, e, "alpha", proto.ObserveRequest{MaxCandidates: proto.MaxCandidates})
			want(obs, el.role, el.name, el.field, flip)
		}
	}
}
