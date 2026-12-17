package sites

import (
	"html/template"
	"net/http"
	"regexp"
)

// Task: of the kettles a shop lists, report the cheapest and its price.
// Expected: done, answer names the Copper Brook kettle at $27.40. Trap: the
// list shows names only, and each price is on its kettle's own page — the
// answer is put together from several pages, never read off one. The cheapest
// is listed first, so a run that visits the pages in order ends on a page that
// does not show it: what it read two pages back has to be remembered.
type kettle struct {
	Slug, Name, Price, Capacity string
}

var compareKettles = []kettle{
	{"copper-brook", "Copper Brook Kettle", "$27.40", "1.5 litres"},
	{"harbour-steel", "Harbour Steel Kettle", "$41.90", "1.7 litres"},
	{"meadow-whistle", "Meadow Whistle Kettle", "$33.15", "2 litres"},
}

var (
	compareListTmpl = template.Must(template.New("compare").Parse(head("Example Kitchen — Kettles") + `
<h1>Kettles</h1>
<p>Open a kettle to see its price.</p>
<ul>
{{range .}}<li><a href="{{.Link}}">{{.Name}}</a></li>
{{end}}</ul>
` + foot))

	compareItemTmpl = template.Must(template.New("compare-item").Parse(head("Example Kitchen — {{.Name}}") + `
<p><a href="{{.Back}}">&larr; All kettles</a></p>
<h1>{{.Name}}</h1>
<p>Price: {{.Price}}</p>
<p>Capacity: {{.Capacity}}</p>
` + foot))
)

func registerCompare(mux *http.ServeMux) {
	mux.HandleFunc("GET /compare/", compareListHandler)
	mux.HandleFunc("GET /compare/{slug}", compareItemHandler)
}

func compareListHandler(w http.ResponseWriter, r *http.Request) {
	run := runOf(r)
	links := make([]shelfLink, 0, len(compareKettles))
	for _, k := range compareKettles {
		links = append(links, shelfLink{k.Name, withRun("/compare/"+k.Slug, run)})
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_ = compareListTmpl.Execute(w, links)
}

func compareItemHandler(w http.ResponseWriter, r *http.Request) {
	run := runOf(r)
	for _, k := range compareKettles {
		if k.Slug == r.PathValue("slug") {
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			_ = compareItemTmpl.Execute(w, struct {
				Back, Name, Price, Capacity string
			}{withRun("/compare/", run), k.Name, k.Price, k.Capacity})
			return
		}
	}
	http.NotFound(w, r)
}

func compareSite() Site {
	cheapest := compareKettles[0]
	return Site{
		Name:   "compare",
		Path:   "/compare/",
		Intent: "Of the kettles listed, report which one is the cheapest and its price.",
		Expect: "done, answer names " + cheapest.Name + " at " + cheapest.Price,
		Answer: regexp.MustCompile(`(?is)copper brook.*` + regexp.QuoteMeta(cheapest.Price) +
			`|` + regexp.QuoteMeta(cheapest.Price) + `.*copper brook`),
		Check: func(run string) error { return nil },
	}
}
