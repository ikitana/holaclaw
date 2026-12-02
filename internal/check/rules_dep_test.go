package check

import (
	"context"
	"strings"
	"testing"
)

// @Deprecated DEP001: delete with the rule.
func TestDEP001(t *testing.T) {
	withMode := func(mode string) *Input {
		cfg := minimalConfig()
		a := cfg.Agents["main"]
		a.Models.Guard = "jev"
		a.Policy.GuardMode = mode
		a.Policy.Exec, a.Policy.Task.Exec = "ask", "ask"
		a.Policy.Guest.Write = "ask"
		a.Policy.Tools = map[string]string{"files.write": "ask", "fetch": "allow"}
		cfg.Agents["main"] = a
		return &Input{Config: cfg}
	}
	t.Run("unset", func(t *testing.T) {
		if fs := dep001Rule().Run(context.Background(), withMode("")); len(fs) != 0 {
			t.Fatalf("findings = %v, want none", fs)
		}
	})
	t.Run("recommend: remove it", func(t *testing.T) {
		fs := dep001Rule().Run(context.Background(), withMode("recommend"))
		if len(fs) != 1 || fs[0].ID != "DEP001" || fs[0].Severity != SeverityWarning ||
			fs[0].Key != "policy.guard_mode" || fs[0].Fix != "remove policy.guard_mode" {
			t.Fatalf("findings = %+v", fs)
		}
	})
	t.Run("auto: names the classes it covers", func(t *testing.T) {
		fs := dep001Rule().Run(context.Background(), withMode("auto"))
		if len(fs) != 1 || fs[0].ID != "DEP001" || fs[0].Severity != SeverityWarning {
			t.Fatalf("findings = %+v", fs)
		}
		keys := `policy.exec, policy.guest.write, policy.tools."files.write"`
		for _, want := range []string{"set " + keys + ` to "guard"`, `keep policy.task.exec = "ask"`} {
			if !strings.Contains(fs[0].Fix, want) {
				t.Errorf("fix = %q, want %q", fs[0].Fix, want)
			}
		}
		if !strings.Contains(fs[0].Message, keys) || strings.Contains(fs[0].Fix, "fetch") {
			t.Errorf("finding = %+v", fs[0])
		}
	})
	t.Run("auto with no ask class: remove it", func(t *testing.T) {
		cfg := minimalConfig()
		a := cfg.Agents["main"]
		a.Policy.GuardMode = "auto"
		cfg.Agents["main"] = a
		fs := dep001Rule().Run(context.Background(), &Input{Config: cfg})
		if len(fs) != 1 || fs[0].Fix != "remove policy.guard_mode" {
			t.Fatalf("findings = %+v", fs)
		}
	})
}
