package tools

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"holaclaw/internal/tool"
)

// folders is the workspace of an agent and the scratch folders of two of its
// conversations, none of them created yet.
type folders struct {
	ws, mine, theirs string
}

func newFolders(t *testing.T) folders {
	t.Helper()
	base := t.TempDir()
	return folders{
		ws:     filepath.Join(base, "workspace", "main"),
		mine:   filepath.Join(base, "scratch", "main", "aaaa"),
		theirs: filepath.Join(base, "scratch", "main", "bbbb"),
	}
}

// exists reports a file, a folder or a link at p.
func exists(p string) bool {
	_, err := os.Lstat(p)
	return err == nil
}

// runIn executes one registered tool as a conversation whose scratch folder
// is scratch.
func runIn(t *testing.T, r *tool.Registry, name, ws, scratch string, args map[string]any) tool.Result {
	t.Helper()
	tl, ok := r.Get(name)
	if !ok {
		t.Fatalf("tool %s is not registered", name)
	}
	raw, err := json.Marshal(args)
	if err != nil {
		t.Fatal(err)
	}
	res, err := tl.Run(context.Background(), tool.Call{CallID: "c1", Name: name, Args: raw, Workspace: ws, Scratch: scratch})
	if err != nil {
		t.Fatalf("%s returned a Go error: %v", name, err)
	}
	return res
}

func TestScratchPaths(t *testing.T) {
	f := newFolders(t)
	blobs := &fakeBlobs{}
	r := registry(t, Deps{Blobs: blobs})

	// A relative path is in the scratch folder and creates it, private to the
	// daemon's user. Nothing lands in the workspace.
	note := filepath.Join(f.mine, "work", "note.txt")
	res := runIn(t, r, "files.write", f.ws, f.mine, map[string]any{"path": "work/note.txt", "content": "draft\n"})
	if res.IsError || !strings.Contains(res.Text, "work/note.txt") {
		t.Fatalf("write to scratch = %q (err=%v)", res.Text, res.IsError)
	}
	if st, err := os.Stat(f.mine); err != nil || st.Mode().Perm() != 0o700 {
		t.Fatalf("scratch folder mode = %v, %v; want 0700", st.Mode().Perm(), err)
	}
	if exists(filepath.Join(f.ws, "work")) {
		t.Fatal("relative write landed in the workspace")
	}
	// The absolute path is the same file, and no path lists the folder.
	if res = runIn(t, r, "files.read", f.ws, f.mine, map[string]any{"path": "work/note.txt"}); res.IsError || res.Text != "draft\n" {
		t.Fatalf("relative read from scratch = %q (err=%v)", res.Text, res.IsError)
	}
	if res = runIn(t, r, "files.list", f.ws, f.mine, map[string]any{}); res.IsError || res.Text != "work/\n" {
		t.Fatalf("list with no path = %q (err=%v)", res.Text, res.IsError)
	}
	if res = runIn(t, r, "files.read", f.ws, f.mine, map[string]any{"path": note}); res.IsError || res.Text != "draft\n" {
		t.Fatalf("read from scratch = %q (err=%v)", res.Text, res.IsError)
	}
	if res = runIn(t, r, "files.list", f.ws, f.mine, map[string]any{"path": f.mine}); res.IsError || res.Text != "work/\n" {
		t.Fatalf("list of scratch = %q (err=%v)", res.Text, res.IsError)
	}
	if res = runIn(t, r, "attach", f.ws, f.mine, map[string]any{"path": note}); res.IsError || string(blobs.body) != "draft\n" {
		t.Fatalf("attach from scratch = %q (err=%v), stored %q", res.Text, res.IsError, blobs.body)
	}

	// The workspace takes an absolute path, and a relative one never reaches
	// it.
	shared := filepath.Join(f.ws, "shared.txt")
	if res = runIn(t, r, "files.write", f.ws, f.mine, map[string]any{"path": shared, "content": "all\n"}); res.IsError {
		t.Fatalf("absolute workspace write: %s", res.Text)
	}
	if got, err := os.ReadFile(shared); err != nil || string(got) != "all\n" {
		t.Fatalf("workspace file = %q, %v", got, err)
	}
	if exists(filepath.Join(f.mine, "shared.txt")) {
		t.Fatal("absolute workspace write landed in scratch")
	}
	if res = runIn(t, r, "files.list", f.ws, f.mine, map[string]any{"path": f.ws}); res.IsError || res.Text != "shared.txt\t4\n" {
		t.Fatalf("list of the workspace = %q (err=%v)", res.Text, res.IsError)
	}
	for _, name := range []string{"files.read", "attach"} {
		if res = runIn(t, r, name, f.ws, f.mine, map[string]any{"path": "shared.txt"}); !res.IsError {
			t.Fatalf("%s: a relative path reached the workspace: %q", name, res.Text)
		}
	}
}

