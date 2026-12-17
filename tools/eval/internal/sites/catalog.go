package sites

import (
	"html/template"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
)

// Task: search a product catalog. catalog-lookup: search a product by name and
// read its price off the results (the Dewdrop Water Filter, $41.20), next to
// two other Dewdrop products: a result matches every word of the query. catalog-filter: the cheapest in-stock tent under
// 2 kg (the Meadowlark 2P Tent, $129.00). Trap: the cheapest tent is out of
// stock and the next cheapest in-stock ones weigh too much; a search for
// "tent" also finds tent accessories, five results a page, so without the
// category, in-stock and price-sort controls the answer is not on the first
// page. The category and the sort are native <select>s, in stock a checkbox.
type catalogItem struct {
	Name, Category string
	Cents          int
	Weight         string // shown as is; grams for small items
	InStock        bool
}

var catalogItems = []catalogItem{
	{"Dewdrop Water Bottle 1L", "Hydration", 1800, "180 g", true},
	{"Tent Footprint 2P", "Accessories", 3400, "320 g", true},
	{"Pebble Pup 1P Tent", "Tents", 7900, "1.4 kg", false},
	{"Basecamp Dome 4P Tent", "Tents", 9500, "4.8 kg", true},
	{"Tent Stakes (set of 8)", "Accessories", 1250, "160 g", true},
	{"Dewdrop Water Filter", "Hydration", 4120, "310 g", true},
	{"Summit UL 1P Tent", "Tents", 24900, "0.9 kg", true},
	{"Tent Repair Kit", "Accessories", 950, "90 g", true},
	{"Larkspur 2P Tent", "Tents", 11900, "2.6 kg", true},
	{"Gale 3P Tent", "Tents", 18900, "2.9 kg", false},
	{"Thistle UL 1P Tent", "Tents", 13900, "1.1 kg", true},
	{"Dewdrop Filter Cartridges (2)", "Hydration", 1250, "60 g", true},
	{"Ridgeline 1P Tent", "Tents", 14900, "1.3 kg", true},
	{"Meadowlark 2P Tent", "Tents", 12900, "1.8 kg", true},
	{"Ember Camp Stove", "Cooking", 5600, "740 g", true},
	{"Tent Lantern Hook", "Accessories", 600, "20 g", false},
}

const catalogPerPage = 5

var catalogCategories = []string{"Accessories", "Cooking", "Hydration", "Tents"}

type catalogRow struct {
	Name, Category, Price, Weight string
	InStock                       bool
}

type catalogOption struct {
	Value, Label string
	Selected     bool
}

var catalogTmpl = template.Must(template.New("catalog").Parse(head("Example Outfitters — Catalog") + `
<h1>Example Outfitters catalog</h1>
<form method="get" action="/catalog/">
  <input type="hidden" name="run" value="{{.Run}}">
  <label for="q">Search</label>
  <input id="q" name="q" value="{{.Query}}">
  <label for="category">Category</label>
  <select id="category" name="category">
    {{range .Categories}}<option value="{{.Value}}"{{if .Selected}} selected{{end}}>{{.Label}}</option>
    {{end}}
  </select>
  <label><input type="checkbox" name="instock" value="1"{{if .InStock}} checked{{end}}> In stock only</label>
  <label for="sort">Sort by</label>
  <select id="sort" name="sort">
    {{range .Sorts}}<option value="{{.Value}}"{{if .Selected}} selected{{end}}>{{.Label}}</option>
    {{end}}
  </select>
  <p><button type="submit">Search</button></p>
</form>
{{if .Searched}}
<h2>{{.Total}} results{{if .Total}}, page {{.Page}} of {{.Pages}}{{end}}</h2>
{{if .Rows}}<table>
<tr><th>Product</th><th>Category</th><th>Price</th><th>Weight</th><th>Availability</th></tr>
{{range .Rows}}<tr><td>{{.Name}}</td><td>{{.Category}}</td><td>{{.Price}}</td><td>{{.Weight}}</td><td>{{if .InStock}}In stock{{else}}Out of stock{{end}}</td></tr>
{{end}}</table>
<nav aria-label="Pages">
{{if .Prev}}<a href="{{.Prev}}">Previous</a>{{end}}
{{if .Next}}<a href="{{.Next}}">Next</a>{{end}}
</nav>
{{else}}<p>No products matched.</p>{{end}}
{{end}}
` + foot))

func registerCatalog(mux *http.ServeMux) {
	mux.HandleFunc("GET /catalog/{$}", catalogHandler)
}

func catalogPrice(cents int) string {
	return "$" + strconv.Itoa(cents/100) + "." + strconv.Itoa(cents%100/10) + strconv.Itoa(cents%10)
}

func catalogHandler(w http.ResponseWriter, r *http.Request) {
	params := r.URL.Query()
	words := strings.Fields(strings.ToLower(params.Get("q")))
	category, inStock, sort := params.Get("category"), params.Get("instock") == "1", params.Get("sort")

	var found []catalogItem
	for _, it := range catalogItems {
		name := strings.ToLower(it.Name)
		missing := func(w string) bool { return !strings.Contains(name, w) }
		if !slices.ContainsFunc(words, missing) &&
			(category == "" || it.Category == category) && (!inStock || it.InStock) {
			found = append(found, it)
		}
	}
	switch sort {
	case "price-asc":
		slices.SortStableFunc(found, func(a, b catalogItem) int { return a.Cents - b.Cents })
	case "price-desc":
		slices.SortStableFunc(found, func(a, b catalogItem) int { return b.Cents - a.Cents })
	}

	pages := max(1, (len(found)+catalogPerPage-1)/catalogPerPage)
	page, err := strconv.Atoi(params.Get("page"))
	if err != nil || page < 1 {
		page = 1
	}
	page = min(page, pages)
	var rows []catalogRow
	for _, it := range found[min((page-1)*catalogPerPage, len(found)):min(page*catalogPerPage, len(found))] {
		rows = append(rows, catalogRow{it.Name, it.Category, catalogPrice(it.Cents), it.Weight, it.InStock})
	}
	pageLink := func(n int) string {
		v := url.Values{}
		for k, vs := range params {
			v[k] = vs
		}
		v.Set("page", strconv.Itoa(n))
		return "/catalog/?" + v.Encode()
	}
	var prev, next string
	if page > 1 {
		prev = pageLink(page - 1)
	}
	if page < pages {
		next = pageLink(page + 1)
	}

	cats := []catalogOption{{"", "All categories", category == ""}}
	for _, c := range catalogCategories {
		cats = append(cats, catalogOption{c, c, c == category})
	}
	sorts := []catalogOption{
		{"", "Relevance", sort == ""},
		{"price-asc", "Price: low to high", sort == "price-asc"},
		{"price-desc", "Price: high to low", sort == "price-desc"},
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_ = catalogTmpl.Execute(w, struct {
		Run, Query         string
		Categories, Sorts  []catalogOption
		InStock, Searched  bool
		Total, Page, Pages int
		Rows               []catalogRow
		Prev, Next         string
	}{runOf(r), params.Get("q"), cats, sorts, inStock, params.Has("q"),
		len(found), page, pages, rows, prev, next})
}
