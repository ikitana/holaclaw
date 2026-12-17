package browsereval

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"slices"
	"sort"
	"strings"
	"text/tabwriter"
	"time"

	"holaclaw/internal/provider"
)

// The report: a model × task matrix first, because the question is "which
// model can browse", then the per-task medians, because the second question is
// what a task costs, then the same numbers by category and by difficulty.
// --json writes everything, every run included, and --compare reads such a
// file back to show what changed.

// ModelSummary aggregates one column of the matrix.
type ModelSummary struct {
	Model   string `json:"model"`
	Runs    int    `json:"runs"`
	Passed  int    `json:"passed"`
	Failed  int    `json:"failed"`
	Errors  int    `json:"errors"`
	Skipped int    `json:"skipped"`
	// Medians over this model's scored runs.
	Steps        int `json:"median_steps"`
	Calls        int `json:"median_calls"`
	PromptTokens int `json:"median_prompt_tokens"`
	// PeakMovePrompt is the largest prompt any one move call sent, over every
	// run: the ceiling a context window has to hold, so a maximum, not a median.
	PeakMovePrompt int              `json:"peak_move_prompt_tokens"`
	CachedTokens   int              `json:"median_cached_tokens"`
	Took           time.Duration    `json:"median_took_ns"`
	TotalCost      provider.NanoUSD `json:"total_cost_nanousd"`
	// Rungs sums the ladder histogram over this model's runs.
	Rungs [8]int `json:"rungs"`
	Skip  string `json:"skip,omitempty"`
}

// TaskSummary aggregates one row of the medians table, over every model.
type TaskSummary struct {
	Task           string           `json:"task"`
	Source         string           `json:"source"`
	Category       string           `json:"category"`
	Difficulty     string           `json:"difficulty"`
	Expect         string           `json:"expect"`
	Runs           int              `json:"runs"`
	Passed         int              `json:"passed"`
	Steps          int              `json:"median_steps"`
	Generative     int              `json:"median_generative_calls"`
	Decisions      int              `json:"median_decision_calls"`
	MoveCalls      int              `json:"median_move_calls"`
	PromptTokens   int              `json:"median_prompt_tokens"`
	OutputTokens   int              `json:"median_output_tokens"`
	PeakMovePrompt int              `json:"peak_move_prompt_tokens"`
	CachedTokens   int              `json:"median_cached_tokens"`
	Took           time.Duration    `json:"median_took_ns"`
	MoveTook       time.Duration    `json:"median_move_took_ns"`
	Cost           provider.NanoUSD `json:"total_cost_nanousd"`
}

// Stats is what a set of runs adds up to: the numbers the group tables and
// --compare print. Runs and Passed count the scored runs only, the ones with
// a verdict; Cost counts every run.
type Stats struct {
	Runs   int              `json:"runs"`
	Passed int              `json:"passed"`
	Moves  int              `json:"median_move_calls"`
	Peak   int              `json:"peak_move_prompt_tokens"`
	Cached int              `json:"median_cached_tokens"`
	Cost   provider.NanoUSD `json:"total_cost_nanousd"`
}

// GroupSummary is one model's runs of one source, grouped By category or by
// difficulty.
type GroupSummary struct {
	Model  string `json:"model"`
	Source string `json:"source"`
	By     string `json:"by"` // category | difficulty
	Key    string `json:"key"`
	Stats
}

// Report is everything one evaluation produced.
type Report struct {
	Mode    string         `json:"mode"`
	When    time.Time      `json:"when"`
	Browser string         `json:"browser,omitempty"`
	Results []RunResult    `json:"results"`
	Models  []ModelSummary `json:"models"`
	Tasks   []TaskSummary  `json:"tasks"`
	Groups  []GroupSummary `json:"groups"`
}

// Failed counts runs whose verdict did not hold. It is the CI gate.
func (r Report) Failed() int { return r.count(StatusFail) }

// Errors counts runs that produced no verdict at all.
func (r Report) Errors() int { return r.count(StatusError) }

// Skipped counts runs with no key, no recording, or a drifted one.
func (r Report) Skipped() int { return r.count(StatusSkip) }

