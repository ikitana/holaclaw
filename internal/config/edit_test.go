package config

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
)

// fullTools is a tool registry the full fixture validates against.
var fullTools = []string{"memory.save", "memory.search", "files.read", "files.write", "fetch", "browser.do", "web.search"}

const agentFile = "agents/main/" + FileAgent

// editDir is a writable copy of the full fixture.
func editDir(t *testing.T) string {
	t.Helper()
	d := t.TempDir()
	if err := os.CopyFS(d, os.DirFS(dir("full"))); err != nil {
		t.Fatal(err)
	}
	return d
}

func content(t *testing.T, d, rel string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(d, rel))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestApplySetAndUnset(t *testing.T) {
	d := editDir(t)
	before, err := Load(d)
	if err != nil {
		t.Fatal(err)
	}
	model := sortedKeys(before.Models)[0]

	for _, e := range []Edit{
		// JSON has one number type: a whole float is an integer here.
		{File: FileConfig, Set: map[string]any{"retention.events_days": float64(7), "backups.keep": float64(3)}},
		{File: FileConfig, Set: map[string]any{"models.extra.provider": before.Models[model].Provider, "models.extra.id": "m", "models.extra.context": 4096}},
		{File: FileChannels, Set: map[string]any{"channels.tg-main.access.dm": "open"}},
		{File: agentFile, Set: map[string]any{"limits.max_steps": int64(9), `policy.tools."files.write"`: "deny", "policy.guard_threshold": float64(1)}},
		{File: agentFile, Set: map[string]any{"skills.disabled": []any{"one", "two"}}},
	} {
		changed, err := Apply(d, e, fullTools)
		if err != nil || !changed {
			t.Fatalf("%+v: changed = %v, err = %v", e, changed, err)
		}
	}
	cfg, err := Load(d)
	if err != nil {
		t.Fatalf("load after the edits: %v", err)
	}
	a := cfg.Agents["main"]
	if cfg.Retention.EventsDays != 7 || cfg.Backups.Keep != 3 || cfg.Models["extra"].Context != 4096 ||
		cfg.Channels["tg-main"].Access.DM != "open" || a.Limits.MaxSteps != 9 || a.Policy.Tools["files.write"] != "deny" ||
		a.Policy.GuardThreshold != 1 || !reflect.DeepEqual(a.Skills.Disabled, []string{"one", "two"}) {
		t.Fatalf("edits not all read back: %+v, %+v", cfg, a)
	}
	// Everything the edits did not name is as it was.
	if !reflect.DeepEqual(cfg.Models[model], before.Models[model]) || !reflect.DeepEqual(cfg.Channels["slack-ops"], before.Channels["slack-ops"]) {
		t.Fatal("an edit changed what it did not name")
	}
	if got := content(t, d, FileConfig); !strings.HasPrefix(got, editHeader) {
		t.Fatalf("no header on the rewritten file:\n%s", got)
	}

	// Unset: a key, a whole table, and a key that is not there.
	for _, e := range []Edit{
		{File: FileConfig, Unset: []string{"backups.keep", "models.extra", "retention.events_days"}},
		{File: FileChannels, Unset: []string{"channels.tg-main.access.dm"}},
		{File: agentFile, Unset: []string{`policy.tools."files.write"`, "limits"}},
	} {
		if changed, err := Apply(d, e, fullTools); err != nil || !changed {
			t.Fatalf("%+v: changed = %v, err = %v", e, changed, err)
		}
	}
	cfg, err = Load(d)
	if err != nil {
		t.Fatal(err)
	}
	a = cfg.Agents["main"]
	if _, ok := cfg.Models["extra"]; ok || cfg.Backups.Keep != DefaultBackupsKeep || cfg.Retention.EventsDays != 30 ||
		cfg.Channels["tg-main"].Access.DM != "invite" || a.Limits.MaxSteps != 0 {
		t.Fatalf("unsets not all read back: %+v, %+v", cfg, a)
	}
	if _, ok := a.Policy.Tools["files.write"]; ok {
		t.Fatal("policy.tools override still there")
	}
}