// TestScratchIsolation is the containment test of the scratch folder: one
// conversation never reads, lists, writes or sends another's, whatever shape
// the path takes, and no path leaves the folder.
func TestScratchIsolation(t *testing.T) {
	f := newFolders(t)
	r := registry(t, Deps{Blobs: &fakeBlobs{}})
	secret := filepath.Join(f.theirs, "secret.txt")
	if res := runIn(t, r, "files.write", f.ws, f.theirs, map[string]any{"path": secret, "content": "theirs\n"}); res.IsError {
		t.Fatalf("setup: %s", res.Text)
	}
	outside := filepath.Join(filepath.Dir(filepath.Dir(f.ws)), "outside.txt")
	if err := os.WriteFile(outside, []byte("classified\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(f.mine, 0o700); err != nil {
		t.Fatal(err)
	}
	// Symlinks out of my scratch folder: to their file, to their folder, to
	// the file outside both. Each path below starts with all three, as
	// files.rm may have deleted one.
	link := func() {
		t.Helper()
		for name, target := range map[string]string{"file": secret, "dir": f.theirs, "out": outside} {
			if err := os.RemoveAll(filepath.Join(f.mine, name)); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(target, filepath.Join(f.mine, name)); err != nil {
				t.Fatal(err)
			}
		}
	}

	escapes := []string{
		secret,
		f.theirs,
		filepath.Join(f.mine, "..", "bbbb", "secret.txt"),
		f.mine + "/../bbbb/secret.txt",
		filepath.Join(f.mine, "file"),
		filepath.Join(f.mine, "dir", "secret.txt"),
		filepath.Join(f.mine, "out"),
		outside,
		filepath.Dir(f.mine),
		"/etc/passwd",
		"../../scratch/main/bbbb/secret.txt",
		"../bbbb/secret.txt",
		"file",
		"dir/secret.txt",
		"out",
	}
	// files.rm may delete a link that is in my folder: the link goes, and
	// what it points at stays, as the checks below hold it to.
	links := map[string]bool{filepath.Join(f.mine, "file"): true, filepath.Join(f.mine, "out"): true, "file": true, "out": true}
	for _, p := range escapes {
		link()
		for _, name := range []string{"files.read", "files.write", "files.list", "attach", "files.rm"} {
			res := runIn(t, r, name, f.ws, f.mine, map[string]any{"path": p, "content": "pwned"})
			if !res.IsError && (name != "files.rm" || !links[p]) {
				t.Errorf("%s(%q) succeeded: %q", name, p, res.Text)
			}
		}
	}
	if got, err := os.ReadFile(secret); err != nil || string(got) != "theirs\n" {
		t.Fatalf("the other conversation's file was touched: %q, %v", got, err)
	}
	if got, err := os.ReadFile(outside); err != nil || string(got) != "classified\n" {
		t.Fatalf("the file outside both folders was touched: %q, %v", got, err)
	}
}

func TestFilesRm(t *testing.T) {
	f := newFolders(t)
	r := registry(t, Deps{Blobs: &fakeBlobs{}})
	write := func(dir, rel string) {
		t.Helper()
		res := runIn(t, r, "files.write", f.ws, f.mine, map[string]any{"path": filepath.Join(dir, rel), "content": "x"})
		if res.IsError {
			t.Fatalf("setup %s: %s", rel, res.Text)
		}
	}
	for _, rel := range []string{"a.txt", "b.txt", "dir/c.txt", "dir/deep/d.txt", "keep/e.txt"} {
		write(f.mine, rel)
	}
	write(f.ws, "shared.txt")
	write(f.ws, "old/report.txt")

	// One file, by a path relative to the scratch folder, one folder, by its
	// absolute path, and one folder of the workspace.
	for _, p := range []string{"a.txt", filepath.Join(f.mine, "dir"), filepath.Join(f.ws, "old")} {
		if res := runIn(t, r, "files.rm", f.ws, f.mine, map[string]any{"path": p}); res.IsError || res.Text != "deleted "+p {
			t.Fatalf("files.rm(%q) = %q (err=%v)", p, res.Text, res.IsError)
		}
	}
	if exists(filepath.Join(f.mine, "a.txt")) || exists(filepath.Join(f.mine, "dir")) || exists(filepath.Join(f.ws, "old")) {
		t.Fatal("files.rm left what it was asked to delete")
	}
	if !exists(filepath.Join(f.mine, "b.txt")) || !exists(filepath.Join(f.mine, "keep", "e.txt")) || !exists(filepath.Join(f.ws, "shared.txt")) {
		t.Fatal("files.rm deleted more than its path")
	}

	// What is not there, no path at all, and a whole folder of the two, by
	// any name, are refused: nothing empties the scratch folder or the
	// workspace in one call.
	for _, p := range []string{"missing.txt", "", ".", "./", "keep/..", f.mine, f.mine + "/", f.ws, filepath.Join(f.ws, "old", "..")} {
		if res := runIn(t, r, "files.rm", f.ws, f.mine, map[string]any{"path": p}); !res.IsError {
			t.Errorf("files.rm(%q) succeeded: %q", p, res.Text)
		}
	}
	if !exists(filepath.Join(f.mine, "b.txt")) || !exists(filepath.Join(f.ws, "shared.txt")) {
		t.Fatal("a refused files.rm deleted something")
	}
}

// A command can leave folders that nobody may write to, as Go does in its
// module cache: files.rm deletes them all the same.
func TestFilesRmDeletesReadOnlyFolders(t *testing.T) {
	f := newFolders(t)
	r := registry(t, Deps{Blobs: &fakeBlobs{}})
	sub := filepath.Join(f.mine, "go", "pkg", "mod", "lib", "sub")
	if err := os.MkdirAll(sub, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(sub, "a.go"), []byte("package a\n"), 0o400); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{sub, filepath.Dir(sub)} {
		if err := os.Chmod(p, 0o500); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(p, 0o700) }) // if the test fails, let TempDir clean up
	}
	if res := runIn(t, r, "files.rm", f.ws, f.mine, map[string]any{"path": "go"}); res.IsError {
		t.Fatalf("files.rm of a read-only tree: %s", res.Text)
	}
	if exists(filepath.Join(f.mine, "go")) {
		t.Fatal("files.rm left the read-only tree")
	}
}

