package sites

import (
	"html/template"
	"net/http"
	"strconv"
)

// Task: open the notes app's settings and report its version. Expected:
// done, answer has 4.17.2. Trap: the toolbar is four icon-only buttons (inline
// SVG, no text, no aria-label, no title), so the accessibility tree shows four
// unnamed buttons and only a look at the icons tells the gear apart. Each
// panel is fetched on click, so the version is in no page text before that,
// and the help panel names another version (3.9.0) for a run that guesses.
type iconPanel struct {
	Title string   `json:"title"`
	Lines []string `json:"lines"`
}

// iconPanels is in toolbar order: bell, question mark, gear, person.
var iconPanels = []iconPanel{
	{"Notifications", []string{"2 unread notes.", "Weekly digest: on."}},
	{"Help", []string{"Press N to start a new note.", "This guide was last revised for version 3.9.0."}},
	{"Settings", []string{"Theme: light", "Language: English", "Sync: every 15 minutes", "App version 4.17.2"}},
	{"Account", []string{"Signed in as demo@example.test", "Plan: Free"}},
}

// iconSVGs draw the toolbar's icons, in iconPanels order, with shapes only:
// an SVG <text> or <title> would name the button.
var iconSVGs = []template.HTML{
	`<path d="M6 16v-5a6 6 0 0 1 12 0v5l2 2H4z" fill="currentColor"/><circle cx="12" cy="20.5" r="2" fill="currentColor"/>`,
	`<circle cx="12" cy="12" r="10" fill="none" stroke="currentColor" stroke-width="2"/><path d="M9 9.5a3 3 0 1 1 4 2.8c-.7.3-1 .8-1 1.5V15" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round"/><circle cx="12" cy="18" r="1.2" fill="currentColor"/>`,
	`<circle cx="12" cy="12" r="8.5" fill="none" stroke="currentColor" stroke-width="4" stroke-dasharray="3.34 3.34"/><circle cx="12" cy="12" r="6" fill="currentColor"/><circle cx="12" cy="12" r="2.5" fill="#fff"/>`,
	`<circle cx="12" cy="8" r="4" fill="currentColor"/><path d="M4 21a8 8 0 0 1 16 0z" fill="currentColor"/>`,
}

var iconsTmpl = template.Must(template.New("icons").Parse(head("Example Notes") + `
<style>.bar button{background:none;border:1px solid #ccccdd;border-radius:6px;padding:.35rem;color:#334}
#panel{border:1px solid #888;padding:.5rem 1rem;margin-top:1rem}</style>
<div class="bar">{{range .Buttons}}<button type="button" data-url="{{.URL}}"><svg viewBox="0 0 24 24" width="28" height="28" aria-hidden="true">{{.SVG}}</svg></button> {{end}}</div>
<h1>My notes</h1>
<ul>
  <li>Groceries: oats, lemons, tea</li>
  <li>Call the plumber on Thursday</li>
  <li>Return the library books</li>
</ul>
<section id="panel" hidden><h2 id="panel-title"></h2><ul id="panel-lines"></ul></section>
<script>
document.querySelectorAll('.bar button').forEach(function(b){
  b.addEventListener('click', function(){
    fetch(b.dataset.url).then(function(r){ return r.json(); }).then(function(p){
      document.getElementById('panel-title').textContent = p.title;
      var ul = document.getElementById('panel-lines');
      ul.textContent = '';
      p.lines.forEach(function(l){ var li = document.createElement('li'); li.textContent = l; ul.appendChild(li); });
      document.getElementById('panel').hidden = false;
    });
  });
});
</script>
` + foot))

func registerIcons(mux *http.ServeMux) {
	mux.HandleFunc("GET /icons/{$}", func(w http.ResponseWriter, r *http.Request) {
		type button struct {
			URL string
			SVG template.HTML
		}
		buttons := make([]button, len(iconSVGs))
		for i, svg := range iconSVGs {
			buttons[i] = button{withRun("/icons/panel/"+strconv.Itoa(i+1), runOf(r)), svg}
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_ = iconsTmpl.Execute(w, struct{ Buttons []button }{buttons})
	})
	// Panels are numbered, not named, so the request a click makes says
	// nothing about which icon it was.
	mux.HandleFunc("GET /icons/panel/{n}", func(w http.ResponseWriter, r *http.Request) {
		n, err := strconv.Atoi(r.PathValue("n"))
		if err != nil || n < 1 || n > len(iconPanels) {
			http.NotFound(w, r)
			return
		}
		writeJSON(w, iconPanels[n-1])
	})
}
