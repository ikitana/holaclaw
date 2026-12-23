package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"holaclaw/internal/api/gen"
	"holaclaw/internal/scratch"
)

func TestScratchListAndClear(t *testing.T) {
	e := startDaemon(t, "", "")
	data := e.daemon.App.DataDir

	code, out, errOut := runCLI(t, "", "scratch", "--config", e.dir)
	if code != 0 || out != "no scratch folders\n" {
		t.Fatalf("scratch with no folders: exit = %d\n%s%s", code, out, errOut)
	}

	folders := map[string]string{
		scratch.Dir(data, "main", "01JSMALL"): strings.Repeat("x", 10),
		scratch.Dir(data, "main", "01JBIG"):   strings.Repeat("x", 2000),
	}
	for dir, body := range folders {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "f.bin"), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	code, out, errOut = runCLI(t, "", "scratch", "--config", e.dir)
	if code != 0 {
		t.Fatalf("scratch: exit = %d\n%s%s", code, out, errOut)
	}
	stampRE := `\d{4}-\d\d-\d\d \d\d:\d\d:\d\dZ`
	want := regexp.MustCompile(`^AGENT +SESSION +SIZE +CHANGED\n` +
		`main +01JBIG +2000 +` + stampRE + `\n` +
		`main +01JSMALL +10 +` + stampRE + `\n$`)
	if !want.MatchString(out) {
		t.Fatalf("scratch list:\n%s", out)
	}

	for _, session := range []string{"01JSMALL", "01JBIG"} {
		code, out, errOut = runCLI(t, "", "scratch", "clear", "main", session, "--config", e.dir)
		if code != 0 || out != "cleared main "+session+"\n" {
			t.Fatalf("clear %s: exit = %d\n%s%s", session, code, out, errOut)
		}
	}
	for dir := range folders {
		if _, err := os.Stat(dir); !os.IsNotExist(err) {
			t.Errorf("%s is still there: %v", dir, err)
		}
	}

	// Clearing what is not there fails, and says so.
	for _, session := range []string{"01JSMALL", "nonsense"} {
		code, out, errOut = runCLI(t, "", "scratch", "clear", "main", session, "--config", e.dir)
		if code != 1 || out != "" || !strings.Contains(errOut, "not found") {
			t.Errorf("clear %q again: exit = %d\nstdout %q\nstderr %q", session, code, out, errOut)
		}
	}
}

func TestScratchUsage(t *testing.T) {
	for _, args := range [][]string{
		{"scratch", "extra"},
		{"scratch", "clear"},
		{"scratch", "clear", "main"},
		{"scratch", "clear", "main", "01JA", "extra"},
	} {
		if code, _, errOut := runCLI(t, "", args...); code != 2 || !strings.Contains(errOut, "usage: holaclaw scratch") {
			t.Errorf("%v: exit = %d, stderr = %q", args, code, errOut)
		}
	}
}

// A refusal from the daemon is reported, with nothing on stdout.
func TestScratchRefused(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/v1/status" {
			_ = json.NewEncoder(w).Encode(gen.Status{})
			return
		}
		w.WriteHeader(http.StatusInternalServerError)
		_ = json.NewEncoder(w).Encode(gen.Error{Code: "internal", Message: "the disk is gone"})
	}))
	t.Cleanup(srv.Close)
	for _, args := range [][]string{
		{"scratch"},
		{"scratch", "clear", "main", "01JA"},
	} {
		code, out, errOut := runCLI(t, "", append(args, "--addr", srv.URL)...)
		if code != 1 || out != "" || !strings.Contains(errOut, "the disk is gone") {
			t.Errorf("%v: exit = %d\nstdout %q\nstderr %q", args, code, out, errOut)
		}
	}
}
