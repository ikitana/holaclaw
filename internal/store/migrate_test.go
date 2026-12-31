package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"testing/fstest"

	"holaclaw/internal/event"
)

// withExtra returns the embedded migrations plus one synthetic step, as a
// later package's migration file would look.
func withExtra(t *testing.T, extra map[string]string) fs.FS {
	t.Helper()
	m := fstest.MapFS{}
	names, err := fs.Glob(MigrationsFS(), "*.sql")
	if err != nil {
		t.Fatal(err)
	}
	for _, n := range names {
		b, err := fs.ReadFile(MigrationsFS(), n)
		if err != nil {
			t.Fatal(err)
		}
		m[n] = &fstest.MapFile{Data: b}
	}
	for n, sql := range extra {
		m[n] = &fstest.MapFile{Data: []byte(sql)}
	}
	return m
}

const extraSQL = `CREATE TABLE notes (id TEXT PRIMARY KEY, body TEXT NOT NULL) STRICT;`

func TestMigrateFresh(t *testing.T) {
	ctx := context.Background()
	s, err := Open(ctx, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	if got := s.AppliedMigrations(); len(got) != len(realVersions(t)) {
		t.Fatalf("applied = %v, want %v", got, realVersions(t))
	}
	var n int
	if err := s.DB().QueryRow(`SELECT count(*) FROM schema_migrations`).Scan(&n); err != nil || n != len(realVersions(t)) {
		t.Fatalf("schema_migrations count = %d, err %v", n, err)
	}
	// Re-opening applies nothing and writes no backup.
	s2, err := Open(ctx, s.Dir())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s2.Close() }()
	if got := s2.AppliedMigrations(); len(got) != 0 {
		t.Fatalf("second open applied %v, want none", got)
	}
	baks, _ := filepath.Glob(filepath.Join(s.Dir(), "holaclaw.db.bak-*"))
	if len(baks) != 0 {
		t.Fatalf("unexpected backups: %v", baks)
	}
}

// Processes opening a fresh database at once, as the daemon and `holaclaw
// init` do on a container's first start, apply each migration once between
// them, and every open succeeds.
func TestMigrateConcurrentOpens(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	const n = 8
	stores := make([]*SQLite, n)
	errs := make([]error, n)
	var wg sync.WaitGroup
	for i := range n {
		wg.Add(1)
		go func() {
			defer wg.Done()
			stores[i], errs[i] = Open(ctx, dir)
		}()
	}
	wg.Wait()
	applied := map[int]int{}
	for i := range n {
		if errs[i] != nil {
			t.Fatalf("open %d: %v", i, errs[i])
		}
		defer func() { _ = stores[i].Close() }()
		for _, v := range stores[i].AppliedMigrations() {
			applied[v]++
		}
	}
	for _, v := range realVersions(t) {
		if applied[v] != 1 {
			t.Errorf("migration %d applied %d times, want once", v, applied[v])
		}
	}
	var rows int
	if err := stores[0].DB().QueryRow(`SELECT count(*) FROM schema_migrations`).Scan(&rows); err != nil || rows != len(realVersions(t)) {
		t.Fatalf("schema_migrations count = %d, err %v", rows, err)
	}
}

func TestMigrateUpgradeBacksUp(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	s, err := Open(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.CreateIdentity(ctx, Identity{Name: "ana", Role: RoleOwner}); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}

	up, err := Open(ctx, dir, WithMigrations(withExtra(t, map[string]string{"9000_notes.sql": extraSQL})))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = up.Close() }()
	if got := up.AppliedMigrations(); len(got) != 1 || got[0] != 9000 {
		t.Fatalf("applied = %v, want [9000]", got)
	}
	if _, err := up.DB().Exec(`INSERT INTO notes (id, body) VALUES ('a', 'b')`); err != nil {
		t.Fatalf("new table missing: %v", err)
	}
	baks, err := filepath.Glob(filepath.Join(dir, fmt.Sprintf("holaclaw.db.bak-%d-*", latestReal(t))))
	if err != nil || len(baks) != 1 {
		t.Fatalf("backups = %v, err %v; want exactly one", baks, err)
	}
	// The backup is a complete database holding the pre-migration rows.
	bakDB, err := sql.Open("sqlite", dsn(baks[0]))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = bakDB.Close() }()
	var name string
	if err := bakDB.QueryRow(`SELECT name FROM identities`).Scan(&name); err != nil || name != "ana" {
		t.Fatalf("backup identity = %q, err %v", name, err)
	}
	if err := bakDB.QueryRow(`SELECT name FROM notes`).Scan(&name); err == nil {
		t.Fatal("backup should predate the 9000 migration")
	}
}

