//go:build unit

package filter

import (
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/ashtonian/pkg/quarry/core"
)

// FlatParam names the parameter QueryParamParser reads as the operator on
// the field, and none for an operator no flat parameter applies.
func TestFlatParam_IsTheParameterTheParserReads(t *testing.T) {
	schema := &ResourceSchema{Name: "items", Fields: map[string]*FieldSchema{
		"status": {ExternalName: "status", Table: "items", Column: "status", DataType: core.FieldTypeString},
	}}
	for _, tt := range []struct {
		field string
		op    FilterOperator
		want  string
	}{
		{"status", OpEq, "status"},
		{"status", OpNe, "status_ne"},
		{"status", OpIn, "status_in"},
		{"status", OpNotNull, "status_not_null"},
		{"status", OpHasKey, ""},
		{"status", OpSome, ""},
	} {
		t.Run(string(tt.op), func(t *testing.T) {
			param, ok := FlatParam(tt.field, tt.op)
			assert.Equal(t, tt.want, param)
			assert.Equal(t, tt.want != "", ok)
			if !ok {
				return
			}
			field, op, read := schema.flatParamField(param)
			assert.True(t, read)
			assert.Equal(t, tt.field, field)
			assert.Equal(t, tt.op, op)
		})
	}
}
