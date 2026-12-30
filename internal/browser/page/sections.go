package page

import (
	"cmp"
	"slices"
	"strconv"
	"strings"
	"unicode"

	"holaclaw/internal/browser/proto"
)

// maxSectionElements is how many elements a section may hold: past it what
// surrounds an element is the page and not a part of it that says what the
// element is for. A month of a calendar still fits.
const maxSectionElements = 40

// maxSectionNodes bounds the walk that reads a section's text.
const maxSectionNodes = 400

// nameKey is what a reader tells elements apart by, in one frame.
type nameKey struct{ session, role, name string }

// nameAt is how a name is counted inside one node of its frame.
type nameAt struct {
	nameKey
	node int64
}

// sectioner decides which part of the page explains an element whose name
// does not. A card is a part of the page with one of each such name in it,
// and its first words say what it is. A list of cards is not told by its first
// words, which are the first card's: it takes the title the page marks as one.
type sectioner struct {
	all     []candidate
	structs map[string]*pageStruct
	at      map[nodeKey]int // node → its place in all
	same    map[nameKey]int // how many elements share a role and a name
	total   map[nodeKey]int // elements inside a node
	inside  map[nameAt]int  // the same, of one name that is not unique
	cards   map[nodeKey]int // cards inside a node, two or more of one kind
	marks   []cardMark
	names   []nameKey      // the names that are not unique, the longest first
	kinds   map[nameAt]int // cards of one kind inside a node
	texts   map[nodeKey]string
}

// cardMark is what is around one repeated element: a card, or as good as one
// when the others of its name are in cards.
type cardMark struct {
	nameKey
	root int64
}

// setSections gives context to the elements whose name does not tell them
// apart: the ones that share their role and name with another, and the ones
// with no name at all. Ten "Buy" buttons are ten cards of the page, and the
// text of its card is what says which one a button belongs to.
//
// An element of the page with a name of its own in between, a link drawn
// around the whole card, says it better, and it can be clicked: it becomes the
// owner. The other elements of a section are marked as members, so they can
// be shown together.
func setSections(all []candidate, structs map[string]*pageStruct) {
	x := &sectioner{
		all: all, structs: structs,
		at: make(map[nodeKey]int, len(all)), same: make(map[nameKey]int, len(all)),
		total: map[nodeKey]int{}, inside: map[nameAt]int{}, cards: map[nodeKey]int{}, kinds: map[nameAt]int{}, texts: map[nodeKey]string{},
	}
	x.count()
	x.findCards()

	roots := map[nodeKey]string{} // the sections, by what they are called
	in := make([]nodeKey, len(all))
	for i := range all {
		if x.vague(i) {
			if root, text, ok := x.sectionOf(i); ok {
				in[i] = nodeKey{all[i].ref.session, root}
				roots[in[i]] = text
			}
		}
	}
	ids := map[nodeKey]string{}
	for i := range all {
		c := &all[i]
		st := structs[c.ref.session]
		if st == nil || c.owner != (nodeKey{}) {
			continue
		}
		root := in[i]
		if root == (nodeKey{}) {
			st.climb(c.ref.backend, func(id int64) bool {
				if n := (nodeKey{st.session, id}); st.dlg[id] == nil {
					if _, ok := roots[n]; !ok {
						return true
					}
					root, c.member = n, true
				}
				return false
			})
		}
		if root == (nodeKey{}) {
			continue
		}
		// The arrows of a list and what they move may have found it at two
		// levels: with no title at either, they are one section.
		if roots[root] == "" {
			st.climb(root.backend, func(id int64) bool {
				if text, ok := roots[nodeKey{st.session, id}]; ok && text == "" {
					root.backend = id
				}
				return st.dlg[id] == nil
			})
		}
		if ids[root] == "" {
			ids[root] = "s" + strconv.Itoa(len(ids)+1)
		}
		c.c.SectionID, c.c.Section = ids[root], roots[root]
	}
}

func (x *sectioner) key(i int) nameKey {
	return nameKey{x.all[i].ref.session, x.all[i].c.Role, x.all[i].c.Name}
}

