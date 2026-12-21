package main

import (
	"context"
	"database/sql"
	"fmt"
	"log"
	"os"

	"github.com/ivoras/harlequin/internal/server/auth"
	"github.com/ivoras/harlequin/internal/server/config"
	"github.com/ivoras/harlequin/internal/server/embed"
	"github.com/ivoras/harlequin/internal/server/llm"
	"github.com/ivoras/harlequin/internal/server/memory"
	"github.com/ivoras/harlequin/internal/server/storage"
	"github.com/ivoras/harlequin/internal/shared/types"
)

// emailMemory files the account's email as the personal memory `user.email`
// (memory.UserEmailKey); the embedding is billed to the user it is about.
type emailMemory struct {
	store *storage.Manager
	mem   *memory.Store
}

func (e emailMemory) sync(ctx context.Context, u *types.User) (changed bool, err error) {
	ctx = llm.WithAttribution(ctx, llm.Attribution{UserID: u.ID})
	err = e.store.WithUser(ctx, u.ID, func(udb *sql.DB) (err error) {
		changed, err = e.mem.SyncUserEmail(ctx, udb, u.ID, u.Email)
		return err
	})
	return changed, err
}

// onCreate is the auth.Store creation hook: failures are logged, never block the
// account (sync-email-memory repairs it later).
func (e emailMemory) onCreate(ctx context.Context, u *types.User) {
	if _, err := e.sync(ctx, u); err != nil {
		log.Printf("user %d: email memory not written: %v", u.ID, err)
	}
}

// openEmailMemory builds what a one-off command needs to write the memory, with
// embedding usage recorded like the server's.
func openEmailMemory(cfg *config.Config) (emailMemory, func()) {
	store, err := storage.New(cfg.DataDir, cfg.DBPath, cfg.Embeddings.Dim)
	if err != nil {
		log.Fatalf("storage: %v", err)
	}
	embedder := embed.New(cfg.Embeddings.BaseURL, cfg.Embeddings.APIKey, cfg.Embeddings.Model, cfg.Embeddings.Dim, cfg.Embeddings.QueryPrefix, cfg.Embeddings.DocPrefix)
	embedder.SetUsageFunc(embedderUsage(cliRecorder(cfg, store)))
	return emailMemory{store, memory.NewStore(store.Shared, embedder)}, func() { store.Close() }
}

// runSyncEmailMemory makes every account's `user.email` memory match its email.
// Idempotent: accounts already in sync cost nothing.
func runSyncEmailMemory(args []string) {
	f, err := parseCmdFlags(args, false)
	if err == nil && f.email != "" {
		err = fmt.Errorf("unexpected argument %q", f.email)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "sync-email-memory:", err)
		os.Exit(2)
	}
	cfg, err := config.Load(f.config)
	if err != nil {
		log.Fatalf("config: %v", err)
	}
	em, closeFn := openEmailMemory(cfg)
	defer closeFn()
	ctx := context.Background()
	users, err := auth.NewStore(em.store.System).ListUsers(ctx)
	if err != nil {
		log.Fatalf("sync-email-memory: %v", err)
	}
	changed, failed := 0, 0
	for i := range users {
		ch, err := em.sync(ctx, &users[i])
		switch {
		case err != nil:
			failed++
			fmt.Printf("user %d: %v\n", users[i].ID, err)
		case ch:
			changed++
		}
	}
	fmt.Printf("done: %d user(s), %d updated, %d already in sync, %d failed\n", len(users), changed, len(users)-changed-failed, failed)
	if failed > 0 {
		os.Exit(1)
	}
}
