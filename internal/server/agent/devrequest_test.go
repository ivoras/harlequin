package agent

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ivoras/harlequin/internal/server/storage"
)

// developer_request stores the text with the acting user in the system db and
// refuses an empty request.
func TestDeveloperRequestTool(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	mgr, err := storage.New(dir, filepath.Join(dir, "harlequin.db"), 4)
	if err != nil {
		t.Fatal(err)
	}
	defer mgr.Close()
	a := &Agent{Storage: mgr}
	rc := &runContext{userDB: mgr.Shared, userID: 7}
	h := a.buildTools(ctx, rc)["developer_request"].handler

	if out, _ := h(ctx, rc, map[string]any{"request": "  "}); !strings.HasPrefix(out, "error:") {
		t.Fatalf("empty request accepted: %q", out)
	}
	if out, _ := h(ctx, rc, map[string]any{"request": "a tool to read .pptx files"}); strings.HasPrefix(out, "error:") {
		t.Fatal(out)
	}
	var uid int64
	var req, at string
	if err := mgr.System.QueryRow(`SELECT user_id, request, created_at FROM developer_requests`).Scan(&uid, &req, &at); err != nil {
		t.Fatal(err)
	}
	if uid != 7 || req != "a tool to read .pptx files" || at == "" {
		t.Fatalf("stored %d %q %q", uid, req, at)
	}
}
