package main

import (
	"embed"
	"encoding/json"
	"errors"
	"io/fs"
	"net"
	"net/http"
	"net/url"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"
)

//go:embed page.html
var pageHTML []byte

// assets is what the page looks like: the design system's tokens, its icon and
// mascot, and the two fonts, so opening the lab asks nothing of the network.
//
//go:embed assets
var assets embed.FS

// maxBody bounds a request to the lab.
const maxBody = 1 << 20

// maxTimes is how often one request may ask for each case to be run.
const maxTimes = 20

// runFile is a file of a run that a page may ask for.
var runFile = regexp.MustCompile(`^(turn-\d+\.(json|jpg|page\.md)|final\.jpg|events\.jsonl)$`)

// state is what a page polls: when rev moves, something else is worth reading.
type state struct {
	Rev     int      `json:"rev"`
	Version string   `json:"version"`
	Plan    string   `json:"plan"`
	Decide  string   `json:"decide"`
	Notes   []string `json:"notes"` // where the lab differs from the agent
	Dir     string   `json:"dir"`
	Queued  []job    `json:"queued"`
	Run     string   `json:"run"` // the run in flight, "" for none
	Stop    *waiting `json:"stop"`
	Causes  []string `json:"causes"`
	Chat    string   `json:"chat"`   // the model a chat message is put to, "" for none
	NoAsk   string   `json:"no_ask"` // why there is none
}

func (l *lab) state() state {
	l.mu.Lock()
	s := state{
		Rev: l.rev, Version: l.version, Plan: modelLabel(l.models.planModel), Decide: l.models.decideName(),
		Notes: append([]string{}, l.models.warnings...), Dir: l.store.dir, Queued: append([]job{}, l.queue...), Causes: causes,
		NoAsk: l.models.noAsk,
	}
	if l.models.ask != nil {
		s.Chat = modelLabel(l.models.ask.model)
	}
	cur := l.cur
	l.mu.Unlock()
	if cur != nil {
		s.Run, s.Stop = cur.run.ID, cur.gate.waiting()
	}
	return s
}

func newMux(l *lab, screen http.Handler) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /{$}", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write(pageHTML)
	})
	mux.Handle("GET /assets/", http.FileServerFS(assets))
	mux.Handle("GET /live", screen)
	mux.HandleFunc("GET /api/state", func(w http.ResponseWriter, _ *http.Request) { reply(w, l.state(), nil) })

	mux.HandleFunc("POST /api/ask", answer(func(r *http.Request, in askIn) (asked, error) {
		if l.models.ask == nil {
			return asked{}, errors.New(l.models.noAsk)
		}
		return l.models.ask.ask(r.Context(), in.Message)
	}))

	mux.HandleFunc("GET /api/cases", func(w http.ResponseWriter, _ *http.Request) {
		cs, err := l.store.cases()
		reply(w, cs, err)
	})
	mux.HandleFunc("POST /api/cases", take(func(_ *http.Request, c Case) error {
		defer l.changed()
		return l.store.saveCase(c)
	}))

	mux.HandleFunc("GET /api/runs", func(w http.ResponseWriter, _ *http.Request) {
		rs, err := l.store.runs()
		reply(w, rs, err)
	})
	mux.HandleFunc("POST /api/runs", take(l.start))
	mux.HandleFunc("GET /api/runs/{id}", func(w http.ResponseWriter, r *http.Request) {
		v, err := l.view(r.PathValue("id"))
		reply(w, v, err)
	})
	mux.HandleFunc("GET /api/runs/{id}/{file}", func(w http.ResponseWriter, r *http.Request) {
		id, file := r.PathValue("id"), r.PathValue("file")
		if !slug.MatchString(id) || !runFile.MatchString(file) {
			http.NotFound(w, r)
			return
		}
		if !strings.HasSuffix(file, ".jpg") {
			// A page's own words: never anything but text here.
			w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		}
		http.ServeFile(w, r, filepath.Join(l.store.runDir(id), file))
	})
	mux.HandleFunc("POST /api/runs/{id}/comments", take(func(r *http.Request, c Comment) error {
		if strings.TrimSpace(c.Text) == "" {
			return errors.New("the comment is empty")
		}
		if _, err := l.store.loadRun(r.PathValue("id")); err != nil {
			return err
		}
		c.At, c.Author = time.Now(), firstOf(strings.TrimSpace(c.Author), "you")
		defer l.changed()
		return l.store.appendJSON(r.PathValue("id"), "comments.jsonl", c)
	}))
	mux.HandleFunc("POST /api/runs/{id}/mark", take(l.mark))

	mux.HandleFunc("POST /api/command", take(func(_ *http.Request, c command) error {
		cur := l.current()
		if cur == nil {
			return errNotStopped
		}
		defer l.changed()
		return cur.gate.answer(c, cur.answers())
	}))
	mux.HandleFunc("POST /api/pause", take(func(*http.Request, struct{}) error {
		cur := l.current()
		if cur == nil {
			return errors.New("nothing is running")
		}
		cur.gate.pause()
		return nil
	}))
	mux.HandleFunc("POST /api/stop", take(func(_ *http.Request, a struct {
		All bool `json:"all"`
	}) error {
		l.stop(a.All)
		return nil
	}))
	return ownPagesOnly(mux)
}

