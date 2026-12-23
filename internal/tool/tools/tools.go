// Package tools holds the built-in tools: files.read / files.write /
// files.list, files.rm, fetch, attach and exec. Every tool here assumes
// the policy gate already authorised the call (docs/security.md); what these
// tools enforce is containment — the workspace and scratch jails (os.Root),
// SSRF-safe dialling, a scrubbed
// exec environment — and the small-model rules of docs/context.md: flat parameters, short
// descriptions, capped results, bad input reported as a Result, never as a
// Go error.
package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"unicode/utf8"

	"holaclaw/internal/tool"
)

// BlobPutter stores an attachment body and returns its content address. The
// blob store is adapted to this interface by the daemon.
type BlobPutter interface {
	PutBlob(ctx context.Context, r io.Reader, mime string) (id string, size int64, err error)
}

// Deps is the wiring the built-in tools need.
type Deps struct {
	// Blobs is required by `attach`.
	Blobs BlobPutter
	// FetchAllowPrivate disables fetch's private-address guard.
	//
	// TESTS ONLY. It exists so unit tests can reach an httptest server on
	// loopback. Setting it in production re-opens the whole SSRF surface:
	// metadata services, loopback admin ports, the LAN.
	FetchAllowPrivate bool
	// Browser reads pages for fetch's `via: browser`. nil refuses every such
	// call as it would with the browser off.
	Browser BrowserBackend
	// ExecPath overrides the fixed PATH handed to exec children. Empty means
	// DefaultExecPath.
	ExecPath string
}

// Register adds every built-in tool to r.
func Register(r *tool.Registry, d Deps) error {
	all := []tool.Tool{
		&filesRead{},
		&filesWrite{},
		&filesList{},
		&filesRm{},
		newFetch(d.FetchAllowPrivate, d.Browser),
		&attachTool{blobs: d.Blobs},
		newExec(d.ExecPath),
	}
	for _, t := range all {
		if err := r.Register(t); err != nil {
			return err
		}
	}
	return nil
}

// capText truncates s to at most maxBytes on a rune boundary and appends a
// marker saying how much was dropped. Every tool result goes through it.
func capText(s string, maxBytes int) string {
	if len(s) <= maxBytes {
		return s
	}
	cut := maxBytes
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut] + fmt.Sprintf("\n[truncated %d bytes]", len(s)-cut)
}

// errf returns a one-line, actionable failure the model can recover from.
func errf(format string, a ...any) tool.Result {
	return tool.Result{Text: fmt.Sprintf(format, a...), IsError: true}
}

// decodeArgs unmarshals a call's arguments into dst. An empty body is an
// empty object.
func decodeArgs(raw json.RawMessage, dst any) error {
	if len(strings.TrimSpace(string(raw))) == 0 {
		return nil
	}
	return json.Unmarshal(raw, dst)
}

// openWorkspace opens the agent workspace as an os.Root, creating it if
// missing. Every filesystem operation of every tool goes through a Root, this
// one or the scratch folder's, so ".." and symlinks pointing outside are
// refused by the kernel-checked walk, not by string matching.
func openWorkspace(c tool.Call) (*os.Root, error) {
	dir, err := ensureWorkspace(c)
	if err != nil {
		return nil, err
	}
	return os.OpenRoot(dir)
}

// ensureWorkspace validates the workspace path and creates the directory.
func ensureWorkspace(c tool.Call) (string, error) {
	if !filepath.IsAbs(c.Workspace) {
		return "", fmt.Errorf("no workspace configured for this agent")
	}
	if err := os.MkdirAll(c.Workspace, 0o750); err != nil {
		return "", fmt.Errorf("workspace is unusable: %w", err)
	}
	return c.Workspace, nil
}

// openScratch opens the conversation's scratch folder as an os.Root, creating
// it if missing: the folder exists from its first use on.
func openScratch(c tool.Call) (*os.Root, error) {
	dir, err := ensureScratch(c)
	if err != nil {
		return nil, err
	}
	return os.OpenRoot(dir)
}

// ensureScratch validates the scratch path and creates the directory, private
// to the daemon's user.
func ensureScratch(c tool.Call) (string, error) {
	if !filepath.IsAbs(c.Scratch) {
		return "", fmt.Errorf("no scratch folder in this conversation")
	}
	if err := os.MkdirAll(c.Scratch, 0o700); err != nil {
		return "", fmt.Errorf("scratch folder is unusable: %w", err)
	}
	return c.Scratch, nil
}

