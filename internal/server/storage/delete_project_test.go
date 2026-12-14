package storage

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"strings"
	"testing"

	_ "github.com/mattn/go-sqlite3"
)

func TestDeleteProjectData(t *testing.T) {
	data := t.TempDir()
	m := &Manager{dataDir: data}
	keep := filepath.Join(ProjectDir(data, 2), "files")
	gone := filepath.Join(ProjectDir(data, 1), "files")
	for _, d := range []string{keep, gone} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(d, "f"), []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := m.DeleteProjectData(1); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(ProjectDir(data, 1)); !os.IsNotExist(err) {
		t.Errorf("project dir still present (err=%v)", err)
	}
	if _, err := os.Stat(filepath.Join(keep, "f")); err != nil {
		t.Errorf("other project's data was touched: %v", err)
	}
	if err := m.DeleteProjectData(0); err == nil {
		t.Error("project id 0 must be rejected (would target the projects/ root)")
	}
}

// MigrateAll migrates every user and project database, and a broken one is
// counted and skipped rather than stopping the rest.
func TestMigrateAllCarriesOnPastABrokenDatabase(t *testing.T) {
	data := t.TempDir()
	m, err := New(data, filepath.Join(data, "harlequin.db"), 4)
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	for _, q := range []string{
		`INSERT INTO users(id, email, password_hash) VALUES (1, 'a@x', 'h'), (2, 'b@x', 'h'), (3, 'c@x', 'h')`,
		`INSERT INTO projects(id, name, created_by) VALUES (1, 'p', 1)`,
	} {
		if _, err := m.System.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	broken := m.UserDBPath(2)
	if err := os.MkdirAll(filepath.Dir(broken), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(broken, []byte("not a database, not at all, long enough to be read as one"), 0o600); err != nil {
		t.Fatal(err)
	}
	if failed := m.MigrateAll(context.Background()); len(failed) != 1 || !strings.Contains(failed[0], "user db 2") {
		t.Fatalf("failures %q, want only user 2", failed)
	}
	for _, path := range []string{m.UserDBPath(1), m.UserDBPath(3), m.ProjectDBPath(1)} {
		d, err := sql.Open("sqlite3", path)
		if err != nil {
			t.Fatal(err)
		}
		var n int
		_ = d.QueryRow(`SELECT count(*) FROM sqlite_master WHERE name = 'session_summaries'`).Scan(&n)
		d.Close()
		if n != 1 {
			t.Errorf("%s was not migrated", path)
		}
	}
}
