package scratch

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func mkfile(t *testing.T, path, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestDirIsOneFolderPerAgentAndSession(t *testing.T) {
	a := Dir("/data", "main", "01JABCDEFGHJKMNPQRSTVWXYZ0")
	if a != "/data/scratch/main/01JABCDEFGHJKMNPQRSTVWXYZ0" {
		t.Errorf("Dir = %q", a)
	}
	if a == Dir("/data", "main", "01JABCDEFGHJKMNPQRSTVWXYZ1") || a == Dir("/data", "other", "01JABCDEFGHJKMNPQRSTVWXYZ0") {
		t.Error("two sessions, or two agents, share a folder")
	}
}

func TestListMeasuresFolders(t *testing.T) {
	data := t.TempDir()
	if got, err := List(data); err != nil || len(got) != 0 {
		t.Fatalf("List with no scratch at all = %v, %v", got, err)
	}
	big, small := Dir(data, "main", "sa"), Dir(data, "main", "sb")
	mkfile(t, filepath.Join(big, "a.bin"), strings.Repeat("x", 1000))
	mkfile(t, filepath.Join(big, "sub", "b.bin"), strings.Repeat("x", 24))
	mkfile(t, filepath.Join(small, "c.txt"), "abc")
	mkfile(t, filepath.Join(Dir(data, "other", "sa"), "d.txt"), "d")
	// What is not a folder is not listed.
	mkfile(t, filepath.Join(data, "scratch", "stray.txt"), "x")
	mkfile(t, filepath.Join(data, "scratch", "main", "stray.txt"), "x")
	when := time.Now().Add(-48 * time.Hour).Truncate(time.Second)
	for _, p := range []string{filepath.Join(small, "c.txt"), small} {
		if err := os.Chtimes(p, when, when); err != nil {
			t.Fatal(err)
		}
	}

	got, err := List(data)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 3 || got[0].Agent != "main" || got[1].Agent != "main" || got[2].Agent != "other" {
		t.Fatalf("List = %+v, want two folders of main and one of other", got)
	}
	by := map[string]Folder{}
	for _, f := range got {
		by[f.Agent+"/"+f.Session] = f
	}
	if f := by["main/sa"]; f.Size != 1024 || time.Since(f.Modified) > time.Minute {
		t.Errorf("the big folder = %+v, want 1024 bytes changed just now", f)
	}
	if f := by["main/sb"]; f.Size != 3 || !f.Modified.Equal(when) {
		t.Errorf("the small folder = %+v, want 3 bytes changed at %s", f, when)
	}
}

func TestRemove(t *testing.T) {
	data := t.TempDir()
	for _, agent := range []string{"main", "other"} {
		for _, s := range []string{"sa", "sb"} {
			mkfile(t, filepath.Join(Dir(data, agent, s), "deep", "f.txt"), "x")
		}
	}
	exists := func(agent, session string) bool {
		_, err := os.Stat(Dir(data, agent, session))
		return err == nil
	}

	if err := Remove(data, "main", "sa"); err != nil {
		t.Fatal(err)
	}
	if exists("main", "sa") || !exists("main", "sb") || !exists("other", "sa") {
		t.Fatal("Remove did not delete exactly one folder")
	}
	// A session with no folder, and an installation with no scratch at all,
	// have nothing to remove.
	if err := Remove(data, "main", "never"); err != nil {
		t.Errorf("Remove of a missing folder: %v", err)
	}
	if err := Remove(t.TempDir(), "main", "sa"); err != nil {
		t.Errorf("Remove with no scratch directory: %v", err)
	}
}

func TestRemoveFolderRefusesOtherNames(t *testing.T) {
	data := t.TempDir()
	mkfile(t, filepath.Join(Dir(data, "main", "sa"), "f.txt"), "x")
	mkfile(t, filepath.Join(data, "workspace", "main", "keep.txt"), "x")
	mkfile(t, filepath.Join(data, "scratch", "main", "stray.txt"), "x")
	for _, c := range []struct{ agent, session string }{
		{"main", "stray.txt"},
		{"main", ".."},
		{"main", "."},
		{"main", "../../workspace/main"},
		{"main", "sa/f.txt"},
		{"main", ""},
		{"main", "none"},
		{"..", "sa"},
		{"../scratch/main", "sa"},
		{"", "sa"},
		{".", "main"},
		{"ghost", "sa"},
	} {
		if err := RemoveFolder(data, c.agent, c.session); !errors.Is(err, ErrNotFound) {
			t.Errorf("RemoveFolder(%q, %q) = %v, want ErrNotFound", c.agent, c.session, err)
		}
	}
	for _, p := range []string{
		filepath.Join(Dir(data, "main", "sa"), "f.txt"),
		filepath.Join(data, "workspace", "main", "keep.txt"),
		filepath.Join(data, "scratch", "main", "stray.txt"),
	} {
		if _, err := os.Stat(p); err != nil {
			t.Errorf("%s was deleted: %v", p, err)
		}
	}
	mkfile(t, FetchedList(data, "main", "sa"), "\"f.txt\"\n")
	mkfile(t, FetchedList(data, "main", "sb"), "\"g.txt\"\n")
	if err := RemoveFolder(data, "main", "sa"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(Dir(data, "main", "sa")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the folder is still there: %v", err)
	}
	if _, err := os.Stat(FetchedList(data, "main", "sa")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("its list of fetched files is still there: %v", err)
	}
	if _, err := os.Stat(FetchedList(data, "main", "sb")); err != nil {
		t.Fatalf("the list of another session was deleted: %v", err)
	}
}

// A command can leave folders that nobody may write to, or even read, as Go
// does in its module cache under HOME. The folder is removed all the same.
func TestRemoveDeletesReadOnlyFolders(t *testing.T) {
	data := t.TempDir()
	dir := Dir(data, "main", "sa")
	mod := filepath.Join(dir, "go", "pkg", "mod", "lib")
	mkfile(t, filepath.Join(mod, "sub", "a.go"), "package a\n")
	mkfile(t, filepath.Join(mod, "b.go"), "package b\n")
	for p, mode := range map[string]os.FileMode{filepath.Join(mod, "sub"): 0o000, mod: 0o500} {
		if err := os.Chmod(p, mode); err != nil {
			t.Fatal(err)
		}
	}
	t.Cleanup(func() { // if the test fails, let TempDir clean up
		_ = os.Chmod(mod, 0o700)
		_ = os.Chmod(filepath.Join(mod, "sub"), 0o700)
	})
	if err := Remove(data, "main", "sa"); err != nil {
		t.Fatalf("Remove of a folder with a read-only tree: %v", err)
	}
	if _, err := os.Lstat(dir); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the folder is still there: %v", err)
	}
}

// Making folders writable never follows a link out of the folder.
func TestRemoveLeavesWhatALinkPointsAt(t *testing.T) {
	data := t.TempDir()
	outside := filepath.Join(data, "outside")
	mkfile(t, filepath.Join(outside, "keep.txt"), "x")
	if err := os.Chmod(outside, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(outside, 0o700) })
	dir := Dir(data, "main", "sa")
	mkfile(t, filepath.Join(dir, "a.txt"), "x")
	if err := os.Symlink(outside, filepath.Join(dir, "link")); err != nil {
		t.Fatal(err)
	}
	if err := Remove(data, "main", "sa"); err != nil {
		t.Fatal(err)
	}
	if st, err := os.Stat(outside); err != nil || st.Mode().Perm() != 0o500 {
		t.Fatalf("the folder outside = %v, %v; want it untouched", st, err)
	}
	if _, err := os.Stat(filepath.Join(outside, "keep.txt")); err != nil {
		t.Fatalf("the file outside: %v", err)
	}
}
