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
	split := func(s string) []string {
		return strings.FieldsFunc(s, func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) })
	}
	var all, long []string
	add := func(term string, isLong bool) {
		all = append(all, `"`+term+`"`)
		if isLong {
			long = append(long, `"`+term+`"`)
		}
	}
	// A balanced "…" segment is one phrase term (words must be adjacent); with an
	// odd number of quotes the last one is stray and its tail is plain words.
	parts := strings.Split(text, `"`)
	quoted := len(parts)
	if quoted%2 == 0 {
		quoted--
	}
	for i, p := range parts {
		words := split(p)
		if i%2 == 1 && i < quoted && len(words) > 1 {
			add(strings.Join(words, " "), true)
			continue
		}
		for _, w := range words {
			add(w, utf8.RuneCountInString(w) >= 3)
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
