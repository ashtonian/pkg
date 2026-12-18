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

// memberPaths makes the members of v's document patchable by JSON Patch:
// add, replace and remove, and the operations more names.
func memberPaths(more ...patch.PatchOp) quarry.Option {
	option := quarry.CustomizeSchemas(func(s quarry.Schemas) error {
		ops := append([]patch.PatchOp{patch.PatchOpAdd, patch.PatchOpReplace, patch.PatchOpRemove}, more...)
		err := s.Patch.AddPath("/v/**", &patch.PathSchema{AllowedOps: ops, DataType: core.FieldTypeAny, SQLColumn: "v"})
		return err
	})
	return option
}

// patchRow updates row a with body, a JSON Patch, or a merge patch where
// it is an object.
func (w ruleWriter[V]) patchRow(t *testing.T, body string) error {
	parsed, err := w.parse(body)
	if err != nil {
		return err
	}
	_, err = w.r.Update(t.Context(), parsed, quarry.ByID("a"), quarry.Scope{})
	return err
}

// parse is body parsed as a JSON Patch, or as a merge patch where it is an
// object.
func (w ruleWriter[V]) parse(body string, opts ...quarry.PatchOption) (*patch.ParsedPatch, error) {
	parse := w.r.ParsePatch
	if strings.HasPrefix(body, "{") {
		parse = w.r.ParseMergePatch
	}
	parsed, err := parse([]byte(body), opts...)
	return parsed, err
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

// withoutMember is document, a JSON object, without its member name.
func withoutMember(t *testing.T, document, name string) string {
	t.Helper()
	whole, ok := spelled(t, document).(map[string]any)
	require.True(t, ok, "%s is no object", document)
	delete(whole, name)
	text, err := json.Marshal(whole)
	require.NoError(t, err)
	left := string(text)
	return left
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

// ruleEmptied leaves its maps and its list out when they are empty, at the
// top, within a struct and within a map's entries, beside maps it writes as
// {} when empty: one it always writes, and one it leaves out only when nil
// (omitzero), which no decoded document is.
type ruleEmptied struct {
	Name   string                      `json:"name"`
	Meta   map[string]string           `json:"meta,omitempty"`
	Tags   []string                    `json:"tags,omitempty"`
	Kept   map[string]string           `json:"kept"`
	Zeroed map[string]string           `json:"zeroed,omitzero"`
	Inner  ruleEmptiedInner            `json:"inner"`
	Sites  map[string]ruleEmptiedInner `json:"sites"`
}

// ruleEmptiedInner leaves its map out when it is empty.
type ruleEmptiedInner struct {
	Meta map[string]string `json:"meta,omitempty"`
}

// checkEmptyingWrites updates the seeded row a with each write, a JSON
// Patch or a merge patch, and holds what it stores of v to what a replace
// of v with the write's whole document stores, as checkMemberWrites does.
// The patch has no finding, and every Go applier of it leaves what the
// update stores: ApplyValidatedPatch of the seeded row and the row the
// judge is shown read as the stored row, and ComposedPatch.Apply of the
// seeded document writes its document. The update skips an unchanged row,
// so the change predicate sees the document it writes, and a merge stores
// the same in a batch.
func checkEmptyingWrites[V any](t *testing.T, b sqlBackend, table ruleTable, writes []memberWrite) {
	t.Run(table.name, func(t *testing.T) {
		r, db := ruleRows[V](t, b, table)
		w := ruleWriter[V]{b: b, db: db, r: r, table: table}
		seeded := w.decoded(t, table.seed)
		note := ruleNote
		seeded.Note = &note
		for _, write := range writes {
			t.Run(write.name, func(t *testing.T) {
				w.reset(t, true)
				require.NoError(t, replaceRow(t, w, write.whole), "the replace")
				replaced := w.held(t)
				w.reset(t, true)
				before := w.held(t)
				judged, err := w.parse(write.operations, quarry.WithPatchFindings())
				require.NoError(t, err)
				assert.Empty(t, judged.Findings())
				parsed, err := w.parse(write.operations)
				require.NoError(t, err)
				judge := &judgments[ruleRow[V]]{}
				res, err := r.Update(t.Context(), parsed, quarry.ByID("a"), quarry.Scope{}, quarry.SkipUnchanged(), quarry.Judge(judge.judge))
				require.NoError(t, err)
				patched := w.held(t)
				assert.Equal(t, spelled(t, replaced.text), spelled(t, patched.text), "it stores what a replace does: %s", patched.text)
				assert.Equal(t, replaced.read, patched.read)
				changed := !assert.ObjectsAreEqual(spelled(t, before.text), spelled(t, patched.text))
				assert.Equal(t, changed, len(res.Changed) == 1, "the change predicate compares the document it writes")

				stored, err := r.Get(t.Context(), nil, quarry.Key{"a"}, quarry.Scope{})
				require.NoError(t, err)
				applied, err := r.ApplyValidatedPatch(parsed, seeded)
				require.NoError(t, err)
				assert.Equal(t, stored.Item, applied, "ApplyValidatedPatch leaves the row the update stores")
				require.Len(t, judge.calls, 1)
				require.Len(t, judge.calls[0], 1)
				assert.Equal(t, stored.Item, judge.calls[0][0].Patched, "the judge is shown the row the update stores")
				composed, err := patch.ComposePatch(parsed)
				require.NoError(t, err)
				rowWrite, err := composed.Apply(func(string) (any, bool) { return table.seed, true })
				require.NoError(t, err)
				require.Len(t, rowWrite.Values, 1)
				text, ok := rowWrite.Values[0].(string)
				require.True(t, ok, "%T is no document text", rowWrite.Values[0])
				assert.Equal(t, spelled(t, patched.text), spelled(t, text), "ComposedPatch.Apply writes what the update stores")
				assert.Equal(t, changed, rowWrite.Changed)

				if !strings.HasPrefix(write.operations, "{") {
					return // A batch writes no member the stored row decides.
				}
				w.reset(t, true)
				_, err = r.UpdateBatch(t.Context(), []quarry.RowUpdate{{Key: quarry.Key{"a"}, Patch: parsed}}, quarry.Scope{}, quarry.SkipUnchanged())
				require.NoError(t, err)
				assert.Equal(t, spelled(t, patched.text), spelled(t, w.held(t).text), "a batch stores what the update stores")
			})
		}
	})
}

// typedMembersDropAMemberARemoveEmpties holds a remove of an entry of a
// map or a list the type leaves out when it is empty, a JSON Patch remove
// or a merge patch's null, to a document the type writes: where it leaves
// the map or the list empty, the same update drops the member, as a
// replace of the document it leaves stores it, and where an entry stays,
// or a later operation adds one, the member stays. Several removes in one
// patch, maps within a struct and within a map's entries, and a map the
// patch wrote whole before are held alike. A map the type writes as {}
// when empty, always or unless it is nil (omitzero), keeps {}. The parse
// keeps no finding of them.
func typedMembersDropAMemberARemoveEmpties(t *testing.T, engine Engine) {
	runOn(t, engine, func(t *testing.T, b sqlBackend) {
		document := column[map[string]any]("v")
		last := `{"name":"n","meta":{"a":"1"},"tags":["x"],"kept":{"k":"v"},"zeroed":{"z":"0"},"inner":{"meta":{"a":"1"}},"sites":{"hq":{"meta":{"a":"1"}}}}`
		checkEmptyingWrites[ruleEmptied](t, b, ruleTable{name: "tm_emptied_last", column: document, opts: []quarry.Option{memberPaths()}, seed: last}, []memberWrite{
			{"the last key", `[{"op":"remove","path":"/v/meta/a"}]`, withoutMember(t, last, "meta")},
			{"the last key, merged away", `{"v":{"meta":{"a":null}}}`, withoutMember(t, last, "meta")},
			{"the last key, then a key added", `[{"op":"remove","path":"/v/meta/a"},{"op":"add","path":"/v/meta/c","value":"3"}]`, withMember(t, last, "/meta", `{"c":"3"}`)},
			{"the last key, merged away beside a key added", `{"v":{"meta":{"a":null,"c":"3"}}}`, withMember(t, last, "/meta", `{"c":"3"}`)},
			{"the last key of a map within a struct", `[{"op":"remove","path":"/v/inner/meta/a"}]`, withMember(t, last, "/inner", `{}`)},
			{"the last key of a map within a struct, merged away", `{"v":{"inner":{"meta":{"a":null}}}}`, withMember(t, last, "/inner", `{}`)},
			{"the last key of a map within a map's entry", `[{"op":"remove","path":"/v/sites/hq/meta/a"}]`, withMember(t, last, "/sites/hq", `{}`)},
			{"the last key of a map within a map's entry, merged away", `{"v":{"sites":{"hq":{"meta":{"a":null}}}}}`, withMember(t, last, "/sites/hq", `{}`)},
			{"the last keys of two maps", `[{"op":"remove","path":"/v/meta/a"},{"op":"remove","path":"/v/inner/meta/a"}]`, withMember(t, withoutMember(t, last, "meta"), "/inner", `{}`)},
			{"the last key of a map the patch wrote whole", `[{"op":"replace","path":"/v","value":` + last + `},{"op":"remove","path":"/v/meta/a"}]`, withoutMember(t, last, "meta")},
			{"the last key of a map the type writes as {}", `[{"op":"remove","path":"/v/kept/k"}]`, withMember(t, last, "/kept", `{}`)},
			{"the last key of a map the type writes as {}, merged away", `{"v":{"kept":{"k":null}}}`, withMember(t, last, "/kept", `{}`)},
			{"the last key of a map the type leaves out only when nil", `[{"op":"remove","path":"/v/zeroed/z"}]`, withMember(t, last, "/zeroed", `{}`)},
			{"the last key of a map the type leaves out only when nil, merged away", `{"v":{"zeroed":{"z":null}}}`, withMember(t, last, "/zeroed", `{}`)},
		})
		more := `{"name":"n","meta":{"a":"1","b":"2"},"kept":{"k":"v"},"inner":{},"sites":{}}`
		checkEmptyingWrites[ruleEmptied](t, b, ruleTable{name: "tm_emptied_more", column: document, opts: []quarry.Option{memberPaths()}, seed: more}, []memberWrite{
			{"a key beside another", `[{"op":"remove","path":"/v/meta/a"}]`, withMember(t, more, "/meta", `{"b":"2"}`)},
			{"a key beside another, merged away", `{"v":{"meta":{"a":null}}}`, withMember(t, more, "/meta", `{"b":"2"}`)},
			{"the last two keys", `[{"op":"remove","path":"/v/meta/a"},{"op":"remove","path":"/v/meta/b"}]`, withoutMember(t, more, "meta")},
			{"the last two keys, merged away", `{"v":{"meta":{"a":null,"b":null}}}`, withoutMember(t, more, "meta")},
		})
		lacking := `{"name":"n","kept":{"k":"v"},"inner":{},"sites":{}}`
		checkEmptyingWrites[ruleEmptied](t, b, ruleTable{name: "tm_emptied_lacking", column: document, opts: []quarry.Option{memberPaths()}, seed: lacking}, []memberWrite{
			{"a key of a map the row lacks, merged away", `{"v":{"meta":{"a":null}}}`, lacking},
		})

		// SQL writes no element of a document's array (E2070), so only
		// ApplyValidatedPatch removes one; it drops the list it empties, so
		// the row it leaves reads back as it is stored.
		t.Run("the last element of a list", func(t *testing.T) {
			table := ruleTable{name: "tm_emptied_list", column: document, opts: []quarry.Option{memberPaths()}, seed: last}
			r, db := ruleRows[ruleEmptied](t, b, table)
			w := ruleWriter[ruleEmptied]{b: b, db: db, r: r, table: table}
			w.reset(t, true)
			row, err := r.Get(t.Context(), nil, quarry.Key{"a"}, quarry.Scope{})
			require.NoError(t, err)
			judged, err := w.parse(`[{"op":"remove","path":"/v/tags/0"}]`, quarry.WithPatchFindings())
			require.NoError(t, err)
			assert.Empty(t, judged.Findings())
			parsed, err := w.parse(`[{"op":"remove","path":"/v/tags/0"}]`)
			require.NoError(t, err)
			applied, err := r.ApplyValidatedPatch(parsed, row.Item)
			require.NoError(t, err)
			assert.Equal(t, w.decoded(t, withoutMember(t, last, "tags")).V, applied.V)
			replace, err := r.ServerReplace(applied)
			require.NoError(t, err)
			_, err = r.Replace(t.Context(), replace, quarry.Key{"a"}, quarry.Scope{})
			require.NoError(t, err)
			stored, err := r.Get(t.Context(), nil, quarry.Key{"a"}, quarry.Scope{})
			require.NoError(t, err)
			assert.Equal(t, stored.Item, applied, "it reads back as ApplyValidatedPatch leaves it")
		})
	})
}

// ruleMoved holds a fixed-size array beside the members ruleEmptied holds
// and one a patch requires.
type ruleMoved struct {
	ruleEmptied
	Pair [2]string `json:"pair"`
	Ref  *string   `json:"ref" required:"patch"`
}

// typedMembersMoveHoldsItsSourceAsARemove holds a JSON Patch move from a
// member of a typed document to what a remove of that member is held to,
// since the move removes it: a member the type writes again, a member a
// patch requires and a fixed-size array's element are refused, as a
// finding with the source under WithPatchFindings, and nothing is written.
// A move of the last entry of a map or a list the type leaves out when it
// is empty drops the map or the list, so the row ApplyValidatedPatch
// leaves, which alone applies a move, reads back as it is stored; one that
// leaves an entry keeps it.
func typedMembersMoveHoldsItsSourceAsARemove(t *testing.T, engine Engine) {
	runOn(t, engine, func(t *testing.T, b sqlBackend) {
		document := column[map[string]any]("v")
		seed := `{"name":"n","meta":{"a":"1"},"tags":["x"],"kept":{"k":"v"},"zeroed":{"z":"0"},"inner":{"meta":{"a":"1"}},"sites":{"hq":{"meta":{"a":"1"}}},"pair":["p","q"],"ref":"r"}`
		moves := []patch.PatchOp{patch.PatchOpMove}
		refused := ruleTable{name: "tm_moved_refused", column: document, opts: []quarry.Option{memberPaths(moves...)}, seed: seed}
		checkMemberRefusals[ruleMoved](t, b, refused, []memberRefusal{
			{"a member the type writes again", `[{"op":"move","from":"/v/name","path":"/v/kept/n"}]`, "/v/name"},
			{"a member a patch requires", `[{"op":"move","from":"/v/ref","path":"/v/kept/r"}]`, "/v/ref"},
			{"a fixed-size array's element", `[{"op":"move","from":"/v/pair/0","path":"/v/kept/p"}]`, "/v/pair"},
		})

		table := ruleTable{name: "tm_moved", column: document, opts: []quarry.Option{memberPaths(moves...)}, seed: seed}
		r, db := ruleRows[ruleMoved](t, b, table)
		w := ruleWriter[ruleMoved]{b: b, db: db, r: r, table: table}
		for _, tt := range []struct{ name, operations, whole string }{
			{"the last key", `[{"op":"move","from":"/v/meta/a","path":"/v/kept/a"}]`,
				withMember(t, withoutMember(t, seed, "meta"), "/kept", `{"k":"v","a":"1"}`)},
			{"the last element of a list", `[{"op":"move","from":"/v/tags/0","path":"/v/kept/t"}]`,
				withMember(t, withoutMember(t, seed, "tags"), "/kept", `{"k":"v","t":"x"}`)},
			{"the last key of a map within a map's entry", `[{"op":"move","from":"/v/sites/hq/meta/a","path":"/v/kept/a"}]`,
				withMember(t, withMember(t, seed, "/sites/hq", `{}`), "/kept", `{"k":"v","a":"1"}`)},
			{"the last key into its own map", `[{"op":"move","from":"/v/meta/a","path":"/v/meta/b"}]`,
				withMember(t, seed, "/meta", `{"b":"1"}`)},
			{"the last key of a map the type writes as {}", `[{"op":"move","from":"/v/kept/k","path":"/v/meta/k"}]`,
				withMember(t, withMember(t, seed, "/kept", `{}`), "/meta", `{"a":"1","k":"v"}`)},
		} {
			t.Run(tt.name, func(t *testing.T) {
				w.reset(t, true)
				row, err := r.Get(t.Context(), nil, quarry.Key{"a"}, quarry.Scope{})
				require.NoError(t, err)
				judged, err := w.parse(tt.operations, quarry.WithPatchFindings())
				require.NoError(t, err)
				assert.Empty(t, judged.Findings())
				parsed, err := w.parse(tt.operations)
				require.NoError(t, err)
				applied, err := r.ApplyValidatedPatch(parsed, row.Item)
				require.NoError(t, err)
				assert.Equal(t, w.decoded(t, tt.whole).V, applied.V)
				replace, err := r.ServerReplace(applied)
				require.NoError(t, err)
				_, err = r.Replace(t.Context(), replace, quarry.Key{"a"}, quarry.Scope{})
				require.NoError(t, err)
				stored, err := r.Get(t.Context(), nil, quarry.Key{"a"}, quarry.Scope{})
				require.NoError(t, err)
				assert.Equal(t, stored.Item, applied, "it reads back as ApplyValidatedPatch leaves it")
			})
		}
	})
}

// typedMembersSpellNumbersAsTheTypeDoes holds a number a JSON Patch writes
// below a typed document to the spelling a replace of the document stores:
// a float64's own text where PostgreSQL's jsonb kept 1.50 and CockroachDB's
// 1E+2. A number below an interface keeps its spelling, as a replace keeps
// it.
func typedMembersSpellNumbersAsTheTypeDoes(t *testing.T, engine Engine) {
	runOn(t, engine, func(t *testing.T, b sqlBackend) {
		seed := `{"name":"a","meta":{"a":"b"},"f":1,"i":1,"u":1}`
		numbers := ruleTable{name: "tm_numbers", column: column[map[string]any]("v"), opts: []quarry.Option{memberPaths()}, seed: seed}
		checkMemberWrites[ruleOmit](t, b, numbers, []memberWrite{
			{"a float with trailing zeros", `[{"op":"replace","path":"/v/f","value":1.50}]`, withMember(t, seed, "/f", `1.5`)},
			{"a float as an exponent", `[{"op":"replace","path":"/v/f","value":1e2}]`, withMember(t, seed, "/f", `100`)},
			{"an untyped number", `[{"op":"replace","path":"/v/u","value":1.50}]`, withMember(t, seed, "/u", `1.50`)},
		})
	})
}

// typedMembersFoldNamesInAValue writes a JSON Patch value below a typed
// document that names a member in another case as a whole write of the
// field folds it: the row stores what a replace of the document it leaves
// stores, where the update stored the name as sent and every read of the
// row then failed. A path names a stored member exactly, so one in another
// case is refused at parse (E2077), under WithPatchFindings too, and nothing
// is written.
func typedMembersFoldNamesInAValue(t *testing.T, engine Engine) {
	runOn(t, engine, func(t *testing.T, b sqlBackend) {
		document := column[map[string]any]("v")
		seed := `{"name":"s","home":null,"nested":{"city":"x","zip":"y"},"labels":null,"tags":null,"any":null}`
		names := ruleTable{name: "tm_names", column: document, opts: []quarry.Option{memberPaths()}, seed: seed}
		checkMemberWrites[ruleProfile](t, b, names, []memberWrite{
			{"an object's member in another case", `[{"op":"add","path":"/v/home","value":{"City":"h","zip":"z"}}]`, withMember(t, seed, "/home", `{"city":"h","zip":"z"}`)},
			{"a nested struct's member in another case", `[{"op":"replace","path":"/v/nested","value":{"city":"c","ZIP":"z"}}]`, withMember(t, seed, "/nested", `{"city":"c","zip":"z"}`)},
		})
		paths := ruleTable{name: "tm_names_path", column: document, opts: []quarry.Option{memberPaths()}, seed: seed}
		t.Run(paths.name, func(t *testing.T) {
			r, db := ruleRows[ruleProfile](t, b, paths)
			w := ruleWriter[ruleProfile]{b: b, db: db, r: r, table: paths}
			w.reset(t, true)
			before := w.held(t)
			const operations = `[{"op":"replace","path":"/v/nested/City","value":"c"}]`
			err := w.patchRow(t, operations)
			refused, ok := errors.AsType[*core.Error](err)
			require.True(t, ok, "a request's error: %v", err)
			assert.Equal(t, patch.ECodePatchValueInvalid.String(), refused.Code)
			_, err = r.ParsePatch([]byte(operations), quarry.WithPatchFindings())
			require.EqualError(t, err, refused.Error(), "no judge can take it")
			assert.Equal(t, before, w.held(t), "nothing is written")
		})
	})
}

// remedied is a patch of row a's v that a document's type refuses, what
// its refusal tells the client to do, and the patches that do it, each with
// the document a replace of v stores alike.
type remedied struct {
	name, refused, says string
	remedies            []memberWrite
}

// checkRemedies holds each refusal's message to the remedy it names, and
// each remedy to what it does: the row stores what a replace of the
// document it leaves stores.
func checkRemedies[V any](t *testing.T, b sqlBackend, table ruleTable, cases []remedied) {
	t.Run(table.name, func(t *testing.T) {
		r, db := ruleRows[V](t, b, table)
		w := ruleWriter[V]{b: b, db: db, r: r, table: table}
		for _, tt := range cases {
			t.Run(tt.name, func(t *testing.T) {
				w.reset(t, true)
				err := w.patchRow(t, tt.refused)
				refused, ok := errors.AsType[*core.Error](err)
				require.True(t, ok, "a request's error: %v", err)
				assert.Equal(t, patch.ECodePatchValueInvalid.String(), refused.Code)
				assert.Contains(t, refused.Message, tt.says)
			})
		}
	})
	writes := []memberWrite{}
	for _, tt := range cases {
		for _, remedy := range tt.remedies {
			writes = append(writes, memberWrite{name: tt.name + ", remedied by " + remedy.name, operations: remedy.operations, whole: remedy.whole})
		}
	}
	remedies := table
	remedies.name += "_remedied"
	checkMemberWrites[V](t, b, remedies, writes)
}

// typedMembersNameARemedyThatWorks holds the refusal of each patch a
// typed document's type refuses, a merge patch's and a JSON Patch's, to a
// remedy the client can follow on its own path: what it names to do is
// accepted, and stores the document a replace of it stores. A merge is
// told what to merge, or the JSON Patch that does what no merge can; none
// is told to send a JSON Patch replace that stores what the type never
// writes.
func typedMembersNameARemedyThatWorks(t *testing.T, engine Engine) {
	runOn(t, engine, func(t *testing.T, b sqlBackend) {
		document := column[map[string]any]("v")
		seed := `{"name":"s","limit":5,"home":{"city":"h","zip":"1"},"office":{"city":"o","zip":"p"},"nested":{"city":"x","zip":"y"},"labels":{"a":"b"},"tags":["s"],"any":{"q":1},"custom":{"custom":"c"}}`
		profiles := ruleTable{name: "tm_remedies", column: document, opts: []quarry.Option{memberPaths()}, seed: seed}
		checkRemedies[ruleProfile](t, b, profiles, []remedied{
			{"a merge deleting a string", `{"v":{"name":null}}`, `writes it again as its zero value; send "" instead`, []memberWrite{
				{"its zero value", `{"v":{"name":""}}`, withMember(t, seed, "/name", `""`)},
			}},
			{"a merge deleting a pointer", `{"v":{"home":null}}`, "writes it again as its zero value; set it to null with JSON Patch replace", []memberWrite{
				{"a JSON Patch replace of null", `[{"op":"replace","path":"/v/home","value":null}]`, withMember(t, seed, "/home", `null`)},
			}},
			{"a merge of an empty member the type leaves out", `{"v":{"limit":0}}`, `is omitted by corpus.ruleProfile when it is empty; use null to delete it`, []memberWrite{
				{"a null", `{"v":{"limit":null}}`, withoutMember(t, seed, "limit")},
			}},
			{"a merge of part of an object that may be absent", `{"v":{"office":{"city":"c"}}}`, `which may be absent, must supply member "zip"`, []memberWrite{
				{"the member", `{"v":{"office":{"city":"c","zip":""}}}`, withMember(t, seed, "/office", `{"city":"c","zip":""}`)},
			}},
			{"a merge into a type that codes itself", `{"v":{"custom":{"custom":"z"}}}`, "set it whole with JSON Patch add", []memberWrite{
				{"a JSON Patch add", `[{"op":"add","path":"/v/custom","value":{"custom":"z"}}]`, withMember(t, seed, "/custom", `{"custom":"z"}`)},
			}},
			{"a JSON Patch removing a member the type writes again", `[{"op":"remove","path":"/v/name"}]`, "writes it again as its zero value; replace it instead", []memberWrite{
				{"a replace", `[{"op":"replace","path":"/v/name","value":""}]`, withMember(t, seed, "/name", `""`)},
			}},
			{"a JSON Patch of an empty member the type leaves out", `[{"op":"add","path":"/v/limit","value":0}]`, `leaves out member "limit" when it is empty; remove it instead`, []memberWrite{
				{"a remove", `[{"op":"remove","path":"/v/limit"}]`, withoutMember(t, seed, "limit")},
			}},
		})
	})
}
