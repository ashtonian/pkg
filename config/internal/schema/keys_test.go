package schema

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestEditDistance(t *testing.T) {
	for _, tt := range []struct {
		a, b string
		want int
	}{
		{"", "", 0},
		{"port", "port", 0},
		{"prot", "port", 1},
		{"ssh-key", "ssh_key", 1},
		{"timout", "timeout", 1},
		{"größe", "grösse", 2},
	} {
		assert.Equal(t, tt.want, editDistance(tt.a, tt.b), "%q → %q", tt.a, tt.b)
	}
}

func TestClosestField_RequiresSharedPosition(t *testing.T) {
	assert.Empty(t, Closest("abc", func(yield func(string) bool) { yield("bca") }))
	assert.Equal(t, "a", Closest("abc", func(yield func(string) bool) { yield("abcxx"); yield("a") }))
}