// place is a model-supplied path resolved to the folder it is in.
type place struct {
	root *os.Root
	// rel is the path inside root.
	rel string
	// shown is the path as results and errors name it: relative for a
	// relative path, absolute for an absolute one.
	shown string
	// scratch says root is the scratch folder, not the workspace.
	scratch bool
	// fetchedList is the list of what fetch saved in the scratch folder.
	fetchedList string
}

// attachment reports a path where attachment.open keeps its copies. Who sent
// the file is not known from its path, so every one of them is outside
// content.
func (p place) attachment() bool {
	return p.scratch && strings.HasPrefix(p.rel, attachmentsDir+string(filepath.Separator))
}

// markFetched lists rel, a path inside the scratch folder, as saved by fetch.
// Where a file came from is not known from its path, so fetch writes it down
// in c.Fetched, one quoted path a line. The list is outside the scratch
// folder and the workspace, so no path a tool takes can replace it.
func markFetched(c tool.Call, rel string) error {
	if !filepath.IsAbs(c.Fetched) {
		return fmt.Errorf("no list of fetched files in this conversation")
	}
	if err := os.MkdirAll(filepath.Dir(c.Fetched), 0o700); err != nil {
		return err
	}
	f, err := os.OpenFile(c.Fetched, os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o600)
	if err != nil {
		return err
	}
	_, err = fmt.Fprintf(f, "%q\n", filepath.Clean(rel))
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	return err
}

// fetched reports a file that fetch saved: outside content, like a page it
// reads. A file written over it later keeps the mark.
func (p place) fetched() bool {
	if !p.scratch {
		return false
	}
	list, err := os.ReadFile(p.fetchedList)
	if err != nil {
		return false
	}
	want := strconv.Quote(p.rel)
	for line := range strings.Lines(string(list)) {
		if strings.TrimSuffix(line, "\n") == want {
			return true
		}
	}
	return false
}

// outside reports a file that holds what someone else wrote: a copy of an
// attachment, or a file that fetch saved.
func (p place) outside() bool { return p.attachment() || p.fetched() }

// openPath resolves a model-supplied path and opens the folder it is in. A
// relative path is in this call's scratch folder, so a file is private unless
// the model names the workspace, and a call with no scratch folder has no
// relative paths. An absolute one must be under the scratch folder or the
// workspace, and anything else is refused: the folder comes
// from where the path points, never from a name the model gives. The caller
// closes the Root.
func openPath(c tool.Call, p string) (place, error) {
	p = strings.TrimSpace(p)
	if !filepath.IsAbs(p) {
		rel, err := relPath(p)
		if err != nil {
			return place{}, err
		}
		root, err := openScratch(c)
		return place{root: root, rel: rel, shown: rel, scratch: true, fetchedList: c.Fetched}, err
	}
	clean := filepath.Clean(p)
	if rel, ok := inside(c.Scratch, clean); ok {
		root, err := openScratch(c)
		return place{root: root, rel: rel, shown: clean, scratch: true, fetchedList: c.Fetched}, err
	}
	if rel, ok := inside(c.Workspace, clean); ok {
		root, err := openWorkspace(c)
		return place{root: root, rel: rel, shown: clean}, err
	}
	return place{}, fmt.Errorf("path must be relative to your scratch folder, or absolute inside it or the workspace %s, not %q", c.Workspace, p)
}

// inside reports where the clean absolute path p is under dir. It only picks
// the Root: the Root's own walk is what holds a symlink or a ".." inside.
func inside(dir, p string) (string, bool) {
	if !filepath.IsAbs(dir) {
		return "", false
	}
	rel, err := filepath.Rel(dir, p)
	if err != nil || !filepath.IsLocal(rel) {
		return "", false
	}
	return rel, true
}

// relPath validates a model-supplied relative path before it reaches a Root:
// it must be relative and free of "..". The Root enforces the same thing;
// this only turns the common mistakes into a readable message.
func relPath(p string) (string, error) {
	p = strings.TrimSpace(p)
	if p == "" {
		return "", fmt.Errorf("path is required")
	}
	if filepath.IsAbs(p) {
		return "", fmt.Errorf("path must be relative, not %q", p)
	}
	c := filepath.Clean(p)
	if c == ".." || strings.HasPrefix(c, ".."+string(filepath.Separator)) {
		return "", fmt.Errorf("path must stay inside its folder, not %q", p)
	}
	return c, nil
}

// jailErr renders a Root failure. p is the path as the model gave it.
func jailErr(op, p string, err error) tool.Result {
	if os.IsNotExist(err) {
		return errf("%s: %s: no such file", op, p)
	}
	if os.IsPermission(err) {
		return errf("%s: %s: permission denied", op, p)
	}
	return errf("%s: %s: refused (outside the workspace and your scratch folder, or unreadable)", op, p)
}
