package searchquery

import (
	"strings"
	"testing"
)

func TestFTSHQ(t *testing.T) {
	t.Parallel()
	got := FTS("EU HQ")
	want := "EU OR European OR \"European Union\" OR HQ OR headquarters OR seat OR Brussels OR Strasbourg OR Luxembourg OR location"
	if got != want {
		t.Fatalf("got %q want %q", got, want)
	}
}

// Queries that are not widened stay "every word must match", but quoted so
// punctuation can't be an FTS5 syntax error.
func TestFTSLongIsQuotedAND(t *testing.T) {
	t.Parallel()
	for q, want := range map[string]string{
		"one two three four five":                   `"one" AND "two" AND "three" AND "four" AND "five"`,
		"Depreciation for Nov-26 28,467 BY INVOICE": `"Depreciation" AND "for" AND "Nov" AND "26" AND "28" AND "467" AND "BY" AND "INVOICE"`,
		"location of seats":                         `"location" AND "of" AND "seats"`,
	} {
		if got := FTS(q); got != want {
			t.Errorf("FTS(%q) = %q, want %q", q, got, want)
		}
	}
}

func TestFTSSingleToken(t *testing.T) {
	t.Parallel()
	got := FTS("HQ")
	if got != "HQ OR headquarters OR seat OR Brussels OR Strasbourg OR Luxembourg OR location" {
		t.Fatalf("got %q", got)
	}
}

func TestFocusedFTSHQ(t *testing.T) {
	t.Parallel()
	got := FocusedFTS("EU HQ")
	want := "headquarters OR Brussels OR Strasbourg OR Luxembourg OR location"
	if got != want {
		t.Fatalf("got %q want %q", got, want)
	}
}

func TestFocusedFTSUnchanged(t *testing.T) {
	t.Parallel()
	if got := FocusedFTS("location of seats"); got != "" {
		t.Fatalf("got %q want empty", got)
	}
}

func TestEmbed(t *testing.T) {
	t.Parallel()
	got := Embed("EU HQ")
	for _, sub := range []string{"EU", "HQ", "headquarters", "seat", "Brussels"} {
		if !strings.Contains(got, sub) {
			t.Fatalf("missing %q in %q", sub, got)
		}
	}
}
