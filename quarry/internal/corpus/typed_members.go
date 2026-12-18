//go:build integration

package corpus

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/quarry"
	"github.com/ashtonian/pkg/quarry/core"
	"github.com/ashtonian/pkg/quarry/patch"
)

// The cases holding a JSON Patch operation below a typed document to the
// rule a whole write follows (typed_writes.go): the value of an add or a
// replace is a whole write of the member it names, and an operation whose
// document the type writes by no value is refused.

// memberPaths makes the members of v's document patchable by JSON Patch.
func memberPaths() quarry.Option {
	option := quarry.CustomizeSchemas(func(s quarry.Schemas) error {
		ops := []patch.PatchOp{patch.PatchOpAdd, patch.PatchOpReplace, patch.PatchOpRemove}
		err := s.Patch.AddPath("/v/**", &patch.PathSchema{AllowedOps: ops, DataType: core.FieldTypeAny, SQLColumn: "v"})
		return err
	})
	return option
}

// patchRow updates row a with operations, a JSON Patch.
func (w ruleWriter[V]) patchRow(t *testing.T, operations string) error {
	parsed, err := w.r.ParsePatch([]byte(operations))
	if err != nil {
		return err
	}
	_, err = w.r.Update(t.Context(), parsed, quarry.ByID("a"), quarry.Scope{})
	return err
}

// spelled is text, a stored document, decoded with each number as the text
// that spells it: two documents are equal spelled where they hold the same
// members, in any order, and spell each number alike.
func spelled(t *testing.T, text string) any {
	t.Helper()
	decoder := json.NewDecoder(strings.NewReader(text))
	decoder.UseNumber()
	var document any
	require.NoError(t, decoder.Decode(&document))
	return document
}

// withMember is document, a JSON object, with the member at pointer, below
// objects it holds, set to value, both as JSON.
func withMember(t *testing.T, document, pointer, value string) string {
	t.Helper()
	whole, ok := spelled(t, document).(map[string]any)
	require.True(t, ok, "%s is no object", document)
	tokens, err := core.ParsePointer(pointer)
	require.NoError(t, err)
	parent := whole
	for _, token := range tokens[:len(tokens)-1] {
		parent, ok = parent[token].(map[string]any)
		require.True(t, ok, "%s holds no object at %s", document, token)
	}
	parent[tokens[len(tokens)-1]] = spelled(t, value)
	text, err := json.Marshal(whole)
	require.NoError(t, err)
	member := string(text)
	return member
}

// memberWrite is a JSON Patch below v and the document, whole, a replace
// of v stores alike.
type memberWrite struct {
	name, operations, whole string
}

// checkMemberWrites updates the seeded row a with each write's operations
// and holds what it stores of v to what a replace of v with the write's
// whole document stores: the same members, each number spelled alike, and
// the same read. The row's other members are left as they were.
func checkMemberWrites[V any](t *testing.T, b sqlBackend, table ruleTable, writes []memberWrite) {
	t.Run(table.name, func(t *testing.T) {
		r, db := ruleRows[V](t, b, table)
		w := ruleWriter[V]{b: b, db: db, r: r, table: table}
		for _, write := range writes {
			t.Run(write.name, func(t *testing.T) {
				w.reset(t, true)
				require.NoError(t, replaceRow(t, w, write.whole), "the replace")
				replaced := w.held(t)
				w.reset(t, true)
				require.NoError(t, w.patchRow(t, write.operations))
				patched := w.held(t)
				assert.Equal(t, spelled(t, replaced.text), spelled(t, patched.text), "it stores what a replace does: %s", patched.text)
				assert.Equal(t, replaced.read, patched.read)
				assert.Equal(t, ruleNote, w.note(t), "it leaves the member it does not name")
			})
		}
	})
}

// memberRefusal is a JSON Patch below v whose document v's type writes by
// no value, and the member at fault.
type memberRefusal struct {
	name, operations, member string
}

