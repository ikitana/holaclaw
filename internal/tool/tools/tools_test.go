package tools

import (
	"context"
	"fmt"
	"io"
	"strings"
	"testing"

	"holaclaw/internal/provider"
	"holaclaw/internal/tokens"
	"holaclaw/internal/tool"
)

// fakeBlobs is a BlobPutter that keeps bodies in memory.
type fakeBlobs struct {
	mime string
	body []byte
	err  error
}

func (f *fakeBlobs) PutBlob(_ context.Context, r io.Reader, mime string) (string, int64, error) {
	if f.err != nil {
		return "", 0, f.err
	}
	b, err := io.ReadAll(r)
	if err != nil {
		return "", 0, err
	}
	f.body, f.mime = b, mime
	return strings.Repeat("ab", 32), int64(len(b)), nil
}

func registry(t *testing.T, d Deps) *tool.Registry {
	t.Helper()
	r := tool.NewRegistry()
	if err := Register(r, d); err != nil {
		t.Fatalf("Register: %v", err)
	}
	return r
}

// overCap says how a description breaks tool.MaxDescriptionTokens, the cap of
// docs/context.md, and "" when it fits. The tool's name and parameters are
// outside the cap.
func overCap(s provider.ToolSpec) string {
	if n := tokens.Estimate(s.Description); n > tool.MaxDescriptionTokens {
		return fmt.Sprintf("%s: description is %d tokens, cap is %d", s.Name, n, tool.MaxDescriptionTokens)
	}
	return ""
}

// checkDescription holds a tool's description to the cap.
func checkDescription(t *testing.T, s provider.ToolSpec) {
	t.Helper()
	if msg := overCap(s); msg != "" {
		t.Error(msg)
	}
}

// TestOverCap: a description one token over the cap is reported, and one at
// the cap is not.
func TestOverCap(t *testing.T) {
	at := provider.ToolSpec{Name: "fat", Description: strings.Repeat("word ", tool.MaxDescriptionTokens)}
	if msg := overCap(at); msg != "" {
		t.Errorf("a description at the cap is reported: %s", msg)
	}
	over := provider.ToolSpec{Name: "fat", Description: at.Description + "word"}
	if msg := overCap(over); !strings.Contains(msg, "fat: description is 101 tokens, cap is 100") {
		t.Errorf("overCap = %q, want the tool and both sizes", msg)
	}
}

// TestRegisterTakesALongDescription: the registry does not check the cap, so
// the daemon starts whatever a description weighs.
func TestRegisterTakesALongDescription(t *testing.T) {
	if err := tool.NewRegistry().Register(longTool{}); err != nil {
		t.Fatalf("Register: %v", err)
	}
}

// longTool is a tool with a description over the cap.
type longTool struct{}

func (longTool) Spec() provider.ToolSpec {
	return provider.ToolSpec{
		Name:        "long",
		Description: strings.Repeat("word ", tool.MaxDescriptionTokens+1),
		Parameters:  object{}.raw(),
	}
}
func (longTool) Risk() tool.Risk { return tool.RiskRead }
func (longTool) Run(context.Context, tool.Call) (tool.Result, error) {
	return tool.Result{}, nil
}

func TestRegisterTwiceFails(t *testing.T) {
	r := registry(t, Deps{})
	if err := Register(r, Deps{}); err == nil {
		t.Fatal("second Register succeeded, want duplicate error")
	}
}

func TestCapText(t *testing.T) {
	if got := capText("hello", 16); got != "hello" {
		t.Errorf("short text was changed: %q", got)
	}
	got := capText("héllo world", 4)
	if !strings.HasPrefix(got, "hé") || strings.Contains(got, "l world") {
		t.Errorf("capText = %q, want a truncated prefix", got)
	}
	if !strings.Contains(got, "[truncated ") {
		t.Errorf("capText = %q, want a truncation marker", got)
	}
	// The cut must land on a rune boundary: "é" is two bytes at offset 1..2.
	if !strings.HasPrefix(got, "hé") {
		t.Errorf("capText split a rune: %q", got)
	}
}

func TestRelPathRefusesEscapes(t *testing.T) {
	for _, p := range []string{"", "   ", "/etc/passwd", "../x", "..", "a/../../b"} {
		if got, err := relPath(p); err == nil {
			t.Errorf("relPath(%q) = %q, want an error", p, got)
		}
	}
	if got, err := relPath("./a/b.txt"); err != nil || got != "a/b.txt" {
		t.Errorf("relPath(./a/b.txt) = %q, %v", got, err)
	}
}
