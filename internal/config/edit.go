package config

import (
	"errors"
	"fmt"
	"io/fs"
	"math"
	"os"
	"path"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"

	"github.com/pelletier/go-toml/v2"

	"holaclaw/internal/fsutil"
)

// Edit is one change to one config file: keys to set and keys to remove, as
// TOML dotted keys (`models.fast.context`, `policy.tools."browser.do"`). It
// is applied whole or not at all.
type Edit struct {
	// File is config.toml, channels.toml or agents/<name>/agent.toml.
	// connectors.toml and auth.toml have their own writers.
	File string
	// Set maps a key to its value: a string, a number, a boolean, a list of
	// strings, or a table of those by key, which replaces the whole table the
	// key names.
	Set map[string]any
	// Unset names keys to remove, a whole table included.
	Unset []string
}

var (
	// ErrBadEdit is an edit that cannot be applied as asked: a file or a key
	// that is not editable, a malformed key, a table where a value belongs.
	// The wrapping error says which.
	ErrBadEdit = errors.New("config: bad edit")
	// ErrHandManaged means the file, or a directory on the way to it, is a
	// symlink, which the daemon reads but never writes through: whoever
	// links it there (dotfiles, home-manager) edits it by hand.
	ErrHandManaged = errors.New("config: the file is a symlink the daemon does not write")
	// ErrBadFile means a file of the directory cannot be shown or rewritten
	// as it is: it does not parse, or it holds a literal secret.
	ErrBadFile = errors.New("config: the file does not parse; fix it by hand")
)

// editHeader opens every file Apply writes.
const editHeader = "# Written by the holaclaw daemon over the API (`holaclaw config set`).\n" +
	"# Comments and formatting are not preserved on rewrite.\n\n"

// keyConfigAPI is the one key of config.toml no edit touches: the switch of
// the API that carries the edits.
const keyConfigAPI = "server.config_api"

// Apply makes one edit to the config directory and reports whether a file
// changed. Under an exclusive lock on the directory it re-reads the file,
// applies the edit to its TOML tree and validates the whole directory with
// the result in place, as Load and Validate do; knownTools is Validate's.
// Only then is the file swapped in (fsutil.WriteAtomic), keeping its mode.
//
// An edit that does not validate returns the Problems and writes nothing. A
// rewritten file loses its comments and formatting; an edit that changes
// nothing writes nothing. The daemon reads its config at start, so a change
// takes effect at the next one.
func Apply(dir string, e Edit, knownTools []string) (bool, error) {
	rel, err := editable(dir, e.File)
	if err != nil {
		return false, err
	}
	unlock, err := fsutil.Flock(filepath.Join(dir, FileConfig+".lock"))
	if err != nil {
		return false, fmt.Errorf("config: %w", err)
	}
	defer unlock()

	target := filepath.Join(dir, filepath.FromSlash(rel))
	if err := fsutil.NoSymlinks(dir, strings.Split(rel, "/")...); errors.Is(err, fsutil.ErrSymlink) {
		return false, fmt.Errorf("%w: %s", ErrHandManaged, rel)
	} else if err != nil {
		return false, fmt.Errorf("config: %w", err)
	}
	before, err := fileTree(target)
	if err != nil {
		return false, fmt.Errorf("%w: %s", err, rel)
	}
	after, _ := fileTree(target)
	if err := e.apply(after, fieldsOf(baseName(rel))); err != nil {
		return false, err
	}
	if rel == FileConfig && !reflect.DeepEqual(configAPI(before), configAPI(after)) {
		return false, fmt.Errorf("%w: %s is only changed in %s itself", ErrBadEdit, keyConfigAPI, FileConfig)
	}
	if reflect.DeepEqual(before, after) {
		return false, nil
	}
	body, err := toml.Marshal(after)
	if err != nil {
		return false, fmt.Errorf("%w: %s: %s", ErrBadEdit, rel, err)
	}
	body = append([]byte(editHeader), body...)

	cfg, err := load(source{dir: dir, over: rel, body: body})
	if err != nil {
		return false, err
	}
	if err := Validate(cfg, knownTools); err != nil {
		return false, err
	}
	if err := fsutil.ReplaceFile(target, body, 0o600); err != nil {
		return false, fmt.Errorf("config: write %s: %w", rel, err)
	}
	return true, nil
}

