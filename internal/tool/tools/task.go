package tools

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"holaclaw/internal/provider"
	"holaclaw/internal/tool"
)

// Tasks schedules and cancels detached runs. internal/task implements it;
// the narrow shape keeps this package free of the task service.
//
// Everything that decides who the task acts for — the agent, the delivery
// target, the user — is read from the Call, not from these arguments, and a
// task carries no grants: inside its runs every `ask` decision is a deny
// (docs/security.md). The model supplies a label, a prompt and a time; an
// empty cron and a zero time mean "run it now". To cancel it supplies the
// task id, and the Call says whose tasks it may cancel.
type Tasks interface {
	CreateFromTool(ctx context.Context, c tool.Call, name, prompt, cron string, at time.Time) (id string, next time.Time, err error)
	CancelFromTool(ctx context.Context, c tool.Call, id string) error
}

// maxInMinutes bounds the convenience form at a year, the same as the service.
const maxInMinutes = 365 * 24 * 60

// RegisterTask adds task.create and task.cancel.
func RegisterTask(r *tool.Registry, s Tasks) error {
	if s == nil {
		return errors.New("tools: RegisterTask needs a task service")
	}
	if err := r.Register(&taskCreate{tasks: s}); err != nil {
		return err
	}
	return r.Register(&taskCancel{tasks: s})
}

type taskCreate struct{ tasks Tasks }

func (*taskCreate) Spec() provider.ToolSpec {
	return provider.ToolSpec{
		Name: "task.create",
		Description: "Run a prompt later and report here. " +
			"One of cron (server time), at (RFC 3339 with offset), in_minutes, else now.",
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

type taskCancel struct{ tasks Tasks }

func (*taskCancel) Spec() provider.ToolSpec {
	return provider.ToolSpec{
		Name:        "task.cancel",
		Description: "Cancel a task you scheduled, by its id.",
		Parameters: object{
			Properties: map[string]prop{"id": {Type: tString}},
			Required:   []string{"id"},
		}.raw(),
	}
}

func (*taskCancel) Risk() tool.Risk { return tool.RiskWrite }

func (t *taskCancel) Run(ctx context.Context, c tool.Call) (tool.Result, error) {
	var a struct {
		ID string `json:"id"`
	}
	if err := decodeArgs(c.Args, &a); err != nil {
		return errf("task.cancel: arguments must be a JSON object: %v", err), nil
	}
	if err := t.tasks.CancelFromTool(ctx, c, a.ID); err != nil {
		return errf("task.cancel: %v", err), nil
	}
	return tool.Result{Text: "cancelled task " + strings.TrimSpace(a.ID)}, nil
}