// An edit that changes nothing writes nothing: the file keeps its comments.
func TestApplyNoop(t *testing.T) {
	d := editDir(t)
	cfg, err := Load(d)
	if err != nil {
		t.Fatal(err)
	}
	before := content(t, d, FileConfig)
	for _, e := range []Edit{
		{File: FileConfig},
		{File: FileConfig, Unset: []string{"models.absent"}},
		{File: FileConfig, Set: map[string]any{"retention.events_days": cfg.Retention.EventsDays}},
	} {
		if changed, err := Apply(d, e, fullTools); err != nil || changed {
			t.Fatalf("%+v: changed = %v, err = %v", e, changed, err)
		}
	}
	if content(t, d, FileConfig) != before {
		t.Fatal("a no-op rewrote the file")
	}
}

// What does not validate comes back as problems and leaves the file alone.
func TestApplyProblems(t *testing.T) {
	d := editDir(t)
	cfg, err := Load(d)
	if err != nil {
		t.Fatal(err)
	}
	model := sortedKeys(cfg.Models)[0]
	for name, tc := range map[string]struct {
		e    Edit
		code string
	}{
		"unknown key":      {Edit{File: FileConfig, Set: map[string]any{"retention.event_days": 7}}, CodeUnknownKey},
		"wrong type":       {Edit{File: FileConfig, Set: map[string]any{"retention.events_days": "seven"}}, CodeWrongType},
		"float for an int": {Edit{File: FileConfig, Set: map[string]any{"retention.events_days": 1.5}}, CodeWrongType},
		"bad enum":         {Edit{File: FileChannels, Set: map[string]any{"channels.tg-main.access.dm": "anyone"}}, CodeBadEnum},
		"broken reference": {Edit{File: FileConfig, Set: map[string]any{"models." + model + ".provider": "nobody"}}, CodeDanglingRef},
		"removed model":    {Edit{File: FileConfig, Unset: []string{"models"}}, CodeDanglingRef},
		"required key":     {Edit{File: FileConfig, Unset: []string{"models." + model + ".id"}}, CodeMissingRequired},
		"literal secret":   {Edit{File: FileConfig, Set: map[string]any{"providers." + cfg.Models[model].Provider + ".api_key": "sk-123"}}, CodeLiteralSecret},
		"unknown tool":     {Edit{File: agentFile, Set: map[string]any{"tools": []any{"memory", "nope"}}}, CodeUnknownTool},
		"wrong file":       {Edit{File: FileChannels, Set: map[string]any{"server.listen": ":1"}}, CodeWrongFile},
	} {
		before := content(t, d, tc.e.File)
		changed, err := Apply(d, tc.e, fullTools)
		var ps Problems
		if changed || !errors.As(err, &ps) {
			t.Errorf("%s: changed = %v, err = %v, want problems", name, changed, err)
			continue
		}
		if _, ok := has(ps, tc.code); !ok {
			t.Errorf("%s: problems %v, want %s", name, ps.Codes(), tc.code)
		}
		if content(t, d, tc.e.File) != before {
			t.Errorf("%s: the file was written", name)
		}
	}
}

