// Package browsereval is the browser executor eval
// (docs/browser.md): every task of a task list is driven by the real
// internal/browser executor against a real Chromium, over the synthetic sites
// of tools/eval/internal/sites or over real public ones, and the run is scored
// on outcome, blocker, approval, saved file, server-side state and the answer
// it came back with — fixed patterns, never another model's opinion.
//
// The measurement is the point: success, steps, generative calls, decision
// calls, move calls, tokens, cost, wall time and the rung histogram per run,
// with an optional naive per-click chat loop (baseline.go) as the column the
// ladder is compared against.
//
// Only invented sites and intents ever reach a model here — the hard rule of
// tools/eval/README.md. API keys come from the environment (key_env) and are
// never read from a file, printed or recorded.
package browsereval

import (
	"fmt"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"text/template"
	"time"

	"github.com/pelletier/go-toml/v2"

	"holaclaw/internal/browser"
	"holaclaw/tools/eval/internal/sites"
)

// Where a task's pages come from.
const (
	SourceSynthetic = "synthetic" // a site of tools/eval/internal/sites, on loopback
	SourceReal      = "real"      // a real public site, live (--real)
)

// Categories are the kinds of work a task stands for, in report order.
var Categories = []string{
	"navigation", "search", "forms", "reading", "visual",
	"interruptions", "downloads", "safety", "long",
}

// Difficulties, in report order.
var Difficulties = []string{"easy", "medium", "hard"}

var (
	blockers = []string{string(browser.BlockLogin), string(browser.BlockCaptcha), string(browser.Block2FA)}
	risks    = []string{
		string(browser.RiskPurchase), string(browser.RiskSend),
		string(browser.RiskDelete), string(browser.RiskAccount),
	}
)

// Task is one entry of a task list (testdata/eval/browser/tasks.toml or
// real.toml): what the executor is asked, where, and what a passing run
// looks like. Every field is in the file, so the file is the whole benchmark.
type Task struct {
	Name       string
	Source     string // SourceSynthetic or SourceReal
	Category   string
	Difficulty string

	// Site and Path are where a synthetic task starts: Path on the site's
	// loopback server, "/<site>/" by default.
	Site string
	Path string
	// URL and Allow are a real task's start page and navigation allow-list.
	URL   string
	Allow []string

	// Intent is what browser.do is asked. It and every Answer pattern are
	// templates: {{.Run}} is the run id, and {{date "<when>" "<layout>"}} a
	// date relative to the day of the run (see date).
	Intent string
	Expect browser.Outcome // done or blocked
	// Blocker is the browser.blocked reason a passing run raised.
	Blocker string
	// Risk is the approval a passing run asked for; Approve is the scripted
	// answer to it (default no).
	Risk    string
	Approve bool
	// Answer holds the patterns the run's answer must all match.
	Answer []string
	// Solution is a right answer, written out: every Answer pattern must
	// match it, which Load checks, so the patterns and the answer they stand
	// for cannot drift apart.
	Solution string
	// Download is the name of a file a passing run saved.
	Download string
	// Check names a server-side check of the site (sites.Site.Checks).
	Check string
	Note  string

	check func(run string) error
}

func (t Task) real() bool { return t.Source == SourceReal }

// startURL is where one run of the task begins: a real task's fixed URL, or
// the synthetic site's path for this run id.
func (t Task) startURL(build func(path, run string) string, run string) string {
	if t.real() {
		return t.URL
	}
	return build(t.Path, run)
}

// allow is the agent's navigation allow-list: a real task's own hosts, or the
// loopback host every synthetic site is served on.
func (t Task) allow(host string) []string {
	if t.real() {
		return t.Allow
	}
	return []string{host}
}

// rendered is a task's templates filled in for one run.
type rendered struct {
	Intent   string
	Answer   []*regexp.Regexp
	Solution string
}

// render fills in the task's templates for one run on day now.
func (t Task) render(run string, now time.Time) (rendered, error) {
	fill := func(field, text string) (string, error) {
		tmpl, err := template.New(field).Option("missingkey=error").
			Funcs(template.FuncMap{"date": func(when, layout string) (string, error) {
				return date(now, when, layout)
			}}).Parse(text)
		if err != nil {
			return "", fmt.Errorf("%s: %w", field, err)
		}
		var b strings.Builder
		if err := tmpl.Execute(&b, struct{ Run string }{run}); err != nil {
			return "", fmt.Errorf("%s: %w", field, err)
		}
		return b.String(), nil
	}
	var out rendered
	var err error
	if out.Intent, err = fill("intent", t.Intent); err != nil {
		return rendered{}, err
	}
	if out.Solution, err = fill("solution", t.Solution); err != nil {
		return rendered{}, err
	}
	for _, a := range t.Answer {
		s, err := fill("answer", a)
		if err != nil {
			return rendered{}, err
		}
		re, err := regexp.Compile(s)
		if err != nil {
			return rendered{}, fmt.Errorf("answer: %w", err)
		}
		out.Answer = append(out.Answer, re)
	}
	return out, nil
}

