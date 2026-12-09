package connector

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/pelletier/go-toml/v2"

	"holaclaw/internal/config"
	"holaclaw/internal/fsutil"
)

// connectorsFile is connectors.toml in the config directory. The daemon
// writes it whole: under an exclusive flock on a sibling lock file it
// re-reads the file, changes one entry and swaps the new file in
// (fsutil.WriteAtomic, docs/connectors.md §4). Comments are not preserved; every
// other entry keeps its keys, `trusted` included. An edit that changes
// nothing writes nothing. Every rewrite leaves the file mode 0640, whatever
// it was before: it holds no secret, and the browser sidecar, which loads the
// whole config, reads it through its group (docs/browser.md §2). A file with
// no version gets the current one.
type connectorsFile struct {
	Version    int64                     `toml:"version"`
	Connectors map[string]map[string]any `toml:"connectors"`
}

const fileHeader = "# holaclaw connectors.toml — written by the daemon over the API, or by hand.\n" +
	"# Machine file: comments and formatting are not preserved on rewrite.\n\n"

func (m *Manager) filePath() string { return filepath.Join(m.o.Dir, config.FileConnectors) }

// writeEntry sets cfg's entry: url, auth, scopes and client_id, and
// allow_insecure_transport when cfg has it. Other keys are kept.
func (m *Manager) writeEntry(cfg config.Connector) error {
	return m.editFile(func(f *connectorsFile) bool {
		e := f.Connectors[cfg.ID]
		if e == nil {
			e = map[string]any{}
			f.Connectors[cfg.ID] = e
		}
		e["url"], e["auth"] = cfg.URL, cfg.Auth
		delete(e, "scopes")
		if cfg.Scopes != nil {
			e["scopes"] = cfg.Scopes
		}
		delete(e, "client_id")
		if cfg.ClientID != "" {
			e["client_id"] = cfg.ClientID
		}
		if cfg.AllowInsecureTransport {
			e["allow_insecure_transport"] = true
		}
		return true
	})
}

// removeEntry deletes id's entry; a missing file or entry is no error and
// leaves the file as it is.
func (m *Manager) removeEntry(id string) error {
	return m.editFile(func(f *connectorsFile) bool {
		if _, ok := f.Connectors[id]; !ok {
			return false
		}
		delete(f.Connectors, id)
		return true
	})
}

// hasEntry reports whether connectors.toml on disk names id.
func (m *Manager) hasEntry(id string) (bool, error) {
	m.fileMu.Lock()
	defer m.fileMu.Unlock()
	f, err := m.readFile()
	if err != nil {
		return false, err
	}
	_, ok := f.Connectors[id]
	return ok, nil
}

// editFile re-reads the file under both locks and writes it back when apply
// reports a change. A symlink is read but never written through: the user
// manages that file (dotfiles, home-manager), so it is edited by hand.
func (m *Manager) editFile(apply func(*connectorsFile) bool) error {
	m.fileMu.Lock()
	defer m.fileMu.Unlock()
	path := m.filePath()
	unlock, err := fsutil.Flock(path + ".lock")
	if err != nil {
		return fmt.Errorf("connector: %w", err)
	}
	defer unlock()
	if info, err := os.Lstat(path); err == nil {
		switch {
		case info.Mode()&os.ModeSymlink != 0:
			return ErrHandManaged
		case !info.Mode().IsRegular():
			return fmt.Errorf("connector: %s is not a regular file", config.FileConnectors)
		}
	}
	f, err := m.readFile()
	if err != nil {
		return err
	}
	if !apply(f) {
		return nil
	}
	body, err := toml.Marshal(f)
	if err != nil {
		return fmt.Errorf("connector: encode %s: %w", config.FileConnectors, err)
	}
	if err := fsutil.WriteAtomic(path, append([]byte(fileHeader), body...), 0o640); err != nil {
		return fmt.Errorf("connector: %w", err)
	}
	return nil
}

// readFile parses connectors.toml; a missing file is an empty one. A file
// that does not parse, or has a top-level key config would refuse, is an
// error, never overwritten.
func (m *Manager) readFile() (*connectorsFile, error) {
	f := &connectorsFile{Version: config.CurrentVersion, Connectors: map[string]map[string]any{}}
	b, err := os.ReadFile(m.filePath())
	if errors.Is(err, os.ErrNotExist) {
		return f, nil
	}
	if err != nil {
		return nil, fmt.Errorf("connector: %w", err)
	}
	if err := toml.NewDecoder(bytes.NewReader(b)).DisallowUnknownFields().Decode(f); err != nil {
		return nil, ErrBadFile // the decoder's text may quote the file
	}
	if f.Connectors == nil {
		f.Connectors = map[string]map[string]any{}
	}
	return f, nil
}