// vague reports whether an element's name leaves open which one it is.
func (x *sectioner) vague(i int) bool {
	return x.structs[x.all[i].ref.session] != nil && (x.all[i].c.Name == "" || x.same[x.key(i)] > 1)
}

func (x *sectioner) count() {
	for i := range x.all {
		x.same[x.key(i)]++
		x.at[nodeKey{x.all[i].ref.session, x.all[i].ref.backend}] = i
	}
	for k, n := range x.same {
		if n > 1 && k.name != "" {
			x.names = append(x.names, k)
		}
	}
	slices.SortFunc(x.names, func(a, b nameKey) int {
		return cmp.Or(len(b.name)-len(a.name), strings.Compare(a.name, b.name), strings.Compare(a.role, b.role), strings.Compare(a.session, b.session))
	})
	for i := range x.all {
		st, k, vague := x.structs[x.all[i].ref.session], x.key(i), x.vague(i)
		if st == nil {
			continue
		}
		st.climb(x.all[i].ref.backend, func(id int64) bool {
			x.total[nodeKey{k.session, id}]++
			if vague {
				x.inside[nameAt{k, id}]++
			}
			return true
		})
	}
}

// findCards takes the largest thing around each repeated element that holds
// no other of its name. It is a card when it says more than the names that
// are on others too. A name with no letters, a day of a calendar, marks none:
// two months of a page share their days, and one month may show a day twice.
func (x *sectioner) findCards() {
	for i := range x.all {
		k := x.key(i)
		if !x.vague(i) || !strings.ContainsFunc(k.name, unicode.IsLetter) {
			continue
		}
		st, root := x.structs[k.session], int64(0)
		st.climb(x.all[i].ref.backend, func(id int64) bool {
			if st.dlg[id] != nil || x.inside[nameAt{k, id}] > 1 {
				return false
			}
			root = id
			return true
		})
		if root == 0 {
			continue
		}
		x.marks = append(x.marks, cardMark{k, root})
		if !x.says(st, root) {
			continue
		}
		st.climb(root, func(id int64) bool {
			x.kinds[nameAt{k, id}]++
			return true
		})
	}
	for at, n := range x.kinds {
		if n > 1 {
			x.cards[nodeKey{at.session, at.node}] += n
		}
	}
}

// sectionOf is the section of a vague element and what it is called, "" for a
// list with no title. The element's owner, when it has one, is set instead.
func (x *sectioner) sectionOf(i int) (root int64, text string, ok bool) {
	c, k := &x.all[i], x.key(i)
	st := x.structs[k.session]
	fits := func(id int64) bool {
		return st.dlg[id] == nil && x.total[nodeKey{k.session, id}] <= maxSectionElements && (k.name == "" || x.inside[nameAt{k, id}] < 2)
	}
	list := int64(0)
	st.climb(c.ref.backend, func(id int64) bool {
		n := nodeKey{k.session, id}
		if !fits(id) {
			return false
		}
		if j, on := x.at[n]; on && x.all[j].c.Name != "" && x.all[j].c.Name != k.name {
			c.owner, c.c.Section, c.c.SectionID = n, x.all[j].c.Name, x.all[j].c.Ref
			return false
		}
		if x.cards[n] > 0 {
			list = id
			return false
		}
		if x.says(st, id) {
			root = id
			return k.name != "" // the nearest will do for one with no name
		}
		return true
	})
	switch {
	case c.owner != (nodeKey{}):
		return 0, "", false
	case root != 0:
		return root, capSection(x.text(st, root)), true
	case list == 0:
		return 0, "", false
	}
	// The title is looked for from the list outwards, short of the level that
	// takes in the cards of another list, whose title it could be.
	root = list
	cards := x.cards[nodeKey{k.session, list}]
	level := func(id int64) bool {
		if !fits(id) || x.cards[nodeKey{k.session, id}] != cards {
			return false
		}
		if text = capSection(x.title(st, id)); text != "" {
			root = id
		}
		return text == ""
	}
	if level(list) {
		st.climb(list, level)
	}
	return root, text, true
}

