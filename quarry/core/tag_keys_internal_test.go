//go:build unit

package core

import (
	"reflect"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Every key quarry lists as its own is one it reads: setting it changes
// what the walk reads from the field, or makes the field's rules
// unreadable, as a row field's default is. A listed key no reader looks at
// would let a field carry it without a word, and point a misspelling at
// it.
func TestQuarryTagKeys_AreRead(t *testing.T) {
	values := map[string]string{
		"quarry": "filter", "indexed": "true",
		ConstraintEnum: "a", ConstraintMinLen: "1", ConstraintMaxLen: "1", ConstraintMin: "1", ConstraintMax: "1",
		ConstraintMinItems: "1", ConstraintMaxItems: "1",
		TagRequired: "create", TagDefaultOn: "create",
	}
	k := fieldsKey{name: "json", column: "db"}
	type read struct {
		tags   Tags
		enum   []string
		bounds Bounds
		rules  MemberRules
	}
	readTag := func(t *testing.T, tag string) (read, error) {
		t.Helper()
		sf := reflect.StructField{Name: "F", Type: reflect.TypeFor[string](), Tag: reflect.StructTag(`json:"f"` + tag)}
		tags, err := readTags(sf, k)
		require.NoError(t, err, tag)
		enum, bounds, err := readConstraints(sf)
		require.NoError(t, err, tag)
		rules, rulesErr := readRowRules(sf, tags.Quarry)
		got := read{tags: tags, enum: enum, bounds: bounds, rules: rules}
		return got, rulesErr
	}
	zero, err := readTag(t, "")
	require.NoError(t, err)
	for _, key := range quarryTagKeys() {
		t.Run(key, func(t *testing.T) {
			value, ok := values[key]
			if !ok {
				value = "x"
			}
			got, rulesErr := readTag(t, ` `+key+`:"`+value+`"`)
			changed := !reflect.DeepEqual(got, zero) || rulesErr != nil
			assert.True(t, changed, "tag key %q changes nothing quarry reads", key)
		})
	}
}