// checkMemberRefusals holds each refusal's operations, on the seeded row a,
// to E2077 at parse, which names the operation's path, and under
// WithPatchFindings to the same finding with the member at fault, and
// nothing is written.
func checkMemberRefusals[V any](t *testing.T, b sqlBackend, table ruleTable, refusals []memberRefusal) {
	t.Run(table.name, func(t *testing.T) {
		r, db := ruleRows[V](t, b, table)
		w := ruleWriter[V]{b: b, db: db, r: r, table: table}
		for _, refusal := range refusals {
			t.Run(refusal.name, func(t *testing.T) {
				w.reset(t, true)
				before := w.held(t)
				err := w.patchRow(t, refusal.operations)
				refused, ok := errors.AsType[*core.Error](err)
				require.True(t, ok, "a request's error: %v", err)
				assert.Equal(t, patch.ECodePatchValueInvalid.String(), refused.Code, refused.Message)
				parsed, err := r.ParsePatch([]byte(refusal.operations), quarry.WithPatchFindings())
				require.NoError(t, err)
				findings := parsed.Findings()
				require.Len(t, findings, 1)
				assert.Equal(t, refusal.member, findings[0].Member)
				assert.Equal(t, refused.Error(), findings[0].Err.Error())
				assert.Equal(t, before, w.held(t), "nothing is written")
			})
		}
	})
}

// typedMembersWriteTheMemberWhole holds a JSON Patch add or replace below a
// typed document to a whole write of the member it names: a part of an
// object is filled with its members' zero values and a null the member
// holds none of is its zero value, so the row stores what a replace of the
// document it leaves stores. An empty value of a member the type leaves out
// when empty, which the type writes by no value, is refused, and nothing is
// written.
func typedMembersWriteTheMemberWhole(t *testing.T, engine Engine) {
	runOn(t, engine, func(t *testing.T, b sqlBackend) {
		document := column[map[string]any]("v")
		seed := `{"name":"s","limit":5,"home":null,"office":{"city":"o","zip":"p"},"nested":{"city":"x","zip":"y"},"labels":{"a":"b"},"tags":["s"],"any":{"q":1}}`
		profiles := ruleTable{name: "tm_profile", column: document, opts: []quarry.Option{memberPaths()}, seed: seed}
		checkMemberWrites[ruleProfile](t, b, profiles, []memberWrite{
			{"an object in part", `[{"op":"add","path":"/v/home","value":{"city":"h"}}]`, withMember(t, seed, "/home", `{"city":"h","zip":""}`)},
			{"an object left out when empty, in part", `[{"op":"replace","path":"/v/office","value":{"zip":"z"}}]`, withMember(t, seed, "/office", `{"city":"","zip":"z"}`)},
			{"a nested struct in part", `[{"op":"replace","path":"/v/nested","value":{"city":"q"}}]`, withMember(t, seed, "/nested", `{"city":"q","zip":""}`)},
			{"a null for a string", `[{"op":"replace","path":"/v/name","value":null}]`, withMember(t, seed, "/name", `""`)},
			{"a null for a map's string", `[{"op":"add","path":"/v/labels/k","value":null}]`, withMember(t, seed, "/labels/k", `""`)},
			{"a null inside an object", `[{"op":"add","path":"/v/home","value":{"city":null,"zip":"z"}}]`, withMember(t, seed, "/home", `{"city":"","zip":"z"}`)},
		})
		places := `{"a":{"city":"x","zip":"y"}}`
		checkMemberWrites[map[string]ruleAddress](t, b, ruleTable{name: "tm_places", column: document, opts: []quarry.Option{memberPaths()}, seed: places}, []memberWrite{
			{"an entry in part", `[{"op":"add","path":"/v/k","value":{"city":"c"}}]`, withMember(t, places, "/k", `{"city":"c","zip":""}`)},
			{"an entry holding a null", `[{"op":"add","path":"/v/k","value":{"city":null}}]`, withMember(t, places, "/k", `{"city":"","zip":""}`)},
		})
		refused := ruleTable{name: "tm_profile_refused", column: document, opts: []quarry.Option{memberPaths()}, seed: seed}
		checkMemberRefusals[ruleProfile](t, b, refused, []memberRefusal{
			{"an empty member the type leaves out", `[{"op":"add","path":"/v/limit","value":0}]`, "/v/limit"},
			{"a null pointer the type leaves out", `[{"op":"replace","path":"/v/office","value":null}]`, "/v/office"},
		})
	})
}
