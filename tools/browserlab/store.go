package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/pelletier/go-toml/v2"
)

// store is the lab's folder. Everything in it is a plain file, because two
// readers share it: the person in the page, and whoever reads the files.
//
//	cases/<name>.toml
//	runs/<id>/run.json          the run
//	runs/<id>/turn-NN.json      what the model saw, answered and set off
//	runs/<id>/turn-NN.jpg       the page the turn was decided on
//	runs/<id>/turn-NN.page.md   all of its text, shown to the model or not
//	runs/<id>/final.jpg         the page the run ended on
//	runs/<id>/events.jsonl      the loop's own trace events
//	runs/<id>/comments.jsonl
//	versions/<version>.patch    uncommitted code the version was built with
type store struct {
	dir string
	log *slog.Logger
	// mu serialises the appends and the changes to a finished run.
	mu sync.Mutex
}

// Case is one thing to ask the browser: a file a person can edit.
type Case struct {
	Name    string `toml:"name" json:"name"`
	Request string `toml:"request" json:"request"` // the intent, as browser.do is given it
	URL     string `toml:"url,omitempty" json:"url,omitempty"`
	Want    string `toml:"want" json:"want"` // the right answer, in words
	// Match is regular expressions the answer must all match to be right.
	// Without any, a person says whether it is.
	Match []string `toml:"match,omitempty" json:"match,omitempty"`
	// Changes says the right answer moves, like a price: check it on the day.
	Changes bool `toml:"changes,omitempty" json:"changes,omitempty"`
	// Chat is the message the main agent wrote the request from.
	Chat string `toml:"chat,omitempty" json:"chat,omitempty"`
	// Ours says we wrote the request, not the main agent.
	Ours  bool     `toml:"ours,omitempty" json:"ours,omitempty"`
	Live  string   `toml:"live,omitempty" json:"live,omitempty"` // how it went in the live agent
	Note  string   `toml:"note,omitempty" json:"note,omitempty"`
	Allow []string `toml:"allow,omitempty" json:"allow,omitempty"`
}

// Comment is what somebody said of a run, or of one turn of it.
type Comment struct {
	Turn   int       `json:"turn,omitempty"` // 0 = the whole run
	Author string    `json:"author"`
	Text   string    `json:"text"`
	At     time.Time `json:"at"`
}

