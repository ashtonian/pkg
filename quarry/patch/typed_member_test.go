//go:build unit

package patch_test

import (
	"encoding/json"
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/quarry/core"
	"github.com/ashtonian/pkg/quarry/patch"
)

// memberRow holds typed documents whose members JSON Patch writes: a struct
// with a member of each kind encoding/json writes, and a map of structs.
type memberRow struct {
	ID      string                   `json:"id"      db:"id"`
	Profile memberProfile            `json:"profile" db:"profile" quarry:"patch"`
	Sites   map[string]memberAddress `json:"sites"   db:"sites"   quarry:"patch"`
}

type memberProfile struct {
	Name   string                `json:"name"`
	Limit  int                   `json:"limit,omitempty"`
	Quota  int                   `json:"quota,omitempty,string"`
	Ratio  float64               `json:"ratio"`
	Home   *memberAddress        `json:"home"`
	Office *memberAddress        `json:"office,omitempty"`
	Nested memberAddress         `json:"nested"`
	Labels map[string]string     `json:"labels"`
	Meta   map[string]string     `json:"meta,omitempty"`
	Tags   []string              `json:"tags,omitempty"`
	Seats  map[int]memberAddress `json:"seats"`
	Pair   [2]string             `json:"pair"`
	Any    any                   `json:"any"`
	Own    documentOwn           `json:"own"`
}

type memberAddress struct {
	City string `json:"city"`
	Zip  string `json:"zip"`
}

// memberSchemas are memberRow's patch schemas, its columns of their Go
// types and declared jsonb, each column's members patchable.
func memberSchemas(t *testing.T) map[string]*patch.PatchSchema {
	t.Helper()
	declared := core.WithColumnTypes(map[string]core.SQLType{"profile": core.SQLJSONB, "sites": core.SQLJSONB})
	schemas := map[string]*patch.PatchSchema{}
	for name, opts := range map[string][]core.GeneratorOption{"of its Go type": nil, "declared jsonb": {declared}} {
		schema, err := patch.GeneratePatchSchema[memberRow](core.NewSchemaGenerator(opts...))
		require.NoError(t, err)
		ops := []patch.PatchOp{patch.PatchOpAdd, patch.PatchOpReplace, patch.PatchOpRemove}
		for _, column := range []string{"profile", "sites"} {
			require.NoError(t, schema.AddPath("/"+column+"/**", &patch.PathSchema{AllowedOps: ops, DataType: core.FieldTypeAny, SQLColumn: column}))
		}
		schemas[name] = schema
	}
	return schemas
}

// parsedValue is the value the one operation of a parse writes, as JSON.
func parsedValue(t *testing.T, parsed *patch.ParsedPatch) string {
	t.Helper()
	require.Len(t, parsed.Operations, 1)
	value, err := json.Marshal(parsed.Operations[0].Value)
	require.NoError(t, err)
	written := string(value)
	return written
}

// An add or a replace below a typed document writes the member it names
// whole, as a whole write of the field writes it: a part of an object is
// filled with its members' zero values, a null the member holds none of is
// its zero value, and the member's tag options apply. The parse keeps no
// finding of it.
func TestParse_WritesAMemberAsItsTypeWritesIt(t *testing.T) {
	tests := []struct{ name, operation, want string }{
		{"an object in part", `{"op":"add","path":"/profile/home","value":{"city":"Oslo"}}`, `{"city":"Oslo","zip":""}`},
		{"an object left out when empty, in part", `{"op":"add","path":"/profile/office","value":{"zip":"0150"}}`, `{"city":"","zip":"0150"}`},
		{"a nested struct in part", `{"op":"replace","path":"/profile/nested","value":{}}`, `{"city":"","zip":""}`},
		{"a map's entry in part", `{"op":"add","path":"/sites/hq","value":{"city":"Rome"}}`, `{"city":"Rome","zip":""}`},
		{"a null for a string", `{"op":"replace","path":"/profile/name","value":null}`, `""`},
		{"a null for a string in a map", `{"op":"add","path":"/profile/labels/k","value":null}`, `""`},
		{"a null inside an object", `{"op":"add","path":"/profile/home","value":{"city":null,"zip":"0150"}}`, `{"city":"","zip":"0150"}`},
		{"a null inside a map's entry", `{"op":"add","path":"/sites/hq","value":{"city":null}}`, `{"city":"","zip":""}`},
		{"a null for a pointer", `{"op":"replace","path":"/profile/home","value":null}`, `null`},
		{"a member of a struct in part", `{"op":"replace","path":"/profile/nested/city","value":null}`, `""`},
		{"a member with the string option", `{"op":"replace","path":"/profile/quota","value":"7"}`, `"7"`},
		{"a fixed-size array's element", `{"op":"replace","path":"/profile/pair/1","value":null}`, `""`},
		{"a type that writes its own JSON", `{"op":"replace","path":"/profile/own","value":{"text":"x"}}`, `{"text":"x"}`},
		{"an untyped member, as sent", `{"op":"add","path":"/profile/any","value":{"a":null,"b":[1,null]}}`, `{"a":null,"b":[1,null]}`},
	}
	for column, schema := range memberSchemas(t) {
		for _, tt := range tests {
			t.Run(tt.name+", a column "+column, func(t *testing.T) {
				for _, opts := range [][]patch.ParseOption{nil, {patch.WithFindings()}} {
					parsed, err := patch.NewParser(schema, nil, opts...).Parse([]byte(`[` + tt.operation + `]`))
					require.NoError(t, err)
					assert.JSONEq(t, tt.want, parsedValue(t, parsed))
					assert.Empty(t, parsed.Findings())
				}
			})
		}
	}
}

