package main

import (
	"context"
	"database/sql"
	"flag"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/ivoras/harlequin/internal/server/agent"
	"github.com/ivoras/harlequin/internal/server/api"
	"github.com/ivoras/harlequin/internal/server/documents"
	"github.com/ivoras/harlequin/internal/server/llm"
	"github.com/ivoras/harlequin/internal/server/pdfextract"
)

// runReingestDoc re-extracts uploaded documents from their stored files with
// the current pipeline (e.g. a scan read before its pages were OCRed) and
// replaces their text in place: id, title and the chunks whose text is
// unchanged (with their citations) are kept. The description is rewritten,
// and the memory bridge runs for a document that has no derived memories yet.
// It can run while the server is up; connected clients see the new text on
// their next listing (no live push from another process).
func runReingestDoc(args []string) {
	fs := flag.NewFlagSet("reingest-doc", flag.ExitOnError)
	configPath := fs.String("config", "server.yaml", "server config YAML")
	shared := fs.Bool("shared", false, "documents in the shared library")
	projectID := fs.Int64("project", 0, "documents in this project")
	userEmail := fs.String("user", "", "documents in this user's personal library")
	fs.Usage = printUsage
	_ = fs.Parse(args)
	var ids []int64
	for _, a := range fs.Args() {
		id, err := strconv.ParseInt(strings.TrimLeft(a, "ups."), 10, 64) // "42" or the UI's "p.42"
		if err != nil || id <= 0 {
			log.Fatalf("reingest-doc: bad document id %q", a)
		}
		ids = append(ids, id)
	}
	scopes := 0
	for _, set := range []bool{*shared, *projectID > 0, *userEmail != ""} {
		if set {
			scopes++
		}
	}
	if scopes != 1 || len(ids) == 0 {
		fmt.Fprintln(os.Stderr, "reingest-doc: give exactly one of --shared, --project <id>, --user <email>, and document ids")
		printUsage()
		os.Exit(2)
	}

	cfg, store, ag, router := cliAgent(*configPath)
	defer store.Close()
	ctx := context.Background()
	srv := &api.Server{Converter: newDocConverter(cfg)}
	if ex, err := pdfextract.New(); err != nil {
		log.Printf("pdf extraction unavailable: %v", err)
	} else {
		defer ex.Close()
		srv.PDFExtract = ex
		useVisionOCR(cfg, srv.Converter, router, ex)
	}

	var scope, filesDir string
	var owner int64 // the personal library's user
	var with func(func(*sql.DB) error) error
	var err error
	switch {
	case *shared:
		scope = documents.ScopeShared
		filesDir, err = store.SharedFilesDir()
		with = func(f func(*sql.DB) error) error { return f(store.Shared) }
	case *projectID > 0:
		scope = documents.ScopeProject
		filesDir, err = store.ProjectFilesDir(*projectID)
		with = func(f func(*sql.DB) error) error { return store.WithProject(ctx, *projectID, f) }
	default:
		scope = documents.ScopePersonal
		if err = store.System.QueryRowContext(ctx, `SELECT id FROM users WHERE email = ?`, *userEmail).Scan(&owner); err != nil {
			log.Fatalf("reingest-doc: user %q: %v", *userEmail, err)
		}
		filesDir, err = store.UserFilesDir(owner)
		with = func(f func(*sql.DB) error) error { return store.WithUser(ctx, owner, f) }
	}
	if err != nil {
		log.Fatalf("reingest-doc: files: %v", err)
	}

	failed := 0
	for _, id := range ids {
		err := with(func(db *sql.DB) error {
			return reingestOne(ctx, srv, ag, db, scope, *projectID, owner, filesDir, id)
		})
		if err != nil {
			fmt.Printf("document %d: %v\n", id, err)
			failed++
		}
	}
	if failed > 0 {
		os.Exit(1)
	}
}

func reingestOne(ctx context.Context, srv *api.Server, ag *agent.Agent, db *sql.DB, scope string, projectID, owner int64, filesDir string, id int64) error {
	var title, uri, name, stored string
	var by int64
	err := db.QueryRowContext(ctx, `SELECT COALESCE(title, ''), COALESCE(uri, ''), COALESCE(original_name, ''),
		COALESCE(stored_path, ''), COALESCE(created_by, 0) FROM documents WHERE id = ?`, id).Scan(&title, &uri, &name, &stored, &by)
	if err != nil {
		return err
	}
	// Generated documents are rebuilt from their source, not re-read.
	if !strings.HasPrefix(uri, "upload://") || stored == "" {
		return fmt.Errorf("not an uploaded file (%s); only uploads can be re-ingested", uri)
	}
	data, err := os.ReadFile(filepath.Join(filesDir, filepath.Base(stored)))
	if err != nil {
		return err
	}
	if name == "" {
		name = strings.TrimPrefix(uri, "upload://")
	}
	if owner != 0 {
		by = owner
	}
	// Vision OCR and embeddings are charged like the original upload's.
	a := llm.Attribution{UserID: by}
	if scope == documents.ScopeProject {
		a.ProjectID = projectID
	}
	ctx = llm.WithAttribution(ctx, a)
	req, err := srv.ExtractFile(ctx, name, data)
	if err != nil {
		return err
	}
	chunks, err := ag.Docs.ReplaceContentPaged(ctx, db, id, req.Content, req.PageStarts)
	if err != nil {
		return err
	}
	fmt.Printf("document %d %q: %d chars, %d pages, %d chunks\n", id, title, len([]rune(req.Content)), len(req.PageStarts), chunks)
	if desc := ag.DescribeDocument(ctx, title, req.Content); desc != "" {
		if err := ag.Docs.SetDescription(ctx, db, id, desc); err != nil {
			return err
		}
		fmt.Printf("  description: %s\n", desc)
	}
	var derived int
	_ = db.QueryRowContext(ctx, `SELECT COUNT(*) FROM memories WHERE source_doc = ?`, id).Scan(&derived)
	switch {
	case derived > 0:
		fmt.Printf("  memories: %d already derived from it, kept\n", derived)
	case by == 0:
		fmt.Println("  memories: skipped (no uploader on record)")
	default:
		fmt.Printf("  memories: %s\n", ag.ExtractMemoriesFromDoc(ctx, by, scope, projectID, id, title, req.Content))
	}
	return nil
}
