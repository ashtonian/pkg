//go:build unit

package onepassword

import (
	"bytes"
	"encoding/json"
	"fmt"
	"log/slog"
	"testing"

	"github.com/stretchr/testify/require"
)

// However an item reaches a log or a report, its fields' values stay out.
func TestPrintedItemsWithholdTheirValues(t *testing.T) {
	const secret = "credential-847192"
	field := Field{ID: "password", Type: "CONCEALED", Label: "deploy password", Value: secret}
	item := Item{ItemMetadata: ItemMetadata{ID: "a", Title: "example"}, Fields: []Field{field}}
	values := map[string]any{
		"field":            field,
		"pointer to field": &field,
		"fields":           item.Fields,
		"item":             item,
		"pointer to item":  &item,
		"items by ID":      map[string]Item{"a": item},
	}
	for name, value := range values {
		t.Run(name, func(t *testing.T) {
			printed := map[string]string{}
			for _, verb := range []string{"%v", "%+v", "%#v", "%s", "%q", "%d", "%40v"} {
				printed[verb] = fmt.Sprintf(verb, value)
			}
			encoded, err := json.Marshal(value)
			require.NoError(t, err)
			printed["json"] = string(encoded)
			var text, structured bytes.Buffer
			slog.New(slog.NewTextHandler(&text, nil)).Info("item", slog.Any("item", value))
			slog.New(slog.NewJSONHandler(&structured, nil)).Info("item", slog.Any("item", value))
			printed["slog text"] = text.String()
			printed["slog JSON"] = structured.String()
			for how, output := range printed {
				require.NotContains(t, output, secret, how)
			}
			// A pointer inside a value prints as an address, so only the forms
			// that follow it are held to show the rest of the field.
			for _, how := range []string{"json", "slog JSON"} {
				require.Contains(t, printed[how], redactedValue, how)
				require.Contains(t, printed[how], "deploy password", how)
			}
		})
	}
	require.NotContains(t, fmt.Sprintf("%x", field), fmt.Sprintf("%x", secret))
	require.Equal(t, secret, item.Fields[0].Value)
}

// A formatted field is the one fmt would print for the plain struct, but for
// its value.
func TestFieldFormatsAsItsStruct(t *testing.T) {
	field := Field{ID: "password", Type: "CONCEALED", Reference: "op://v/a/password", Label: "password", Value: "credential-847192"}
	require.Equal(t, "{ID:password Type:CONCEALED Reference:op://v/a/password Section:<nil> Label:password Value:[REDACTED]}", fmt.Sprintf("%+v", field))
	require.Equal(t, "{password CONCEALED op://v/a/password <nil> password [REDACTED]}", field.String())
	require.Equal(t, `onepassword.Field{ID:"password", Type:"CONCEALED", Reference:"op://v/a/password", Section:(*onepassword.Section)(nil), Label:"password", Value:"[REDACTED]"}`, field.GoString())
}

// Encoding keeps op's shape and decoding is op's: only the value is lost
// between them.
func TestFieldEncodesInOpShapeWithoutItsValue(t *testing.T) {
	const wire = `{"id":"password","type":"CONCEALED","reference":"op://v/a/password","section":{"id":"s","label":"deploy"},"label":"password","value":"credential-847192"}`
	var field Field
	require.NoError(t, json.Unmarshal([]byte(wire), &field))
	require.Equal(t, "credential-847192", field.Value)
	encoded, err := json.Marshal(field)
	require.NoError(t, err)
	require.JSONEq(t, `{"id":"password","type":"CONCEALED","reference":"op://v/a/password","section":{"id":"s","label":"deploy"},"label":"password","value":"[REDACTED]"}`, string(encoded))
}
