package onepassword

import (
	"encoding/json"
	"fmt"
	"log/slog"
)

// redactedValue is what a formatted Field shows in place of its value.
const redactedValue = "[REDACTED]"

// Field is one field of an item. Value is the secret itself: read it directly.
//
// Printing, logging or JSON-encoding a Field, or an [Item] that holds it, shows
// [REDACTED] in place of Value, through the methods below. They cannot cover a
// Field held by value in an unexported struct field or printed with %p, where
// fmt calls no method, nor an encoder that reads the struct itself, as YAML
// packages do.
type Field struct {
	ID        string   `json:"id"`
	Type      string   `json:"type"`
	Reference string   `json:"reference"`
	Section   *Section `json:"section,omitempty"`
	Label     string   `json:"label"`
	Value     string   `json:"value"`
}

// namedField lets redacted declare a type that is also called Field.
type namedField = Field

// redacted returns f without its value, as a type with Field's name and fields
// and none of its methods, so that formatting the result does not call them.
func (f Field) redacted() any {
	type Field namedField
	shown := Field(f)
	shown.Value = redactedValue
	return shown
}

// Format prints the field with [REDACTED] in place of its value, whatever the
// verb and flags.
func (f Field) Format(state fmt.State, verb rune) {
	_, _ = fmt.Fprintf(state, fmt.FormatString(state, verb), f.redacted())
}

// String is the field as %v prints it, without its value.
func (f Field) String() string {
	text := fmt.Sprintf("%v", f.redacted())
	return text
}

// GoString is the field as %#v prints it, without its value.
func (f Field) GoString() string {
	text := fmt.Sprintf("%#v", f.redacted())
	return text
}

// LogValue is the field as slog logs it, without its value.
func (f Field) LogValue() slog.Value {
	value := slog.AnyValue(f.redacted())
	return value
}

// MarshalJSON encodes the field in op's shape, with "value":"[REDACTED]". A
// Field decoded from that has lost its value.
func (f Field) MarshalJSON() ([]byte, error) {
	data, err := json.Marshal(f.redacted())
	return data, err
}