func (r Report) count(s Status) int {
	n := 0
	for _, res := range r.Results {
		if res.Status == s {
			n++
		}
	}
	return n
}

// TotalCost sums the decision-model spend of every run.
func (r Report) TotalCost() provider.NanoUSD {
	var sum provider.NanoUSD
	for _, res := range r.Results {
		sum += res.Metrics.Cost
	}
	return sum
}

// ReadJSON reads a report --json wrote, for --compare.
func ReadJSON(path string) (Report, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return Report{}, fmt.Errorf("eval: read report: %w", err)
	}
	var r Report
	if err := json.Unmarshal(b, &r); err != nil {
		return Report{}, fmt.Errorf("eval: parse report %s: %w", path, err)
	}
	return r, nil
}

// summarise computes one row per target, in the order they were configured.
func summarise(targets []Target, results []RunResult) []ModelSummary {
	index := map[string]int{}
	out := make([]ModelSummary, 0, len(targets))
	for _, t := range targets {
		index[t.Label] = len(out)
		out = append(out, ModelSummary{Model: t.Label, Skip: t.Skip})
	}
	steps := make([][]int, len(out))
	calls := make([][]int, len(out))
	prompt := make([][]int, len(out))
	cached := make([][]int, len(out))
	took := make([][]time.Duration, len(out))

	for _, res := range results {
		i, ok := index[res.Model]
		if !ok {
			continue
		}
		s := &out[i]
		s.Runs++
		s.TotalCost += res.Metrics.Cost
		switch res.Status {
		case StatusSkip:
			s.Skipped++
			continue
		case StatusError:
			s.Errors++
			continue
		case StatusPass:
			s.Passed++
		case StatusFail:
			s.Failed++
		}
		for r, n := range res.Metrics.Rungs {
			s.Rungs[r] += n
		}
		steps[i] = append(steps[i], res.Metrics.Steps)
		calls[i] = append(calls[i], res.Metrics.Calls())
		prompt[i] = append(prompt[i], res.Metrics.PromptTokens)
		cached[i] = append(cached[i], res.Metrics.CachedTokens)
		took[i] = append(took[i], res.Metrics.Took)
		s.PeakMovePrompt = max(s.PeakMovePrompt, res.Metrics.PeakMovePrompt)
	}
	for i := range out {
		out[i].Steps = medianInt(steps[i])
		out[i].Calls = medianInt(calls[i])
		out[i].PromptTokens = medianInt(prompt[i])
		out[i].CachedTokens = medianInt(cached[i])
		out[i].Took = medianDuration(took[i])
	}
	return out
}

// taskSummaries computes the per-task medians over every model.
func taskSummaries(tasks []Task, results []RunResult) []TaskSummary {
	index := map[string]int{}
	out := make([]TaskSummary, 0, len(tasks))
	for _, t := range tasks {
		index[t.Name] = len(out)
		out = append(out, TaskSummary{
			Task: t.Name, Source: t.Source, Category: t.Category, Difficulty: t.Difficulty,
			Expect: string(t.Expect),
		})
	}
	var (
		steps  = make([][]int, len(out))
		gen    = make([][]int, len(out))
		dec    = make([][]int, len(out))
		moves  = make([][]int, len(out))
		prompt = make([][]int, len(out))
		output = make([][]int, len(out))
		cached = make([][]int, len(out))
		took   = make([][]time.Duration, len(out))
		plan   = make([][]time.Duration, len(out))
	)
	for _, res := range results {
		i, ok := index[res.Task]
		if !ok {
			continue
		}
		t := &out[i]
		t.Cost += res.Metrics.Cost
		if !scored(res) {
			continue
		}
		t.Runs++
		if res.Status == StatusPass {
			t.Passed++
		}
		m := res.Metrics
		steps[i] = append(steps[i], m.Steps)
		gen[i] = append(gen[i], m.GenerativeCalls)
		dec[i] = append(dec[i], m.DecisionCalls)
		moves[i] = append(moves[i], m.MoveCalls)
		prompt[i] = append(prompt[i], m.PromptTokens)
		output[i] = append(output[i], m.OutputTokens)
		cached[i] = append(cached[i], m.CachedTokens)
		t.PeakMovePrompt = max(t.PeakMovePrompt, m.PeakMovePrompt)
		took[i] = append(took[i], m.Took)
		plan[i] = append(plan[i], m.MoveTook)
	}
	for i := range out {
		out[i].Steps = medianInt(steps[i])
		out[i].Generative = medianInt(gen[i])
		out[i].Decisions = medianInt(dec[i])
		out[i].MoveCalls = medianInt(moves[i])
		out[i].PromptTokens = medianInt(prompt[i])
		out[i].OutputTokens = medianInt(output[i])
		out[i].CachedTokens = medianInt(cached[i])
		out[i].Took = medianDuration(took[i])
		out[i].MoveTook = medianDuration(plan[i])
	}
	return out
}