// title is what the page itself calls a list of cards: the name it gives the
// node, else the last heading before the first card.
func (x *sectioner) title(st *pageStruct, node int64) string {
	if s := st.label(node); strings.TrimSpace(s) != "" {
		return s
	}
	roots := map[int64]bool{node: true}
	first := -1
	for _, m := range x.marks {
		if m.session == st.session && x.kinds[nameAt{m.nameKey, node}] > 1 && st.within(m.root, roots) {
			if p := st.pos(m.root); first < 0 || p < first {
				first = p
			}
		}
	}
	out := ""
	for _, h := range st.headings {
		if st.pos(h) < first && st.within(h, roots) {
			if s := x.text(st, h); s != "" {
				out = s
			}
		}
	}
	return out
}

func (x *sectioner) text(st *pageStruct, node int64) string {
	k := nodeKey{st.session, node}
	s, ok := x.texts[k]
	if !ok {
		s = strings.Join(strings.Fields(st.text(node)), " ")
		x.texts[k] = s
	}
	return s
}

// says reports whether a node has any text but the names that elements
// outside it have too: "Previous Next" does not say what they move.
func (x *sectioner) says(st *pageStruct, node int64) bool {
	s := x.text(st, node)
	for _, k := range x.names {
		if in := x.inside[nameAt{k, node}]; k.session == st.session && in > 0 && in < x.same[k] {
			s = strings.ReplaceAll(s, k.name, "")
		}
	}
	return strings.ContainsFunc(s, func(r rune) bool { return unicode.IsLetter(r) || unicode.IsDigit(r) })
}

func capSection(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	if len(s) > proto.MaxSectionBytes {
		s = strings.TrimSpace(truncate(s, proto.MaxSectionBytes)) + "…"
	}
	return s
}

// climb calls f with every node around one, the nearest first, until f says
// to stop.
func (st *pageStruct) climb(node int64, f func(id int64) bool) {
	for n := 0; n < ancestorLimit; n++ {
		p, ok := st.parent[node]
		if !ok || p == 0 || p == node || !f(p) {
			return
		}
		node = p
	}
}

// shownText is the beginning of the text the page shows under a node. The
// text of an element with no box is not shown, and neither is code.
func (x *domIndex) shownText(node int64, boxes map[int64]rect) string {
	d, i, ok := x.node(node)
	if !ok {
		return ""
	}
	drawn := func(k int) bool {
		box, ok := boxes[d.doc.Nodes.BackendNodeID[k]]
		return ok && !box.empty()
	}
	var b strings.Builder
	for k := i + 1; k < d.n && k-i <= maxSectionNodes && b.Len() <= proto.MaxSectionBytes; k++ {
		p := d.parentRaw(k)
		if p < i {
			break
		}
		if k >= len(d.doc.Nodes.NodeType) || d.doc.Nodes.NodeType[k] != nodeText || !drawn(k) && !drawn(p) {
			continue
		}
		if t := d.tags[p]; t == "style" || t == "script" || t == "noscript" {
			continue
		}
		b.WriteString(d.str(d.nodeValue(k)) + " ")
	}
	return b.String()
}

// withOwners puts the owner of an element right before it when it comes later
// on the list: a "Buy" button says nothing without the card it is in, and
// buttons go before links.
func withOwners(ranked []candidate) []candidate {
	at := make(map[nodeKey]int, len(ranked))
	for i := range ranked {
		at[nodeKey{ranked[i].ref.session, ranked[i].ref.backend}] = i
	}
	out, put := make([]candidate, 0, len(ranked)), make([]bool, len(ranked))
	for i := range ranked {
		if put[i] {
			continue
		}
		if j, ok := at[ranked[i].owner]; ok && !put[j] && ranked[i].owner != (nodeKey{}) {
			out, put[j] = append(out, ranked[j]), true
		}
		out, put[i] = append(out, ranked[i]), true
	}
	return out
}

// dropLoneSections takes the section off the members whose section explains
// no element of the list.
func dropLoneSections(list []candidate) {
	used := map[string]bool{}
	for i := range list {
		if !list[i].member {
			used[list[i].c.SectionID] = true
		}
	}
	for i := range list {
		if list[i].member && !used[list[i].c.SectionID] {
			list[i].c.Section, list[i].c.SectionID = "", ""
		}
	}
}