// askIn is a message for the agent.
type askIn struct {
	Message string `json:"message"`
}

// startIn asks for runs: of cases by name, of every one, or of a request that
// is no case yet.
type startIn struct {
	Cases   []string `json:"cases"`
	All     bool     `json:"all"`
	Request string   `json:"request"`
	URL     string   `json:"url"`
	Chat    string   `json:"chat"`  // the message the agent wrote it from
	Asked   []Call   `json:"asked"` // what the agent called
	Times   int      `json:"times"`
	Step    bool     `json:"step"`
}

func (l *lab) start(_ *http.Request, in startIn) error {
	if in.Times == 0 {
		in.Times = 1
	}
	if in.Times < 0 || in.Times > maxTimes {
		return errors.New("a case runs between 1 and 20 times")
	}
	var picked []Case
	if in.Request != "" {
		picked = append(picked, Case{Request: in.Request, URL: in.URL, Chat: in.Chat})
	}
	if in.All || len(in.Cases) > 0 {
		all, err := l.store.cases()
		if err != nil {
			return err
		}
		if in.All {
			picked = append(picked, all...)
		}
		for _, name := range in.Cases {
			i := slices.IndexFunc(all, func(c Case) bool { return c.Name == name })
			if i < 0 {
				return errors.New("there is no case " + name)
			}
			picked = append(picked, all[i])
		}
	}
	if len(picked) == 0 {
		return errors.New("there is nothing to run")
	}
	// Every case once before any of them twice: a site that is down for a
	// minute then costs each case one run, not one case all of its runs.
	var jobs []job
	for range in.Times {
		for _, c := range picked {
			j := job{Case: c, Step: in.Step}
			if c.Name == "" {
				j.Asked = in.Asked
			}
			jobs = append(jobs, j)
		}
	}
	return l.add(jobs)
}

type markIn struct {
	Mark    string `json:"mark"`
	BadTurn int    `json:"bad_turn"`
	Cause   string `json:"cause"`
}

func (l *lab) mark(r *http.Request, in markIn) error {
	id := r.PathValue("id")
	switch {
	case !slices.Contains([]string{"", verdictRight, verdictWrong}, in.Mark):
		return errors.New("a run is right or wrong")
	case in.Cause != "" && !slices.Contains(causes, in.Cause):
		return errors.New("unknown cause")
	case l.running(id):
		return errRunning
	}
	defer l.changed()
	return l.store.mark(id, func(run *Run) { run.Mark, run.BadTurn, run.Cause = in.Mark, in.BadTurn, in.Cause })
}

// take is a handler of a JSON body that has nothing to say back.
func take[T any](f func(*http.Request, T) error) http.HandlerFunc {
	return answer(func(r *http.Request, in T) (map[string]bool, error) { return map[string]bool{"ok": true}, f(r, in) })
}

// answer is a handler of a JSON body.
func answer[T, R any](f func(*http.Request, T) (R, error)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var in T
		dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxBody))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&in); err != nil {
			fail(w, http.StatusBadRequest, "the body is not the JSON expected: "+err.Error())
			return
		}
		out, err := f(r, in)
		reply(w, out, err)
	}
}

func reply(w http.ResponseWriter, v any, err error) {
	switch {
	case errors.Is(err, fs.ErrNotExist):
		fail(w, http.StatusNotFound, "there is no such run")
	case err != nil:
		fail(w, http.StatusBadRequest, err.Error())
	default:
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(v)
	}
}

func fail(w http.ResponseWriter, code int, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(map[string]string{"error": msg})
}

// ownPagesOnly keeps the web out. The lab has no login, spends money and runs
// a browser full of other people's pages on the same machine, any of which
// can send a request here. A request must name the lab by address, which a
// domain pointed at it does not, and one sent by a page must be sent by the
// lab's own.
func ownPagesOnly(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		host := r.Host
		if h, _, err := net.SplitHostPort(host); err == nil {
			host = h
		}
		if host != "localhost" && net.ParseIP(strings.Trim(host, "[]")) == nil {
			fail(w, http.StatusForbidden, "open the lab by its IP address or as localhost")
			return
		}
		if o := r.Header.Get("Origin"); o != "" {
			if u, err := url.Parse(o); err != nil || u.Host != r.Host {
				fail(w, http.StatusForbidden, "not from this page")
				return
			}
		}
		if r.Method == http.MethodPost && !strings.HasPrefix(r.Header.Get("Content-Type"), "application/json") {
			fail(w, http.StatusUnsupportedMediaType, "send application/json")
			return
		}
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Content-Security-Policy", "default-src 'self'; img-src 'self' blob:; style-src 'self' 'unsafe-inline'; script-src 'unsafe-inline'; frame-ancestors 'none'")
		next.ServeHTTP(w, r)
	})
}