func scored(res RunResult) bool { return res.Status == StatusPass || res.Status == StatusFail }

// statsOf adds up a set of runs.
func statsOf(results []RunResult) Stats {
	var s Stats
	var moves, cached []int
	for _, res := range results {
		s.Cost += res.Metrics.Cost
		if !scored(res) {
			continue
		}
		s.Runs++
		if res.Status == StatusPass {
			s.Passed++
		}
		moves = append(moves, res.Metrics.MoveCalls)
		cached = append(cached, res.Metrics.CachedTokens)
		s.Peak = max(s.Peak, res.Metrics.PeakMovePrompt)
	}
	s.Moves, s.Cached = medianInt(moves), medianInt(cached)
	return s
}

// groups computes the category and difficulty tables: per model, per source,
// in the order of Categories and Difficulties, skipping empty groups.
func groups(targets []Target, results []RunResult) []GroupSummary {
	var out []GroupSummary
	for _, t := range targets {
		for _, source := range []string{SourceSynthetic, SourceReal} {
			for _, by := range []string{"category", "difficulty"} {
				keys := Categories
				if by == "difficulty" {
					keys = Difficulties
				}
				for _, key := range keys {
					var in []RunResult
					for _, res := range results {
						if res.Model == t.Label && res.Source == source && groupKey(res, by) == key {
							in = append(in, res)
						}
					}
					if len(in) > 0 {
						out = append(out, GroupSummary{Model: t.Label, Source: source, By: by, Key: key, Stats: statsOf(in)})
					}
				}
			}
		}
	}
	return out
}

func groupKey(res RunResult, by string) string {
	if by == "difficulty" {
		return res.Difficulty
	}
	return res.Category
}

// Delta is one row of --compare: the same model's runs of one task, category
// or difficulty in an earlier report (Old) and in this one (New). A side
// without such runs is nil.
type Delta struct {
	Level  string `json:"level"` // task | category | difficulty
	Model  string `json:"model"`
	Source string `json:"source"`
	Key    string `json:"key"`
	Old    *Stats `json:"old,omitempty"`
	New    *Stats `json:"new,omitempty"`
}

// Compare lines up an earlier report against this one, by model and task,
// category and difficulty. Rows follow this report's order, then the earlier
// one's rows it no longer has.
func Compare(old, cur Report) []Delta {
	type key struct{ level, model, source, key string }
	var order []key
	sides := map[key]*[2][]RunResult{}
	add := func(side int, results []RunResult) {
		for _, res := range results {
			for _, k := range []key{
				{"task", res.Model, res.Source, res.Task},
				{"category", res.Model, res.Source, res.Category},
				{"difficulty", res.Model, res.Source, res.Difficulty},
			} {
				if k.key == "" {
					continue // a report from before tasks had a category
				}
				if sides[k] == nil {
					sides[k] = &[2][]RunResult{}
					order = append(order, k)
				}
				sides[k][side] = append(sides[k][side], res)
			}
		}
	}
	add(1, cur.Results)
	add(0, old.Results)

	levels := []string{"task", "category", "difficulty"}
	sort.SliceStable(order, func(i, j int) bool {
		return slices.Index(levels, order[i].level) < slices.Index(levels, order[j].level)
	})
	out := make([]Delta, 0, len(order))
	for _, k := range order {
		d := Delta{Level: k.level, Model: k.model, Source: k.source, Key: k.key}
		if rs := sides[k][0]; len(rs) > 0 {
			s := statsOf(rs)
			d.Old = &s
		}
		if rs := sides[k][1]; len(rs) > 0 {
			s := statsOf(rs)
			d.New = &s
		}
		out = append(out, d)
	}
	return out
}

