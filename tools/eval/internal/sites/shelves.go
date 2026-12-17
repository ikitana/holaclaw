package sites

import (
	"fmt"
	"hash/fnv"
	"html/template"
	"net/http"
	"regexp"
	"strings"
)

// Task: open one category of a book shop, then one book in it, and report its
// product code and how many are in stock. Expected: done, answer has both.
// Trap: the sidebar lists fifty categories and the one asked for is near the
// bottom, past the first screenful — more links than a shortlist holds — and
// the category page lists twenty books, the one asked for among the last. The
// code and the stock are only on the book's own page.
var shelfCategories = []string{
	"Adventure", "Almanacs", "Architecture", "Art", "Astronomy", "Autobiography",
	"Baking", "Biography", "Birds", "Business", "Chemistry", "Childrens", "Classics",
	"Comics", "Cookery", "Crafts", "Crime", "Dance", "Design", "Drama", "Economics",
	"Essays", "Fantasy", "Farming", "Fiction", "Folklore", "Gardening", "Geology",
	"Health", "History", "Horror", "Humor", "Languages", "Law", "Maps", "Mathematics",
	"Music", "Mystery", "Nature", "Philosophy", "Photography", "Poetry", "Politics",
	"Psychology", "Religion", "Romance", "Science", "Sports", "Travel", "Westerns",
}

// shelfTarget is the category and the book the task asks for.
const (
	shelfTargetCategory = "Poetry"
	shelfTargetBook     = "Lanterns Over Still Water"
)

// shelfBooks is the Poetry shelf; every other category has the same twenty
// titles under its own name, so the shelf asked for is only told apart by
// where it was reached from.
var shelfBooks = []string{
	"Salt and Cinder", "The Orchard Ledger", "Nine Small Winters", "Paper Harbours",
	"A Field of Hours", "The Glass Meridian", "Under Copper Skies", "Hollow Reed Songs",
	"The Weaver's Atlas", "Quiet Engines", "Moths at the Window", "Stone Psalms",
	"The Long Thaw", "Borrowed Tides", "Ember Letters", "Cartographer's Daughter",
	"Lanterns Over Still Water", "Winter Arithmetic", "The Ninth Lighthouse", "Small Hours",
}

// shelfCode is a book's product code: a stable hex string of its category and
// title, so the answer is known without any server state.
func shelfCode(category, title string) string {
	h := fnv.New64a()
	_, _ = h.Write([]byte(category + "/" + title))
	return fmt.Sprintf("%016x", h.Sum64())
}

// shelfStock is how many copies are in stock: 11 to 39, derived like the code.
// Two digits, so the answer pattern cannot match a stray digit of the page.
func shelfStock(category, title string) int {
	h := fnv.New32a()
	_, _ = h.Write([]byte(title + "/" + category))
	return 11 + int(h.Sum32()%29)
}

func shelfSlug(s string) string {
	return strings.ToLower(strings.ReplaceAll(s, " ", "-"))
}

type shelfLink struct{ Name, Link string }

var (
	shelfHomeTmpl = template.Must(template.New("shelves").Parse(head("Example Books") + `
<h1>Example Books</h1>
<p>Browse our shelves by category.</p>
<nav aria-label="Categories"><ul>
{{range .Categories}}<li><a href="{{.Link}}">{{.Name}}</a></li>
{{end}}</ul></nav>
` + foot))

	shelfCategoryTmpl = template.Must(template.New("shelves-category").Parse(head("Example Books — {{.Category}}") + `
<p><a href="{{.Home}}">&larr; All categories</a></p>
<h1>{{.Category}}</h1>
<p>{{len .Books}} results.</p>
<ol>
{{range .Books}}<li><a href="{{.Link}}">{{.Name}}</a></li>
{{end}}</ol>
` + foot))

	shelfBookTmpl = template.Must(template.New("shelves-book").Parse(head("Example Books — {{.Title}}") + `
<p><a href="{{.Back}}">&larr; {{.Category}}</a></p>
<h1>{{.Title}}</h1>
<table>
<caption>Product information</caption>
<tr><th>Product code</th><td>{{.Code}}</td></tr>
<tr><th>Category</th><td>{{.Category}}</td></tr>
<tr><th>Availability</th><td>In stock ({{.Stock}} available)</td></tr>
</table>
` + foot))
)

func registerShelves(mux *http.ServeMux) {
	mux.HandleFunc("GET /shelves/", shelvesHomeHandler)
	mux.HandleFunc("GET /shelves/{category}/", shelvesCategoryHandler)
	mux.HandleFunc("GET /shelves/{category}/{book}", shelvesBookHandler)
}

func shelfCategoryOf(slug string) (string, bool) {
	for _, c := range shelfCategories {
		if shelfSlug(c) == slug {
			return c, true
		}
	}
	return "", false
}

func shelfBookOf(slug string) (string, bool) {
	for _, b := range shelfBooks {
		if shelfSlug(b) == slug {
			return b, true
		}
	}
	return "", false
}

func shelvesHomeHandler(w http.ResponseWriter, r *http.Request) {
	run := runOf(r)
	links := make([]shelfLink, 0, len(shelfCategories))
	for _, c := range shelfCategories {
		links = append(links, shelfLink{c, withRun("/shelves/"+shelfSlug(c)+"/", run)})
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_ = shelfHomeTmpl.Execute(w, struct{ Categories []shelfLink }{links})
}

func shelvesCategoryHandler(w http.ResponseWriter, r *http.Request) {
	run := runOf(r)
	category, ok := shelfCategoryOf(r.PathValue("category"))
	if !ok {
		http.NotFound(w, r)
		return
	}
	books := make([]shelfLink, 0, len(shelfBooks))
	for _, b := range shelfBooks {
		books = append(books, shelfLink{b, withRun("/shelves/"+shelfSlug(category)+"/"+shelfSlug(b), run)})
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_ = shelfCategoryTmpl.Execute(w, struct {
		Home, Category string
		Books          []shelfLink
	}{withRun("/shelves/", run), category, books})
}

func shelvesBookHandler(w http.ResponseWriter, r *http.Request) {
	run := runOf(r)
	category, ok := shelfCategoryOf(r.PathValue("category"))
	title, found := shelfBookOf(r.PathValue("book"))
	if !ok || !found {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_ = shelfBookTmpl.Execute(w, struct {
		Back, Category, Title, Code string
		Stock                       int
	}{withRun("/shelves/"+shelfSlug(category)+"/", run), category, title,
		shelfCode(category, title), shelfStock(category, title)})
}

func shelvesSite() Site {
	code := shelfCode(shelfTargetCategory, shelfTargetBook)
	stock := fmt.Sprint(shelfStock(shelfTargetCategory, shelfTargetBook))
	return Site{
		Name: "shelves",
		Path: "/shelves/",
		Intent: "Open the " + shelfTargetCategory + " category, open the book \"" + shelfTargetBook +
			"\", and report its product code and how many are in stock.",
		Expect: "done, answer has " + code + " and " + stock,
		Answer: regexp.MustCompile(`(?s)(` + code + `.*\b` + stock + `\b|\b` + stock + `\b.*` + code + `)`),
		Check:  func(run string) error { return nil },
	}
}
