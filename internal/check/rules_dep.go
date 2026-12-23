package check

import (
	"context"
	"fmt"
	"path"
	"strings"

	"holaclaw/internal/config"
)

// dep001Rule: `guard_mode` is deprecated (ARCHITECTURE.md §7.1). It keeps
// working; the finding says what replaces it.
//
// @Deprecated DEP001: once the key is removed, keep the rule id retired in
// RULES.md (ids are never reused) and delete this rule and its test.
func dep001Rule() Rule {
	return Rule{
		ID:      "DEP001",
		Summary: "agent policy sets the deprecated guard_mode",
		Run: func(_ context.Context, in *Input) []Finding {
			if in.Config == nil {
				return nil
			}
			var out []Finding
			for _, name := range sortedKeys(in.Config.Agents) {
				p := in.Config.Agents[name].Policy
				if p.GuardMode == "" {
					continue
				}
				f := Finding{
					ID:       "DEP001",
					Severity: SeverityWarning,
					File:     path.Join("agents", name, config.FileAgent),
					Key:      "policy.guard_mode",
					Message:  fmt.Sprintf("policy.guard_mode = %q is deprecated", p.GuardMode),
					Fix:      "remove policy.guard_mode",
				}
				if keys := policyKeys(p, "ask", false); p.GuardMode == "auto" && len(keys) > 0 {
					f.Message += "; it hands " + strings.Join(keys, ", ") + " to the guard"
					f.Fix = "set " + strings.Join(keys, ", ") + " to \"guard\" and remove policy.guard_mode"
					// guard_mode never reached a detached run. [policy.task]
					// inherits [policy] at load, so an inherited ask looks
					// written: the fix says to write it, or the new "guard"
					// would reach tasks too.
					var task []string
					for _, r := range riskClasses {
						if p.Decision(r) == "ask" && p.Task.Decision(r) == "ask" {
							task = append(task, "policy.task."+r)
						}
					}
					if len(task) > 0 {
						f.Fix += "; set " + strings.Join(task, ", ") + " = \"ask\" so tasks still need a grant"
					}
				}
				out = append(out, f)
			}
			return out
		},
	}
}

// dep002Rule: `limits.reply_reserve` is deprecated (ARCHITECTURE.md §7.1). It
// keeps working, as the room a prompt leaves free; it was mostly set to get
// longer replies, which it no longer limits.
//
// @Deprecated DEP002: once the key is removed, keep the rule id retired in
// RULES.md (ids are never reused) and delete this rule and its test.
func dep002Rule() Rule {
	return Rule{
		ID:      "DEP002",
		Summary: "agent limits set the deprecated reply_reserve",
		Run: func(_ context.Context, in *Input) []Finding {
			if in.Config == nil {
				return nil
			}
			var out []Finding
			for _, name := range sortedKeys(in.Config.Agents) {
				a := in.Config.Agents[name]
				if a.Limits.ReplyReserve == 0 {
					continue
				}
				out = append(out, Finding{
					ID:       "DEP002",
					Severity: SeverityWarning,
					File:     path.Join("agents", name, config.FileAgent),
					Key:      "limits.reply_reserve",
					Message: fmt.Sprintf("limits.reply_reserve = %d is deprecated: it no longer limits a reply, "+
						"it only keeps that much of the window free", a.Limits.ReplyReserve),
					Fix: fmt.Sprintf("remove limits.reply_reserve; to limit a reply, set models.%s.max_output", a.Models.Chat),
				})
			}
			return out
		},
	}
}