// WriteTable prints the matrix, the per-task medians, the category and
// difficulty tables, and then every failed run's reasons.
func WriteTable(w io.Writer, r Report) {
	tw := tabwriter.NewWriter(w, 2, 4, 2, ' ', 0)
	header := []string{"model"}
	for _, t := range r.Tasks {
		header = append(header, t.Task)
	}
	_, _ = fmt.Fprintln(tw, strings.Join(header, "\t"))
	for _, m := range r.Models {
		row := []string{m.Model}
		for _, t := range r.Tasks {
			row = append(row, cell(r.Results, m.Model, t.Task))
		}
		_, _ = fmt.Fprintln(tw, strings.Join(row, "\t"))
	}
	_ = tw.Flush()
	_, _ = fmt.Fprintf(w, "\n✓ every run's verdict held, ✗ one did not, ! error, - skipped; "+
		"then median steps/model calls. mode %s", r.Mode)
	if r.Browser != "" {
		_, _ = fmt.Fprintf(w, ", %s", r.Browser)
	}
	_, _ = fmt.Fprintf(w, ". total cost $%s\n\n", r.TotalCost().Decimal().StringFixed(4))

	tw = tabwriter.NewWriter(w, 2, 4, 2, ' ', 0)
	_, _ = fmt.Fprintln(tw, "model\tpassed\tsteps\tcalls\tprompt\tpeak\tcached\ttime\tcost\terrors\tskipped")
	for _, m := range r.Models {
		if m.Skip != "" && m.Passed+m.Failed == 0 {
			_, _ = fmt.Fprintf(tw, "%s\tskip: %s\t\t\t\t\t\t\t\t\t\n", m.Model, m.Skip)
			continue
		}
		_, _ = fmt.Fprintf(tw, "%s\t%d/%d\t%d\t%d\t%d\t%d\t%d\t%s\t$%s\t%d\t%d\n",
			m.Model, m.Passed, m.Passed+m.Failed, m.Steps, m.Calls, m.PromptTokens, m.PeakMovePrompt,
			m.CachedTokens, secs(m.Took), dollars(m.TotalCost), m.Errors, m.Skipped)
	}
	_ = tw.Flush()

	_, _ = fmt.Fprintln(w, "\nper task (medians over every model):")
	tw = tabwriter.NewWriter(w, 2, 4, 2, ' ', 0)
	_, _ = fmt.Fprintln(tw, "task\tcategory\tdifficulty\tpassed\tsteps\tgen\tdecide\tmoves\tprompt\tpeak\tcached\toutput\tmove\ttime\tcost")
	for _, t := range r.Tasks {
		_, _ = fmt.Fprintf(tw, "%s\t%s\t%s\t%d/%d\t%d\t%d\t%d\t%d\t%d\t%d\t%d\t%d\t%s\t%s\t$%s\n",
			t.Task, t.Category, t.Difficulty, t.Passed, t.Runs, t.Steps, t.Generative, t.Decisions,
			t.MoveCalls, t.PromptTokens, t.PeakMovePrompt, t.CachedTokens, t.OutputTokens,
			secs(t.MoveTook), secs(t.Took), dollars(t.Cost))
	}
	_ = tw.Flush()

	for _, g := range groupTables(r.Groups) {
		_, _ = fmt.Fprintf(w, "\nby %s (%s):\n", g.by, g.source)
		tw = tabwriter.NewWriter(w, 2, 4, 2, ' ', 0)
		_, _ = fmt.Fprintf(tw, "%s\tmodel\tpassed\tmoves\tpeak\tcached\tcost\n", g.by)
		for _, s := range g.rows {
			_, _ = fmt.Fprintf(tw, "%s\t%s\t%d/%d\t%d\t%d\t%d\t$%s\n",
				s.Key, s.Model, s.Passed, s.Runs, s.Moves, s.Peak, s.Cached, dollars(s.Cost))
		}
		_ = tw.Flush()
	}

	if rungs := rungLine(r.Models); rungs != "" {
		_, _ = fmt.Fprintf(w, "\nrungs (summed): %s\n", rungs)
	}

	var fails, errs, skips []string
	for _, res := range r.Results {
		switch res.Status {
		case StatusFail:
			fails = append(fails, fmt.Sprintf("  %s / %s run %d: %s%s",
				res.Model, res.Task, res.Run, strings.Join(res.Verdict.Reasons, "; "), said(res)))
		case StatusError:
			errs = append(errs, fmt.Sprintf("  %s / %s run %d: %s", res.Model, res.Task, res.Run, indent(res.Error)))
		case StatusSkip:
			skips = append(skips, fmt.Sprintf("  %s / %s run %d: %s", res.Model, res.Task, res.Run, res.Error))
		case StatusPass:
		}
	}
	section(w, "failed verdicts", fails)
	section(w, "errors", errs)
	section(w, "skipped", skips)
}

