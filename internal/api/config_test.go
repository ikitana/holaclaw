package api

import (
	"context"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"holaclaw/internal/api/gen"
	"holaclaw/internal/config"
	"holaclaw/internal/event"
)

// configHarness is the harness on a writable copy of the full config
// fixture, with the edits going to config.Apply as the daemon sends them.
func configHarness(t *testing.T) (*harness, string) {
	t.Helper()
	h := newHarness(t)
	dir := t.TempDir()
	if err := os.CopyFS(dir, os.DirFS(filepath.Join("..", "..", "testdata", "config", "full"))); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	h.b.Config = cfg
	h.b.EditConfig = func(_ context.Context, e config.Edit, _ event.ID) (bool, error) {
		return config.Apply(dir, e, []string{"memory.save", "memory.search", "files.read", "files.write", "fetch", "browser.do", "web.search"})
	}
	return h, dir
}

func TestGetConfig(t *testing.T) {
	h, _ := configHarness(t)
	out := decode[gen.ConfigFiles](t, h.do(http.MethodGet, "/config", h.adminToken, nil), http.StatusOK)
	var names []string
	for _, f := range out.Files {
		names = append(names, f.File)
	}
	if strings.Join(names, " ") != "config.toml channels.toml agents/main/agent.toml" {
		t.Fatalf("files = %v", names)
	}
	server, _ := out.Files[0].Values["server"].(map[string]any)
	if server["listen"] != "127.0.0.1:8899" {
		t.Fatalf("config.toml values = %v", out.Files[0].Values)
	}
	sources := map[string]gen.ConfigOverrideSource{}
	for _, o := range out.Overrides {
		sources[o.Key] = o.Source
	}
	if len(out.Overrides) != len(config.EnvOverrides) || sources["server.listen"] != "config.toml" || sources["server.public_url"] != "default" {
		t.Fatalf("overrides = %+v", out.Overrides)
	}
}

func TestEditConfig(t *testing.T) {
	h, dir := configHarness(t)
	read := func(rel string) string {
		b, err := os.ReadFile(filepath.Join(dir, rel))
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}

	in := gen.ConfigEdit{File: "config.toml", Set: &map[string]any{"retention.events_days": 7}, Unset: &[]string{"backups.keep"}}
	out := decode[gen.ConfigEdited](t, h.do(http.MethodPatch, "/config", h.adminToken, in), http.StatusOK)
	cfg, err := config.Load(dir)
	if !out.RestartRequired || err != nil || cfg.Retention.EventsDays != 7 {
		t.Fatalf("restart_required = %v, load = %v, config = %+v", out.RestartRequired, err, cfg)
	}
	// The daemon keeps the config it started on.
	if h.b.Config.Retention.EventsDays == 7 {
		t.Fatal("the running config changed")
	}
	// The same edit again changes nothing.
	out = decode[gen.ConfigEdited](t, h.do(http.MethodPatch, "/config", h.adminToken, in), http.StatusOK)
	if out.RestartRequired {
		t.Fatal("a no-op asks for a restart")
	}

	in = gen.ConfigEdit{File: "agents/main/agent.toml", Set: &map[string]any{"limits.max_steps": 4}}
	decode[gen.ConfigEdited](t, h.do(http.MethodPatch, "/config", h.adminToken, in), http.StatusOK)
	if cfg, err = config.Load(dir); err != nil || cfg.Agents["main"].Limits.MaxSteps != 4 {
		t.Fatalf("agent edit: %v", err)
	}

	// A table is set whole, as a JSON object.
	in = gen.ConfigEdit{File: "agents/main/agent.toml", Set: &map[string]any{"policy": map[string]any{"guard_threshold": 1, "tools": map[string]any{"files.write": "deny"}}}}
	decode[gen.ConfigEdited](t, h.do(http.MethodPatch, "/config", h.adminToken, in), http.StatusOK)
	if cfg, err = config.Load(dir); err != nil || cfg.Agents["main"].Policy.GuardThreshold != 1 || cfg.Agents["main"].Policy.Tools["files.write"] != "deny" {
		t.Fatalf("table edit: %v", err)
	}

	// A change that does not validate: every problem, and nothing written.
	before := read("config.toml")
	in = gen.ConfigEdit{File: "config.toml", Set: &map[string]any{"retention.events_days": "seven", "retention.event_days": 7}}
	bad := decode[gen.ConfigError](t, h.do(http.MethodPatch, "/config", h.adminToken, in), http.StatusBadRequest)
	if bad.Code != CodeBadRequest || bad.Problems == nil || len(*bad.Problems) != 2 {
		t.Fatalf("answer = %+v", bad)
	}
	for _, p := range *bad.Problems {
		switch {
		case p.Code == config.CodeWrongType && p.File == "config.toml" && *p.Key == "retention.events_days":
		case p.Code == config.CodeUnknownKey && *p.Key == "retention.event_days" && strings.Contains(*p.Hint, "events_days"):
		default:
			t.Errorf("unexpected problem %+v", p)
		}
	}
	if read("config.toml") != before {
		t.Fatal("an invalid change was written")
	}

	// Not an edit at all: a plain bad request.
	for _, in := range []gen.ConfigEdit{
		{File: "config.toml", Set: &map[string]any{"version": 2}},
		{File: "config.toml", Set: &map[string]any{"server.config_api": false}},
		{File: "config.toml", Set: &map[string]any{"server": map[string]any{"config_api": false}}},
		{File: "config.toml", Set: &map[string]any{"server.secrets_dir": "/tmp/secrets"}},
		{File: "config.toml", Unset: &[]string{"server.tls_cert"}},
		{File: "connectors.toml", Unset: &[]string{"connectors"}},
		{File: "../config.toml", Unset: &[]string{"server"}},
		{},
	} {
		bad := decode[gen.ConfigError](t, h.do(http.MethodPatch, "/config", h.adminToken, in), http.StatusBadRequest)
		if bad.Code != CodeBadRequest || bad.Problems != nil {
			t.Errorf("%+v: answer = %+v", in, bad)
		}
	}
	errorBody(t, h.do(http.MethodPatch, "/config", h.adminToken, "not an object"), http.StatusBadRequest, CodeBadRequest)
	if read("config.toml") != before {
		t.Fatal("a refused edit was written")
	}
}

