package memory

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"time"

	"github.com/ivoras/harlequin/internal/shared/types"
)

// Project memories live in a project's own database with the "p." composite-id
// scope. They reuse the generic per-file memDB machinery (insert/list/delete/
// search); a project session fuses them with the user + shared scopes via
// SearchFused. Anyone in the project may read and write them.

func (s *Store) projectMem(projDB *sql.DB) memDB { return memDB{db: projDB, scope: scopeProject} }

// ProjectAdd stores a memory in the project database (FTS + vector indexed) and
// returns it. userID is the acting member (recorded as provenance via source).
func (s *Store) ProjectAdd(ctx context.Context, projDB *sql.DB, content, source string) (*types.Memory, error) {
	return s.ProjectAddFrom(ctx, projDB, content, source, 0)
}

// ProjectAddFrom is ProjectAdd for a memory derived from the project document
// sourceDoc (its local id; 0 = none).
func (s *Store) ProjectAddFrom(ctx context.Context, projDB *sql.DB, content, source string, sourceDoc int64) (*types.Memory, error) {
	if source == "" {
		source = "manual"
	}
	blob, err := s.embed(ctx, content)
	if err != nil {
		return nil, fmt.Errorf("embed memory content: %w", err)
	}
	id, err := s.projectMem(projDB).insert(ctx, content, source, nil, blob, sourceDoc)
	if err != nil {
		return nil, fmt.Errorf("insert memory row: %w", err)
	}
	mem := &types.Memory{
		ID: encodeID(scopeProject, id), Scope: scopeProject, Content: content,
		Source: source, CreatedAt: time.Now().UTC(),
	}
	if sourceDoc > 0 {
		mem.SourceDoc = docRefFor(mem.ID, sourceDoc)
	}
	return mem, nil
}

// ProjectList returns the project's memories (newest/pinned first).
func (s *Store) ProjectList(ctx context.Context, projDB *sql.DB, limit int) ([]types.Memory, error) {
	if limit <= 0 {
		limit = 100
	}
	return s.projectMem(projDB).list(ctx, 0, limit)
}

// ProjectChange replaces a project memory's content in place (same composite
// id, "mp.<n>"), re-embedding it for search.
func (s *Store) ProjectChange(ctx context.Context, projDB *sql.DB, id, content string) (*types.Memory, error) {
	scope, local, ok := decodeID(id)
	if !ok || scope != scopeProject {
		return nil, ErrNotFound
	}
	content = strings.TrimSpace(content)
	if content == "" {
		return nil, fmt.Errorf("empty content")
	}
	blob, err := s.embed(ctx, content)
	if err != nil {
		return nil, fmt.Errorf("embed memory content: %w", err)
	}
	updated, err := s.projectMem(projDB).updateContent(ctx, local, content, blob)
	if err != nil {
		return nil, err
	}
	if !updated {
		return nil, ErrNotFound
	}
	return &types.Memory{ID: id, Scope: scopeProject, Content: content}, nil
}

// ProjectDelete removes a project memory by its composite id ("mp.<n>").
func (s *Store) ProjectDelete(ctx context.Context, projDB *sql.DB, id string) error {
	scope, local, ok := decodeID(id)
	if !ok || scope != scopeProject {
		return ErrNotFound
	}
	found, err := s.projectMem(projDB).deleteMemory(ctx, local)
	if err != nil {
		return err
	}
	if !found {
		return ErrNotFound
	}
	return nil
}