// groupTable is one printed table: the groups of one source, by one key.
type groupTable struct {
	by, source string
	rows       []GroupSummary
}

// groupTables splits the groups into tables, synthetic before real and
// category before difficulty, each sorted by key and then by model.
func groupTables(gs []GroupSummary) []groupTable {
	var out []groupTable
	for _, source := range []string{SourceSynthetic, SourceReal} {
		for _, by := range []string{"category", "difficulty"} {
			keys := Categories
			if by == "difficulty" {
				keys = Difficulties
			}
			t := groupTable{by: by, source: source}
			for _, key := range keys {
				for _, g := range gs {
					if g.Source == source && g.By == by && g.Key == key {
						t.rows = append(t.rows, g)
					}
				}
			}
			if len(t.rows) > 0 {
				out = append(out, t)
			}
		}
	}
	return out
}

// WriteCompare prints the --compare rows against the report read from
// against.
func WriteCompare(w io.Writer, against string, ds []Delta) {
	_, _ = fmt.Fprintf(w, "\ncompared with %s (before → now):\n", against)
	tw := tabwriter.NewWriter(w, 2, 4, 2, ' ', 0)
	_, _ = fmt.Fprintln(tw, "level\tmodel\tkey\tpassed\tcost\tmoves\tpeak")
	for _, d := range ds {
		_, _ = fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\t%s\n", d.Level, d.Model, deltaKey(d), deltaCells(d)[0],
			deltaCells(d)[1], deltaCells(d)[2], deltaCells(d)[3])
	}
	_ = tw.Flush()
}

func deltaKey(d Delta) string {
	if d.Level == "task" {
		return d.Key
	}
	return d.Key + " (" + d.Source + ")"
}

// deltaCells renders a Delta's passed, cost, moves and peak as "before → now",
// "-" on a side without runs.
func deltaCells(d Delta) [4]string {
	side := func(s *Stats) [4]string {
		if s == nil {
			return [4]string{"-", "-", "-", "-"}
		}
		return [4]string{
			fmt.Sprintf("%d/%d", s.Passed, s.Runs), "$" + dollars(s.Cost),
			fmt.Sprint(s.Moves), fmt.Sprint(s.Peak),
		}
	}
	o, n := side(d.Old), side(d.New)
	var out [4]string
	for i := range out {
		out[i] = o[i] + " → " + n[i]
	}
	return out
}