// FileValues is one editable config file as it is written.
type FileValues struct {
	File   string
	Values map[string]any
}

// Files returns the files Apply edits, as they are on disk now: config.toml,
// channels.toml when there is one, and every agent.toml. None of them may
// hold a secret (`api_key` only takes an `env:VAR` reference); a directory
// where one does anyway is an ErrBadFile, so no reader is handed it.
func Files(dir string) ([]FileValues, error) {
	if _, err := Load(dir); err != nil {
		var ps Problems
		if errors.As(err, &ps) {
			for _, p := range ps {
				if p.Code == CodeLiteralSecret {
					return nil, fmt.Errorf("%w: %s holds a literal secret", ErrBadFile, p.File)
				}
			}
		}
	}
	rels := []string{FileConfig, FileChannels}
	var ps Problems
	for _, name := range agentDirs(dir, &ps) {
		rels = append(rels, path.Join("agents", name, FileAgent))
	}
	var out []FileValues
	for _, rel := range rels {
		target := filepath.Join(dir, filepath.FromSlash(rel))
		if _, err := os.Stat(target); errors.Is(err, fs.ErrNotExist) {
			continue
		}
		tree, err := fileTree(target)
		if err != nil {
			return nil, fmt.Errorf("%w: %s", err, rel)
		}
		out = append(out, FileValues{File: rel, Values: tree})
	}
	return out, nil
}

// ParseValue turns the text of a command-line argument into the value an
// Edit sets key of file to, by the kind the schema gives the key: an
// integer, a float, a boolean, a list (a TOML array, or its items separated
// by commas), a table (a TOML inline table) or the text itself. A key the
// schema does not have keeps the text, for Apply to report.
func ParseValue(file, key, raw string) (any, error) {
	segs, err := splitKey(key)
	if err != nil {
		return nil, err
	}
	f, ok := fieldAt(fieldsOf(baseName(file)), segs)
	if !ok {
		return raw, nil
	}
	bad := func(want string) error {
		return fmt.Errorf("%w: %s takes %s, not %q", ErrBadEdit, key, want, raw)
	}
	switch f.kind {
	case kInt:
		n, err := strconv.ParseInt(raw, 10, 64)
		if err != nil {
			return nil, bad("an integer")
		}
		return n, nil
	case kFloat:
		x, err := strconv.ParseFloat(raw, 64)
		if err != nil {
			return nil, bad("a number")
		}
		return x, nil
	case kBool:
		b, err := strconv.ParseBool(raw)
		if err != nil {
			return nil, bad("true or false")
		}
		return b, nil
	case kStringList, kHostList:
		if strings.HasPrefix(strings.TrimSpace(raw), "[") {
			var v struct{ V []any }
			if err := toml.Unmarshal([]byte("V = "+raw), &v); err != nil {
				return nil, bad("a list")
			}
			return append([]any{}, v.V...), nil
		}
		list := []any{}
		for _, item := range strings.Split(raw, ",") {
			if item = strings.TrimSpace(item); item != "" {
				list = append(list, item)
			}
		}
		return list, nil
	case kTable, kMapTable, kMapEnum:
		var v struct{ V map[string]any }
		if err := toml.Unmarshal([]byte("V = "+raw), &v); err != nil || v.V == nil {
			return nil, bad("a table, as in { name = \"value\" }")
		}
		return v.V, nil
	}
	return raw, nil
}

