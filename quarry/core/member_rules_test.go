//go:build unit

package core_test

import (
	"reflect"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/quarry/core"
)

func TestParseWriteOperations(t *testing.T) {
	tests := []struct {
		name, text string
		want       core.WriteOperations
		err        string
	}{
		{name: "one", text: "create", want: core.WriteCreate},
		{name: "every one, spaced", text: "patch, create ,replace", want: core.AllWriteOperations},
		{name: "empty", text: "", err: "an operation is empty"},
		{name: "an empty entry", text: "create,", err: "an operation is empty"},
		{name: "unknown", text: "delete", err: `unknown operation "delete"`},
		{name: "twice", text: "create,create", err: `operation "create" is listed twice`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := core.ParseWriteOperations(tt.text)
			if tt.err != "" {
				assert.ErrorContains(t, err, tt.err)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tt.want, got)
		})
	}
}

func TestWriteOperations_Names(t *testing.T) {
	assert.Equal(t, []string{"create", "replace", "patch"}, core.AllWriteOperations.Names())
	assert.Equal(t, "replace,patch", (core.WritePatch | core.WriteReplace).String())
	assert.True(t, core.AllWriteOperations.Has(core.WriteCreate|core.WritePatch))
	assert.False(t, core.WriteCreate.Has(core.WriteCreate|core.WritePatch))
	assert.False(t, core.AllWriteOperations.Has(0), "the empty set is no operation")
}

// ruledMembers declares each rule tag a document member takes, and tags
// JSONFieldsOf keeps as an error without refusing the walk.
type ruledMembers struct {
	Status  string            `json:"status" default:"draft" default_on:"create"`
	Pointer *string           `json:"pointer" default:"a \"b\""`
	Limit   int               `json:"limit" default:"10" default_on:"create,replace" required:"patch" min:"1"`
	Labels  map[string]string `json:"labels" default:"{\"k\":\"v\"}"`
	Mode    string            `json:"mode" enum:"a,b" required:"create,replace"`
	Unread  int               `json:"unread" min:"abc"`
	Both    string            `json:"both" default:"x" required:"create"`
	Alone   string            `json:"alone" default_on:"create"`
	NotJSON int               `json:"not_json" default:"ten"`
	Unknown string            `json:"unknown" required:"delete"`
}

func TestJSONFieldsOf_ReadsMemberRules(t *testing.T) {
	fields, err := core.JSONFieldsOf(reflect.TypeFor[ruledMembers]())
	require.NoError(t, err, "a rule tag it cannot read refuses no walk")
	tests := []struct {
		member string
		rules  core.MemberRules
		err    string
	}{
		{member: "status", rules: core.MemberRules{Default: `"draft"`, DefaultOn: core.WriteCreate}},
		{member: "pointer", rules: core.MemberRules{Default: `"a \"b\""`, DefaultOn: core.AllWriteOperations}},
		{member: "limit", rules: core.MemberRules{Default: `10`, DefaultOn: core.WriteCreate | core.WriteReplace, Required: core.WritePatch}},
		{member: "labels", rules: core.MemberRules{Default: `{"k":"v"}`, DefaultOn: core.AllWriteOperations}},
		{member: "mode", rules: core.MemberRules{Required: core.WriteCreate | core.WriteReplace}},
		{member: "unread", err: `min: "abc" is not a decimal number`},
		{member: "both", err: "both required and defaulted on create"},
		{member: "alone", err: `default_on:"create" lists the operations of a default, but there is no default tag`},
		{member: "not_json", err: `default:"ten": a int member's default is JSON`},
		{member: "unknown", err: `required:"delete": unknown operation "delete"`},
	}
	for _, tt := range tests {
		t.Run(tt.member, func(t *testing.T) {
			field, ok := fields.External(tt.member)
			require.True(t, ok)
			if tt.err != "" {
				assert.ErrorContains(t, field.CheckMemberRules(), tt.err)
				return
			}
			require.NoError(t, field.CheckMemberRules())
			assert.Equal(t, tt.rules, field.MemberRules())
		})
	}
	limit, _ := fields.External("limit")
	assert.Equal(t, "1", limit.Bounds().Min, "the constraint tags are read too")
	mode, _ := fields.External("mode")
	assert.Equal(t, []string{"a", "b"}, mode.Enum())
}