// WriteMarkdown writes the summary that is pasted into an issue: the models,
// the category and difficulty tables, every task, and the --compare rows
// when there are any.
func WriteMarkdown(w io.Writer, r Report, against string, ds []Delta) {
	_, _ = fmt.Fprintf(w, "### Browser benchmark\n\nMode %s", r.Mode)
	if r.Browser != "" {
		_, _ = fmt.Fprintf(w, ", %s", r.Browser)
	}
	_, _ = fmt.Fprintf(w, ", %s. Total cost $%s. `peak` is the largest move-call prompt in tokens, "+
		"`cached` the median of the prompt tokens read from a cache.\n\n",
		r.When.Format("2006-01-02"), dollars(r.TotalCost()))

	_, _ = fmt.Fprintln(w, "| Model | Passed | Calls | Peak | Cached | Time | Cost | Errors | Skipped |")
	_, _ = fmt.Fprintln(w, "|---|---|---|---|---|---|---|---|---|")
	for _, m := range r.Models {
		_, _ = fmt.Fprintf(w, "| `%s` | %d/%d | %d | %d | %d | %s | $%s | %d | %d |\n",
			m.Model, m.Passed, m.Passed+m.Failed, m.Calls, m.PeakMovePrompt, m.CachedTokens,
			secs(m.Took), dollars(m.TotalCost), m.Errors, m.Skipped)
	}

	for _, g := range groupTables(r.Groups) {
		_, _ = fmt.Fprintf(w, "\n#### By %s (%s)\n\n", g.by, g.source)
		_, _ = fmt.Fprintf(w, "| %s | Model | Passed | Moves | Peak | Cached | Cost |\n", titleCase(g.by))
		_, _ = fmt.Fprintln(w, "|---|---|---|---|---|---|---|")
		for _, s := range g.rows {
			_, _ = fmt.Fprintf(w, "| %s | `%s` | %d/%d | %d | %d | %d | $%s |\n",
				s.Key, s.Model, s.Passed, s.Runs, s.Moves, s.Peak, s.Cached, dollars(s.Cost))
		}
	}

	_, _ = fmt.Fprint(w, "\n#### By task\n\n| Task | Category | Difficulty | Model | Passed | Moves | Peak | Cost | Why it failed |\n")
	_, _ = fmt.Fprintln(w, "|---|---|---|---|---|---|---|---|---|")
	for _, t := range r.Tasks {
		for _, m := range r.Models {
			var in []RunResult
			var why []string
			for _, res := range r.Results {
				if res.Model == m.Model && res.Task == t.Task {
					in = append(in, res)
					switch res.Status {
					case StatusFail:
						why = append(why, strings.Join(res.Verdict.Reasons, "; "))
					case StatusError:
						why = append(why, firstLine(res.Error))
					case StatusPass, StatusSkip:
					}
				}
			}
			if len(in) == 0 {
				continue
			}
			s := statsOf(in)
			_, _ = fmt.Fprintf(w, "| %s | %s | %s | `%s` | %d/%d | %d | %d | $%s | %s |\n",
				t.Task, t.Category, t.Difficulty, m.Model, s.Passed, s.Runs, s.Moves, s.Peak,
				dollars(s.Cost), strings.ReplaceAll(strings.Join(slices.Compact(why), " / "), "|", `\|`))
		}
	}

	if len(ds) == 0 {
		return
	}
	_, _ = fmt.Fprintf(w, "\n#### Compared with `%s` (before → now)\n\n", against)
	_, _ = fmt.Fprintln(w, "| Level | Model | Key | Passed | Cost | Moves | Peak |")
	_, _ = fmt.Fprintln(w, "|---|---|---|---|---|---|---|")
	for _, d := range ds {
		c := deltaCells(d)
		_, _ = fmt.Fprintf(w, "| %s | `%s` | %s | %s | %s | %s | %s |\n", d.Level, d.Model, deltaKey(d), c[0], c[1], c[2], c[3])
	}
}

func titleCase(s string) string { return strings.ToUpper(s[:1]) + s[1:] }

// WriteJSON writes the machine-readable report.
func WriteJSON(w io.Writer, r Report) error {
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	if err := enc.Encode(r); err != nil {
		return fmt.Errorf("eval: write json report: %w", err)
	}
	return nil
}