// editable resolves the file an edit names to its path relative to dir.
func editable(dir, file string) (string, error) {
	switch file {
	case FileConfig, FileChannels:
		return file, nil
	case FileConnectors, FileAuth:
		return "", fmt.Errorf("%w: %s is not edited here; it has its own commands", ErrBadEdit, file)
	}
	parts := strings.Split(file, "/")
	if len(parts) != 3 || parts[0] != "agents" || parts[2] != FileAgent || !ValidAgentName(parts[1]) {
		return "", fmt.Errorf("%w: %q is not %s, %s or agents/<name>/%s", ErrBadEdit, file, FileConfig, FileChannels, FileAgent)
	}
	if _, err := os.Stat(filepath.Join(dir, filepath.FromSlash(file))); err != nil {
		return "", fmt.Errorf("%w: no agent %q", ErrBadEdit, parts[1])
	}
	return file, nil
}

// fileTree parses one config file into its TOML tree. A missing file is one
// that only carries the version, so an edit can start channels.toml.
func fileTree(target string) (map[string]any, error) {
	b, err := os.ReadFile(target)
	if errors.Is(err, fs.ErrNotExist) {
		return map[string]any{"version": int64(CurrentVersion)}, nil
	}
	if err != nil {
		return nil, fmt.Errorf("config: %w", err)
	}
	var tree map[string]any
	if err := toml.Unmarshal(b, &tree); err != nil {
		return nil, ErrBadFile // the decoder's text may quote the file
	}
	if tree == nil {
		tree = map[string]any{}
	}
	return tree, nil
}

// apply changes tree as the edit asks; fs is the schema of its file. What
// the result means is left to validation: apply only refuses what would not
// be an edit of a value at all.
func (e Edit) apply(tree map[string]any, fs []field) error {
	for _, key := range sortedKeys(e.Set) {
		segs, err := e.key(key)
		if err != nil {
			return err
		}
		f, known := fieldAt(fs, segs)
		if _, table := e.Set[key].(map[string]any); known && !table && isTable(f.kind) {
			return fmt.Errorf("%w: %s is a table: set its keys, or a table", ErrBadEdit, key)
		}
		v, err := tomlValue(e.Set[key], f)
		if err != nil {
			return fmt.Errorf("%w: %s: %s", ErrBadEdit, key, err)
		}
		t := tree
		for _, s := range segs[:len(segs)-1] {
			sub, ok := t[s].(map[string]any)
			if _, present := t[s]; present && !ok {
				return fmt.Errorf("%w: %s: %q is not a table", ErrBadEdit, key, s)
			}
			if !ok {
				sub = map[string]any{}
				t[s] = sub
			}
			t = sub
		}
		t[segs[len(segs)-1]] = v
	}
	for _, key := range e.Unset {
		segs, err := e.key(key)
		if err != nil {
			return err
		}
		t, present := tree, true
		for _, s := range segs[:len(segs)-1] {
			if t, present = t[s].(map[string]any); !present {
				break
			}
		}
		if present {
			_, present = t[segs[len(segs)-1]]
		}
		if !present {
			if _, known := fieldAt(fs, segs); !known {
				return fmt.Errorf("%w: unknown key %s", ErrBadEdit, key)
			}
			continue
		}
		delete(t, segs[len(segs)-1])
	}
	return nil
}

// configAPI is what tree says of keyConfigAPI: nil when it does not set it.
func configAPI(tree map[string]any) any {
	server, _ := tree["server"].(map[string]any)
	return server["config_api"]
}

func isTable(k kind) bool { return k == kTable || k == kMapTable || k == kMapEnum }

// key splits one key of the edit, and refuses the two no edit may name.
// Apply also refuses an edit of the table around keyConfigAPI that changes it.
func (e Edit) key(key string) ([]string, error) {
	segs, err := splitKey(key)
	if err != nil {
		return nil, err
	}
	switch {
	case len(segs) == 1 && segs[0] == "version":
		return nil, fmt.Errorf("%w: version is changed by `holaclaw config migrate`", ErrBadEdit)
	case e.File == FileConfig && strings.Join(segs, ".") == keyConfigAPI:
		return nil, fmt.Errorf("%w: %s is only changed in %s itself", ErrBadEdit, keyConfigAPI, FileConfig)
	}
	return segs, nil
}

