package agent

import (
	"context"
	"database/sql"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ivoras/harlequin/internal/server/memory"
	"github.com/ivoras/harlequin/internal/server/storage"
	"github.com/ivoras/harlequin/internal/shared/types"
)

func TestRenderResultsIncludesIDAndSlotKey(t *testing.T) {
	t.Parallel()
	out := renderResults([]types.SearchResult{{
		ID: "s.4", SlotKeys: []string{"organisation.name"},
		Content: "The organisation name is WoodChucks Inc.",
	}})
	if !strings.Contains(out, "[s.4 {organisation.name}]") {
		t.Fatalf("got %q", out)
	}
	out = renderResults([]types.SearchResult{{ID: "u.1", Scope: "personal", Created: "2026-12-21", Expires: "2027-01-31", Content: "x"}})
	if !strings.Contains(out, "[u.1 personal created 2026-12-21 expires 2027-01-31] x") {
		t.Fatalf("dates: got %q", out)
	}
}

func TestRenderResultsJoinsMultipleSlotKeys(t *testing.T) {
	t.Parallel()
	out := renderResults([]types.SearchResult{{
		ID: "u.16", SlotKeys: []string{"memory.date", "user.birthday"},
		Content: "December 5th",
	}})
	if !strings.Contains(out, "[u.16 {memory.date, user.birthday}]") {
		t.Fatalf("got %q", out)
	}
}

func TestRenderDocResultsHeaderAndSource(t *testing.T) {
	t.Parallel()
	out := renderDocResults([]types.SearchResult{{
		ID: "d.u.943", Scope: "personal", Source: "teu_tfeu.pdf · chunk 942",
		Content: "The Council shall have its seat in Brussels.",
	}})
	if !strings.Contains(out, "Ranked document results") {
		t.Fatalf("missing doc header: %q", out)
	}
	if strings.Contains(out, "memory_change") {
		t.Fatalf("doc output mentions memory tools: %q", out)
	}
	if !strings.Contains(out, "[d.u.943 personal · teu_tfeu.pdf · chunk 942]") {
		t.Fatalf("got %q", out)
	}
}

func TestQualifiedProjectRefs(t *testing.T) {
	t.Parallel()
	// parseDocRefs: p<id>.N resolves to that project's qualified scope.
	byScope, errMsg := parseDocRefs([]string{"p3.17", "p.4", "u.2", "d.p12.9"})
	if errMsg != "" {
		t.Fatalf("unexpected error: %s", errMsg)
	}
	if got := byScope["project:3"]; len(got) != 1 || got[0] != 17 {
		t.Fatalf("project:3 docs = %v, want [17]", got)
	}
	if got := byScope["project:12"]; len(got) != 1 || got[0] != 9 {
		t.Fatalf("project:12 docs = %v, want [9]", got)
	}
	if got := byScope["project"]; len(got) != 1 || got[0] != 4 {
		t.Fatalf("project docs = %v, want [4]", got)
	}
	if _, errMsg = parseDocRefs([]string{"px.1"}); errMsg == "" {
		t.Fatal("px.1 should be rejected")
	}
	// scopeLetter round-trips the qualified scope back to the p<id> prefix.
	if got := scopeLetter("project:3"); got != "p3" {
		t.Fatalf("scopeLetter(project:3) = %q, want p3", got)
	}
	if got := scopeLetter("project"); got != "p" {
		t.Fatalf("scopeLetter(project) = %q, want p", got)
	}
}

func TestPinProjectCitations(t *testing.T) {
	t.Parallel()
	in := `Fee cap "25 EUR" [d.p.421] vs [d.p.9]; keep [d.u.3], [d.s.7] and already-pinned [d.p5.11]; prose p.19 stays.`
	got := pinProjectCitations(in, 3)
	want := `Fee cap "25 EUR" [d.p3.421] vs [d.p3.9]; keep [d.u.3], [d.s.7] and already-pinned [d.p5.11]; prose p.19 stays.`
	if got != want {
		t.Fatalf("got %q\nwant %q", got, want)
	}
}

// The account's email is one personal memory under user.email: created once,
// rewritten when the email changes, left alone (changed=false) when it is right.
func TestSyncUserEmailKeepsOneMemory(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	mgr, err := storage.New(dir, filepath.Join(dir, "harlequin.db"), 4)
	if err != nil {
		t.Fatal(err)
	}
	defer mgr.Close()
	mem := memory.NewStore(mgr.Shared, crossCheckFakeEmbedder{dim: 4})
	err = mgr.WithUser(ctx, 7, func(udb *sql.DB) error {
		for i, c := range []struct {
			email   string
			changed bool
		}{{"a@x.io", true}, {"a@x.io", false}, {"b@x.io", true}} {
			got, err := mem.SyncUserEmail(ctx, udb, 7, c.email)
			if err != nil || got != c.changed {
				t.Fatalf("step %d: changed=%v err=%v, want changed=%v", i, got, err, c.changed)
			}
		}
		if got := memContents(t, udb); len(got) != 1 || got[0] != "User's email address: b@x.io" {
			t.Fatalf("memories = %v, want just the b@x.io sentence", got)
		}
		// A plain "email" search finds it, filed under the slot key.
		if res, err := mem.SearchFused(ctx, udb, nil, "email", 7, 5); err != nil || len(res) != 1 || len(res[0].SlotKeys) != 1 || res[0].SlotKeys[0] != memory.UserEmailKey {
			t.Fatalf(`search "email" = %+v err=%v`, res, err)
		}
		// Search hits carry the memory's dates (date only, no time).
		exp := time.Now().UTC().AddDate(0, 0, 30)
		if _, err := mem.Add(ctx, udb, types.CreateMemoryRequest{Scope: "user", Content: "Likes oolong tea", ExpiresAt: &exp}, 7); err != nil {
			t.Fatal(err)
		}
		res, err := mem.SearchFused(ctx, udb, nil, "oolong", 7, 5)
		if err != nil || len(res) != 1 || res[0].Created != time.Now().UTC().Format("2006-01-02") || res[0].Expires != exp.Format("2006-01-02") {
			t.Fatalf("search = %+v err=%v", res, err)
		}
		// An extra word or punctuation in the query doesn't veto the match.
		for _, q := range []string{"oolong tea preference", "oolong, tea?! (likes)"} {
			if res, err := mem.SearchFused(ctx, udb, nil, q, 7, 5); err != nil || len(res) != 1 {
				t.Fatalf("search %q = %+v err=%v", q, res, err)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}
