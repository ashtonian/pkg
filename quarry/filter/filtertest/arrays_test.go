//go:build unit

package filtertest

import (
	"reflect"
	"testing"

	"github.com/stretchr/testify/assert"
)

// The resource declaration and the stored row differ only in Labels' Go
// element type and Weights' JSON text: every field, tag and other type is
// the same.
func TestArrayResourceDeclaresArrayRecord(t *testing.T) {
	row, decl := reflect.TypeFor[ArrayRecord](), reflect.TypeFor[arrayResource]()
	numField := row.NumField()
	field := decl.NumField()
	if !assert.Equal(t, numField, field) {
		return
	}
	for i := range row.NumField() {
		r, d := row.Field(i), decl.Field(i)
		assert.Equal(t, r.Name, d.Name)
		assert.Equal(t, r.Tag, d.Tag, r.Name)
		switch r.Name {
		case "Labels":
			assert.Equal(t, reflect.PointerTo(d.Type.Elem()), r.Type.Elem())
		case "Weights":
			assert.True(t, r.Type.ConvertibleTo(d.Type), "Weights holds the declared []float64")
		default:
			assert.Equal(t, r.Type, d.Type, r.Name)
		}
	}
}