// splitKey splits a TOML dotted key into its parts: bare (`models`) or
// quoted (`"browser.do"`, 'browser.do'), for a name that holds a dot.
func splitKey(key string) ([]string, error) {
	bad := fmt.Errorf("%w: %q is not a key", ErrBadEdit, key)
	var segs []string
	for rest := key; ; {
		var seg string
		switch {
		case strings.HasPrefix(rest, `"`), strings.HasPrefix(rest, "'"):
			end := strings.IndexByte(rest[1:], rest[0])
			if end < 0 {
				return nil, bad
			}
			seg, rest = rest[1:end+1], rest[end+2:]
		default:
			end := strings.IndexByte(rest, '.')
			if end < 0 {
				end = len(rest)
			}
			seg, rest = rest[:end], rest[end:]
			if strings.ContainsFunc(seg, func(r rune) bool {
				return r != '-' && r != '_' && (r < '0' || r > '9') && (r < 'a' || r > 'z') && (r < 'A' || r > 'Z')
			}) {
				return nil, bad
			}
		}
		if seg == "" {
			return nil, bad
		}
		segs = append(segs, seg)
		if rest == "" {
			return segs, nil
		}
		if rest[0] != '.' {
			return nil, bad
		}
		rest = rest[1:]
	}
}

// fieldAt finds the schema field a key path names: a key, a table, or, for a
// path that ends on a user's name, the table or the value that name holds.
// It is false for a path the schema does not have.
func fieldAt(fs []field, segs []string) (field, bool) {
	if len(segs) == 0 {
		return field{}, false
	}
	f, ok := findField(fs, segs[0])
	rest := segs[1:]
	switch {
	case !ok:
		return field{}, false
	case len(rest) == 0:
		return f, true
	case f.kind == kTable:
		return fieldAt(f.fields, rest)
	case f.kind == kMapTable && len(rest) == 1:
		return field{name: rest[0], kind: kTable, fields: f.fields}, true
	case f.kind == kMapTable:
		return fieldAt(f.fields, rest[1:])
	case f.kind == kMapEnum && len(rest) == 1:
		return field{name: rest[0], kind: kString, enum: f.enum}, true
	}
	return field{}, false
}

// tomlValue is v as the TOML tree holds it; f is the schema field of its
// key, zero for a key the schema does not have. JSON has one number type, so
// a whole number becomes an integer unless the key is a float.
func tomlValue(v any, f field) (any, error) {
	switch x := v.(type) {
	case string, bool, int64:
		return v, nil
	case int:
		return int64(x), nil
	case float64:
		if f.kind != kFloat && x == math.Trunc(x) && math.Abs(x) < 1<<53 {
			return int64(x), nil
		}
		return x, nil
	case []string:
		out := make([]any, len(x))
		for i, s := range x {
			out[i] = s
		}
		return out, nil
	case []any:
		out := make([]any, len(x))
		for i, item := range x {
			if _, ok := item.(string); !ok {
				return nil, errors.New("a list holds strings")
			}
			out[i] = item
		}
		return out, nil
	case map[string]any:
		out := make(map[string]any, len(x))
		for name, item := range x {
			if name == "" {
				return nil, errors.New("a table has an empty key")
			}
			sub, _ := fieldAt([]field{f}, []string{f.name, name})
			item, err := tomlValue(item, sub)
			if err != nil {
				return nil, fmt.Errorf("%s: %w", name, err)
			}
			out[name] = item
		}
		return out, nil
	case nil:
		return nil, errors.New("no value: unset the key instead")
	}
	return nil, errors.New("a value is a string, a number, a boolean, a list of strings or a table of those")
}
