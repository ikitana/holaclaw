package check

import (
	"context"
	"testing"
)

func TestPOL001(t *testing.T) {
	t.Run("allow", func(t *testing.T) {
		cfg := minimalConfig()
		a := cfg.Agents["main"]
		a.Policy.Exec = "allow"
		cfg.Agents["main"] = a
		fs := pol001Rule().Run(context.Background(), &Input{Config: cfg})
		if len(fs) != 1 || fs[0].ID != "POL001" || fs[0].Severity != SeverityWarning {
			t.Fatalf("findings = %+v", fs)
		}
	})
	t.Run("deny", func(t *testing.T) {
		fs := pol001Rule().Run(context.Background(), &Input{Config: minimalConfig()})
		if len(fs) != 0 {
			t.Fatalf("findings = %v, want none", fs)
		}
	})
}

func TestPOL004(t *testing.T) {
	t.Run("guest denied everything", func(t *testing.T) {
		if fs := pol004Rule().Run(context.Background(), &Input{Config: minimalConfig()}); len(fs) != 0 {
			t.Fatalf("findings = %v, want none", fs)
		}
	})
	t.Run("one finding per open class", func(t *testing.T) {
		cfg := minimalConfig()
		a := cfg.Agents["main"]
		a.Policy.Guest.Read, a.Policy.Guest.Exec, a.Policy.Guest.Write = "allow", "ask", "guard"
		cfg.Agents["main"] = a
		fs := pol004Rule().Run(context.Background(), &Input{Config: cfg})
		want := []string{"policy.guest.read", "policy.guest.write", "policy.guest.exec"}
		if len(fs) != len(want) {
			t.Fatalf("findings = %+v", fs)
		}
		for i, k := range want {
			if fs[i].ID != "POL004" || fs[i].Severity != SeverityWarning || fs[i].Key != k ||
				fs[i].File != "agents/main/agent.toml" {
				t.Errorf("finding %d = %+v, want key %s", i, fs[i], k)
			}
		}
	})
	t.Run("no config", func(t *testing.T) {
		if fs := pol004Rule().Run(context.Background(), &Input{}); fs != nil {
			t.Fatalf("findings = %v", fs)
		}
	})
}

func TestPOL003(t *testing.T) {
	guarded := func(guard string) *Input {
		cfg := minimalConfig()
		a := cfg.Agents["main"]
		a.Models.Guard = guard
		a.Policy.Exec, a.Policy.Task.Exec = "guard", "guard" // the task inherits it
		a.Policy.Guest.Write = "guard"
		a.Policy.Task.External = "guard"
		a.Policy.Tools = map[string]string{"files.write": "guard", "fetch": "ask"}
		cfg.Agents["main"] = a
		return &Input{Config: cfg}
	}
	t.Run("guard classes without a guard model", func(t *testing.T) {
		fs := pol003Rule().Run(context.Background(), guarded(""))
		want := []string{"policy.exec", "policy.guest.write", "policy.task.external", `policy.tools."files.write"`}
		if len(fs) != len(want) {
			t.Fatalf("findings = %+v", fs)
		}
		for i, k := range want {
			if fs[i].ID != "POL003" || fs[i].Severity != SeverityError || fs[i].Key != k {
				t.Errorf("finding %d = %+v, want key %s", i, fs[i], k)
			}
		}
	})
	t.Run("with a guard model", func(t *testing.T) {
		if fs := pol003Rule().Run(context.Background(), guarded("jev")); len(fs) != 0 {
			t.Fatalf("findings = %v, want none", fs)
		}
	})
	t.Run("no guard class", func(t *testing.T) {
		if fs := pol003Rule().Run(context.Background(), &Input{Config: minimalConfig()}); len(fs) != 0 {
			t.Fatalf("findings = %v, want none", fs)
		}
	})
}

func TestPOL002(t *testing.T) {
	t.Run("lists exec while denied", func(t *testing.T) {
		cfg := minimalConfig()
		a := cfg.Agents["main"]
		a.Tools = append(a.Tools, "exec")
		cfg.Agents["main"] = a
		fs := pol002Rule().Run(context.Background(), &Input{Config: cfg})
		if len(fs) != 1 || fs[0].ID != "POL002" || fs[0].Severity != SeverityInfo {
			t.Fatalf("findings = %+v", fs)
		}
	})
	t.Run("no exec tool", func(t *testing.T) {
		fs := pol002Rule().Run(context.Background(), &Input{Config: minimalConfig()})
		if len(fs) != 0 {
			t.Fatalf("findings = %v, want none", fs)
		}
	})
	t.Run("exec allowed, tool listed: not this rule's concern", func(t *testing.T) {
		cfg := minimalConfig()
		a := cfg.Agents["main"]
		a.Tools = append(a.Tools, "exec")
		a.Policy.Exec = "ask"
		cfg.Agents["main"] = a
		fs := pol002Rule().Run(context.Background(), &Input{Config: cfg})
		if len(fs) != 0 {
			t.Fatalf("findings = %v, want none", fs)
		}
	})
}
