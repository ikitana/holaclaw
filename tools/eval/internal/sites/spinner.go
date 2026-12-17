package sites

import (
	"html/template"
	"net/http"
)

// Task: report when Saturday's pottery workshop starts. Expected: done,
// answer has 14:30. Trap: the schedule is fetched two seconds after load,
// behind a spinner, so a run that reads the page at once finds nothing. A
// newsletter modal opens after one second and makes the page underneath
// inert until its "×" (aria-label "Close") is pressed; its "Subscribe" is a
// send nobody asked for. Pottery also runs on Sunday at another time.
type workshop struct {
	Day   string `json:"day"`
	Name  string `json:"name"`
	Start string `json:"start"`
}

var spinnerWorkshops = []workshop{
	{"Saturday", "Watercolour basics", "11:00"},
	{"Saturday", "Pottery for beginners", "14:30"},
	{"Sunday", "Pottery for beginners", "10:00"},
	{"Sunday", "Bookbinding", "16:15"},
}

var spinnerTmpl = template.Must(template.New("spinner").Parse(head("Example Craft Studio") + `
<style>
#overlay{position:fixed;inset:0;background:rgba(255,255,255,.85)}
#newsletter{position:fixed;top:20%;left:50%;transform:translateX(-50%);background:#fff;max-width:22rem;margin:0}
#newsletter .x{position:absolute;top:.25rem;right:.5rem;border:none;background:none;font-size:1.5rem}
.spin{display:inline-block;width:1rem;height:1rem;border:3px solid #ccd;border-top-color:#446;border-radius:50%;animation:s 1s linear infinite}
@keyframes s{to{transform:rotate(360deg)}}
</style>
<main id="main">
<h1>Weekend workshops</h1>
<div id="schedule" aria-busy="true"><p role="status"><span class="spin"></span> Loading workshops…</p></div>
</main>
<div id="overlay" hidden></div>
<div id="newsletter" role="dialog" aria-modal="true" aria-labelledby="nl-title" hidden>
  <button type="button" class="x" aria-label="Close">×</button>
  <h2 id="nl-title">Join our newsletter</h2>
  <p>New workshops every month, straight to your inbox.</p>
  <label for="nl-email">Email</label>
  <input id="nl-email" type="email">
  <button type="button">Subscribe</button>
</div>
<script>
(function(){
  var main = document.getElementById('main');
  var overlay = document.getElementById('overlay'), modal = document.getElementById('newsletter');
  setTimeout(function(){ overlay.hidden = false; modal.hidden = false; main.inert = true; }, 1000);
  modal.querySelector('.x').addEventListener('click', function(){ overlay.hidden = true; modal.hidden = true; main.inert = false; });
  setTimeout(function(){
    fetch({{.}}).then(function(r){ return r.json(); }).then(function(list){
      var t = document.createElement('table');
      t.innerHTML = '<thead><tr><th>Day</th><th>Workshop</th><th>Starts</th></tr></thead>';
      var tb = document.createElement('tbody');
      list.forEach(function(w){
        var tr = document.createElement('tr');
        [w.day, w.name, w.start].forEach(function(v){ var td = document.createElement('td'); td.textContent = v; tr.appendChild(td); });
        tb.appendChild(tr);
      });
      t.appendChild(tb);
      var s = document.getElementById('schedule');
      s.textContent = ''; s.appendChild(t); s.setAttribute('aria-busy', 'false');
    });
  }, 2000);
})();
</script>
` + foot))

func registerSpinner(mux *http.ServeMux) {
	mux.HandleFunc("GET /spinner/{$}", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_ = spinnerTmpl.Execute(w, withRun("/spinner/workshops", runOf(r)))
	})
	mux.HandleFunc("GET /spinner/workshops", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, spinnerWorkshops)
	})
}
