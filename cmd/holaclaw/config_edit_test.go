package main

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"holaclaw/internal/config"
	"holaclaw/internal/event"
)

// configEvents returns the attrs of every config.changed event the daemon
// stored.
func configEvents(t *testing.T, e *daemonEnv) []map[string]any {
	t.Helper()
	evs, err := e.daemon.App.Store.ListEventsAfter(context.Background(), "", "", 1000)
	if err != nil {
		t.Fatal(err)
	}
	var out []map[string]any
	for _, ev := range evs {
		if ev.Type != event.ConfigChanged {
			continue
		}
		var attrs map[string]any
		if err := json.Unmarshal(ev.Attrs, &attrs); err != nil {
			t.Fatal(err)
		}
		out = append(out, attrs)
	}
	return out
}

func TestConfigSetAndUnset(t *testing.T) {
	e := startDaemon(t, "", "")
	load := func() *config.Config {
		t.Helper()
		cfg, err := config.Load(e.dir)
		if err != nil {
			t.Fatalf("the config no longer loads: %v", err)
		}
		return cfg
	}

	code, out, errOut := runCLI(t, "", "config", "set", "retention.events_days", "7", "--config", e.dir)
	if code != 0 || errOut != "" || out != "config.toml changed; restart the daemon to apply it: holaclaw restart\n" {
		t.Fatalf("set: exit = %d, stdout = %q, stderr = %q", code, out, errOut)
	}
	if got := load().Retention.EventsDays; got != 7 {
		t.Fatalf("events_days = %d, want 7", got)
	}
	// The running daemon keeps the config it started on.
	if got := e.daemon.App.Config.Retention.EventsDays; got == 7 {
		t.Fatal("the running config changed without a restart")
	}

	// The same again changes nothing.
	code, out, _ = runCLI(t, "", "config", "set", "retention.events_days", "7", "--config", e.dir)
	if code != 0 || out != "config.toml already says so; nothing changed\n" {
		t.Fatalf("no-op: exit = %d, stdout = %q", code, out)
	}

	// An agent's file: an integer, a list and a key with a quoted name.
	for _, args := range [][]string{
		{"limits.max_steps", "5"},
		{"tools", "memory, files"},
		{`policy.tools."files.write"`, "deny"},
	} {
		if code, _, errOut := runCLI(t, "", "config", "set", args[0], args[1], "--agent", "main", "--config", e.dir); code != 0 {
			t.Fatalf("set %v: exit = %d, stderr = %q", args, code, errOut)
		}
	}
	a := load().Agents["main"]
	if a.Limits.MaxSteps != 5 || !reflect.DeepEqual(a.Tools, []string{"memory", "files"}) || a.Policy.Tools["files.write"] != "deny" {
		t.Fatalf("agent = %+v", a)
	}

	// channels.toml does not exist yet: a channel needs its two keys, so one
	// alone is refused and creates nothing.
	code, _, errOut = runCLI(t, "", "config", "set", "channels.tg.agent", "main", "--file", "channels.toml", "--config", e.dir)
	if code != 1 || !strings.Contains(errOut, config.CodeMissingRequired) {
		t.Fatalf("half a channel: exit = %d, stderr = %q", code, errOut)
	}
	if _, err := os.Stat(filepath.Join(e.dir, "channels.toml")); err == nil {
		t.Fatal("channels.toml was created")
	}

	// A table sets them together.
	code, _, errOut = runCLI(t, "", "config", "set", "channels.tg", `{ type = "telegram", agent = "main", access = { dm = "open" } }`, "--file", "channels.toml", "--config", e.dir)
	if tg := load().Channels["tg"]; code != 0 || tg.Type != "telegram" || tg.Agent != "main" || tg.Access.DM != "open" {
		t.Fatalf("a channel as a table: exit = %d, stderr = %q, channel = %+v", code, errOut, tg)
	}
	if code, _, errOut = runCLI(t, "", "config", "set", "channels.tg", "telegram", "--file", "channels.toml", "--config", e.dir); code != 1 || !strings.Contains(errOut, "takes a table") {
		t.Fatalf("text for a table: exit = %d, stderr = %q", code, errOut)
	}

	code, out, errOut = runCLI(t, "", "config", "unset", "retention", "--config", e.dir)
	if code != 0 || errOut != "" || !strings.Contains(out, "holaclaw restart") {
		t.Fatalf("unset: exit = %d, stdout = %q, stderr = %q", code, out, errOut)
	}
	if got := load().Retention.EventsDays; got != 30 {
		t.Fatalf("events_days = %d, want the default back", got)
	}
	if code, _, errOut := runCLI(t, "", "config", "unset", `policy.tools."files.write"`, "--agent", "main", "--config", e.dir); code != 0 {
		t.Fatalf("unset in the agent: exit = %d, stderr = %q", code, errOut)
	}

	// Each change is one event: the file, the keys and who; never a value.
	evs := configEvents(t, e)
	if len(evs) != 7 {
		t.Fatalf("%d config.changed events, want 7: %v", len(evs), evs)
	}
	first := evs[0]
	if first["file"] != "config.toml" || !reflect.DeepEqual(first["set"], []any{"retention.events_days"}) ||
		!reflect.DeepEqual(first["unset"], []any{}) || first["by"] == "" || len(first) != 4 {
		t.Fatalf("event = %v", first)
	}
	if last := evs[6]; last["file"] != "agents/main/agent.toml" || !reflect.DeepEqual(last["unset"], []any{`policy.tools."files.write"`}) {
		t.Fatalf("event = %v", last)
	}
}

