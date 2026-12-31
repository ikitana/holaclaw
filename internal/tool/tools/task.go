package tools

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"holaclaw/internal/provider"
	"holaclaw/internal/tool"
)

// Tasks schedules, lists, pauses, resumes and deletes detached runs.
// internal/task implements it; the narrow shape keeps this package free of the
// task service.
//
// Everything that decides who the task acts for — the agent, the delivery
// target, the user — is read from the Call, not from these arguments, and a
// task carries no grants: inside its runs every `ask` decision is a deny
// (docs/security.md). The model supplies a label, a prompt and a time; an
// empty cron and a zero time mean "run it now". To pause, resume
// or delete it supplies the task id, and the Call says whose tasks it may act
// on and list.
type Tasks interface {
	CreateFromTool(ctx context.Context, c tool.Call, name, prompt, cron string, at time.Time) (id string, next time.Time, err error)
	ListFromTool(ctx context.Context, c tool.Call) ([]TaskInfo, error)
	PauseFromTool(ctx context.Context, c tool.Call, id string) error
	ResumeFromTool(ctx context.Context, c tool.Call, id string) error
	DeleteFromTool(ctx context.Context, c tool.Call, id string) error
}

// TaskInfo is what task.list tells the model about one active or paused task.
// Cron is empty for a task that runs once, and Next is zero when no run is
// armed, as in a paused task.
type TaskInfo struct {
	ID, Name, Prompt, Cron string
	Next                   time.Time
	Paused                 bool
}

// maxInMinutes bounds the convenience form at a year, the same as the service.
const maxInMinutes = 365 * 24 * 60

// maxListedPrompt is how much of a task's prompt task.list shows: enough to
// tell the tasks apart.
const maxListedPrompt = 80

// RegisterTask adds task.create, task.list, task.pause, task.resume and
// task.delete.
func RegisterTask(r *tool.Registry, s Tasks) error {
	if s == nil {
		return errors.New("tools: RegisterTask needs a task service")
	}
	for _, t := range []tool.Tool{
		&taskCreate{tasks: s}, &taskList{tasks: s},
		&taskAction{
			name: "task.pause", done: "paused", do: s.PauseFromTool,
			description: "Pause a recurring task that you scheduled. " +
				"The task does not run until you use task.resume. " +
				"You cannot pause a task that runs one time. " +
				"To stop that task, use task.delete. ",
		},
		&taskAction{
			name: "task.resume", done: "resumed", do: s.ResumeFromTool,
			description: "Resume a paused task that you scheduled. " +
				"The task runs again at its next scheduled time. " +
				"It does not do the runs that it missed during the pause. ",
		},
		&taskAction{
			name: "task.delete", done: "deleted", do: s.DeleteFromTool,
			description: "Delete a task that you scheduled. " +
				"The task does not run again, and you cannot restore it. " +
				"To stop a recurring task for some time, use task.pause. ",
		},
	} {
		if err := r.Register(t); err != nil {
			return err
		}
	}
	return nil
}

type taskCreate struct{ tasks Tasks }

func (*taskCreate) Spec() provider.ToolSpec {
	return provider.ToolSpec{
		Name: "task.create",
		Description: "Schedule a prompt to run later. " +
			"The task sends its reply to this conversation. " +
			"Set a maximum of one of cron, at and in_minutes. " +
			"cron repeats the task and has five fields in server time. " +
			"at runs the task one time at an RFC 3339 time with a UTC offset. " +
			"in_minutes runs the task one time after that number of minutes. " +
			"The default is to run the task now.",
		Parameters: object{
			Properties: map[string]prop{
				"prompt":     {Type: tString},
				"name":       {Type: tString},
				"cron":       {Type: tString},
				"at":         {Type: tString},
				"in_minutes": {Type: tInteger},
			},
			Required: []string{"prompt"},
		}.raw(),
	}
}

func (*taskCreate) Risk() tool.Risk { return tool.RiskWrite }

type taskArgs struct {
	Name      string `json:"name"`
	Prompt    string `json:"prompt"`
	Cron      string `json:"cron"`
	At        string `json:"at"`
	InMinutes int    `json:"in_minutes"`
}

func (t *taskCreate) Run(ctx context.Context, c tool.Call) (tool.Result, error) {
	var a taskArgs
	if err := decodeArgs(c.Args, &a); err != nil {
		return errf("task.create: arguments must be a JSON object: %v", err), nil
	}
	a.Cron = strings.TrimSpace(a.Cron)
	at, res, ok := scheduleTime(a)
	if !ok {
		return res, nil
	}
	id, next, err := t.tasks.CreateFromTool(ctx, c, a.Name, a.Prompt, a.Cron, at)
	if err != nil {
		return errf("task.create: %v", err), nil
	}
	return tool.Result{Text: fmt.Sprintf("scheduled task %s: next run %s",
		id, next.In(time.Local).Format(time.RFC3339))}, nil
}

