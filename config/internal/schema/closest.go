package schema

import (
	"iter"
	"strings"
	"unicode/utf8"
)

// Closest is the candidate key most likely misspells, by input.ClosestField's
// rules, or "".
func Closest(key string, candidates iter.Seq[string]) string {
	key = strings.ToLower(key)
	keyLen := utf8.RuneCountInString(key)
	best, bestDist := "", max(2, keyLen/3)+1
	for c := range candidates {
		lower := strings.ToLower(c)
		runes := []rune(lower)
		if keyLen-len(runes) > bestDist || len(runes)-keyLen > bestDist {
			continue
		}
		shared := false
		for i, r := range []rune(key) {
			if i < len(runes) && r == runes[i] {
				shared = true
				break
			}
		}
		if !shared {
			continue
		}
		d := editDistance(key, lower)
		n := max(keyLen, utf8.RuneCountInString(lower))
		if d >= n {
			continue
		}
		if d < bestDist || d == bestDist && c < best {
			best, bestDist = c, d
		}
	}
	return best
}

// editDistance is the optimal string alignment distance, in runes.
func editDistance(a, b string) int {
	ra, rb := []rune(a), []rune(b)
	prev := make([]int, len(rb)+1)
	var before []int
	for j := range prev {
		prev[j] = j
	}
	for i := 1; i <= len(ra); i++ {
		cur := make([]int, len(rb)+1)
		cur[0] = i
		for j := 1; j <= len(rb); j++ {
			cost := 1
			if ra[i-1] == rb[j-1] {
				cost = 0
			}
			cur[j] = min(prev[j]+1, cur[j-1]+1, prev[j-1]+cost)
			if i > 1 && j > 1 && ra[i-1] == rb[j-2] && ra[i-2] == rb[j-1] {
				cur[j] = min(cur[j], before[j-2]+1)
			}
		}
		before, prev = prev, cur
	}
	distance := prev[len(rb)]
	return distance
}