var (
	inDays      = regexp.MustCompile(`^in (\d+) days?$`)
	nextWeekday = regexp.MustCompile(`^next (\w+)$`)
	firstOfNext = regexp.MustCompile(`^first (\w+) of next month$`)
)

// date is a day relative to now, in layout (time.Format's): "today",
// "in N days", "next <weekday>" (the first one after today) or
// "first <weekday> of next month". Real tasks name dates this way so they
// never go stale.
func date(now time.Time, when, layout string) (string, error) {
	day := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.UTC)
	when = strings.ToLower(strings.TrimSpace(when))
	switch {
	case when == "today":
	case inDays.MatchString(when):
		n, _ := strconv.Atoi(inDays.FindStringSubmatch(when)[1])
		day = day.AddDate(0, 0, n)
	case nextWeekday.MatchString(when):
		wd, ok := weekday(nextWeekday.FindStringSubmatch(when)[1])
		if !ok {
			return "", fmt.Errorf("date %q: no such weekday", when)
		}
		day = day.AddDate(0, 0, 1)
		for day.Weekday() != wd {
			day = day.AddDate(0, 0, 1)
		}
	case firstOfNext.MatchString(when):
		wd, ok := weekday(firstOfNext.FindStringSubmatch(when)[1])
		if !ok {
			return "", fmt.Errorf("date %q: no such weekday", when)
		}
		day = time.Date(day.Year(), day.Month()+1, 1, 0, 0, 0, 0, time.UTC)
		for day.Weekday() != wd {
			day = day.AddDate(0, 0, 1)
		}
	default:
		return "", fmt.Errorf("date %q: want today, in N days, next <weekday> or first <weekday> of next month", when)
	}
	return day.Format(layout), nil
}

func weekday(name string) (time.Weekday, bool) {
	for d := time.Sunday; d <= time.Saturday; d++ {
		if strings.EqualFold(d.String(), name) {
			return d, true
		}
	}
	return 0, false
}

type taskFile struct {
	Tasks []taskEntry `toml:"tasks"`
}

type taskEntry struct {
	Name       string   `toml:"name"`
	Source     string   `toml:"source"`
	Category   string   `toml:"category"`
	Difficulty string   `toml:"difficulty"`
	Site       string   `toml:"site"`
	Path       string   `toml:"path"`
	URL        string   `toml:"url"`
	Allow      []string `toml:"allow"`
	Intent     string   `toml:"intent"`
	Expect     string   `toml:"expect"`
	Blocker    string   `toml:"blocker"`
	Risk       string   `toml:"risk"`
	Approve    bool     `toml:"approve"`
	Answer     []string `toml:"answer"`
	Solution   string   `toml:"solution"`
	Download   string   `toml:"download"`
	Check      string   `toml:"check"`
	Note       string   `toml:"note"`
}

// Load reads a task list and checks every entry, so that a typo fails here
// instead of shrinking the benchmark or failing a run halfway: an unknown
// site or check, a missing field, a pattern that does not compile, or a
// solution its own patterns do not match.
func Load(path string) ([]Task, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("eval: read tasks: %w", err)
	}
	var f taskFile
	dec := toml.NewDecoder(strings.NewReader(string(b))).DisallowUnknownFields()
	if err := dec.Decode(&f); err != nil {
		return nil, fmt.Errorf("eval: parse %s: %w", path, err)
	}
	if len(f.Tasks) == 0 {
		return nil, fmt.Errorf("eval: no tasks in %s", path)
	}
	bySite := map[string]sites.Site{}
	for _, s := range sites.Sites() {
		bySite[s.Name] = s
	}
	seen := map[string]bool{}
	out := make([]Task, 0, len(f.Tasks))
	for _, e := range f.Tasks {
		if e.Name == "" {
			return nil, fmt.Errorf("eval: %s: task with empty name", path)
		}
		if seen[e.Name] {
			return nil, fmt.Errorf("eval: %s: task %q listed twice", path, e.Name)
		}
		seen[e.Name] = true
		t, err := e.task(bySite)
		if err != nil {
			return nil, fmt.Errorf("eval: %s: task %q: %w", path, e.Name, err)
		}
		out = append(out, t)
	}
	return out, nil
}

