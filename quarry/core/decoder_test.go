//go:build unit

package core_test

import (
	"encoding/json"
	"encoding/json/jsontext"
	jsonv2 "encoding/json/v2"
	"errors"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/quarry/core"
)

// decoderFunc is a function as a JSONDecoder.
type decoderFunc func(data []byte, v any) error

func (f decoderFunc) Decode(data []byte, v any) error {
	err := f(data, v)
	return err
}

// Each decoder breaks one rule and no other, and the error names the rule
// with the document that showed it.
func TestCheckJSONDecoder(t *testing.T) {
	strict := core.StdlibJSON{}
	for _, tt := range []struct {
		name   string
		decode decoderFunc
		want   string
	}{
		{"the last of a repeated member wins", func(data []byte, v any) error {
			err := jsonv2.Unmarshal(data, v, json.DefaultOptionsV1(), jsontext.AllowInvalidUTF8(false))
			return err
		}, "accepts a member named twice: `{\"id\":1,\"id\":2}` read as map[string]interface {}{\"id\":2}"},
		{"numbers become float64", func(data []byte, v any) error {
			err := strict.Decode(data, v)
			if err != nil {
				return err
			}
			err = json.Unmarshal(data, v)
			return err
		}, "changes a number: `{\"id\":9007199254740993}` read as map[string]interface {}{\"id\":9.007199254740992e+15}"},
		{"a fraction is cut to an integer", func(data []byte, v any) error {
			target, isInt := v.(*int)
			if !isInt {
				err := strict.Decode(data, v)
				return err
			}
			var f float64
			err := strict.Decode(data, &f)
			*target = int(f)
			return err
		}, "stores another integer than the one sent: `1.5` read as 1"},
		{"an integer wraps in a narrow type", func(data []byte, v any) error {
			target, isInt8 := v.(*int8)
			if !isInt8 {
				err := strict.Decode(data, v)
				return err
			}
			var n int64
			err := strict.Decode(data, &n)
			*target = int8(n)
			return err
		}, "stores another integer than the one sent: `300` read as 44"},
		{"invalid UTF-8 is replaced", func(data []byte, v any) error {
			text := strings.ToValidUTF8(string(data), "?")
			err := strict.Decode([]byte(text), v)
			return err
		}, "accepts invalid UTF-8: \"{\\\"name\\\":\\\"\\xff\\\"}\" read as map[string]interface {}{\"name\":\"?\"}"},
		{"half a surrogate pair is replaced", func(data []byte, v any) error {
			text := strings.ReplaceAll(string(data), `\ud800`, "?")
			err := strict.Decode([]byte(text), v)
			return err
		}, "accepts invalid UTF-8: `{\"name\":\"\\ud800\"}` read as map[string]interface {}{\"name\":\"?\"}"},
		{"text after the value is left", func(data []byte, v any) error {
			dec := jsontext.NewDecoder(strings.NewReader(string(data)))
			value, err := dec.ReadValue()
			if err != nil {
				return err
			}
			err = strict.Decode(value, v)
			return err
		}, "accepts text after the value: `{\"id\":1} {\"id\":2}` read as map[string]interface {}{\"id\":\"1\"}"},
		{"an empty array is null", func(data []byte, v any) error {
			text := strings.ReplaceAll(string(data), "[]", "null")
			err := strict.Decode([]byte(text), v)
			return err
		}, "reads another document than the one sent: `{\"in\":[null,true,\"\\u00e9\\n\",{},[]]}` read as map[string]interface {}{\"in\":[]interface {}{interface {}(nil), true, \"é\\n\", map[string]interface {}{}, interface {}(nil)}}"},
		{"a deep document is cut short", func(data []byte, v any) error {
			tooDeep := strings.Repeat("[", 513)
			if strings.Contains(string(data), tooDeep) {
				err := errors.New("nested more than 512 deep")
				return err
			}
			err := strict.Decode(data, v)
			return err
		}, "refuses `{\"value\":[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[… (2010 bytes)`: nested more than 512 deep"},
		{"nesting has no limit", func(data []byte, v any) error {
			err := strict.Decode(data, v)
			members, isAny := v.(*map[string]any)
			deep := strings.Repeat("[", 10_000)
			if err == nil || !isAny || !strings.Contains(string(data), deep) {
				return err
			}
			*members = map[string]any{"value": []any{}}
			return nil
		}, "reads a document nested without limit: `{\"value\":[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[… (20010 bytes)` read as map[string]interface {}{\"value\":[]interface {}{}}"},
		{"the text of a member is not read", func(data []byte, v any) error {
			err := strict.Decode(data, v)
			members, isRaw := v.(*map[string]json.RawMessage)
			deep := strings.Repeat("[", 10_000)
			if err == nil || !isRaw || !strings.Contains(string(data), deep) {
				return err
			}
			*members = map[string]json.RawMessage{"filter": json.RawMessage(deep)}
			return nil
		}, "reads a document nested without limit: `{\"filter\":[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[… (20011 bytes)` read as map[\"filter\":\"[[[[[[[[[[[[[[[[[[[[[[[[[[… (10016 bytes)"},
		{"nothing decodes", func([]byte, any) error {
			err := errors.New("not implemented")
			return err
		}, "refuses `{\"id\":9007199254740993}`: not implemented"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			err := core.CheckJSONDecoder(tt.decode)
			require.ErrorContains(t, err, "JSON decoder core_test.decoderFunc: "+tt.want)

			configured := core.DefaultConfig()
			core.WithJSONDecoder(tt.decode)(configured)
			invalid := configured.Validate()
			assert.ErrorContains(t, invalid, "WithJSONDecoder: "+err.Error())
		})
	}
}

// encoding/json as it decodes by default breaks several rules, and the
// error names each.
func TestCheckJSONDecoder_NamesEveryBreach(t *testing.T) {
	err := core.CheckJSONDecoder(decoderFunc(json.Unmarshal))
	for _, breach := range []string{"accepts a member named twice", "accepts invalid UTF-8", "9.007199254740992e+15"} {
		require.ErrorContains(t, err, breach)
	}
	assert.NotContains(t, err.Error(), "stores another integer")
	assert.NotContains(t, err.Error(), "text after the value")
}

func TestCheckJSONDecoder_AcceptsOneThatKeepsTheDocument(t *testing.T) {
	require.NoError(t, core.CheckJSONDecoder(core.StdlibJSON{}))
	require.EqualError(t, core.CheckJSONDecoder(nil), "no JSON decoder to check")
	require.NoError(t, (&core.ParserConfig{}).Validate(), "no decoder configured is StdlibJSON")
}
