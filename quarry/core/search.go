package core

import (
	"strings"
	"unicode"
	"unicode/utf8"
)

// FoldText lowercases s by Unicode's simple lower-case mapping, one code
// point at a time, and keeps each byte that is not UTF-8 as it is.
// It is the mapping `$ilike` and substring search compare characters by
// (filter.MatchLike): SQLite, whose own lower() folds ASCII alone, folds a
// search's query with it and each searched field through the quarry_fold
// function it registers. The mapping is one code point to one, so "İ"
// folds to "i" and "Σ" to "σ", never to "ς".
func FoldText(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); {
		r, size := utf8.DecodeRuneInString(s[i:])
		if r == utf8.RuneError && size == 1 {
			b.WriteByte(s[i])
			i++
			continue
		}
		lower := unicode.ToLower(r)
		b.WriteRune(lower)
		i += size
	}
	folded := b.String()
	return folded
}