// An add or a replace below a typed document whose document the type writes
// by no value is refused, and under WithFindings is a finding with the
// member's path, at the operation's or the fixed-size array's holding it:
// an empty value of a member the type leaves out when empty, and an add to
// a fixed-size array. The operation keeps the value sent.
func TestParse_RefusesAMemberItsTypeWritesByNoValue(t *testing.T) {
	tests := []struct{ name, operation, member, value string }{
		{"an empty member the type leaves out", `{"op":"add","path":"/profile/limit","value":0}`, "/profile/limit", `0`},
		{"a null the type leaves out", `{"op":"replace","path":"/profile/limit","value":null}`, "/profile/limit", `null`},
		{"an empty member with the string option", `{"op":"replace","path":"/profile/quota","value":"0"}`, "/profile/quota", `"0"`},
		{"a null pointer the type leaves out", `{"op":"replace","path":"/profile/office","value":null}`, "/profile/office", `null`},
		{"an element added to a fixed-size array", `{"op":"add","path":"/profile/pair/0","value":"x"}`, "/profile/pair", `"x"`},
	}
	for column, schema := range memberSchemas(t) {
		for _, tt := range tests {
			t.Run(tt.name+", a column "+column, func(t *testing.T) {
				body := []byte(`[` + tt.operation + `]`)
				_, refused := patch.NewParser(schema, nil).Parse(body)
				require.Error(t, refused)
				parsed, err := patch.NewParser(schema, nil, patch.WithFindings()).Parse(body)
				require.NoError(t, err)
				assert.JSONEq(t, tt.value, parsedValue(t, parsed))
				findings := parsed.Findings()
				require.Len(t, findings, 1)
				assert.Equal(t, tt.member, findings[0].Member)
				assert.Equal(t, patch.ECodePatchValueInvalid.String(), findings[0].Err.Code)
				require.EqualError(t, refused, findings[0].Err.Error())
			})
		}
	}
}

// A remove below a typed document whose document the type writes by no
// value is refused, and under WithFindings is a finding with the path of
// the member at fault: a struct member the type writes again, and a
// fixed-size array's element, its finding the array's. A remove that
// leaves a document the type writes is neither, an entry of a map or a list
// the type leaves out when it is empty among them: the update drops the
// member where the remove empties it.
func TestParse_RefusesARemoveItsTypeWritesByNoValue(t *testing.T) {
	tests := []struct{ name, operation, member string }{
		{"a member the type writes again", `{"op":"remove","path":"/profile/name"}`, "/profile/name"},
		{"an element of a fixed-size array", `{"op":"remove","path":"/profile/pair/0"}`, "/profile/pair"},
		{"a member of an entry", `{"op":"remove","path":"/sites/hq/zip"}`, "/sites/hq/zip"},
		{"a key of a map the type leaves out when empty", `{"op":"remove","path":"/profile/meta/k"}`, ""},
		{"an element of a list the type leaves out when empty", `{"op":"remove","path":"/profile/tags/0"}`, ""},
		{"a key of a map the type writes when empty", `{"op":"remove","path":"/profile/labels/k"}`, ""},
		{"a member the type leaves out when empty", `{"op":"remove","path":"/profile/meta"}`, ""},
		{"a map's entry", `{"op":"remove","path":"/sites/hq"}`, ""},
	}
	for column, schema := range memberSchemas(t) {
		for _, tt := range tests {
			t.Run(tt.name+", a column "+column, func(t *testing.T) {
				body := []byte(`[` + tt.operation + `]`)
				_, refused := patch.NewParser(schema, nil).Parse(body)
				parsed, err := patch.NewParser(schema, nil, patch.WithFindings()).Parse(body)
				require.NoError(t, err)
				findings := parsed.Findings()
				if tt.member == "" {
					require.NoError(t, refused)
					assert.Empty(t, findings)
					return
				}
				require.Error(t, refused)
				require.Len(t, findings, 1)
				assert.Equal(t, tt.member, findings[0].Member)
				require.EqualError(t, refused, findings[0].Err.Error())
			})
		}
	}
}

