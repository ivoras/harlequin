package agent

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/ivoras/harlequin/internal/server/db"
	"github.com/ivoras/harlequin/internal/server/userconfig"
)

// A turn's effort: the prompt's pick, else the user's (valid) saved choice, else
// none (the model's configured effort applies).
func TestResolveEffort(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct{ name, picked, saved, want string }{
		{"pick wins", "high", "medium", "high"},
		{"saved choice", "", "medium", "medium"},
		{"invalid pick uses saved", "max", "high", "high"},
		{"invalid saved uses configured", "", "max", ""},
		{"nothing saved", "", "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d, err := db.Open(filepath.Join(t.TempDir(), "user.db"), db.User, 4)
			if err != nil {
				t.Fatal(err)
			}
			defer d.Close()
			if tc.saved != "" {
				if err := userconfig.NewStore().Set(ctx, d, userconfig.KeyReasoningEffort, tc.saved); err != nil {
					t.Fatal(err)
				}
			}
			if got := resolveEffort(ctx, d, tc.picked); got != tc.want {
				t.Fatalf("resolveEffort(%q) with saved %q = %q, want %q", tc.picked, tc.saved, got, tc.want)
			}
		})
	}
}
