//go:build unit

package patch_test

import (
	"encoding/json/jsontext"
	"reflect"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/quarry/core"
	"github.com/ashtonian/pkg/quarry/patch"
)

// codedV1 and codedV2 write themselves as one string: through
// encoding/json's methods, and through encoding/json/v2's, which
// encoding/json honours too.
type (
	codedV1 struct{ A int }
	codedV2 struct{ A int }
)

func (codedV1) MarshalJSON() ([]byte, error) {
	json := []byte(`"coded"`)
	return json, nil
}
func (*codedV1) UnmarshalJSON([]byte) error { return nil }

func (codedV2) MarshalJSONTo(enc *jsontext.Encoder) error {
	err := enc.WriteToken(jsontext.String("coded"))
	return err
}

func (*codedV2) UnmarshalJSONFrom(dec *jsontext.Decoder) error {
	_, err := dec.ReadValue()
	return err
}

// A document of a type that writes itself is no object of its Go fields,
// whichever encoding/json methods it writes itself through: an object merge
// into it is refused, not merged into fields the stored document lacks.
func TestMergePatch_ATypeThatWritesItselfIsNoObject(t *testing.T) {
	for _, typ := range []reflect.Type{reflect.TypeFor[codedV1](), reflect.TypeFor[codedV2]()} {
		t.Run(typ.Name(), func(t *testing.T) {
			_, err := patch.ParseMergePatchMap(map[string]any{"value": map[string]any{"A": 3}}, declaredJSONSchema(typ), nil)
			require.ErrorContains(t, err, "object merge into patch_test."+typ.Name()+", which codes itself as JSON, is not supported")
		})
	}
}

// texted writes itself as text, which encoding/json writes as a string, and
// reads no text back, so a decode of an object fills its fields.
type texted struct{ A int }

func (texted) MarshalText() ([]byte, error) {
	text := []byte("texted")
	return text, nil
}

// A document of a type that writes itself as text is a JSON string, which
// no object merges into, declared JSON or not.
func TestMergePatch_ATypeThatWritesTextIsNoObject(t *testing.T) {
	typ := reflect.TypeFor[texted]()
	schemas := map[string]*patch.PatchSchema{
		"declared": declaredJSONSchema(typ),
		"typed": newSchema("", 0, map[string]*patch.PathSchema{
			"/value": {GoType: typ, SQLColumn: "value", DataType: core.FieldTypeObject, AllowedOps: []patch.PatchOp{patch.PatchOpReplace, patch.PatchOpRemove}},
		}),
	}
	for name, schema := range schemas {
		t.Run(name, func(t *testing.T) {
			_, err := patch.ParseMergePatchMap(map[string]any{"value": map[string]any{"A": 3}}, schema, nil)
			require.ErrorContains(t, err, "object merge into patch_test.texted, which does not encode an object, is not supported")
		})
	}
}
