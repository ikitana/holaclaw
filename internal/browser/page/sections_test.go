package page

import (
	"strconv"
	"strings"
	"testing"

	"holaclaw/internal/browser/proto"
)

// words adds an element with text in it.
func (b *domBuilder) words(parent int, tag, text string, attrs ...string) int {
	i := b.el(parent, tag, attrs...)
	b.text(i, text)
	return i
}

func bodyOf(b *domBuilder) int { return b.el(b.el(-1, "html"), "body") }

// A shop's cards: the same button in each, and beside it the product, which
// is an element of its own. The section says which card a button is in, the
// rest of the card comes with it, and an element whose name is its own is
// left as it is.
func TestARepeatedNameGetsItsSection(t *testing.T) {
	b := newDOM()
	body := bodyOf(b)
	b.words(body, "button", "Menu")
	list := b.el(body, "div")
	for _, p := range []string{"Yakitori skewers", "Chicken wings"} {
		card := b.el(list, "div")
		b.words(card, "style", ".x{}")
		hidden := b.words(card, "p", "Out of stock")
		b.unbox(hidden)
		b.words(card, "button", p+" 3 EUR")
		b.words(b.el(card, "div"), "button", "Add")
	}
	snap, _ := b.build()
	var got []string
	for _, c := range observeOf(t, nil, snap, proto.ObserveRequest{}).Candidates {
		got = append(got, c.Name+"|"+c.Section)
	}
	want := "Menu|, Yakitori skewers 3 EUR|Yakitori skewers 3 EUR Add, Add|Yakitori skewers 3 EUR Add, " +
		"Chicken wings 3 EUR|Chicken wings 3 EUR Add, Add|Chicken wings 3 EUR Add"
	if s := strings.Join(got, ", "); s != want {
		t.Errorf("got  %s\nwant %s", s, want)
	}
}

// Offers drawn as one link with a button inside. Buttons go before links, so
// a full list held the buttons alone: each one brings its link now.
func TestAButtonBringsTheLinkItIsIn(t *testing.T) {
	b := newDOM()
	body := bodyOf(b)
	for i := range 40 {
		a := b.el(b.el(body, "li"), "a", "href", "/"+strconv.Itoa(i))
		b.words(a, "p", "Offer "+strconv.Itoa(i))
		b.words(a, "button", "See offers")
	}
	snap, _ := b.build()
	obs := observeOf(t, nil, snap, proto.ObserveRequest{MaxCandidates: 10})
	if len(obs.Candidates) != 10 {
		t.Fatalf("%d candidates, want 10", len(obs.Candidates))
	}
	for i := 0; i < 10; i += 2 {
		link, button := obs.Candidates[i], obs.Candidates[i+1]
		if link.Role != "link" || button.Role != "button" || button.In != link.Ref || button.Section != link.Name {
			t.Errorf("link %+v\nbutton %+v", link, button)
		}
	}
}

// A carousel: offers that are links, arrows beside it and an unnamed button
// inside. The section is called what the page's own heading says and never
// what its first card does, and the arrows and the offers share it. The title
// of another carousel is not taken: with none, the section has no title. One
// offer is in both.
func TestAListOfCardsTakesTheTitleOfThePage(t *testing.T) {
	carousel := func(b *domBuilder, body int, offers []string, title func(outer int)) {
		outer := b.el(body, "div")
		title(outer)
		b.words(outer, "button", "Previous")
		b.words(outer, "button", "Next")
		inner := b.el(outer, "div")
		for _, offer := range offers {
			a := b.el(b.el(inner, "div"), "a", "href", "/"+offer)
			b.words(a, "h3", offer)
			b.words(a, "button", "See offers")
		}
		b.el(inner, "button")
	}
	for name, tc := range map[string]struct {
		title func(b *domBuilder, outer int)
		want  string
	}{
		"heading": {func(b *domBuilder, o int) { b.words(o, "h2", "Best offers") }, "Best offers"},
		"role":    {func(b *domBuilder, o int) { b.words(o, "div", "Best offers", "role", "heading") }, "Best offers"},
		"aria-label": {func(b *domBuilder, o int) {
			b.doc.Nodes.Attributes[o] = append(b.doc.Nodes.Attributes[o], b.str("aria-label"), b.str("Best offers"))
		}, "Best offers"},
		"plain text": {func(b *domBuilder, o int) { b.words(o, "div", "Best offers") }, ""},
		"hidden":     {func(b *domBuilder, o int) { b.unbox(b.words(o, "h2", "Best offers")) }, ""},
		"no title":   {func(*domBuilder, int) {}, ""},
	} {
		t.Run(name, func(t *testing.T) {
			b := newDOM()
			body := bodyOf(b)
			carousel(b, body, []string{"Rings", "Books", "Games"}, func(o int) { b.words(o, "h2", "News") })
			carousel(b, body, []string{"Rings", "Coats", "Shoes"}, func(o int) { tc.title(b, o) })
			snap, _ := b.build()
			got := map[string]string{} // section id → its elements
			title := map[string]string{}
			for _, c := range observeOf(t, nil, snap, proto.ObserveRequest{MaxCandidates: 64}).Candidates {
				if c.In == "" {
					got[c.SectionID] += c.Role + " " + c.Name + "|"
					title[c.SectionID] = c.Section
				}
			}
			if len(got) != 2 {
				t.Fatalf("sections = %q called %q, want the two carousels", got, title)
			}
			found := map[string]bool{}
			for id, els := range got {
				found[title[id]] = true
				for _, el := range []string{"button Previous|", "button Next|", "button |", "link Rings See offers|"} {
					if !strings.Contains(els, el) {
						t.Errorf("section %q lacks %q: %s", title[id], el, els)
					}
				}
			}
			if !found["News"] || !found[tc.want] {
				t.Errorf("titles = %v, want News and %q", title, tc.want)
			}
		})
	}
}

