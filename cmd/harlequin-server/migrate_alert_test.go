package main

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"

	"github.com/ivoras/harlequin/internal/server/notify"
	"github.com/ivoras/harlequin/internal/server/storage"
	"github.com/ivoras/harlequin/internal/shared/types"
)

// Owners (only) get one migration alert per startup with failures, replacing
// the previous one; a clean startup clears it.
func TestSyncMigrationAlert(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	store, err := storage.New(dir, filepath.Join(dir, "harlequin.db"), 4)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if _, err := store.System.Exec(`INSERT INTO users(id, email, password_hash, role) VALUES (1, 'o@x', 'h', 'owner'), (2, 'u@x', 'h', 'user')`); err != nil {
		t.Fatal(err)
	}
	notes := notify.NewStore()
	pending := func(user int64) (n int) {
		_ = store.WithUser(ctx, user, func(udb *sql.DB) error {
			list, err := notes.ListPending(ctx, udb, types.InterfaceWeb)
			for _, x := range list {
				if x.Kind == types.NotifyKindMigrationFailed {
					n++
				}
			}
			return err
		})
		return n
	}
	for _, tc := range []struct {
		failed      []string
		owner, user int
	}{
		{[]string{"open user db 7: broken"}, 1, 0},
		{[]string{"open user db 7: broken"}, 1, 0}, // replaced, not added
		{nil, 0, 0}, // fixed: cleared
	} {
		syncMigrationAlert(ctx, store, notes, tc.failed)
		if o, u := pending(1), pending(2); o != tc.owner || u != tc.user {
			t.Fatalf("failed=%v: owner has %d alerts, user %d", tc.failed, o, u)
		}
	}
}