// A table is set whole: it replaces the one the key names, tables inside it
// included.
func TestApplySetsATable(t *testing.T) {
	d := editDir(t)
	before, err := Load(d)
	if err != nil {
		t.Fatal(err)
	}
	provider := before.Models[sortedKeys(before.Models)[0]].Provider
	for _, e := range []Edit{
		{File: FileConfig, Set: map[string]any{"models.extra": map[string]any{
			"provider": provider, "id": "m", "context": float64(4096), "thinking_tags": []any{"think"},
		}}},
		{File: FileChannels, Set: map[string]any{"channels.tg-extra": map[string]any{
			"type": "telegram", "agent": "main", "access": map[string]any{"dm": "open"},
		}}},
		{File: agentFile, Set: map[string]any{"policy": map[string]any{
			"guard_threshold": float64(1), "tools": map[string]any{"files.write": "deny"},
		}}},
	} {
		if changed, err := Apply(d, e, fullTools); err != nil || !changed {
			t.Fatalf("%+v: changed = %v, err = %v", e, changed, err)
		}
	}
	cfg, err := Load(d)
	if err != nil {
		t.Fatalf("load after the edits: %v", err)
	}
	m, a := cfg.Models["extra"], cfg.Agents["main"]
	if m.Provider != provider || m.ID != "m" || m.Context != 4096 || !reflect.DeepEqual(m.ThinkingTags, []string{"think"}) ||
		cfg.Channels["tg-extra"].Access.DM != "open" || a.Policy.GuardThreshold != 1 ||
		!reflect.DeepEqual(a.Policy.Tools, map[string]string{"files.write": "deny"}) {
		t.Fatalf("tables not read back: %+v, %+v, %+v", m, cfg.Channels["tg-extra"], a.Policy)
	}

	// The same table again changes nothing; a smaller one drops the rest.
	e := Edit{File: FileConfig, Set: map[string]any{"models.extra": map[string]any{"provider": provider, "id": "m", "context": 1024}}}
	if changed, err := Apply(d, e, fullTools); err != nil || !changed {
		t.Fatalf("replace: changed = %v, err = %v", changed, err)
	}
	if changed, err := Apply(d, e, fullTools); err != nil || changed {
		t.Fatalf("no-op: changed = %v, err = %v", changed, err)
	}
	if cfg, err = Load(d); err != nil || cfg.Models["extra"].Context != 1024 || len(cfg.Models["extra"].ThinkingTags) != 0 {
		t.Fatalf("the table was merged, not replaced: %+v (%v)", cfg.Models["extra"], err)
	}

	// A table is validated as the keys it holds.
	for name, tc := range map[string]struct {
		e    Edit
		code string
	}{
		"half a model":   {Edit{File: FileConfig, Set: map[string]any{"models.half": map[string]any{"id": "m"}}}, CodeMissingRequired},
		"unknown key":    {Edit{File: FileConfig, Set: map[string]any{"models.extra": map[string]any{"provider": provider, "id": "m", "context": 1024, "contxt": 1}}}, CodeUnknownKey},
		"bad enum":       {Edit{File: agentFile, Set: map[string]any{"policy.tools": map[string]any{"files.write": "never"}}}, CodeBadEnum},
		"under a value":  {Edit{File: FileConfig, Set: map[string]any{"retention.events_days": map[string]any{"a": 1}}}, CodeWrongType},
		"float in table": {Edit{File: FileConfig, Set: map[string]any{"retention": map[string]any{"events_days": 1.5}}}, CodeWrongType},
	} {
		before := content(t, d, tc.e.File)
		changed, err := Apply(d, tc.e, fullTools)
		var ps Problems
		if changed || !errors.As(err, &ps) || ps[0].Code != tc.code {
			t.Errorf("%s: changed = %v, err = %v, want %s", name, changed, err, tc.code)
		}
		if content(t, d, tc.e.File) != before {
			t.Errorf("%s: the file was written", name)
		}
	}
}