func TestMigrateRefusesNewerSchema(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	s, err := Open(ctx, dir, WithMigrations(withExtra(t, map[string]string{"9000_notes.sql": extraSQL})))
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	_, err = Open(ctx, dir) // binary knows only 0001
	var newer *ErrSchemaNewer
	if !errors.As(err, &newer) {
		t.Fatalf("err = %v, want *ErrSchemaNewer", err)
	}
	if newer.DBVersion != 9000 || newer.KnownLatest != latestReal(t) {
		t.Fatalf("got %+v", newer)
	}
}

func TestMigrateRefusesBackfilledVersion(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	s, err := Open(ctx, dir, WithMigrations(withExtra(t, map[string]string{"9000_notes.sql": extraSQL})))
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	// Pretend 0001 was never applied: a migration numbered below the applied
	// version may not run afterwards.
	db, err := sql.Open("sqlite", dsn(filepath.Join(dir, "holaclaw.db")))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`DELETE FROM schema_migrations WHERE version = 1`); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	_, err = Open(ctx, dir, WithMigrations(withExtra(t, map[string]string{"9000_notes.sql": extraSQL})))
	if err == nil || !strings.Contains(err.Error(), "forward-only") {
		t.Fatalf("err = %v, want a forward-only refusal", err)
	}
}

func TestLoadMigrations(t *testing.T) {
	tests := []struct {
		name  string
		files map[string]string
		want  string // "" means success
	}{
		{"ok", map[string]string{"0001_a.sql": "SELECT 1;", "0010_b.sql": "SELECT 1;"}, ""},
		{"bad name", map[string]string{"1_a.sql": "SELECT 1;"}, "want NNNN_name.sql"},
		{"duplicate version", map[string]string{"0001_a.sql": "SELECT 1;", "0001_b.sql": "SELECT 1;"}, "share version"},
		{"zero version", map[string]string{"0000_a.sql": "SELECT 1;"}, "bad version"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			m := fstest.MapFS{}
			for n, body := range tc.files {
				m[n] = &fstest.MapFile{Data: []byte(body)}
			}
			got, err := LoadMigrations(m)
			if tc.want == "" {
				if err != nil {
					t.Fatalf("err = %v", err)
				}
				if len(got) != len(tc.files) {
					t.Fatalf("got %d migrations, want %d", len(got), len(tc.files))
				}
				for i := 1; i < len(got); i++ {
					if got[i-1].Version >= got[i].Version {
						t.Fatalf("not sorted: %v", got)
					}
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want mention of %q", err, tc.want)
			}
		})
	}
}

func TestMigrateRunsWithoutStore(t *testing.T) {
	// Migrate is usable directly, so a later package can ship its own file.
	ctx := context.Background()
	s := newStore(t)
	applied, err := Migrate(ctx, s.DB(), withExtra(t, map[string]string{"9000_notes.sql": extraSQL}), "")
	if err != nil {
		t.Fatal(err)
	}
	if len(applied) != 1 || applied[0] != 9000 {
		t.Fatalf("applied = %v", applied)
	}
	if _, err := s.DB().Exec(`INSERT INTO notes (id, body) VALUES (?, ?)`, string(event.NewID()), "x"); err != nil {
		t.Fatal(err)
	}
}