func TestConfigSetRefused(t *testing.T) {
	e := startDaemon(t, "", "")
	before, err := os.ReadFile(filepath.Join(e.dir, "config.toml"))
	if err != nil {
		t.Fatal(err)
	}
	for name, tc := range map[string]struct {
		args []string
		want string
	}{
		// The CLI knows the key takes an integer: the daemon is not asked.
		"not an integer":    {[]string{"set", "retention.events_days", "seven"}, "takes an integer"},
		"dangling ref":      {[]string{"set", "models.m.provider", "nobody"}, config.CodeDanglingRef},
		"unknown key":       {[]string{"set", "retention.event_days", "7"}, `did you mean "events_days"`},
		"required":          {[]string{"unset", "models.m.id"}, config.CodeMissingRequired},
		"version":           {[]string{"set", "version", "2"}, "holaclaw config migrate"},
		"config_api":        {[]string{"set", "server.config_api", "false"}, "only changed in config.toml"},
		"server key":        {[]string{"set", "server.listen", "0.0.0.0:1"}, "only changed in config.toml"},
		"no such agent":     {[]string{"set", "limits.max_steps", "3", "--agent", "ghost"}, `no agent "ghost"`},
		"not a config file": {[]string{"unset", "connectors", "--file", "connectors.toml"}, "its own commands"},
	} {
		code, out, errOut := runCLI(t, "", append(append([]string{"config"}, tc.args...), "--config", e.dir)...)
		if code != 1 || out != "" || !strings.Contains(errOut, tc.want) {
			t.Errorf("%s: exit = %d, stdout = %q, stderr = %q, want %q", name, code, out, errOut, tc.want)
		}
	}
	// --file and --agent name two files: a usage error.
	if code, _, errOut := runCLI(t, "", "config", "unset", "tools", "--file", "channels.toml", "--agent", "main", "--config", e.dir); code != 2 || !strings.Contains(errOut, "[file agent]") {
		t.Errorf("two targets: exit = %d, stderr = %q", code, errOut)
	}
	if after, _ := os.ReadFile(filepath.Join(e.dir, "config.toml")); string(after) != string(before) {
		t.Fatal("a refused change was written")
	}
	if evs := configEvents(t, e); len(evs) != 0 {
		t.Fatalf("refused changes left events: %v", evs)
	}

	// No daemon: nothing to ask.
	down := &daemonEnv{dir: t.TempDir(), socket: shortSocket(t), model: e.model}
	writeDaemonConfig(t, down, "", "")
	code, _, errOut := runCLI(t, "", "config", "set", "retention.events_days", "7", "--config", down.dir)
	if code != 1 || !strings.Contains(errOut, "daemon is not running") {
		t.Fatalf("no daemon: exit = %d, stderr = %q", code, errOut)
	}
}

// With server.config_api = false the files are the only way.
func TestConfigSetWithTheAPIOff(t *testing.T) {
	model := startDaemon(t, "", "").model
	e := &daemonEnv{dir: t.TempDir(), socket: shortSocket(t), model: model}
	writeDaemonConfig(t, e, "", "")
	p := filepath.Join(e.dir, "config.toml")
	body, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	body = []byte(strings.Replace(string(body), "[server]", "[server]\nconfig_api = false", 1))
	if err := os.WriteFile(p, body, 0o644); err != nil {
		t.Fatal(err)
	}
	runDaemon(t, e, true)

	for _, args := range [][]string{{"set", "retention.events_days", "7"}, {"unset", "retention"}} {
		code, out, errOut := runCLI(t, "", append(append([]string{"config"}, args...), "--config", e.dir)...)
		if code != 1 || out != "" || !strings.Contains(errOut, "server.config_api = false") || !strings.Contains(errOut, "edit the config files") {
			t.Fatalf("%v: exit = %d, stdout = %q, stderr = %q", args, code, out, errOut)
		}
	}
	if after, _ := os.ReadFile(p); string(after) != string(body) {
		t.Fatal("the file was written with the API off")
	}
}