// What is not an edit of a value at all is refused before validation.
func TestApplyBadEdit(t *testing.T) {
	d := editDir(t)
	for name, e := range map[string]Edit{
		"version":              {File: FileConfig, Set: map[string]any{"version": 2}},
		"version unset":        {File: agentFile, Unset: []string{"version"}},
		"config_api":           {File: FileConfig, Set: map[string]any{"server.config_api": false}},
		"config_api unset":     {File: FileConfig, Unset: []string{"server.config_api"}},
		"server key":           {File: FileConfig, Set: map[string]any{"server.secrets_dir": "/tmp/secrets"}},
		"server key unset":     {File: FileConfig, Unset: []string{"server.tls_cert"}},
		"server unset":         {File: FileConfig, Unset: []string{"server"}},
		"server, quoted":       {File: FileConfig, Set: map[string]any{`"server".listen`: "0.0.0.0:1"}},
		"connectors.toml":      {File: FileConnectors, Set: map[string]any{"connectors.x.url": "https://x.example"}},
		"auth.toml":            {File: FileAuth, Set: map[string]any{"providers.x.api_key": "k"}},
		"another file":         {File: "agents/main/prompt.md", Set: map[string]any{"a": "b"}},
		"path escape":          {File: "agents/../agent.toml", Set: map[string]any{"a": "b"}},
		"no such agent":        {File: "agents/ghost/agent.toml", Set: map[string]any{"limits.max_steps": 1}},
		"a table":              {File: FileConfig, Set: map[string]any{"retention": "x"}},
		"a named table":        {File: FileConfig, Set: map[string]any{"models.extra": "x"}},
		"server as a table":    {File: FileConfig, Set: map[string]any{"server": map[string]any{"listen": "127.0.0.1:1"}}},
		"null in a table":      {File: FileConfig, Set: map[string]any{"models.extra": map[string]any{"id": nil}}},
		"numbers in a table":   {File: agentFile, Set: map[string]any{"skills": map[string]any{"disabled": []any{1.0}}}},
		"empty key in a table": {File: FileConfig, Set: map[string]any{"models.extra": map[string]any{"": "x"}}},
		"null":                 {File: FileConfig, Set: map[string]any{"retention.events_days": nil}},
		"a list of numbers":    {File: agentFile, Set: map[string]any{"tools": []any{1.0}}},
		"under a value":        {File: FileConfig, Set: map[string]any{"version.x": 1}},
		"empty key":            {File: FileConfig, Set: map[string]any{"": 1}},
		"empty part":           {File: FileConfig, Unset: []string{"retention..events_days"}},
		"open quote":           {File: FileConfig, Unset: []string{`models."a`}},
		"junk after a quote":   {File: FileConfig, Unset: []string{`models."a"b`}},
		"a space":              {File: FileConfig, Unset: []string{"retention events_days"}},
		"unknown unset":        {File: FileConfig, Unset: []string{"retention.event_days"}},
	} {
		before := content(t, d, FileConfig)
		if changed, err := Apply(d, e, fullTools); changed || !errors.Is(err, ErrBadEdit) {
			t.Errorf("%s: changed = %v, err = %v, want ErrBadEdit", name, changed, err)
		}
		if content(t, d, FileConfig) != before {
			t.Errorf("%s: the file was written", name)
		}
	}
}

