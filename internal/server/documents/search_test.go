package documents

import (
	"context"
	"strings"
	"testing"

	"github.com/ivoras/harlequin/internal/server/db"
	"github.com/ivoras/harlequin/internal/shared/types"
)

// A model's query is rarely a clean keyword string: extra words and punctuation
// ("Nov-26", "28,467") must not switch the lexical arm off. The fake embedder
// gives every chunk the same vector, so only that arm can pick the winner.
func TestSearchLexicalArmSurvivesExtraWordsAndPunctuation(t *testing.T) {
	ctx := context.Background()
	sqlDB, err := db.Open(":memory:", db.Shared, 4)
	if err != nil {
		t.Fatal(err)
	}
	defer sqlDB.Close()
	store := NewStore(sqlDB, fakeEmbedder{dim: 4})
	for _, d := range []struct{ title, text string }{
		{"menu", "Lunch menu: soup, bread and a salad."},
		{"rota", "Cleaning rota for the second floor."},
		{"minutes", "The Cooperation Committee approved the depreciation schedule for Nov-26."}, // last: dense ties favour earlier rows
	} {
		if _, err := store.Ingest(ctx, types.CreateDocumentRequest{Title: d.title, Content: d.text}, 1); err != nil {
			t.Fatal(err)
		}
	}
	for _, q := range []string{
		"Cooperation Committee depreciation Nov-26 28,467 invoice", // some words absent, punctuation present
		`"Cooperation Committee" (depreciation: Nov-26)?`,
	} {
		res, err := store.SearchScoped(ctx, store.ScopesFor(nil, nil), q, 3)
		if err != nil || len(res) == 0 || !strings.HasPrefix(res[0].Source, "minutes") {
			t.Fatalf("query %q: top = %+v err=%v, want the minutes", q, res, err)
		}
	}
}
