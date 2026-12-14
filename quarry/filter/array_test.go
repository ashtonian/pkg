//go:build unit

package filter

import (
	"reflect"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/quarry/core"
)

// mustDocument is text read as a document's Document.
func mustDocument(t *testing.T, text string) *Document {
	t.Helper()
	d, err := DecodeDocumentString(text)
	require.NoError(t, err)
	document := &d
	return document
}

// A `$contains` listing NULL holds on no array, as no element equals NULL;
// one listing a value its element type does not hold is refused as it is
// compiled.
func TestArrayColumn_ContainsOperands(t *testing.T) {
	scores := &FieldSchema{ExternalName: "scores", Column: "scores", DataType: core.FieldTypeArray, Elem: core.FieldTypeInt, NumberKind: reflect.Int64}
	truth, err := Evaluate(&FilterNode{Field: scores, Op: OpContains, Value: []any{int64(1), nil}}, valueRow([]any{int64(1), int64(2)}))
	require.NoError(t, err)
	assert.Equal(t, False, truth)
	_, err = CompileFilter(&FilterNode{Field: scores, Op: OpContains, Value: []any{"one"}})
	require.ErrorContains(t, err, "field scores")
}
