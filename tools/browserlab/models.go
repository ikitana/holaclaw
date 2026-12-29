package main

import (
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	"holaclaw/internal/app"
	"holaclaw/internal/auth/secrets"
	"holaclaw/internal/config"
	"holaclaw/internal/event"
	"holaclaw/internal/provider"
	"holaclaw/internal/provider/decisions"
	devmodel "holaclaw/tools/internal/model"
)

// models is the two roles of a run: plan drives the browser, and decide, when
// there is one, answers the narrow questions.
type models struct {
	planModel   provider.Model
	plan        provider.Provider
	decideModel provider.Model
	decide      provider.Decider // nil for none: the plan model answers them
	allow       []string         // the agent's browser.allow
	warnings    []string
	// ask puts a chat message to the agent; nil when it cannot, and noAsk says why.
	ask   *asker
	noAsk string
}

// noDecide is the --decide that turns off the one the agent has.
const noDecide = "none"

type modelFlags struct {
	configDir, agent string
	list             string
	plan, decide     string
	chat             string
	decideURL        string
	paid             bool
}

func loadModels(f modelFlags) (models, error) {
	if f.configDir != "" {
		return fromAgent(f)
	}
	return fromList(f)
}

// fromAgent takes the roles of an agent of a config directory. Only the
// config and its secrets are read: the agent's database is not opened.
func fromAgent(f modelFlags) (models, error) {
	cfg, err := config.Load(f.configDir)
	if err != nil {
		return models{}, err
	}
	name := f.agent
	if name == "" {
		if len(cfg.Agents) != 1 {
			return models{}, fmt.Errorf("%w: say which agent with --agent: %s", errUsage,
				strings.Join(slices.Sorted(maps.Keys(cfg.Agents)), ", "))
		}
		for n := range cfg.Agents {
			name = n
		}
	}
	ag, ok := cfg.Agents[name]
	if !ok {
		return models{}, fmt.Errorf("%w: there is no agent %q in %s", errUsage, name, f.configDir)
	}
	sec, err := secrets.Open(app.SecretsPath(cfg.Server.SecretsDir))
	if err != nil {
		return models{}, err
	}

	m := models{allow: ag.Browser.Allow}
	// The agent's own fallback: with no plan role its chat model drives.
	plan := firstOf(f.plan, ag.Models.Plan, ag.Models.Chat)
	if m.planModel, err = cfg.Model(plan); err != nil {
		return models{}, err
	}
	if m.plan, err = agentProvider(cfg, sec, m.planModel, "--plan"); err != nil {
		return models{}, err
	}

	decide := firstOf(f.decide, ag.Models.Decide)
	if decide != "" && decide != noDecide {
		dm, err := cfg.Model(decide)
		if err != nil {
			return models{}, err
		}
		dp := cfg.Providers[dm.Provider]
		if dm.API != provider.APIDecisions || dp.Type != "openai-compatible" {
			return models{}, fmt.Errorf("%w: model %q is not a decision model", errUsage, decide)
		}
		m.decideModel = dm
		m.decide = decisions.New(decisions.Options{Name: dp.Name, APIKey: app.APIKey(dp, sec), MaxConcurrent: dp.MaxConcurrent})
	}
	if ag.Models.Vision != "" && !m.planModel.Vision {
		m.warnings = append(m.warnings, "the live agent reads screenshots with its vision model; here the plan model cannot, so the look tool is not offered")
	}

	// Only the page's chat box needs this one, so a lab without it still opens.
	chat := firstOf(f.chat, ag.Models.Chat)
	cm, err := cfg.Model(chat)
	if err != nil {
		return models{}, err
	}
	if cp, err := agentProvider(cfg, sec, cm, "--chat"); err != nil {
		m.noAsk = err.Error()
	} else if m.ask, err = newAsker(f.configDir, name, cm, cp); err != nil {
		m.noAsk = err.Error()
	}
	return m, m.check()
}

// agentProvider is the connection of one of the agent's models. flag is the
// one that picks another.
func agentProvider(cfg *config.Config, sec *secrets.File, m provider.Model, flag string) (provider.Provider, error) {
	pc := cfg.Providers[m.Provider]
	if pc.Type == "codex" && pc.Auth != "api-key" {
		// Its refresh tokens work once and belong to the daemon: a second
		// process that spends one can log the live agent out.
		return nil, fmt.Errorf("%w: model %q uses a Codex subscription, whose login only the daemon may use; pick another with %s", errUsage, m.Name, flag)
	}
	return app.NewProvider(pc, sec, event.Discard)
}

// fromList takes the roles from the development model list.
func fromList(f modelFlags) (models, error) {
	if f.plan == "" {
		return models{}, fmt.Errorf("%w: --plan names the model that drives the browser, or --config takes an agent's", errUsage)
	}
	list, err := devmodel.Load(f.list)
	if err != nil {
		return models{}, err
	}
	find := func(name string) (devmodel.Model, error) {
		i := slices.IndexFunc(list, func(m devmodel.Model) bool { return m.Name == name })
		if i < 0 {
			return devmodel.Model{}, fmt.Errorf("%w: there is no model %q in %s", errUsage, name, f.list)
		}
		if list[i].Paid && !f.paid {
			return devmodel.Model{}, fmt.Errorf("%w: model %q is paid: pass --paid", errUsage, name)
		}
		if why := list[i].Skip(); why != "" {
			return devmodel.Model{}, errors.New(why)
		}
		return list[i], nil
	}
	pm, err := find(f.plan)
	if err != nil {
		return models{}, err
	}
	m := models{planModel: pm.Spec(0, 0), plan: pm.Provider(), noAsk: "open the lab with --config to ask an agent"}
	if f.decide != "" && f.decide != noDecide {
		dm, err := find(f.decide)
		if err != nil {
			return models{}, err
		}
		if f.decideURL == "" {
			return models{}, fmt.Errorf("%w: --decide needs --decide-url with the model list", errUsage)
		}
		m.decide, m.decideModel = dm.Decider(), dm.Spec(0, 0)
		m.decideModel.API, m.decideModel.URL = provider.APIDecisions, f.decideURL
	}
	return m, m.check()
}

func (m models) check() error {
	if !m.planModel.Tools {
		return fmt.Errorf("%w: model %q does not support tool calls", errUsage, m.planModel.Name)
	}
	return nil
}

func (m models) decideName() string {
	if m.decide == nil {
		return ""
	}
	return modelLabel(m.decideModel)
}

// modelLabel is the model's own id, then the name the config gives it: a name
// such as "cloud" does not say what ran, and can be moved to another model.
func modelLabel(m provider.Model) string {
	if m.ID == "" || m.ID == m.Name {
		return m.Name
	}
	return m.ID + " (" + m.Name + ")"
}

func firstOf(s ...string) string {
	for _, v := range s {
		if v != "" {
			return v
		}
	}
	return ""
}