// A card that links to its product twice, by picture and by title, is still
// one card: its Add button is not in a list.
func TestTheTwoLinksOfACardMakeNoList(t *testing.T) {
	b := newDOM()
	body := bodyOf(b)
	for _, p := range []string{"Tea", "Milk"} {
		card := b.el(body, "div")
		b.el(b.el(card, "div"), "a", "href", "/"+p, "aria-label", p)
		b.words(b.el(card, "h3"), "a", p, "href", "/"+p)
		b.words(card, "span", "3 EUR")
		b.words(card, "button", "Add")
	}
	snap, _ := b.build()
	ids := map[string]int{}
	for _, c := range observeOf(t, nil, snap, proto.ObserveRequest{}).Candidates {
		if c.Name == "Add" && c.Section != "Tea 3 EUR Add" && c.Section != "Milk 3 EUR Add" {
			t.Errorf("Add is in %q", c.Section)
		}
		ids[c.SectionID]++
	}
	if len(ids) != 2 {
		t.Errorf("elements by section = %v, want two cards", ids)
	}
}

// What gets no section: an element whose surroundings say nothing but its own
// name, and one of a part of the page too large to be a section. Text a
// section repeats is cut, and an unnamed element takes the nearest there is.
func TestSectionLimits(t *testing.T) {
	b := newDOM()
	body := bodyOf(b)
	bare := b.el(body, "div")
	b.words(b.el(bare, "div"), "button", "Next")
	b.words(b.el(bare, "div"), "button", "Next")
	big := b.el(body, "div")
	b.words(big, "h2", "Everything")
	for i := range maxSectionElements {
		b.words(big, "button", "Item "+strconv.Itoa(i))
	}
	b.words(big, "button", "Send")
	b.words(body, "button", "Send")
	near := b.el(b.el(body, "div"), "div")
	b.words(near, "p", "Cart "+strings.Repeat("ñ", 100))
	b.el(near, "button")
	snap, _ := b.build()
	for _, c := range observeOf(t, nil, snap, proto.ObserveRequest{MaxCandidates: 64}).Candidates {
		if c.Name == "" {
			if !strings.HasPrefix(c.Section, "Cart ñ") || !strings.HasSuffix(c.Section, "ñ…") || len(c.Section) > proto.MaxSectionBytes+len("…") {
				t.Errorf("the unnamed button is in %q", c.Section)
			}
		} else if c.Section != "" {
			t.Errorf("%q is in %q, want no section", c.Name, c.Section)
		}
	}
}

// A member of a section nothing on the list needs is shown without it, and a
// section does not reach past the dialog the element is in.
func TestSectionsStayWhereTheyAreNeeded(t *testing.T) {
	b := newDOM()
	body := bodyOf(b)
	for _, p := range []string{"Tea", "Milk"} {
		card := b.el(body, "div")
		b.el(card, "input", "type", "text", "aria-label", p+" amount")
		b.words(card, "button", "Add")
	}
	out := b.el(body, "div")
	b.words(out, "p", "The page behind")
	dialog := b.el(out, "div", "role", "dialog", "aria-label", "Cookies")
	b.words(dialog, "button", "Close")
	b.words(body, "button", "Close")
	snap, _ := b.build()
	for _, c := range observeOf(t, nil, snap, proto.ObserveRequest{}).Candidates {
		if c.Name == "Close" && c.Section != "" {
			t.Errorf("a Close button is in %q", c.Section)
		}
	}
	list := []candidate{
		{c: proto.Candidate{Section: "Tea", SectionID: "s1"}, member: true},
		{c: proto.Candidate{Section: "Milk", SectionID: "s2"}, member: true}, {c: proto.Candidate{Section: "Milk", SectionID: "s2"}},
	}
	dropLoneSections(list)
	if list[0].c.Section != "" || list[1].c.Section != "Milk" || list[2].c.Section != "Milk" {
		t.Errorf("sections = %+v", list)
	}
}

// cardsHTML is offers drawn as links with a button inside, and products with
// a button of their own beside them.
const cardsHTML = `<!doctype html><html><head><title>cards</title></head><body><ul>
<h2>Best offers</h2><button>Next</button>
<li><a href="/other"><p>Up to 40% off</p><h3>Coats</h3><button>See offers</button></a></li>
<li><a href="/other"><p>Up to 30% off</p><h3>Shoes</h3><button>See offers</button></a></li></ul>
<div><h2>Food</h2><button>Next</button><div><h3>Chicken skewers</h3><p style="display:none">Sold out</p><span>3,40 €</span><button>Add</button></div>
<div><h3>Chicken wings</h3><span>3,30 €</span><button>Add</button></div></div></body></html>`

// Chromium's own tree and snapshot give the same sections.
func TestIntegrationSections(t *testing.T) {
	e := open(t, "alpha")
	goTo(t, e, "alpha", "/cards")
	links, buttons := map[string]string{}, []string{}
	obs := observe(t, e, "alpha", proto.ObserveRequest{})
	for _, c := range obs.Candidates {
		if c.Role == "link" {
			links[c.Ref] = c.Name
		}
	}
	for _, c := range obs.Candidates {
		if c.Role == "button" {
			if c.Name == "See offers" && links[c.In] != c.Section {
				t.Errorf("%+v is not in the link its section names", c)
			}
			buttons = append(buttons, c.Section)
		}
	}
	want := "Best offers|Up to 40% off Coats See offers|Up to 30% off Shoes See offers|Food|Chicken skewers 3,40 € Add|Chicken wings 3,30 € Add"
	if got := strings.Join(buttons, "|"); got != want {
		t.Errorf("sections:\n%s\nwant:\n%s", got, want)
	}
}
