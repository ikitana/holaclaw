package check

import (
	"context"
	"fmt"
	"path"

	"holaclaw/internal/config"
)

// pol001Rule: a blanket exec = "allow" runs any command with no gate at all;
// "ask" plus a narrow exec_allow is the intended shape (docs/security.md).
func pol001Rule() Rule {
	return Rule{
		ID:      "POL001",
		Summary: "agent policy has exec = allow",
		Run: func(_ context.Context, in *Input) []Finding {
			if in.Config == nil {
				return nil
			}
			var out []Finding
			for _, name := range sortedKeys(in.Config.Agents) {
				a := in.Config.Agents[name]
				if a.Policy.Exec != "allow" {
					continue
				}
				out = append(out, Finding{
					ID:       "POL001",
					Severity: SeverityWarning,
					File:     path.Join("agents", name, config.FileAgent),
					Key:      "policy.exec",
					Message:  "policy.exec = \"allow\" runs any command with no approval",
					Fix:      "set policy.exec = \"ask\" and list allowed commands in policy.exec_allow",
				})
			}
			return out
		},
	}
}

// pol002Rule: listing the exec tool while the exec class is denied costs
// prompt tokens for a tool the gate will never let run.
func pol002Rule() Rule {
	return Rule{
		ID:      "POL002",
		Summary: "agent lists the exec tool but policy exec = deny",
		Run: func(_ context.Context, in *Input) []Finding {
			if in.Config == nil {
				return nil
			}
			var out []Finding
			for _, name := range sortedKeys(in.Config.Agents) {
				a := in.Config.Agents[name]
				if a.Policy.Exec != "deny" || !contains(a.Tools, "exec") {
					continue
				}
				out = append(out, Finding{
					ID:       "POL002",
					Severity: SeverityInfo,
					File:     path.Join("agents", name, config.FileAgent),
					Key:      "tools",
					Message:  fmt.Sprintf("agent %q lists the exec tool, but policy.exec = \"deny\" means it can never run", name),
					Fix:      "remove \"exec\" from tools to save prompt tokens",
				})
			}
			return out
		},
	}
}

// pol003Rule: a `guard` class hands its calls to the guard model, and without
// one the gate denies every one of them.
func pol003Rule() Rule {
	return Rule{
		ID:      "POL003",
		Summary: "agent policy has a guard class or override but no guard model",
		Run: func(_ context.Context, in *Input) []Finding {
			if in.Config == nil {
				return nil
			}
			var out []Finding
			for _, name := range sortedKeys(in.Config.Agents) {
				a := in.Config.Agents[name]
				if a.Models.Guard != "" {
					continue
				}
				for _, key := range policyKeys(a.Policy, "guard", true) {
					out = append(out, Finding{
						ID:       "POL003",
						Severity: SeverityError,
						File:     path.Join("agents", name, config.FileAgent),
						Key:      key,
						Message:  fmt.Sprintf("%s = \"guard\" but agent %q has no guard model, so every such call is denied", key, name),
						Fix:      "set models.guard, or set " + key + " to \"allow\", \"ask\" or \"deny\"",
					})
				}
			}
			return out
		},
	}
}

// pol004Rule: a guest is a stranger until an admin confirms them, and the
// default gives them no tools. ACC001 refuses the riskier classes under open
// access; this flags any opening at all.
func pol004Rule() Rule {
	return Rule{
		ID:      "POL004",
		Summary: "guest policy has a class that is not deny",
		Run: func(_ context.Context, in *Input) []Finding {
			if in.Config == nil {
				return nil
			}
			var out []Finding
			for _, name := range sortedKeys(in.Config.Agents) {
				a := in.Config.Agents[name]
				for _, r := range riskClasses {
					d := a.Policy.Guest.Decision(r)
					if d == "deny" {
						continue
					}
					key := "policy.guest." + r
					out = append(out, Finding{
						ID:       "POL004",
						Severity: SeverityWarning,
						File:     path.Join("agents", name, config.FileAgent),
						Key:      key,
						Message:  fmt.Sprintf("%s = %q gives a pending sender, a stranger, the %s tools", key, d, r),
						Fix:      "set " + key + " = \"deny\"; confirm or assign the people who need tools",
					})
				}
			}
			return out
		},
	}
}

// policyKeys names the policy keys set to value: the agent's classes, the
// guest's, the task's when withTask is set, and the per-tool overrides. A
// task class that holds the agent's value is named once, as the agent's: it
// is what a task inherits.
func policyKeys(p config.Policy, value string, withTask bool) []string {
	var out []string
	for _, r := range riskClasses {
		if p.Decision(r) == value {
			out = append(out, "policy."+r)
		}
	}
	for _, r := range riskClasses {
		if p.Guest.Decision(r) == value {
			out = append(out, "policy.guest."+r)
		}
	}
	for _, r := range riskClasses {
		if withTask && p.Task.Decision(r) == value && p.Decision(r) != value {
			out = append(out, "policy.task."+r)
		}
	}
	for _, t := range sortedKeys(p.Tools) {
		if p.Tools[t] == value {
			out = append(out, fmt.Sprintf("policy.tools.%q", t))
		}
	}
	return out
}

// riskClasses are the risk classes, in the order the docs list them.
var riskClasses = []string{"read", "write", "external", "exec"}