// A number an add or a replace writes below a typed document takes the
// spelling its type writes, as a whole write of the field gives it: a
// float64's shortest text, one an exponent spells too. Below an interface
// the number is stored as sent.
func TestParse_WritesAMembersNumberAsItsTypeSpellsIt(t *testing.T) {
	tests := []struct{ name, operation, want string }{
		{"a float with trailing zeros", `{"op":"replace","path":"/profile/ratio","value":1.50}`, `1.5`},
		{"a float as an exponent", `{"op":"replace","path":"/profile/ratio","value":1e2}`, `100`},
		{"an untyped number", `{"op":"replace","path":"/profile/any","value":1.50}`, `1.50`},
	}
	for column, schema := range memberSchemas(t) {
		for _, tt := range tests {
			t.Run(tt.name+", a column "+column, func(t *testing.T) {
				parsed, err := patch.NewParser(schema, nil).Parse([]byte(`[` + tt.operation + `]`))
				require.NoError(t, err)
				assert.Equal(t, tt.want, parsedValue(t, parsed))
			})
		}
	}
}

// A value an add or a replace writes below a typed document may name a
// member in another case, and a map's key in another spelling, as a decode
// reads them: the member is written as its type writes it, as a whole write
// of the field folds them. A path names a stored member exactly, so one in
// another case is refused, under WithFindings too.
func TestParse_FoldsAMemberNamedOtherwise(t *testing.T) {
	folded := []struct{ name, operation, want string }{
		{"a struct member in another case", `{"op":"add","path":"/profile/home","value":{"City":"Oslo","zip":"0150"}}`, `{"city":"Oslo","zip":"0150"}`},
		{"a nested struct's member in another case", `{"op":"replace","path":"/profile/nested","value":{"city":"Oslo","ZIP":"0150"}}`, `{"city":"Oslo","zip":"0150"}`},
		{"an entry's member in another case", `{"op":"add","path":"/sites/hq","value":{"CITY":"Rome"}}`, `{"city":"Rome","zip":""}`},
		{"a map key in another spelling", `{"op":"replace","path":"/profile/seats","value":{"01":{"city":"Oslo"}}}`, `{"1":{"city":"Oslo","zip":""}}`},
	}
	refused := []struct{ name, operation string }{
		{"a member in another case", `{"op":"replace","path":"/profile/Name","value":"x"}`},
		{"a nested member in another case", `{"op":"replace","path":"/profile/home/City","value":"x"}`},
		{"a map key in another spelling", `{"op":"add","path":"/profile/seats/01","value":{"city":"Oslo"}}`},
	}
	for column, schema := range memberSchemas(t) {
		for _, tt := range folded {
			t.Run(tt.name+", a column "+column, func(t *testing.T) {
				parsed, err := patch.NewParser(schema, nil).Parse([]byte(`[` + tt.operation + `]`))
				require.NoError(t, err)
				assert.JSONEq(t, tt.want, parsedValue(t, parsed))
			})
		}
		for _, tt := range refused {
			t.Run(tt.name+" in a path, a column "+column, func(t *testing.T) {
				body := []byte(`[` + tt.operation + `]`)
				_, refusal := patch.NewParser(schema, nil).Parse(body)
				require.Error(t, refusal)
				assert.Contains(t, refusal.Error(), "[E2077]")
				_, err := patch.NewParser(schema, nil, patch.WithFindings()).Parse(body)
				require.EqualError(t, err, refusal.Error())
			})
		}
	}
}

// strictLabel refuses a null as it decodes, as core.Date does.
type strictLabel string

func (l *strictLabel) UnmarshalJSON(data []byte) error {
	var text *string
	err := json.Unmarshal(data, &text)
	if err != nil {
		return err
	}
	if text == nil {
		err = errors.New("a label is never null")
		return err
	}
	*l = strictLabel(*text)
	return nil
}

type labelledRow struct {
	ID  string      `json:"id"  db:"id"`
	Doc labelledDoc `json:"doc" db:"doc" quarry:"patch"`
}

type labelledDoc struct {
	Label  strictLabel            `json:"label"`
	Labels map[string]strictLabel `json:"labels"`
}

// A null for a member that holds none is no value, which the member takes
// as its zero value, whatever its type's decoder makes of a null.
func TestParse_WritesANullAsNoValue(t *testing.T) {
	schema, err := patch.GeneratePatchSchema[labelledRow](core.NewSchemaGenerator())
	require.NoError(t, err)
	ops := []patch.PatchOp{patch.PatchOpAdd, patch.PatchOpReplace, patch.PatchOpRemove}
	require.NoError(t, schema.AddPath("/doc/**", &patch.PathSchema{AllowedOps: ops, DataType: core.FieldTypeAny, SQLColumn: "doc"}))
	for _, operation := range []string{
		`{"op":"replace","path":"/doc/label","value":null}`,
		`{"op":"add","path":"/doc/labels/k","value":null}`,
	} {
		parsed, err := patch.NewParser(schema, nil).Parse([]byte(`[` + operation + `]`))
		require.NoError(t, err, operation)
		assert.Equal(t, `""`, parsedValue(t, parsed), operation)
	}
}
