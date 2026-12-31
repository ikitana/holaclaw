package app

import (
	"testing"

	"holaclaw/internal/tokens"
	"holaclaw/internal/tool"
)

// TestSchemaSizes holds the description of every built-in tool to
// tool.MaxDescriptionTokens and logs the budget. The registry is the one the
// daemon registers, so a new tool cannot be left out. Nothing checks the cap
// at runtime: this test is the check.
func TestSchemaSizes(t *testing.T) {
	r, err := NewRegistry()
	if err != nil {
		t.Fatalf("NewRegistry: %v", err)
	}
	names := r.Names()
	if len(names) == 0 {
		t.Fatal("no tool is registered")
	}
	total := 0
	for _, name := range names {
		tl, _ := r.Get(name)
		s := tl.Spec()
		size, n := tool.SchemaTokens(s), tokens.Estimate(s.Description)
		total += size
		t.Logf("%-16s %3d tokens, description %3d", name, size, n)
		if n > tool.MaxDescriptionTokens {
			t.Errorf("%s: description is %d tokens, cap is %d", name, n, tool.MaxDescriptionTokens)
		}
	}
	t.Logf("%-16s %3d tokens", "TOTAL", total)
}
