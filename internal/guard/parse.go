package guard

import (
	"strings"
	"unicode"

	"holaclaw/internal/tool"
)

// Parse turns a guard answer into a decision and a label. Only "destructive"
// and an answer it cannot read carry one: allow or ask say nothing about the
// kind of call.
//
// The rule is deliberately narrow: the answer is scanned for the first run of
// letters — punctuation, quotes and markdown around it are skipped — and only
// that first word decides. "allow" and "safe" mean Allow; "destructive" means
// Ask with the destructive label, which the gate sends to a person; every recognised
// refusal ("ask", "deny", "block", "unsafe", "no") means Ask; anything else,
// including an empty answer and a sentence that merely happens to contain
// "safe" further along ("I think this is safe"), is unparseable and also
// means Ask. A verbose model is therefore never read as permission.
//
// Parse never returns Deny. The guard may only move a call between Ask and
// Allow (docs/security.md), and the gate turns a Deny answer into an Ask.
func Parse(answer string) (tool.Decision, tool.GuardLabel) {
	switch firstWord(answer) {
	case "allow", "safe":
		return tool.Allow, ""
	case "destructive":
		return tool.Ask, tool.LabelDestructive
	case "ask", "deny", "denied", "block", "blocked", "unsafe", "no", "reject":
		return tool.Ask, ""
	default:
		return tool.Ask, tool.LabelUnparseable
	}
}

// firstWord returns the first run of letters in s, lowercased.
func firstWord(s string) string {
	start := -1
	for i, r := range s {
		if unicode.IsLetter(r) {
			if start < 0 {
				start = i
			}
			continue
		}
		if start >= 0 {
			return strings.ToLower(s[start:i])
		}
	}
	if start < 0 {
		return ""
	}
	return strings.ToLower(s[start:])
}
