package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"time"

	"holaclaw/internal/agent"
	"holaclaw/internal/app"
	"holaclaw/internal/event"
	"holaclaw/internal/provider"
	"holaclaw/internal/tool"
)

// askTimeout bounds asking the agent, for a model with no timeout of its own.
const askTimeout = 2 * time.Minute

const browserTool = "browser.do"

// asker puts a chat message to the agent and takes its first decision, to see
// what it would hand to browser.do. No tool is ever run.
type asker struct {
	app   *app.App
	agent string
	model provider.Model
	prov  provider.Provider
}

// asked is what the agent decided on a message.
type asked struct {
	Model string `json:"model"`
	// Found says it called browser.do: Request and URL are that call's.
	Found   bool   `json:"found"`
	Request string `json:"request"`
	URL     string `json:"url"`
	// Calls is every call it made, and Text what it said.
	Calls  []Call   `json:"calls"`
	Text   string   `json:"text"`
	TookMS int64    `json:"took_ms"`
	Notes  []string `json:"notes"` // where this differs from the live agent
}

// newAsker assembles the agent the way `holaclaw prompt-size` does: from its
// config, with its database closed.
func newAsker(configDir, name string, m provider.Model, p provider.Provider) (*asker, error) {
	a, err := app.Static(configDir)
	if err != nil {
		return nil, err
	}
	a.Logger = slog.New(slog.DiscardHandler)
	return &asker{app: a, agent: name, model: m, prov: p}, nil
}

func (k *asker) ask(ctx context.Context, message string) (asked, error) {
	if strings.TrimSpace(message) == "" {
		return asked{}, errors.New("the message is empty")
	}
	def, err := k.app.Definition(k.agent)
	if err != nil {
		return asked{}, err
	}
	def.Skills = k.app.PromptSkills(k.agent)
	exec, err := k.app.Executor(k.agent)
	if err != nil {
		return asked{}, err
	}
	var specs []provider.ToolSpec
	if exec != nil {
		specs = agent.VisibleTools(exec.Specs(), def.Skills, tool.Call{Agent: k.agent, Role: tool.RoleOwner, RunKind: tool.RunInteractive})
	}
	if !slices.ContainsFunc(specs, func(s provider.ToolSpec) bool { return s.Name == browserTool }) {
		return asked{}, fmt.Errorf("agent %q does not have %s", k.agent, browserTool)
	}
	now := time.Now()
	p, err := agent.NewBuilder().Build(ctx, agent.BuildInput{
		Def: def, Model: k.model, Tools: specs,
		History: []event.Message{{ID: event.NewID(), Role: event.RoleUser, Text: message, CreatedAt: now}},
		// What the daemon adds to every turn (daemon.prepare).
		Injections: []agent.Injection{{Text: "now: " + now.Format("2006-01-02 15:04 -07:00")}},
	})
	if err != nil {
		return asked{}, err
	}

	ctx, cancel := context.WithTimeout(ctx, askTimeout)
	defer cancel()
	stream, err := k.prov.Chat(ctx, provider.Request{
		Model: k.model, System: p.System, Messages: p.Messages, Tools: p.Tools,
		MaxTokens: agent.OutputLimit(k.model, max(p.Breakdown.Window-p.Breakdown.Total, p.Breakdown.ReplyReserve)),
	})
	if err != nil {
		return asked{}, err
	}
	resp, err := provider.Collect(stream, nil)
	if err != nil {
		return asked{}, err
	}

	out := asked{
		Model: modelLabel(k.model), Text: resp.Text, Calls: callsFrom(resp.ToolCalls), TookMS: time.Since(now).Milliseconds(),
		Notes: []string{"asked as the first message of a new chat, without memories"},
	}
	if len(def.Connectors) > 0 {
		out.Notes = append(out.Notes, "the tools of its connectors were not offered")
	}
	for _, c := range resp.ToolCalls {
		if c.Name != browserTool {
			continue
		}
		var args struct {
			Intent string `json:"intent"`
			URL    string `json:"url"`
		}
		if json.Unmarshal([]byte(c.Arguments), &args) == nil && args.Intent != "" {
			out.Found, out.Request, out.URL = true, args.Intent, args.URL
			break
		}
	}
	return out, nil
}
