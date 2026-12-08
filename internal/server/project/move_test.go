package project

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/ivoras/harlequin/internal/server/db"
)

// Moving a session into a project keeps its messages' reasoning (the model gets
// it back with the history) and each turn's effort.
func TestMoveSessionKeepsReasoning(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	udb, err := db.Open(filepath.Join(dir, "user.db"), db.User, 4)
	if err != nil {
		t.Fatal(err)
	}
	defer udb.Close()
	pdb, err := db.Open(filepath.Join(dir, "project.db"), db.Project, 4)
	if err != nil {
		t.Fatal(err)
	}
	defer pdb.Close()
	res, err := udb.Exec(`INSERT INTO sessions(title) VALUES ('t')`)
	if err != nil {
		t.Fatal(err)
	}
	sid, _ := res.LastInsertId()
	if _, err := udb.Exec(`INSERT INTO messages(session_id, role, content, reasoning, reasoning_effort) VALUES (?, 'assistant', 'a', 'because', 'high')`, sid); err != nil {
		t.Fatal(err)
	}
	newID, err := NewStore(nil).MoveSessionToProject(ctx, udb, pdb, 1, sid, 1)
	if err != nil {
		t.Fatal(err)
	}
	var r, e string
	if err := pdb.QueryRow(`SELECT reasoning, reasoning_effort FROM messages WHERE session_id = ?`, newID).Scan(&r, &e); err != nil || r != "because" || e != "high" {
		t.Fatalf("reasoning = %q, effort = %q, %v", r, e, err)
	}
}
