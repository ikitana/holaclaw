// Package scratch names and manages the scratch folders: one private folder
// per conversation, under <data_dir>/scratch/<agent>/<session id>
// (docs/sessions.md §8), and the list of what fetch saved in each, under
// <data_dir>/fetched. A folder lasts as long as its session: the daemon
// removes it when the session is deleted, an agent deletes from its own with
// files.rm, and an operator clears any of them with `holaclaw scratch clear`.
package scratch

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// ErrNotFound is returned for a folder that does not exist, and for an agent
// or a session id that cannot name one.
var ErrNotFound = errors.New("scratch: no such folder")

// Dir is the scratch folder of a session of an agent. It is not created.
func Dir(dataDir, agent, session string) string {
	return filepath.Join(dataDir, "scratch", agent, session)
}

// FetchedList is the file that lists what fetch saved in the scratch folder of
// a session of an agent. It is outside the folder, where no path a tool takes
// reaches it. It is not created.
func FetchedList(dataDir, agent, session string) string {
	return filepath.Join(dataDir, "fetched", agent, session)
}

// Folder is one scratch folder on disk.
type Folder struct {
	Agent string
	// Session is the id of the session it belongs to: the folder's name.
	Session string
	// Size is the bytes of the regular files in it.
	Size int64
	// Modified is the newest change of the folder or anything in it.
	Modified time.Time
}

// List returns every scratch folder under dataDir, by agent and then by
// session.
func List(dataDir string) ([]Folder, error) {
	base := filepath.Join(dataDir, "scratch")
	agents, err := os.ReadDir(base)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("scratch: %w", err)
	}
	var out []Folder
	for _, a := range agents {
		if !a.IsDir() {
			continue
		}
		dirs, err := os.ReadDir(filepath.Join(base, a.Name()))
		if err != nil {
			return nil, fmt.Errorf("scratch: %w", err)
		}
		for _, d := range dirs {
			if !d.IsDir() {
				continue
			}
			f := Folder{Agent: a.Name(), Session: d.Name()}
			f.Size, f.Modified = measure(filepath.Join(base, a.Name(), d.Name()))
			out = append(out, f)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Agent != out[j].Agent {
			return out[i].Agent < out[j].Agent
		}
		return out[i].Session < out[j].Session
	})
	return out, nil
}

// measure walks a folder for its size and its newest change. What cannot be
// read, or goes away while it is walked, is left out: the folder is in use.
func measure(dir string) (size int64, modified time.Time) {
	_ = filepath.WalkDir(dir, func(_ string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil //nolint:nilerr // skip what cannot be read
		}
		info, err := d.Info()
		if err != nil {
			return nil //nolint:nilerr // gone since it was listed
		}
		if info.Mode().IsRegular() {
			size += info.Size()
		}
		if info.ModTime().After(modified) {
			modified = info.ModTime()
		}
		return nil
	})
	return size, modified
}

// Remove deletes the scratch folder of a session of an agent, if it has one.
func Remove(dataDir, agent, session string) error {
	err := RemoveFolder(dataDir, agent, session)
	if errors.Is(err, ErrNotFound) {
		return nil
	}
	return err
}

// RemoveFolder deletes one scratch folder by the session id List gives it,
// and its list of what fetch saved. It goes through an os.Root of the agent's
// folders, so no agent or session id reaches anything else.
func RemoveFolder(dataDir, agent, session string) error {
	if !oneName(session) || !oneName(agent) {
		return ErrNotFound
	}
	if err := os.Remove(FetchedList(dataDir, agent, session)); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("scratch: %w", err)
	}
	root, err := os.OpenRoot(filepath.Join(dataDir, "scratch", agent))
	if errors.Is(err, fs.ErrNotExist) {
		return ErrNotFound
	}
	if err != nil {
		return fmt.Errorf("scratch: %w", err)
	}
	defer root.Close() //nolint:errcheck // nothing was written through it
	if info, err := root.Lstat(session); err != nil || !info.IsDir() {
		if err == nil || errors.Is(err, fs.ErrNotExist) {
			return ErrNotFound
		}
		return fmt.Errorf("scratch: %w", err)
	}
	if err := RemoveAll(root, session); err != nil {
		return fmt.Errorf("scratch: %w", err)
	}
	return nil
}

// RemoveAll deletes name under root, with everything in it. A command can
// leave folders nobody may write to, as Go does in its module cache under
// HOME, so each folder is made writable before what it holds is removed.
func RemoveAll(root *os.Root, name string) error {
	if info, err := root.Lstat(name); err == nil && info.IsDir() {
		_ = fs.WalkDir(root.FS(), filepath.ToSlash(name), func(p string, d fs.DirEntry, err error) error {
			if err == nil && d.IsDir() {
				_ = root.Chmod(p, 0o700) // what stays closed fails the removal below
			}
			return nil
		})
	}
	return root.RemoveAll(name)
}

// oneName reports whether s can name one folder: a single path element.
func oneName(s string) bool {
	return s != "" && s != "." && s != ".." && !strings.ContainsAny(s, `/\`)
}
