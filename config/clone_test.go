package config

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

// The type parameter may be an interface or a pointer, nil or not: the copy
// has v's static type and the dynamic type of what v holds.
func TestClone_KeepsTheTypeItIsGiven(t *testing.T) {
	type settings struct{ Hosts []string }

	t.Run("nil interface", func(t *testing.T) {
		var v any
		assert.Nil(t, Clone(v))
	})
	t.Run("nil pointer", func(t *testing.T) {
		var v *settings
		assert.Nil(t, Clone(v))
	})
	t.Run("nil map", func(t *testing.T) {
		var v map[string]any
		assert.Nil(t, Clone(v))
	})
	t.Run("nil pointer in an interface", func(t *testing.T) {
		var v any = (*settings)(nil)
		got := Clone(v)
		assert.Equal(t, v, got)
	})
	t.Run("struct", func(t *testing.T) {
		v := settings{Hosts: []string{"a"}}
		got := Clone(v)
		got.Hosts[0] = "b"
		assert.Equal(t, []string{"a"}, v.Hosts)
	})
	t.Run("struct in an interface", func(t *testing.T) {
		var v any = settings{Hosts: []string{"a"}}
		got := Clone(v)
		got.(settings).Hosts[0] = "b"
		assert.Equal(t, settings{Hosts: []string{"a"}}, v)
	})
}