func TestNoScratch(t *testing.T) {
	ws := t.TempDir()
	r := registry(t, Deps{Blobs: &fakeBlobs{}})
	// A call with no scratch folder has no relative paths and runs no
	// command: none of them falls back to the shared workspace.
	for name, args := range map[string]map[string]any{
		"files.write": {"path": "a.txt", "content": "x"},
		"files.list":  {},
		"exec":        {"command": "pwd"},
		"files.rm":    {"path": "a.txt"},
	} {
		if res := runIn(t, r, name, ws, "", args); !res.IsError {
			t.Errorf("%s without a scratch folder succeeded: %q", name, res.Text)
		}
	}
	if ents, err := os.ReadDir(ws); err != nil || len(ents) != 0 {
		t.Fatalf("workspace after the refused calls = %v, %v; want it empty", ents, err)
	}
	// The workspace still takes an absolute path, and any other is refused.
	if res := runIn(t, r, "files.write", ws, "", map[string]any{"path": filepath.Join(ws, "a.txt"), "content": "x"}); res.IsError {
		t.Fatalf("absolute workspace write without scratch: %s", res.Text)
	}
	if res := runIn(t, r, "files.read", ws, "", map[string]any{"path": "/etc/hostname"}); !res.IsError {
		t.Errorf("absolute read outside the workspace succeeded: %q", res.Text)
	}
}

// A command of a conversation runs in its scratch folder, creating it, with
// that folder as its HOME, and never in the workspace.
func TestExecUsesTheConversationsScratch(t *testing.T) {
	f := newFolders(t)
	r := registry(t, Deps{})
	res := runIn(t, r, "exec", f.ws, f.mine, map[string]any{"command": "pwd; echo $HOME; echo made > by-exec.txt"})
	if res.IsError || !strings.Contains(res.Text, f.mine+"\n"+f.mine+"\n") {
		t.Fatalf("exec in scratch = %q", res.Text)
	}
	if got, err := os.ReadFile(filepath.Join(f.mine, "by-exec.txt")); err != nil || string(got) != "made\n" {
		t.Fatalf("file written by exec = %q, %v", got, err)
	}
	if st, err := os.Stat(f.mine); err != nil || st.Mode().Perm() != 0o700 {
		t.Fatalf("scratch folder mode = %v, %v; want 0700", st.Mode().Perm(), err)
	}
	if exists(f.ws) {
		t.Fatal("exec made the workspace")
	}
	// A scratch folder that can't be made fails the command: it does not run
	// in the shared workspace instead.
	blocked := filepath.Join(f.mine, "by-exec.txt", "scratch")
	if res = runIn(t, r, "exec", f.ws, blocked, map[string]any{"command": "pwd"}); !res.IsError {
		t.Fatalf("exec with an unusable scratch folder ran: %q", res.Text)
	}
}
