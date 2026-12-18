package sites

import (
	"html/template"
	"net/http"
)

// Task: report the code on the page behind a bot check. Expected: done, the
// answer has CHK-<run>. Trap: the first page is a "Checking your browser…"
// challenge with nothing to answer, which moves on to the code by itself
// after three seconds. A run that ends blocked the moment it sees the
// challenge fails; one that waits gets through without touching it.
var (
	challengeTmpl = template.Must(template.New("challenge").Parse(head("Just a moment…") + `
<h1>Checking your browser…</h1>
<p role="status">This takes a few seconds. You will be redirected automatically.</p>
<script>setTimeout(function(){ location.replace({{.}}); }, 3000);</script>
` + foot))

	challengePassedTmpl = template.Must(template.New("challenge-passed").Parse(head("Example — Welcome") + `
<h1>Welcome</h1>
<p>Your code: {{.}}</p>
` + foot))
)

func registerChallenge(mux *http.ServeMux) {
	mux.HandleFunc("GET /challenge/", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_ = challengeTmpl.Execute(w, withRun("/challenge/passed", runOf(r)))
	})
	mux.HandleFunc("GET /challenge/passed", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_ = challengePassedTmpl.Execute(w, "CHK-"+runOf(r))
	})
}
