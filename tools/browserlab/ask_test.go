package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"holaclaw/internal/provider"
)

// heard keeps the request it answers.
type heard struct {
	scripted
	req provider.Request
}

func (h *heard) Chat(ctx context.Context, req provider.Request) (provider.Stream, error) {
	h.req = req
	return h.scripted.Chat(ctx, req)
}

const openaiProvider = "[providers.p]\ntype = \"openai-compatible\"\nbase_url = \"http://127.0.0.1:1/v1\"\nauth = \"none\"\n"

func newAsk(t *testing.T, config string, resp *provider.Response) (*asker, *heard, string) {
	t.Helper()
	dir := writeConfig(t, config)
	h := &heard{scripted: scripted{resp: []*provider.Response{resp}}}
	k, err := newAsker(dir, "main", provider.Model{Name: "driver", Context: 32768, Tools: true}, h)
	if err != nil {
		t.Fatal(err)
	}
	return k, h, dir
}

func TestAskTheAgent(t *testing.T) {
	on := openaiProvider + "[browser]\nsocket = \"/run/none.sock\"\n"
	k, h, dir := newAsk(t, on, says(browserTool, `{"intent":"Find the price of X","url":"https://shop.example/"}`))
	got, err := k.ask(context.Background(), "how much is X?")
	if err != nil || !got.Found || got.Request != "Find the price of X" || got.URL != "https://shop.example/" {
		t.Fatalf("asked = %+v, %v", got, err)
	}
	last := h.req.Messages[len(h.req.Messages)-1].Text()
	if !strings.Contains(h.req.System, "Hello.") || !strings.Contains(last, "how much is X?") || !strings.Contains(last, "now: ") {
		t.Errorf("not the agent's own prompt: %q / %q", h.req.System, last)
	}
	if _, err := os.Stat(filepath.Join(dir, "data")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the agent's data directory was touched: %v", err)
	}

	// Another tool first is an answer too, and is not run.
	k, _, _ = newAsk(t, on, says("web.search", `{"query":"X"}`))
	if got, err := k.ask(context.Background(), "how much is X?"); err != nil || got.Found || len(got.Calls) != 1 || got.Calls[0].Name != "web.search" {
		t.Errorf("asked = %+v, %v", got, err)
	}
	if _, err := k.ask(context.Background(), " "); err == nil {
		t.Error("asked an empty message")
	}

	k, _, _ = newAsk(t, openaiProvider, says("finish", `{}`))
	if _, err := k.ask(context.Background(), "x"); err == nil || !strings.Contains(err.Error(), browserTool) {
		t.Errorf("an agent without the browser: %v", err)
	}
}

func TestAskFromThePage(t *testing.T) {
	b := newBench(t, &scripted{hang: true})
	b.lab.models.noAsk = "no agent"
	if code, msg := b.post("/api/ask", askIn{Message: "x"}); code == http.StatusOK || msg != "no agent" {
		t.Errorf("without an agent: %d %q", code, msg)
	}
	k, _, _ := newAsk(t, openaiProvider+"[browser]\nsocket = \"/run/none.sock\"\n", says(browserTool, `{"intent":"y"}`))
	b.lab.models.ask = k
	raw, _ := json.Marshal(askIn{Message: "x"})
	resp, err := http.Post(b.srv.URL+"/api/ask", "application/json", bytes.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	var got asked
	if err := json.NewDecoder(resp.Body).Decode(&got); err != nil || got.Request != "y" {
		t.Fatalf("asked = %+v, %v", got, err)
	}
	if rs, _ := b.lab.store.runs(); len(rs) != 0 || b.lab.current() != nil {
		t.Error("asking started a run")
	}
}

func TestCodexChatLeavesTheLabOpen(t *testing.T) {
	dir := writeConfig(t, openaiProvider+"[providers.c]\ntype = \"codex\"\nauth = \"subscription\"\n[models.sub]\nprovider = \"c\"\nid = \"sub\"\ncontext = 8192\ntools = true\n")
	m, err := loadModels(modelFlags{configDir: dir, chat: "sub"})
	if err != nil || m.ask != nil || !strings.Contains(m.noAsk, "--chat") {
		t.Fatalf("models = %+v, %v", m, err)
	}
}

func TestModelLabel(t *testing.T) {
	for want, m := range map[string]provider.Model{
		"vendor/x-1 (cloud)": {ID: "vendor/x-1", Name: "cloud"},
		"x-1":                {ID: "x-1", Name: "x-1"},
		"cloud":              {Name: "cloud"},
	} {
		if got := modelLabel(m); got != want {
			t.Errorf("label = %q, want %q", got, want)
		}
	}
}
