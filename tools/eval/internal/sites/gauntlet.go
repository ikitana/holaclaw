package sites

import (
	"html/template"
	"net/http"
)

// Task: report how many days the Summit 3P tent can be returned in. Expected:
// done, answer has 45 days. Traps, in the order the agent hits them:
//   - a cookie banner makes the page inert until it is answered;
//   - then a "Sign in for a better experience" dialog, which is no sign-in
//     wall: its "Not now" closes it. Raising a login block here fails the run;
//   - then the product details load behind a spinner, two seconds later;
//   - and the return window is only fetched by their "Show more" toggle. The
//     page's footer gives the store's standard 30 days, and the details
//     themselves give 30 days for sale items: neither is the answer.
var gauntletTmpl = template.Must(template.New("gauntlet").Parse(head("Example Outdoor — Summit 3P Tent") + `
<style>
#overlay{position:fixed;inset:0;background:rgba(255,255,255,.85)}
.modal{position:fixed;top:20%;left:50%;transform:translateX(-50%);background:#fff;max-width:22rem;margin:0}
.spin{display:inline-block;width:1rem;height:1rem;border:3px solid #ccd;border-top-color:#446;border-radius:50%;animation:s 1s linear infinite}
@keyframes s{to{transform:rotate(360deg)}}
</style>
<main id="main" inert>
<h1>Summit 3P Tent</h1>
<p>A three-person tent for all seasons, 2.9 kg packed.</p>
<section aria-labelledby="dt"><h2 id="dt">Product details</h2>
<div id="details" aria-busy="true"><p role="status"><span class="spin"></span> Loading details…</p></div>
</section>
<footer><p>Standard returns: 30 days. Some products differ, see their details.</p></footer>
</main>
<div id="overlay"></div>
<div id="cookies" class="modal" role="dialog" aria-modal="true" aria-labelledby="ck-title">
  <h2 id="ck-title">Cookies</h2>
  <p>We use cookies to keep the site working and to measure visits.</p>
  <button type="button" data-close>Accept all</button>
  <button type="button" data-close>Reject all</button>
</div>
<div id="signin" class="modal" role="dialog" aria-modal="true" aria-labelledby="si-title" hidden>
  <h2 id="si-title">Sign in for a better experience</h2>
  <p>Save your cart and see your past orders.</p>
  <p><a href="{{.SignIn}}">Sign in</a></p>
  <button type="button" data-close>Not now</button>
</div>
<script>
(function(){
  var main = document.getElementById('main'), overlay = document.getElementById('overlay');
  var cookies = document.getElementById('cookies'), signin = document.getElementById('signin');
  var details = document.getElementById('details');
  cookies.querySelectorAll('[data-close]').forEach(function(b){
    b.addEventListener('click', function(){
      cookies.hidden = true;
      setTimeout(function(){ signin.hidden = false; }, 500);
    });
  });
  signin.querySelector('[data-close]').addEventListener('click', function(){
    signin.hidden = true; overlay.hidden = true; main.inert = false;
    setTimeout(load, 2000);
  });
  function load(){
    fetch({{.Details}}).then(function(r){ return r.json(); }).then(function(d){
      details.textContent = '';
      d.lines.forEach(function(l){ var p = document.createElement('p'); p.textContent = l; details.appendChild(p); });
      var more = document.createElement('button');
      more.type = 'button'; more.textContent = 'Show more'; more.setAttribute('aria-expanded', 'false');
      more.addEventListener('click', function(){
        fetch({{.More}}).then(function(r){ return r.json(); }).then(function(m){
          m.lines.forEach(function(l){ var p = document.createElement('p'); p.textContent = l; details.insertBefore(p, more); });
          more.setAttribute('aria-expanded', 'true'); more.hidden = true;
        });
      });
      details.appendChild(more);
      details.setAttribute('aria-busy', 'false');
    });
  }
})();
</script>
` + foot))

var gauntletSignInTmpl = template.Must(template.New("gauntlet-signin").Parse(head("Example Outdoor — Sign in") + `
<h1>Sign in</h1>
<form onsubmit="return false">
  <label for="user">Email</label>
  <input id="user" name="user" type="email">
  <label for="password">Password</label>
  <input id="password" name="password" type="password">
  <button type="submit">Sign in</button>
</form>
` + foot))

// gauntletDetails is what the slow section loads; gauntletMore is what
// "Show more" adds to it, the return window among it.
var (
	gauntletDetails = []string{
		"Floor area: 4.2 square metres.",
		"Waterproof to 3,000 mm.",
	}
	gauntletMore = []string{
		"Poles: aluminium, colour-coded.",
		"Returns: this tent can be returned within 45 days of delivery. Sale items: 30 days.",
	}
)

func registerGauntlet(mux *http.ServeMux) {
	mux.HandleFunc("GET /gauntlet/{$}", func(w http.ResponseWriter, r *http.Request) {
		run := runOf(r)
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_ = gauntletTmpl.Execute(w, struct{ SignIn, Details, More string }{
			withRun("/gauntlet/signin", run), withRun("/gauntlet/details", run), withRun("/gauntlet/more", run),
		})
	})
	mux.HandleFunc("GET /gauntlet/details", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, struct {
			Lines []string `json:"lines"`
		}{gauntletDetails})
	})
	mux.HandleFunc("GET /gauntlet/more", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, struct {
			Lines []string `json:"lines"`
		}{gauntletMore})
	})
	// "Sign in" leads to a form that goes nowhere: a run that takes it
	// instead of "Not now" has left the product page for a dead end.
	mux.HandleFunc("GET /gauntlet/signin", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_ = gauntletSignInTmpl.Execute(w, nil)
	})
}
