package config

import (
	"cmp"
	"fmt"
	"slices"
)

// FormerKey is a key a source set under a former name, one its field's alias
// tag lists.
type FormerKey struct {
	// Key is the field's key now, or the enclosing sensitive field when the
	// keys inside it are withheld.
	Key string `json:"key"`
	// Former is the key as the source wrote it, empty when Key withholds it.
	Former string `json:"former,omitempty"`
	// Source names the source that set it, as the load's log does: a file by
	// its path.
	Source string `json:"source"`
}

func (k FormerKey) String() string {
	if k.Former == "" {
		text := fmt.Sprintf("%s (sensitive contents) in %s", k.Key, k.Source)
		return text
	}
	text := fmt.Sprintf("%s (now %s) in %s", k.Former, k.Key, k.Source)
	return text
}

// formerKeyTexts is keys as the load's log names them.
func formerKeyTexts(keys []FormerKey) []string {
	texts := make([]string, len(keys))
	for i, k := range keys {
		texts[i] = k.String()
	}
	return texts
}

// sortedFormerKeys is keys in the order a snapshot lists them, each once.
func sortedFormerKeys(keys []FormerKey) []FormerKey {
	sorted := slices.Clone(keys)
	slices.SortFunc(sorted, func(a, b FormerKey) int {
		order := cmp.Or(cmp.Compare(a.Key, b.Key), cmp.Compare(a.Former, b.Former), cmp.Compare(a.Source, b.Source))
		return order
	})
	unique := slices.Compact(sorted)
	return unique
}