func TestEditConfigClient(t *testing.T) {
	h, _ := configHarness(t)
	c, err := Dial(h.srv.URL, h.adminToken)
	if err != nil {
		t.Fatal(err)
	}
	out, err := c.EditConfig(context.Background(), gen.ConfigEdit{File: "channels.toml", Set: &map[string]any{"channels.tg-main.access.dm": "open"}})
	if err != nil || !out.RestartRequired {
		t.Fatalf("out = %+v, err = %v", out, err)
	}
	_, err = c.EditConfig(context.Background(), gen.ConfigEdit{File: "channels.toml", Set: &map[string]any{"channels.tg-main.agent": "ghost"}})
	var ce *ClientError
	if !errors.As(err, &ce) || ce.Status != http.StatusBadRequest || len(ce.Problems) != 1 || ce.Problems[0].Code != config.CodeDanglingRef {
		t.Fatalf("err = %#v", err)
	}
}

// A symlinked or broken file is a conflict: it is edited by hand.
func TestEditConfigConflict(t *testing.T) {
	h, dir := configHarness(t)
	moved := filepath.Join(t.TempDir(), "channels.toml")
	if err := os.Rename(filepath.Join(dir, "channels.toml"), moved); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(moved, filepath.Join(dir, "channels.toml")); err != nil {
		t.Fatal(err)
	}
	in := gen.ConfigEdit{File: "channels.toml", Set: &map[string]any{"channels.tg-main.access.dm": "open"}}
	errorBody(t, h.do(http.MethodPatch, "/config", h.adminToken, in), http.StatusConflict, CodeConflict)

	if err := os.WriteFile(moved, []byte("version ="), 0o600); err != nil {
		t.Fatal(err)
	}
	errorBody(t, h.do(http.MethodPatch, "/config", h.adminToken, in), http.StatusConflict, CodeConflict)
	errorBody(t, h.do(http.MethodGet, "/config", h.adminToken, nil), http.StatusConflict, CodeConflict)
}

// Only an admin reads or changes the config, and nobody does with the API
// off or not wired.
func TestConfigRefused(t *testing.T) {
	h, dir := configHarness(t)
	before, err := os.ReadFile(filepath.Join(dir, "config.toml"))
	if err != nil {
		t.Fatal(err)
	}
	in := gen.ConfigEdit{File: "config.toml", Set: &map[string]any{"retention.events_days": 7}}
	both := func(token string, status int, code string) {
		t.Helper()
		errorBody(t, h.do(http.MethodGet, "/config", token, nil), status, code)
		errorBody(t, h.do(http.MethodPatch, "/config", token, in), status, code)
	}
	both(h.ownerToken, http.StatusForbidden, CodeForbidden)
	both("", http.StatusUnauthorized, CodeUnauthorized)

	h.b.Config.Server.ConfigAPI = false
	both(h.adminToken, http.StatusForbidden, CodeForbidden)
	both(h.ownerAdmin, http.StatusForbidden, CodeForbidden)
	off := decode[gen.Error](t, h.do(http.MethodPatch, "/config", h.adminToken, in), http.StatusForbidden)
	if !strings.Contains(off.Message, "server.config_api") {
		t.Fatalf("message %q does not name the key", off.Message)
	}

	h.b.Config.Server.ConfigAPI = true
	h.b.EditConfig = nil
	both(h.adminToken, http.StatusNotImplemented, CodeNotImplemented)

	if after, _ := os.ReadFile(filepath.Join(dir, "config.toml")); string(after) != string(before) {
		t.Fatal("a refused call wrote the file")
	}
}