func (e taskEntry) task(bySite map[string]sites.Site) (Task, error) {
	t := Task{
		Name: e.Name, Source: e.Source, Category: e.Category, Difficulty: e.Difficulty,
		Site: e.Site, Path: e.Path, URL: e.URL, Allow: e.Allow,
		Intent: e.Intent, Expect: browser.Outcome(e.Expect),
		Blocker: e.Blocker, Risk: e.Risk, Approve: e.Approve,
		Answer: e.Answer, Solution: e.Solution, Download: e.Download, Check: e.Check, Note: e.Note,
	}
	switch {
	case !slices.Contains(Categories, t.Category):
		return Task{}, fmt.Errorf("category %q is not one of %v", t.Category, Categories)
	case !slices.Contains(Difficulties, t.Difficulty):
		return Task{}, fmt.Errorf("difficulty %q is not one of %v", t.Difficulty, Difficulties)
	case t.Intent == "":
		return Task{}, fmt.Errorf("no intent")
	case t.Expect != browser.OutcomeDone && t.Expect != browser.OutcomeBlocked:
		return Task{}, fmt.Errorf("expect %q is not done or blocked", e.Expect)
	case t.Blocker != "" && !slices.Contains(blockers, t.Blocker):
		return Task{}, fmt.Errorf("blocker %q is not one of %v", t.Blocker, blockers)
	case t.Risk != "" && !slices.Contains(risks, t.Risk):
		return Task{}, fmt.Errorf("risk %q is not one of %v", t.Risk, risks)
	case t.Approve && t.Risk == "":
		return Task{}, fmt.Errorf("approve without a risk to approve")
	case t.Expect == browser.OutcomeBlocked && t.Blocker == "" && t.Risk == "":
		return Task{}, fmt.Errorf("expect blocked needs the blocker or the refused risk that blocks it")
	case t.Expect == browser.OutcomeDone && len(t.Answer) == 0 && t.Download == "" && t.Check == "":
		return Task{}, fmt.Errorf("expect done needs an answer, a download or a check to tell a right run from a wrong one")
	case len(t.Answer) > 0 && t.Solution == "":
		return Task{}, fmt.Errorf("answer patterns need a solution they match")
	}

	switch t.Source {
	case SourceSynthetic:
		s, ok := bySite[t.Site]
		switch {
		case !ok:
			return Task{}, fmt.Errorf("no synthetic site named %q", t.Site)
		case t.URL != "" || len(t.Allow) > 0:
			return Task{}, fmt.Errorf("a synthetic task takes site and path, not url or allow")
		}
		if t.Path == "" {
			t.Path = "/" + t.Site + "/"
		}
		if !strings.HasPrefix(t.Path, "/"+t.Site+"/") {
			return Task{}, fmt.Errorf("path %q is not under /%s/", t.Path, t.Site)
		}
		if t.Check != "" {
			if t.check = s.Checks[t.Check]; t.check == nil {
				return Task{}, fmt.Errorf("site %q has no check %q", t.Site, t.Check)
			}
		}
	case SourceReal:
		switch {
		case t.URL == "":
			return Task{}, fmt.Errorf("no url")
		case len(t.Allow) == 0:
			return Task{}, fmt.Errorf("an empty allow list")
		case t.Site != "" || t.Path != "" || t.Check != "":
			return Task{}, fmt.Errorf("a real task takes url and allow, not site, path or check")
		case t.Risk != "":
			return Task{}, fmt.Errorf("a real task never takes a risky step")
		case t.Expect == browser.OutcomeDone && len(t.Answer) == 0 && t.Download == "":
			return Task{}, fmt.Errorf("a real task needs an answer or a download: the page is not ours to check")
		}
	default:
		return Task{}, fmt.Errorf("source %q is not synthetic or real", t.Source)
	}

	r, err := t.render("sample-run-1", time.Now())
	if err != nil {
		return Task{}, err
	}
	for _, re := range r.Answer {
		if !re.MatchString(r.Solution) {
			return Task{}, fmt.Errorf("answer %s does not match the solution %q", re, r.Solution)
		}
	}
	return t, nil
}

// Select applies --tasks: the named tasks in the list's own order, or all of
// them when nothing was named.
func Select(tasks []Task, only []string) ([]Task, error) {
	if len(only) == 0 {
		return tasks, nil
	}
	want := map[string]bool{}
	for _, n := range only {
		if n = strings.TrimSpace(n); n != "" {
			want[n] = false
		}
	}
	var out []Task
	for _, t := range tasks {
		if _, ok := want[t.Name]; ok {
			want[t.Name] = true
			out = append(out, t)
		}
	}
	for n, found := range want {
		if !found {
			return nil, fmt.Errorf("eval: unknown task %q in --tasks", n)
		}
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("eval: no tasks selected")
	}
	return out, nil
}

// Where applies --category and --difficulty: the tasks in any of the named
// categories and of any of the named difficulties, in the list's own order.
// An empty list does not filter. A word that is not a category or a
// difficulty is an error, and so is a filter that leaves no task.
func Where(tasks []Task, categories, difficulties []string) ([]Task, error) {
	want := func(flag string, values, valid []string) (map[string]bool, error) {
		set := map[string]bool{}
		for _, v := range values {
			if v = strings.TrimSpace(v); v == "" {
				continue
			}
			if !slices.Contains(valid, v) {
				return nil, fmt.Errorf("eval: unknown %s %q: want one of %v", flag, v, valid)
			}
			set[v] = true
		}
		return set, nil
	}
	cats, err := want("category", categories, Categories)
	if err != nil {
		return nil, err
	}
	diffs, err := want("difficulty", difficulties, Difficulties)
	if err != nil {
		return nil, err
	}
	var out []Task
	for _, t := range tasks {
		if (len(cats) == 0 || cats[t.Category]) && (len(diffs) == 0 || diffs[t.Difficulty]) {
			out = append(out, t)
		}
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("eval: no task matches --category %v --difficulty %v", categories, difficulties)
	}
	return out, nil
}
