//go:build unit

package core_test

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/quarry/core"
)

func TestParseEnumTag(t *testing.T) {
	for _, tc := range []struct {
		tag  string
		want []string
	}{
		{"a,b", []string{"a", "b"}},
		{"a, b ,c", []string{"a", "b", "c"}},
		{"'net 30, eom','b'", []string{"net 30, eom", "b"}},
		{"' padded', 'trailing '", []string{" padded", "trailing "}},
		{"'it''s',''''", []string{"it's", "'"}},
		{"a, 'b, c' ,d", []string{"a", "b, c", "d"}},
		{"'',a", []string{"", "a"}},
		{"'a,b'", []string{"a,b"}},
	} {
		t.Run(tc.tag, func(t *testing.T) {
			got, err := core.ParseEnumTag(tc.tag)
			require.NoError(t, err)
			assert.Equal(t, tc.want, got)
		})
	}
	for _, tag := range []string{"'a", "'a''", "'a'b", "'a' b", "a,,b", "a,", ",a", " "} {
		t.Run("refuses "+tag, func(t *testing.T) {
			_, err := core.ParseEnumTag(tag)
			assert.Error(t, err)
		})
	}
}

// FormatEnumTag writes a tag ParseEnumTag reads back as the values it
// lists, quoting only the values a plain one cannot hold.
func TestFormatEnumTag(t *testing.T) {
	for _, tc := range []struct {
		values []string
		want   string
	}{
		{[]string{"low", "it's urgent"}, "low,it's urgent"},
		{[]string{"net 30, eom", "b"}, "'net 30, eom',b"},
		{[]string{" padded", "trailing "}, "' padded','trailing '"},
		{[]string{"'quoted'", ""}, "'''quoted''',''"},
	} {
		t.Run(tc.want, func(t *testing.T) {
			tag := core.FormatEnumTag(tc.values)
			assert.Equal(t, tc.want, tag)
			read, err := core.ParseEnumTag(tag)
			require.NoError(t, err)
			assert.Equal(t, tc.values, read)
		})
	}
}

// A database enum's labels hold their positions, the empty label among
// them; no labels, a label listed twice and NUL, which no database's text
// holds, are refused.
func TestNewEnum(t *testing.T) {
	e, err := core.NewEnum([]string{"low", "", "it's urgent"})
	require.NoError(t, err)
	at, ok := e.Position("it's urgent")
	assert.True(t, ok)
	assert.Equal(t, 2, at)
	_, ok = e.Position("high")
	assert.False(t, ok)
	same, err := core.NewEnum([]string{"low", "", "it's urgent"})
	require.NoError(t, err)
	assert.True(t, e.Equal(same))
	reordered, err := core.NewEnum([]string{"", "low", "it's urgent"})
	require.NoError(t, err)
	assert.False(t, e.Equal(reordered))
	for name, labels := range map[string][]string{
		"no labels":            nil,
		"a label listed twice": {"low", "high", "low"},
		"NUL":                  {"low", "hi\x00gh"},
	} {
		t.Run("refuses "+name, func(t *testing.T) {
			_, err := core.NewEnum(labels)
			assert.Error(t, err)
		})
	}
}