// 0003 gives a session or always grant written before it the person who made
// it, and leaves a task grant to its task; deleting an identity then deletes
// its grants.
func TestMigrateGrantsGetTheirPerson(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	v1, err := fs.ReadFile(MigrationsFS(), "0001_schema.sql")
	if err != nil {
		t.Fatal(err)
	}
	old, err := Open(ctx, dir, WithMigrations(fstest.MapFS{"0001_schema.sql": {Data: v1}}))
	if err != nil {
		t.Fatal(err)
	}
	ana := Identity{ID: event.NewID(), Name: "ana", Role: RoleUser}
	if err := old.CreateIdentity(ctx, ana); err != nil {
		t.Fatal(err)
	}
	for _, g := range [][]string{
		{"g1", "always", "", string(ana.ID)},
		{"g2", "session", "", string(ana.ID)},
		{"g3", "task", "t1", string(ana.ID)},
		{"g4", "always", "", "someone-else"},
		{"g5", "always", "", ""},
		{"g6", "task", "t2", ""},
	} {
		if _, err := old.DB().Exec(`INSERT INTO grants (id, agent, tool, scope, task_id, created_by, created_at)
			VALUES (?, 'main', 'exec', ?, ?, ?, 0)`, g[0], g[1], g[2], g[3]); err != nil {
			t.Fatal(err)
		}
	}
	if err := old.Close(); err != nil {
		t.Fatal(err)
	}

	s, err := Open(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	userOf := func(id string) (string, bool) {
		var u string
		err := s.DB().QueryRow(`SELECT user_id FROM grants WHERE id = ?`, id).Scan(&u)
		return u, err == nil
	}
	for id, want := range map[string]string{"g1": string(ana.ID), "g2": string(ana.ID), "g3": "", "g4": "someone-else"} {
		if got, _ := userOf(id); got != want {
			t.Errorf("%s user_id = %q, want %q", id, got, want)
		}
	}
	// A personal grant nobody is known to have made could never match: it
	// goes. A task grant covers its task, whoever made it.
	if _, ok := userOf("g5"); ok {
		t.Error("g5, an always grant with no creator, survived the migration")
	}
	if _, ok := userOf("g6"); !ok {
		t.Error("g6, a task grant with no creator, was deleted")
	}
	if err := s.DeleteIdentity(ctx, ana.ID); err != nil {
		t.Fatal(err)
	}
	for id, want := range map[string]bool{"g1": false, "g2": false, "g3": true, "g4": true} {
		if _, ok := userOf(id); ok != want {
			t.Errorf("%s exists = %v after the delete, want %v", id, ok, want)
		}
	}
}

// 0004 rebuilds approvals: a row written before it keeps every column, guard
// verdict included, and a step approval can be written after it.
func TestMigrateApprovalSteps(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	old := fstest.MapFS{}
	for _, name := range []string{"0001_schema.sql", "0002_approval_guard.sql", "0003_approval_requesters.sql"} {
		b, err := fs.ReadFile(MigrationsFS(), name)
		if err != nil {
			t.Fatal(err)
		}
		old[name] = &fstest.MapFile{Data: b}
	}
	s3, err := Open(ctx, dir, WithMigrations(old))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s3.DB().Exec(`INSERT INTO approvals (id, kind, status, tool, summary, args, choice,
		resolved_by, created_at, expires_at, resolved_at, guard_score, guard_label)
		VALUES ('a1', 'tool', 'approved', 'exec', 'ls', '{}', 'once', 'u1', 1, 2, 3, 0.5, 'benign')`); err != nil {
		t.Fatal(err)
	}
	if err := s3.Close(); err != nil {
		t.Fatal(err)
	}

	s, err := Open(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	var kind, status, tool, choice, label, callID string
	var score float64
	var resolved int64
	if err := s.DB().QueryRow(`SELECT kind, status, tool, choice, guard_label, guard_score, resolved_at, call_id
		FROM approvals WHERE id = 'a1'`).Scan(&kind, &status, &tool, &choice, &label, &score, &resolved, &callID); err != nil {
		t.Fatal(err)
	}
	if kind != "tool" || status != "approved" || tool != "exec" || choice != "once" || label != "benign" ||
		score != 0.5 || resolved != 3 || callID != "" {
		t.Fatalf("migrated row = %s %s %s %s %s %v %d %q", kind, status, tool, choice, label, score, resolved, callID)
	}
	if _, err := s.DB().Exec(`INSERT INTO approvals (id, kind, status, tool, call_id, step_kind, created_at, expires_at)
		VALUES ('a2', 'step', 'pending', 'browser.do', 'c1', 'send', 1, 2)`); err != nil {
		t.Fatalf("a step approval: %v", err)
	}
	var idx int
	if err := s.DB().QueryRow(`SELECT count(*) FROM sqlite_master WHERE type = 'index' AND name = 'approvals_pending'`).Scan(&idx); err != nil || idx != 1 {
		t.Fatalf("approvals_pending index: %d, %v", idx, err)
	}
}

// 0005 adds archived_at to a database that has sessions: every one of them
// comes out unarchived, and can then be archived.
func TestMigrateSessionArchived(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	old := fstest.MapFS{}
	for _, name := range []string{"0001_schema.sql", "0002_approval_guard.sql", "0003_approval_requesters.sql", "0004_approval_steps.sql"} {
		b, err := fs.ReadFile(MigrationsFS(), name)
		if err != nil {
			t.Fatal(err)
		}
		old[name] = &fstest.MapFile{Data: b}
	}
	s4, err := Open(ctx, dir, WithMigrations(old))
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"s1", "s2"} {
		if _, err := s4.DB().Exec(`INSERT INTO sessions (id, key, agent, kind, origin, title, created_at, updated_at, ended_at)
			VALUES (?, ?, 'main', 'chat', '{}', 'hi', 1, 2, 3)`, id, "main/tg/"+id); err != nil {
			t.Fatal(err)
		}
	}
	if err := s4.Close(); err != nil {
		t.Fatal(err)
	}

	s, err := Open(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	list, err := s.ListSessions(ctx)
	if err != nil || len(list) != 2 {
		t.Fatalf("sessions = %+v, err %v; want the two written before the migration", list, err)
	}
	for _, sess := range list {
		if sess.ArchivedAt != nil {
			t.Errorf("session %s came out archived at %s", sess.ID, sess.ArchivedAt)
		}
		if sess.Title != "hi" || sess.UpdatedAt.UnixMilli() != 2 || sess.EndedAt == nil || sess.EndedAt.UnixMilli() != 3 {
			t.Errorf("session %s lost a column: %+v", sess.ID, sess)
		}
	}
	if got, err := s.SetSessionArchive(ctx, "s1", SessionArchived); err != nil || got.ArchivedAt == nil {
		t.Fatalf("archive a migrated session: archived_at = %v, err %v", got.ArchivedAt, err)
	}
}

// realVersions lists the versions of the embedded migrations, so these tests
// keep passing as later packages add files.
func realVersions(t *testing.T) []int {
	t.Helper()
	ms, err := LoadMigrations(MigrationsFS())
	if err != nil {
		t.Fatal(err)
	}
	out := make([]int, len(ms))
	for i, m := range ms {
		out[i] = m.Version
	}
	return out
}

func latestReal(t *testing.T) int {
	v := realVersions(t)
	return v[len(v)-1]
}

// 0006 rebuilds tasks: every row written before it keeps every column, and a
// task can be paused after it.
func TestMigrateTaskPaused(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	old := fstest.MapFS{}
	for _, name := range []string{"0001_schema.sql", "0002_approval_guard.sql", "0003_approval_requesters.sql",
		"0004_approval_steps.sql", "0005_session_archived.sql"} {
		b, err := fs.ReadFile(MigrationsFS(), name)
		if err != nil {
			t.Fatal(err)
		}
		old[name] = &fstest.MapFile{Data: b}
	}
	s5, err := Open(ctx, dir, WithMigrations(old))
	if err != nil {
		t.Fatal(err)
	}
	// Every column has a value of its own, so a swapped pair shows.
	for _, status := range []string{"active", "done", "failed", "cancelled"} {
		if _, err := s5.DB().Exec(`INSERT INTO tasks (id, agent, name, prompt, schedule_kind, cron, at, delivery_kind, delivery,
			missed, max_steps, status, next_run, last_run, last_trace_id, parent_trace, created_by, created_at)
			VALUES (?1, 'main', 'digest', 'summarise', 'cron', '0 9 * * *', 1, 'session', '{"kind":"session"}',
			'run_once', 2, ?1, 3, 4, 'tr1', 'tr2', 'u1', 5)`, status); err != nil {
			t.Fatal(err)
		}
	}
	before := dumpTasks(t, s5)
	if err := s5.Close(); err != nil {
		t.Fatal(err)
	}

	s, err := Open(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	if after := dumpTasks(t, s); len(before) != 4 || !reflect.DeepEqual(after, before) {
		t.Fatalf("tasks after the migration = %v, want %v", after, before)
	}
	if _, err := s.DB().Exec(`UPDATE tasks SET status = 'paused' WHERE id = 'active'`); err != nil {
		t.Fatalf("pause a migrated task: %v", err)
	}
	var idx int
	if err := s.DB().QueryRow(`SELECT count(*) FROM sqlite_master WHERE type = 'index' AND name = 'tasks_due'`).Scan(&idx); err != nil || idx != 1 {
		t.Fatalf("tasks_due index: %d, %v", idx, err)
	}
}

// dumpTasks is every task row, column by column name.
func dumpTasks(t *testing.T, s *SQLite) []map[string]any {
	t.Helper()
	rows, err := s.DB().Query(`SELECT * FROM tasks ORDER BY id`)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	cols, err := rows.Columns()
	if err != nil {
		t.Fatal(err)
	}
	var out []map[string]any
	for rows.Next() {
		vals, ptrs := make([]any, len(cols)), make([]any, len(cols))
		for i := range vals {
			ptrs[i] = &vals[i]
		}
		if err := rows.Scan(ptrs...); err != nil {
			t.Fatal(err)
		}
		row := map[string]any{}
		for i, c := range cols {
			row[c] = vals[i]
		}
		out = append(out, row)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}