// An unknown key somebody wrote by hand can be removed.
func TestApplyUnsetsAStrayKey(t *testing.T) {
	d := editDir(t)
	body := strings.Replace(content(t, d, agentFile), "version = 1", "version = 1\nmax_stepz = 3", 1)
	if err := os.WriteFile(filepath.Join(d, agentFile), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(d); err == nil {
		t.Fatal("the stray key loads")
	}
	if changed, err := Apply(d, Edit{File: agentFile, Unset: []string{"max_stepz"}}, fullTools); err != nil || !changed {
		t.Fatalf("changed = %v, err = %v", changed, err)
	}
	if _, err := Load(d); err != nil {
		t.Fatal(err)
	}
}

// channels.toml is optional: the first edit creates it, at mode 0600.
func TestApplyCreatesChannels(t *testing.T) {
	d := t.TempDir()
	if err := os.CopyFS(d, os.DirFS(dir("minimal"))); err != nil {
		t.Fatal(err)
	}
	e := Edit{File: FileChannels, Set: map[string]any{"channels.tg.type": "telegram", "channels.tg.agent": "main"}}
	if changed, err := Apply(d, e, []string{"memory.save"}); err != nil || !changed {
		t.Fatalf("changed = %v, err = %v", changed, err)
	}
	cfg, err := Load(d)
	if err != nil || cfg.Channels["tg"].Agent != "main" {
		t.Fatalf("channels = %+v, err = %v", cfg.Channels, err)
	}
	if st, err := os.Stat(filepath.Join(d, FileChannels)); err != nil || st.Mode().Perm() != 0o600 {
		t.Fatalf("mode %v (%v)", st.Mode(), err)
	}
	// One that does not validate creates nothing.
	if err := os.Remove(filepath.Join(d, FileChannels)); err != nil {
		t.Fatal(err)
	}
	e.Set["channels.tg.agent"] = "ghost"
	if _, err := Apply(d, e, []string{"memory.save"}); err == nil {
		t.Fatal("a channel of an unknown agent was accepted")
	}
	if _, err := os.Stat(filepath.Join(d, FileChannels)); err == nil {
		t.Fatal("channels.toml was created")
	}
}

func TestApplyKeepsMode(t *testing.T) {
	d := editDir(t)
	p := filepath.Join(d, FileConfig)
	if err := os.Chmod(p, 0o640); err != nil {
		t.Fatal(err)
	}
	if _, err := Apply(d, Edit{File: FileConfig, Set: map[string]any{"retention.events_days": 3}}, fullTools); err != nil {
		t.Fatal(err)
	}
	if st, err := os.Stat(p); err != nil || st.Mode().Perm() != 0o640 {
		t.Fatalf("mode %v (%v), want 0640 kept", st.Mode(), err)
	}
	if left, _ := filepath.Glob(filepath.Join(d, ".config.toml-*")); len(left) != 0 {
		t.Fatalf("temp files left: %v", left)
	}
}

// A symlinked file, or agent directory, is read but never written through.
func TestApplySymlink(t *testing.T) {
	d := editDir(t)
	real := filepath.Join(t.TempDir(), "config.toml")
	if err := os.Rename(filepath.Join(d, FileConfig), real); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(real, filepath.Join(d, FileConfig)); err != nil {
		t.Fatal(err)
	}
	before := content(t, d, FileConfig)
	_, err := Apply(d, Edit{File: FileConfig, Set: map[string]any{"retention.events_days": 3}}, fullTools)
	if !errors.Is(err, ErrHandManaged) || content(t, d, FileConfig) != before {
		t.Fatalf("symlinked file: %v", err)
	}
	// The other files of the directory are still edited.
	if _, err := Apply(d, Edit{File: agentFile, Set: map[string]any{"limits.max_steps": 3}}, fullTools); err != nil {
		t.Fatal(err)
	}

	agent := filepath.Join(d, "agents", "main")
	moved := filepath.Join(t.TempDir(), "main")
	if err := os.Rename(agent, moved); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(moved, agent); err != nil {
		t.Fatal(err)
	}
	_, err = Apply(d, Edit{File: agentFile, Set: map[string]any{"limits.max_steps": 4}}, fullTools)
	if !errors.Is(err, ErrHandManaged) {
		t.Fatalf("symlinked agent directory: %v", err)
	}
}

func TestApplyBrokenFile(t *testing.T) {
	d := editDir(t)
	if err := os.WriteFile(filepath.Join(d, FileChannels), []byte("version = \n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Apply(d, Edit{File: FileChannels, Set: map[string]any{"channels.tg-main.agent": "main"}}, fullTools); !errors.Is(err, ErrBadFile) {
		t.Fatalf("err = %v, want ErrBadFile", err)
	}
	if _, err := Files(d); !errors.Is(err, ErrBadFile) {
		t.Fatalf("Files: err = %v, want ErrBadFile", err)
	}
}

// Writers that race each keep their change: the lock covers read to rename.
func TestApplyConcurrent(t *testing.T) {
	d := editDir(t)
	cfg, err := Load(d)
	if err != nil {
		t.Fatal(err)
	}
	provider := sortedKeys(cfg.Providers)[0]
	const n = 8
	var wg sync.WaitGroup
	errs := make([]error, n)
	for i := range n {
		wg.Add(1)
		go func() {
			defer wg.Done()
			name := fmt.Sprintf("models.m%d.", i)
			_, errs[i] = Apply(d, Edit{File: FileConfig, Set: map[string]any{name + "provider": provider, name + "id": "x", name + "context": 1024}}, fullTools)
		}()
	}
	wg.Wait()
	for _, err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	after, err := Load(d)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := len(after.Models), len(cfg.Models)+n; got != want {
		t.Fatalf("%d models, want %d", got, want)
	}
}

func TestFiles(t *testing.T) {
	d := editDir(t)
	files, err := Files(d)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, f := range files {
		names = append(names, f.File)
		if f.Values["version"] != int64(CurrentVersion) {
			t.Errorf("%s: version = %v", f.File, f.Values["version"])
		}
	}
	if want := []string{FileConfig, FileChannels, agentFile}; !reflect.DeepEqual(names, want) {
		t.Fatalf("files = %v, want %v", names, want)
	}

	// No channels.toml: the file is left out.
	if files, err = Files(dir("minimal")); err != nil || len(files) != 2 {
		t.Fatalf("minimal: %d files, err = %v", len(files), err)
	}
	// A literal secret is never handed to a reader.
	if _, err := Files(dir("bad-literal-secret")); !errors.Is(err, ErrBadFile) {
		t.Fatalf("literal secret: err = %v, want ErrBadFile", err)
	}
}

func TestParseValue(t *testing.T) {
	for _, tc := range []struct {
		file, key, raw string
		want           any
	}{
		{FileConfig, "retention.events_days", "7", int64(7)},
		{FileConfig, "server.allow_insecure_transport", "true", true},
		{FileConfig, "server.listen", "127.0.0.1:8080", "127.0.0.1:8080"},
		{FileConfig, "models.fast.context", "8192", int64(8192)},
		{FileConfig, "models.fast.id", "42", "42"},
		{FileConfig, "models.fast.thinking_tags", "think, reason", []any{"think", "reason"}},
		{FileConfig, "models.fast.thinking_tags", `["a,b", "c"]`, []any{"a,b", "c"}},
		{FileConfig, "models.fast.thinking_tags", "", []any{}},
		{FileConfig, "models.fast.thinking_tags", "[]", []any{}},
		{agentFile, "policy.guard_threshold", "0.8", 0.8},
		{agentFile, `policy.tools."browser.do"`, "ask", "ask"},
		{agentFile, "browser.allow", "example.com", []any{"example.com"}},
		{FileConfig, "models.fast", `{ provider = "p", context = 8192, thinking_tags = ["a"] }`, map[string]any{"provider": "p", "context": int64(8192), "thinking_tags": []any{"a"}}},
		{FileConfig, "retention", "{}", map[string]any{}},
		{agentFile, "policy", `{ guard_threshold = 0.5, tools = { "browser.do" = "ask" } }`, map[string]any{"guard_threshold": 0.5, "tools": map[string]any{"browser.do": "ask"}}},
		{agentFile, "policy.tools", `{ fetch = "deny" }`, map[string]any{"fetch": "deny"}},
		// Not in the schema: the text goes through, for Apply to report.
		{FileConfig, "server.lissen", "7", "7"},
	} {
		got, err := ParseValue(tc.file, tc.key, tc.raw)
		if err != nil || !reflect.DeepEqual(got, tc.want) {
			t.Errorf("%s %s %q = %#v (%v), want %#v", tc.file, tc.key, tc.raw, got, err, tc.want)
		}
	}
	for _, tc := range [][2]string{
		{"retention.events_days", "seven"},
		{"server.allow_insecure_transport", "maybe"},
		{"models.fast.thinking_tags", "[1"},
		{"models.fast", "x"},
		{"models.fast", `{ id = "m"`},
		{"server", `"x"`},
		{"models..id", "x"},
	} {
		if _, err := ParseValue(FileConfig, tc[0], tc[1]); !errors.Is(err, ErrBadEdit) {
			t.Errorf("%s %q: err = %v, want ErrBadEdit", tc[0], tc[1], err)
		}
	}
	if _, err := ParseValue(agentFile, "policy.guard_threshold", "high"); !errors.Is(err, ErrBadEdit) {
		t.Errorf("float: err = %v", err)
	}
}

func TestConfigAPIDefault(t *testing.T) {
	cfg, err := Load(dir("minimal"))
	if err != nil || !cfg.Server.ConfigAPI {
		t.Fatalf("config_api = %v (%v), want true by default", cfg.Server.ConfigAPI, err)
	}
	d := editDir(t)
	if _, err := Apply(d, Edit{File: FileConfig, Set: map[string]any{"retention.events_days": 7}}, fullTools); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(d, FileConfig)
	if err := os.WriteFile(p, []byte(strings.Replace(content(t, d, FileConfig), "[server]", "[server]\nconfig_api = false", 1)), 0o600); err != nil {
		t.Fatal(err)
	}
	if cfg, err = Load(d); err != nil || cfg.Server.ConfigAPI {
		t.Fatalf("config_api = %v (%v), want false", cfg.Server.ConfigAPI, err)
	}
}
