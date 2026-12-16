//go:build unit

package quarryopenapi

import (
	"encoding/json"
	"reflect"
	"slices"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// keptList's IsZero says no value of it is zero, so omitzero leaves none out.
type keptList []string

func (keptList) IsZero() bool { return false }

// nilMembers holds a nil of each kind encoding/json writes as null, under
// each option that may leave it out.
type nilMembers struct {
	Pointer      *string           `json:"pointer"`
	PointerEmpty *string           `json:"pointer_empty,omitempty"`
	PointerZero  *string           `json:"pointer_zero,omitzero"`
	Slice        []string          `json:"slice"`
	SliceEmpty   []string          `json:"slice_empty,omitempty"`
	SliceZero    []string          `json:"slice_zero,omitzero"`
	Bytes        []byte            `json:"bytes"`
	BytesEmpty   []byte            `json:"bytes_empty,omitempty"`
	Map          map[string]int    `json:"map"`
	MapEmpty     map[string]int    `json:"map_empty,omitempty"`
	MapZero      map[string]int    `json:"map_zero,omitzero"`
	Kept         keptList          `json:"kept"`
	KeptZero     keptList          `json:"kept_zero,omitzero"`
	KeptBoth     keptList          `json:"kept_both,omitempty,omitzero"`
	KeptPointer  *keptList         `json:"kept_pointer,omitzero"`
	Quoted       *int64            `json:"quoted,string,omitempty"`
	Nested       *nilMembersNested `json:"nested,omitempty"`
}

type nilMembersNested struct {
	Note *string  `json:"note,omitempty"`
	Tags []string `json:"tags"`
}

// admitsNull reports that a value of s may be null.
func admitsNull(s *Schema) bool {
	admits := slices.Contains(s.Type, "null") || slices.ContainsFunc(s.AnyOf, admitsNull)
	return admits
}

// An answer's member may be null exactly where encoding/json writes null for
// its nil, and every one may be null in a body, which reads null into it.
func TestShapes_MayBeNullWhereEncodingJSONWritesNull(t *testing.T) {
	data, err := json.Marshal(nilMembers{})
	require.NoError(t, err)
	var written map[string]any
	require.NoError(t, json.Unmarshal(data, &written))
	answer, err := newShapes(false).of(reflect.TypeFor[nilMembers](), false)
	require.NoError(t, err)
	body, err := newShapes(true).of(reflect.TypeFor[nilMembers](), false)
	require.NoError(t, err)
	require.Len(t, answer.Properties, reflect.TypeFor[nilMembers]().NumField())
	for name, member := range answer.Properties {
		value, isWritten := written[name]
		writesNull := isWritten && value == nil
		// A pointer that is not nil may point to a nil slice, written null.
		pointsToNil := name == "kept_pointer"
		assert.Equal(t, writesNull || pointsToNil, admitsNull(member), name)
		assert.True(t, admitsNull(body.Properties[name]), "%s in a body", name)
	}
	assert.Equal(t, Types{"string"}, answer.Properties["pointer_empty"].Type)
	assert.Equal(t, Types{"array"}, answer.Properties["slice_zero"].Type)
	assert.Equal(t, Types{"object"}, answer.Properties["map_empty"].Type)
	nested := answer.Properties["nested"].Properties
	assert.False(t, admitsNull(nested["note"]), "a nested member its options leave out")
	assert.True(t, admitsNull(nested["tags"]), "a nested member they do not")
}
