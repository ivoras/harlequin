package memory

import (
	"reflect"
	"testing"
)

// Free text becomes FTS5 expressions that can't be syntax errors: every word
// first, then any word.
func TestFTSQueries(t *testing.T) {
	for _, c := range []struct {
		in   string
		want []string
	}{
		{"tea", []string{`"tea"`}},
		{"likes tea Earl Grey preference", []string{`"likes" AND "tea" AND "Earl" AND "Grey" AND "preference"`, `"likes" OR "tea" OR "Earl" OR "Grey" OR "preference"`}},
		{`ivoras@gmail.com`, []string{`"ivoras" AND "gmail" AND "com"`, `"ivoras" OR "gmail" OR "com"`}},
		{`say "hi" AND (NOT x*)`, []string{`"say" AND "hi" AND "AND" AND "NOT" AND "x"`, `"say" OR "AND" OR "NOT"`}},
		{"weather in Paris", []string{`"weather" AND "in" AND "Paris"`, `"weather" OR "Paris"`}},
		{"AI HR", []string{`"AI" AND "HR"`, `"AI" OR "HR"`}},
		{"  @ . - ", nil},
		{"", nil},
	} {
		if got := ftsQueries(c.in); !reflect.DeepEqual(got, c.want) {
			t.Errorf("ftsQueries(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}
