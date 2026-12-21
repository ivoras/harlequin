// Package ftsquery turns free text (a model's search query) into FTS5 MATCH
// expressions that are safe and forgiving; memory and document search share it.
package ftsquery

import (
	"strings"
	"unicode"
	"unicode/utf8"
)

// Match returns MATCH expressions for text, strictest first: every word (AND),
// then any word (OR). Words are split on anything but letters and digits and
// quoted, so punctuation ("a@b.io", "user.email", "Nov-26") can't be a syntax
// error and an extra word ("preference") doesn't veto a match. The OR form
// skips words under 3 letters ("in", "to", "je"): they match nearly every row
// and would pad results with noise. One word gives one expression; no words
// give none.
func Match(text string) []string {
	words := strings.FieldsFunc(text, func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) })
	var all, long []string
	for _, w := range words {
		all = append(all, `"`+w+`"`)
		if utf8.RuneCountInString(w) >= 3 {
			long = append(long, `"`+w+`"`)
		}
	}
	switch len(all) {
	case 0:
		return nil
	case 1:
		return all
	}
	if len(long) == 0 {
		long = all // e.g. "AI HR": nothing else to go on
	}
	return []string{strings.Join(all, " AND "), strings.Join(long, " OR ")}
}