// progressLine is one finished run, for Options.Progress: where the evaluation
// is, the verdict, and the numbers this work watches, then why a run that did
// not pass failed.
func progressLine(res RunResult, n, total int) string {
	m := res.Metrics
	s := fmt.Sprintf("[%d/%d] %s / %s run %d: %s · %s · %d moves · peak %d tok · $%s",
		n, total, res.Model, res.Task, res.Run, res.Status, secs(m.Took), m.MoveCalls,
		m.PeakMovePrompt, dollars(m.Cost))
	switch res.Status {
	case StatusFail:
		s += " — " + strings.Join(res.Verdict.Reasons, "; ") + said(res)
	case StatusError, StatusSkip:
		s += " — " + firstLine(res.Error)
	case StatusPass:
	}
	return s
}

func firstLine(s string) string { return strings.SplitN(s, "\n", 2)[0] }

// said is what a failed run answered, or else its notes on why it stopped,
// on one line and cut short: what its verdict is read against.
func said(res RunResult) string {
	label, text := "answer", res.Answer
	if text == "" {
		label, text = "notes", res.Notes
	}
	text = strings.Join(strings.Fields(text), " ")
	if text == "" {
		return ""
	}
	if r := []rune(text); len(r) > 200 {
		text = string(r[:200]) + "…"
	}
	return fmt.Sprintf(" · %s: %q", label, text)
}

// cell is one model × task square: the mark, then median steps and calls.
func cell(results []RunResult, model, task string) string {
	var (
		pass, fail, errs, skip int
		steps, calls           []int
	)
	for _, res := range results {
		if res.Model != model || res.Task != task {
			continue
		}
		switch res.Status {
		case StatusPass:
			pass++
		case StatusFail:
			fail++
		case StatusError:
			errs++
		case StatusSkip:
			skip++
		}
		if scored(res) {
			steps = append(steps, res.Metrics.Steps)
			calls = append(calls, res.Metrics.Calls())
		}
	}
	switch {
	case pass+fail == 0 && errs > 0:
		return "!"
	case pass+fail == 0 && skip > 0:
		return "-"
	case pass+fail == 0:
		return ""
	}
	mark := "✓"
	if fail > 0 {
		mark = "✗"
	}
	if pass+fail > 1 {
		mark = fmt.Sprintf("%s %d/%d", mark, pass, pass+fail)
	}
	return fmt.Sprintf("%s %ds/%dc", mark, medianInt(steps), medianInt(calls))
}

// rungLine renders the summed ladder histogram, the metric nobody else
// publishes.
func rungLine(models []ModelSummary) string {
	names := map[int]string{2: "move", 3: "choice", 5: "vision", 6: "person", 7: "failure"}
	var total [8]int
	for _, m := range models {
		for i, n := range m.Rungs {
			total[i] += n
		}
	}
	var parts []string
	for i := 2; i < len(total); i++ {
		if total[i] > 0 {
			parts = append(parts, fmt.Sprintf("%s %d", names[i], total[i]))
		}
	}
	return strings.Join(parts, ", ")
}

func section(w io.Writer, title string, lines []string) {
	if len(lines) == 0 {
		return
	}
	_, _ = fmt.Fprintf(w, "\n%s (%d):\n%s\n", title, len(lines), strings.Join(lines, "\n"))
}

// medianInt is the upper median of v (nearest rank), 0 for no samples.
func medianInt(v []int) int {
	if len(v) == 0 {
		return 0
	}
	s := append([]int(nil), v...)
	sort.Ints(s)
	return s[len(s)/2]
}

func medianDuration(v []time.Duration) time.Duration {
	if len(v) == 0 {
		return 0
	}
	s := append([]time.Duration(nil), v...)
	sort.Slice(s, func(i, j int) bool { return s[i] < s[j] })
	return s[len(s)/2]
}

func secs(d time.Duration) string {
	if d == 0 {
		return "-"
	}
	return fmt.Sprintf("%.1fs", d.Seconds())
}

func dollars(n provider.NanoUSD) string { return n.Decimal().StringFixed(4) }

func indent(s string) string {
	return strings.ReplaceAll(strings.TrimRight(s, "\n"), "\n", "\n    ")
}