// atLayouts are the spellings of `at`. Each names its zone: several people in
// different zones can share one daemon, so a time with none is refused
// instead of being read in the daemon's.
var atLayouts = []string{time.RFC3339, "2006-01-02T15:04Z07:00"}

// parseAt reads `at`, which must carry a UTC offset or `Z`.
func parseAt(s string) (time.Time, bool) {
	for _, layout := range atLayouts {
		if at, err := time.Parse(layout, s); err == nil {
			return at, true
		}
	}
	return time.Time{}, false
}

// scheduleTime turns the two one-shot spellings into one instant and enforces
// that exactly one schedule form was given.
func scheduleTime(a taskArgs) (time.Time, tool.Result, bool) {
	given := 0
	for _, on := range []bool{a.Cron != "", strings.TrimSpace(a.At) != "", a.InMinutes != 0} {
		if on {
			given++
		}
	}
	if given > 1 {
		return time.Time{}, errf("task.create: give at most one of cron, at, in_minutes"), false
	}
	switch {
	case strings.TrimSpace(a.At) != "":
		at, ok := parseAt(strings.TrimSpace(a.At))
		if !ok {
			return time.Time{}, errf("task.create: at must be a time with a UTC offset, like 2026-01-31T09:00+01:00"), false
		}
		return at.UTC(), tool.Result{}, true
	case a.InMinutes != 0:
		if a.InMinutes < 1 || a.InMinutes > maxInMinutes {
			return time.Time{}, errf("task.create: in_minutes must be between 1 and %d", maxInMinutes), false
		}
		return time.Now().UTC().Add(time.Duration(a.InMinutes) * time.Minute), tool.Result{}, true
	}
	return time.Time{}, tool.Result{}, true
}

type taskList struct{ tasks Tasks }

func (*taskList) Spec() provider.ToolSpec {
	return provider.ToolSpec{
		Name: "task.list",
		Description: "List the active and paused tasks that you scheduled. " +
			"Each line shows the id, the next run and the start of the prompt of one task. " +
			"If the task has a name or a cron expression, the line shows them also. " +
			"The line of a paused task shows the word paused and no next run.",
		Parameters: object{}.raw(),
	}
}

func (*taskList) Risk() tool.Risk { return tool.RiskRead }

func (t *taskList) Run(ctx context.Context, c tool.Call) (tool.Result, error) {
	list, err := t.tasks.ListFromTool(ctx, c)
	if err != nil {
		return errf("task.list: %v", err), nil
	}
	if len(list) == 0 {
		return tool.Result{Text: "no active or paused tasks"}, nil
	}
	var b strings.Builder
	for _, i := range list {
		b.WriteString(i.ID)
		if i.Name != "" {
			fmt.Fprintf(&b, " %q", i.Name)
		}
		if i.Cron != "" {
			b.WriteString(" cron " + i.Cron)
		}
		if i.Paused {
			b.WriteString(" paused")
		}
		if !i.Next.IsZero() {
			b.WriteString(" next run " + i.Next.In(time.Local).Format(time.RFC3339))
		}
		b.WriteString(": " + listedPrompt(i.Prompt) + "\n")
	}
	return tool.Result{Text: strings.TrimSuffix(b.String(), "\n")}, nil
}

// listedPrompt folds a prompt onto one line and cuts it to maxListedPrompt
// bytes, on a rune boundary.
func listedPrompt(p string) string {
	p = strings.Join(strings.Fields(p), " ")
	if len(p) <= maxListedPrompt {
		return p
	}
	cut := maxListedPrompt
	for cut > 0 && !utf8.RuneStart(p[cut]) {
		cut--
	}
	return p[:cut] + "…"
}

// taskAction is a tool that takes the id of one task and does one thing to it:
// task.pause, task.resume or task.delete.
type taskAction struct {
	name string
	// description ends where the text about the id starts.
	description string
	// done is the action in the result: "paused task <id>".
	done string
	do   func(ctx context.Context, c tool.Call, id string) error
}

func (t *taskAction) Spec() provider.ToolSpec {
	return provider.ToolSpec{
		Name: t.name,
		Description: t.description +
			"id is the id of the task. " +
			"task.create and task.list show this id.",
		Parameters: object{
			Properties: map[string]prop{"id": {Type: tString}},
			Required:   []string{"id"},
		}.raw(),
	}
}

func (*taskAction) Risk() tool.Risk { return tool.RiskWrite }

func (t *taskAction) Run(ctx context.Context, c tool.Call) (tool.Result, error) {
	var a struct {
		ID string `json:"id"`
	}
	if err := decodeArgs(c.Args, &a); err != nil {
		return errf("%s: arguments must be a JSON object: %v", t.name, err), nil
	}
	if err := t.do(ctx, c, a.ID); err != nil {
		return errf("%s: %v", t.name, err), nil
	}
	return tool.Result{Text: t.done + " task " + strings.TrimSpace(a.ID)}, nil
}
