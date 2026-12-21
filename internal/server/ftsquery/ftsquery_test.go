package ftsquery

import (
	"reflect"
	"testing"
)

// Free text becomes FTS5 expressions that can't be syntax errors: every word
// first, then any word.
func TestMatch(t *testing.T) {
	for _, c := range []struct {
		in   string
		want []string
	}{
		{"tea", []string{`"tea"`}},
		{"likes tea Earl Grey preference", []string{`"likes" AND "tea" AND "Earl" AND "Grey" AND "preference"`, `"likes" OR "tea" OR "Earl" OR "Grey" OR "preference"`}},
		{`ivoras@gmail.com`, []string{`"ivoras" AND "gmail" AND "com"`, `"ivoras" OR "gmail" OR "com"`}},
		{`say "hi" AND (NOT x*)`, []string{`"say" AND "hi" AND "AND" AND "NOT" AND "x"`, `"say" OR "AND" OR "NOT"`}},
		{`"Cooperation Committee" minutes`, []string{`"Cooperation Committee" AND "minutes"`, `"Cooperation Committee" OR "minutes"`}},
		{`"solo" word`, []string{`"solo" AND "word"`, `"solo" OR "word"`}},
		{`"unbalanced phrase here`, []string{`"unbalanced" AND "phrase" AND "here"`, `"unbalanced" OR "phrase" OR "here"`}},
		{`"a b" "c d"`, []string{`"a b" AND "c d"`, `"a b" OR "c d"`}},
		{"weather in Paris", []string{`"weather" AND "in" AND "Paris"`, `"weather" OR "Paris"`}},
		{"AI HR", []string{`"AI" AND "HR"`, `"AI" OR "HR"`}},
		{"  @ . - ", nil},
		{"", nil},
	} {
		if got := Match(c.in); !reflect.DeepEqual(got, c.want) {
			t.Errorf("Match(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}
