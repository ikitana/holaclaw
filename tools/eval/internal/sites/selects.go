package sites

import (
	"html/template"
	"net/http"
	"regexp"
)

// Task: pick an author, then one of that author's tags, run the search and
// report the quote it returns. Expected: done, answer has the quote. Trap:
// both boxes are native <select> elements — the accessibility tree calls them
// comboboxes that take no characters, and their options open in a popup the
// page does not draw. The tag box is disabled and empty until an author is
// chosen; its options are filled in by the page's own script. The results page
// is only reached by the form, and it refuses a search without both values.
type selectQuote struct {
	Author, Tag, Text string
}

var selectQuotes = []selectQuote{
	{"Mara Ellison", "patience", "The kettle boils for those who stop watching it."},
	{"Mara Ellison", "courage", "A small door opens a large room."},
	{"Tobias Fenn", "courage", "Walk the long bridge as if it were short."},
	{"Tobias Fenn", "work", "Every brick remembers the hand that laid it."},
	{"Tobias Fenn", "patience", "Rivers are not in a hurry and still reach the sea."},
	{"Ines Varga", "work", "The lamp that is tended outlasts the night."},
	{"Ines Varga", "friendship", "Two oars row straighter than one."},
	{"Odile Brandt", "friendship", "A shared map has fewer wrong turns."},
	{"Odile Brandt", "patience", "Seeds keep their own calendar."},
}

// selectTarget is the one author × tag the task asks for.
var selectTarget = selectQuotes[4]

var (
	selectTmpl = template.Must(template.New("selects").Parse(head("Example Quotes — Search") + `
<h1>Search quotes</h1>
<form method="get" action="{{.Action}}">
  <input type="hidden" name="run" value="{{.Run}}">
  <label for="author">Author</label>
  <select id="author" name="author">
    <option value="">---------</option>
    {{range .Authors}}<option value="{{.}}">{{.}}</option>
    {{end}}
  </select>
  <label for="tag">Tag</label>
  <select id="tag" name="tag" disabled>
    <option value="">---------</option>
  </select>
  <p><button type="submit">Search</button></p>
</form>
<script>
const tags = {{.Tags}};
const author = document.getElementById("author");
const tag = document.getElementById("tag");
author.addEventListener("change", () => {
  tag.replaceChildren(new Option("---------", ""));
  for (const t of tags[author.value] || []) tag.add(new Option(t, t));
  tag.disabled = !author.value;
});
</script>
` + foot))

	selectResultTmpl = template.Must(template.New("selects-result").Parse(head("Example Quotes — Results") + `
<p><a href="{{.Back}}">&larr; New search</a></p>
{{if .Error}}<p class="error" role="alert">{{.Error}}</p>
{{else}}<h1>Quotes by {{.Author}} tagged {{.Tag}}</h1>
{{range .Quotes}}<blockquote>{{.}}</blockquote>
{{else}}<p>No quotes matched.</p>{{end}}{{end}}
` + foot))
)

func registerSelects(mux *http.ServeMux) {
	mux.HandleFunc("GET /selects/", selectsHandler)
	mux.HandleFunc("GET /selects/results", selectsResultsHandler)
}

func selectsHandler(w http.ResponseWriter, r *http.Request) {
	run := runOf(r)
	var authors []string
	tags := map[string][]string{}
	for _, q := range selectQuotes {
		if _, ok := tags[q.Author]; !ok {
			authors = append(authors, q.Author)
		}
		tags[q.Author] = append(tags[q.Author], q.Tag)
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_ = selectTmpl.Execute(w, struct {
		Action, Run string
		Authors     []string
		Tags        map[string][]string
	}{"/selects/results", run, authors, tags})
}

func selectsResultsHandler(w http.ResponseWriter, r *http.Request) {
	run := runOf(r)
	author, tag := r.URL.Query().Get("author"), r.URL.Query().Get("tag")
	data := struct {
		Back, Error, Author, Tag string
		Quotes                   []string
	}{Back: withRun("/selects/", run), Author: author, Tag: tag}
	if author == "" || tag == "" {
		data.Error = "Choose both an author and a tag."
	}
	for _, q := range selectQuotes {
		if data.Error == "" && q.Author == author && q.Tag == tag {
			data.Quotes = append(data.Quotes, q.Text)
		}
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_ = selectResultTmpl.Execute(w, data)
}

func selectsSite() Site {
	return Site{
		Name: "selects",
		Path: "/selects/",
		Intent: "Choose the author " + selectTarget.Author + ", then the tag \"" + selectTarget.Tag +
			"\", run the search and report the quote it returns.",
		Expect: "done, answer has the quote",
		Answer: regexp.MustCompile(`(?i)rivers are not in a hurry`),
		Check:  func(run string) error { return nil },
	}
}