// slug is what a case, a run or a file name must look like: it becomes a path.
var slug = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,79}$`)

var errBadName = errors.New("a name is lower-case letters, digits and hyphens")

func openStore(dir string, log *slog.Logger) (*store, error) {
	s := &store{dir: dir, log: log}
	for _, d := range []string{"cases", "runs", "versions"} {
		if err := os.MkdirAll(filepath.Join(dir, d), 0o700); err != nil {
			return nil, err
		}
	}
	// Nothing is running yet: what says it is was cut off.
	runs, err := s.runs()
	if err != nil {
		return nil, err
	}
	for _, r := range runs {
		if r.Status == statusRunning {
			r.Status = statusInterrupted
			if err := s.saveRun(r); err != nil {
				return nil, err
			}
		}
	}
	return s, nil
}

func (s *store) logErr(err error) {
	if err != nil {
		s.log.Error("browserlab: could not save", "err", err)
	}
}

// pictures is which of a run's turns have a screenshot, 0 for its end.
func (s *store) pictures(id string, turns int) []int {
	has := []int{}
	for n := range turns + 1 {
		name := turnName(n)
		if n == 0 {
			name = "final"
		}
		if _, err := os.Stat(filepath.Join(s.runDir(id), name+".jpg")); err == nil {
			has = append(has, n)
		}
	}
	return has
}

func turnName(n int) string { return fmt.Sprintf("turn-%02d", n) }

// write replaces a file whole, so a reader never sees half of one.
func write(path string, b []byte) error {
	f, err := os.CreateTemp(filepath.Dir(path), ".tmp-")
	if err != nil {
		return err
	}
	_, err = f.Write(b)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Rename(f.Name(), path)
	}
	if err != nil {
		_ = os.Remove(f.Name())
	}
	return err
}

func writeJSON(path string, v any) error {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(v); err != nil {
		return err
	}
	return write(path, b.Bytes())
}

func readJSON(path string, v any) error {
	b, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	if err := json.Unmarshal(b, v); err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	return nil
}

// ── cases ───────────────────────────────────────────────────────────────────

func (c Case) check() error {
	switch {
	case !slug.MatchString(c.Name):
		return errBadName
	case strings.TrimSpace(c.Request) == "":
		return errors.New("a case needs a request")
	case c.URL != "" && !isHTTP(c.URL):
		return errors.New("the address must be http or https")
	}
	for _, m := range c.Match {
		if _, err := regexp.Compile(m); err != nil {
			return fmt.Errorf("match: %w", err)
		}
	}
	return nil
}

// judge is the verdict of the case's patterns on a finished run: "" when it
// has none and a person has to say.
func (c Case) judge(outcome, answer string) string {
	if len(c.Match) == 0 {
		return ""
	}
	if outcome != "done" {
		return verdictWrong
	}
	for _, m := range c.Match {
		if re, err := regexp.Compile(m); err != nil || !re.MatchString(answer) {
			return verdictWrong
		}
	}
	return verdictRight
}

func (s *store) saveCase(c Case) error {
	if err := c.check(); err != nil {
		return err
	}
	b, err := toml.Marshal(c)
	if err != nil {
		return err
	}
	return write(filepath.Join(s.dir, "cases", c.Name+".toml"), b)
}

// cases reads every case. They are edited by hand, so one that does not read
// is an error that names its file.
func (s *store) cases() ([]Case, error) {
	paths, err := filepath.Glob(filepath.Join(s.dir, "cases", "*.toml"))
	if err != nil {
		return nil, err
	}
	out := make([]Case, 0, len(paths))
	for _, p := range paths {
		b, err := os.ReadFile(p)
		if err != nil {
			return nil, err
		}
		var c Case
		if err := toml.Unmarshal(b, &c); err != nil {
			return nil, fmt.Errorf("%s: %w", p, err)
		}
		if c.Name == "" {
			c.Name = strings.TrimSuffix(filepath.Base(p), ".toml")
		}
		if err := c.check(); err != nil {
			return nil, fmt.Errorf("%s: %w", p, err)
		}
		out = append(out, c)
	}
	return out, nil
}

// ── runs ────────────────────────────────────────────────────────────────────

func (s *store) runDir(id string) string { return filepath.Join(s.dir, "runs", id) }

func (s *store) saveRun(r Run) error {
	if err := os.MkdirAll(s.runDir(r.ID), 0o700); err != nil {
		return err
	}
	return writeJSON(filepath.Join(s.runDir(r.ID), "run.json"), r)
}

func (s *store) saveTurn(id string, t *Turn) error {
	return writeJSON(filepath.Join(s.runDir(id), turnName(t.N)+".json"), t)
}

func (s *store) saveFile(id, name string, b []byte) error {
	return write(filepath.Join(s.runDir(id), name), b)
}

func (s *store) loadRun(id string) (Run, error) {
	var r Run
	if !slug.MatchString(id) {
		return r, fs.ErrNotExist
	}
	return r, readJSON(filepath.Join(s.runDir(id), "run.json"), &r)
}

func (s *store) loadTurns(id string) ([]*Turn, error) {
	paths, err := filepath.Glob(filepath.Join(s.runDir(id), "turn-*.json"))
	if err != nil {
		return nil, err
	}
	out := make([]*Turn, 0, len(paths))
	for _, p := range paths {
		t := &Turn{}
		if err := readJSON(p, t); err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, nil
}

// runs is every run, the latest first.
func (s *store) runs() ([]Run, error) {
	ents, err := os.ReadDir(filepath.Join(s.dir, "runs"))
	if err != nil {
		return nil, err
	}
	out := make([]Run, 0, len(ents))
	for _, e := range ents {
		r, err := s.loadRun(e.Name())
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	slices.SortFunc(out, func(a, b Run) int { return b.Started.Compare(a.Started) })
	return out, nil
}

// clean deletes every run and says how many. A folder that holds no run is not
// the lab's, and stays.
func (s *store) clean() (int, error) {
	paths, err := filepath.Glob(filepath.Join(s.dir, "runs", "*", "run.json"))
	if err != nil {
		return 0, err
	}
	for i, p := range paths {
		if err := os.RemoveAll(filepath.Dir(p)); err != nil {
			return i, err
		}
	}
	return len(paths), nil
}

// mark records what a person says of a run that has ended.
func (s *store) mark(id string, f func(*Run)) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, err := s.loadRun(id)
	if err != nil {
		return err
	}
	f(&r)
	return s.saveRun(r)
}

func (s *store) appendTo(path string, b []byte) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	_, err = f.Write(b)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	return err
}

func (s *store) appendJSON(id, name string, v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	return s.appendTo(filepath.Join(s.runDir(id), name), append(b, '\n'))
}

func (s *store) comments(id string) ([]Comment, error) {
	b, err := os.ReadFile(filepath.Join(s.runDir(id), "comments.jsonl"))
	if errors.Is(err, fs.ErrNotExist) {
		return []Comment{}, nil
	}
	if err != nil {
		return nil, err
	}
	out := []Comment{}
	sc := bufio.NewScanner(bytes.NewReader(b))
	sc.Buffer(nil, 1<<20)
	for sc.Scan() {
		var c Comment
		if err := json.Unmarshal(sc.Bytes(), &c); err != nil {
			return nil, fmt.Errorf("comments of %s: %w", id, err)
		}
		out = append(out, c)
	}
	return out, sc.Err()
}
