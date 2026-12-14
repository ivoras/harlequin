package main

import (
	"context"
	"database/sql"
	"fmt"
	"log"
	"strings"

	"github.com/ivoras/harlequin/internal/server/notify"
	"github.com/ivoras/harlequin/internal/server/storage"
	"github.com/ivoras/harlequin/internal/shared/types"
)

// syncMigrationAlert gives every owner a persistent alert listing the databases
// that failed to migrate at startup, replacing the previous one (restarts with
// the same fault don't pile up), and clears it once a startup has no failures.
// An owner whose own database is broken can't hold the alert; the log has it.
func syncMigrationAlert(ctx context.Context, store *storage.Manager, notes *notify.Store, failed []string) {
	rows, err := store.System.QueryContext(ctx, `SELECT id FROM users WHERE role = ? ORDER BY id`, types.RoleOwner)
	if err != nil {
		log.Printf("migrate: listing owners: %v", err)
		return
	}
	var owners []int64
	for rows.Next() {
		var id int64
		if rows.Scan(&id) == nil {
			owners = append(owners, id)
		}
	}
	rows.Close()

	shown := failed
	if len(shown) > 10 {
		shown = append(shown[:10:10], fmt.Sprintf("and %d more", len(failed)-10))
	}
	alert := types.Notification{
		Kind:  types.NotifyKindMigrationFailed,
		Title: fmt.Sprintf("Database update failed for %d database(s)", len(failed)),
		Description: "At startup the server could not update these databases to the current version: " + strings.Join(shown, "; ") +
			". It retries each one when it is next used; until then, requests that use them may fail. Details are in the server log.",
	}
	for _, id := range owners {
		err := store.WithUser(ctx, id, func(udb *sql.DB) error {
			if err := notes.DismissKind(ctx, udb, types.NotifyKindMigrationFailed); err != nil || len(failed) == 0 {
				return err
			}
			_, err := notes.Create(ctx, udb, alert)
			return err
		})
		if err != nil {
			log.Printf("migrate: alerting owner %d: %v", id, err)
		}
	}
}
