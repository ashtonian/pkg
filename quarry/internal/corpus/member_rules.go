//go:build integration

package corpus

import (
	"encoding/json"
	"errors"
	"maps"
	"slices"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/quarry"
	"github.com/ashtonian/pkg/quarry/core"
	"github.com/ashtonian/pkg/quarry/patch"
)

// The cases holding the members of a typed document to the rules their
// tags declare: a default and the operations it applies on (default,
// default_on), the operations a member is required on (required), and the
// constraint tags a column takes, which hold a member on every write that
// sets it.

// mrProfile's members are defaulted and required per operation: Owner is
// required on a create and defaulted on the others.
type mrProfile struct {
	Name   string `json:"name" required:"create,replace"`
	Status string `json:"status" default:"draft" default_on:"create"`
	Limit  int    `json:"limit,omitempty" default:"10"`
	Mode   string `json:"mode" default:"auto" default_on:"replace,patch"`
	Owner  string `json:"owner" required:"create" default:"system" default_on:"replace,patch"`
	Note   string `json:"note"`
}

// mrLine is required and defaulted on every operation, as a list's
// element, a map's value and a pointer's target.
type mrLine struct {
	SKU string `json:"sku" required:"create,replace,patch"`
	Qty int    `json:"qty" default:"1"`
}

// mrSettings is held by value; its member's default fills it where a
// write leaves it out.
type mrSettings struct {
	Theme string `json:"theme" default:"light"`
}

// mrOrder holds mrLine and mrSettings at each depth a document holds a
// struct.
type mrOrder struct {
	Lines    []mrLine          `json:"lines"`
	ByKey    map[string]mrLine `json:"by_key"`
	Settings mrSettings        `json:"settings"`
	Ship     *mrLine           `json:"ship"`
}

// mrTitled's members are required on patch: a patch can neither remove
// them nor set them to null.
type mrTitled struct {
	Title string  `json:"title,omitempty" required:"patch"`
	Ref   *string `json:"ref" required:"patch"`
	Note  string  `json:"note"`
}

// mrSigned is required and defaulted on patch, which a merge into a NULL
// document follows.
type mrSigned struct {
	Title string `json:"title" required:"patch"`
	Mode  string `json:"mode" default:"auto"`
	Note  string `json:"note"`
}

// mrBounded's members take each constraint tag a column takes, the element
// counts on a list of structs too.
type mrBounded struct {
	Mode  string           `json:"mode,omitempty" enum:"auto,manual"`
	Code  string           `json:"code,omitempty" minlen:"2" maxlen:"4"`
	Count int              `json:"count,omitempty" min:"1" max:"9"`
	Tags  []string         `json:"tags" minitems:"1" maxitems:"2" enum:"a,b,c"`
	Inner *mrBoundedInner  `json:"inner,omitempty"`
	Lines []mrBoundedInner `json:"lines,omitempty" minitems:"2" maxitems:"3"`
}

// mrBoundedInner bounds a member nested below mrBounded.
type mrBoundedInner struct {
	Level int `json:"level" max:"3"`
}

// mrDated holds dates, whose zero value a document holds by no value.
type mrDated struct {
	Name string    `json:"name"`
	When core.Date `json:"when"`
	Due  core.Date `json:"due" default:"2027-01-01"`
}

// mrPath is a write that sets v whole and the operation whose member rules
// it follows: create, replace or patch, an upsert's update, whose body is a
// create's too, or none for a Go value, which carries every member.
type mrPath[V any] struct {
	rulePath[V]
	operation string
}

// mrPaths are the writes that set v whole from a document, each with its
// operation, and the Go values: everyPath, but for the Go client's create,
// whose body names every member a Go value writes, with a JSON Patch add of
// the column and a merge into a NULL column, both patches. Each write of a
// seeded row writes over a stored document, but for the merge, which
// writes into NULL.
func mrPaths[V any]() []mrPath[V] {
	operations := map[string]string{
		"create": "create", "batch create": "create", "ServerCreateMap": "create", "upsert insert": "create",
		"replace": "replace", "body upsert": "upsert",
		"JSON Patch replace": "patch",
		"ServerCreate":       "", "ServerReplace": "", "ServerCreate upsert": "",
	}
	var paths []mrPath[V]
	for _, path := range everyPath[V]() {
		operation, listed := operations[path.name]
		if !listed {
			continue
		}
		paths = append(paths, mrPath[V]{rulePath: path, operation: operation})
	}
	update := func(t *testing.T, w ruleWriter[V], body string) error {
		parsed, err := w.parse(body)
		if err != nil {
			return err
		}
		_, err = w.r.Update(t.Context(), parsed, quarry.ByID("a"), quarry.Scope{})
		return err
	}
	add := rulePath[V]{name: "JSON Patch add", seeded: true, keeps: true, write: func(t *testing.T, w ruleWriter[V], v string) error {
		err := update(t, w, `[{"op":"add","path":"/v","value":`+v+`}]`)
		return err
	}}
	merge := rulePath[V]{name: "merge into NULL", seeded: true, keeps: true, write: func(t *testing.T, w ruleWriter[V], v string) error {
		w.hold(t, ruleStored{id: "a"})
		err := update(t, w, `{"v":`+v+`}`)
		return err
	}}
	paths = append(paths, mrPath[V]{rulePath: add, operation: "patch"}, mrPath[V]{rulePath: merge, operation: "patch"})
	return paths
}

// mrStored is what a write of body stores of v by its operation: the
// document a read answers, by operation, "" for a Go value; or, where
// refused names the operation, the E2077 message the write is refused with.
// A path named in paths stores, or is refused, as it says instead, and
// the paths of an operation skip lists are not written.
type mrStored struct {
	body    string
	stored  map[string]string
	refused map[string]string
	paths   map[string]mrStored
	skip    []string
}

// outcome is what body stores through the path name of operation, or the
// message it is refused with, and whether it is refused. An upsert's body
// is refused as a create's, and its update stores what a replace does.
func (body mrStored) outcome(name, operation string) (string, bool) {
	own, named := body.paths[name]
	if named {
		body = own
	}
	operations := []string{operation}
	if operation == "upsert" {
		operations = []string{"create", "replace"}
	}
	for _, op := range operations {
		reason, refused := body.refused[op]
		if refused {
			return reason, true
		}
	}
	stored := body.stored[operations[len(operations)-1]]
	return stored, false
}

// checkMemberRules writes each body through each path and holds what it
// stores, or its refusal, to the body's for the path's operation. A refused
// write writes nothing.
func checkMemberRules[V any](t *testing.T, b sqlBackend, table ruleTable, bodies []mrStored) {
	t.Run(table.name, func(t *testing.T) {
		r, db := ruleRows[V](t, b, table)
		w := ruleWriter[V]{b: b, db: db, r: r, table: table}
		for _, body := range bodies {
			t.Run(body.body, func(t *testing.T) {
				for _, path := range mrPaths[V]() {
					if slices.Contains(body.skip, path.operation) {
						continue
					}
					t.Run(path.name, func(t *testing.T) {
						w.reset(t, path.seeded)
						before := w.count(t)
						err := path.write(t, w, body.body)
						want, refused := body.outcome(path.name, path.operation)
						if refused {
							assertRefused(t, err, want)
							assert.Equal(t, before, w.count(t), "nothing is written")
							return
						}
						require.NoError(t, err)
						assert.JSONEq(t, want, w.held(t).read)
						if path.keeps {
							assert.Equal(t, ruleNote, w.note(t), "it leaves the member it does not name")
						}
					})
				}
			})
		}
	})
}

// assertRefused holds err to E2077 whose message holds reason.
func assertRefused(t *testing.T, err error, reason string) {
	t.Helper()
	refusal, ok := errors.AsType[*core.Error](err)
	require.True(t, ok, "a request's error: %v", err)
	assert.Equal(t, patch.ECodePatchValueInvalid.String(), refusal.Code, refusal.Message)
	assert.Contains(t, refusal.Message, reason)
}

// memberRulesDefaultAndRequirePerOperation holds a document's members to
// their default, default_on and required tags on every write that sets the
// document whole from a body: a member left out takes its default where
// the write's operation is listed, is refused where the operation requires
// it, and takes its zero value otherwise. A member can be required on one
// operation and defaulted on another. A Go value carries every member, so
// no default applies to it, and a required member's zero value is stored.
func memberRulesDefaultAndRequirePerOperation(t *testing.T, engine Engine) {
	runOn(t, engine, func(t *testing.T, b sqlBackend) {
		table := ruleTable{name: "mr_profile", column: column[map[string]any]("v"),
			seed: `{"name":"s","status":"s","limit":5,"mode":"s","owner":"s","note":"s"}`}
		checkMemberRules[mrProfile](t, b, table, []mrStored{
			{body: `{"name":"n","owner":"o"}`, stored: map[string]string{
				"create":  `{"name":"n","status":"draft","limit":10,"mode":"","owner":"o","note":""}`,
				"replace": `{"name":"n","status":"","limit":10,"mode":"auto","owner":"o","note":""}`,
				"patch":   `{"name":"n","status":"","limit":10,"mode":"auto","owner":"o","note":""}`,
				"":        `{"name":"n","status":"","mode":"","owner":"o","note":""}`,
			}},
			{body: `{"name":"n","status":"set","limit":2,"mode":"manual","owner":"o","note":"x"}`, stored: map[string]string{
				"create":  `{"name":"n","status":"set","limit":2,"mode":"manual","owner":"o","note":"x"}`,
				"replace": `{"name":"n","status":"set","limit":2,"mode":"manual","owner":"o","note":"x"}`,
				"patch":   `{"name":"n","status":"set","limit":2,"mode":"manual","owner":"o","note":"x"}`,
				"":        `{"name":"n","status":"set","limit":2,"mode":"manual","owner":"o","note":"x"}`,
			}},
			{body: `{"name":"n"}`, refused: map[string]string{
				"create": `member "owner" is required on create`,
			}, stored: map[string]string{
				"replace": `{"name":"n","status":"","limit":10,"mode":"auto","owner":"system","note":""}`,
				"patch":   `{"name":"n","status":"","limit":10,"mode":"auto","owner":"system","note":""}`,
				"":        `{"name":"n","status":"","mode":"","owner":"","note":""}`,
			}},
			// A null a member holds none of is no value; a merge's deletes
			// the member, which its type writes again.
			{body: `{"name":"n","status":null,"owner":null}`, refused: map[string]string{
				"create": `member "owner" is required on create`,
			}, stored: map[string]string{
				"replace": `{"name":"n","status":"","limit":10,"mode":"auto","owner":"system","note":""}`,
				"patch":   `{"name":"n","status":"","limit":10,"mode":"auto","owner":"system","note":""}`,
				"":        `{"name":"n","status":"","mode":"","owner":"","note":""}`,
			}, paths: map[string]mrStored{
				"merge into NULL": {refused: map[string]string{"patch": `deleting JSON member "owner"`}},
			}},
			{body: `{"owner":"o"}`, refused: map[string]string{
				"create":  `member "name" is required on create`,
				"replace": `member "name" is required on replace`,
			}, stored: map[string]string{
				"patch": `{"name":"","status":"","limit":10,"mode":"auto","owner":"o","note":""}`,
				"":      `{"name":"","status":"","mode":"","owner":"o","note":""}`,
			}},
		})
	})
}

// memberRulesHoldNestedListsAndMaps holds the members of a struct a
// document holds to their rules wherever it sits: a member held by value,
// which a write that leaves it out fills, a pointer's target, a list's
// element and a map's value, the last two sent as null too, which stands
// for an object that names no member. A JSON Patch add or replace of such
// a struct below the document follows the patch's rules, and a part of it
// sent is filled; one that leaves a required member out is refused, as a
// finding with its member under WithPatchFindings.
func memberRulesHoldNestedListsAndMaps(t *testing.T, engine Engine) {
	runOn(t, engine, func(t *testing.T, b sqlBackend) {
		document := column[map[string]any]("v")
		seed := `{"lines":[{"sku":"s","qty":5}],"by_key":{"a":{"sku":"s","qty":5}},"settings":{"theme":"s"},"ship":null}`
		filled := `{"lines":[{"sku":"a","qty":1}],"by_key":{"k":{"sku":"b","qty":1}},"settings":{"theme":"light"},"ship":{"sku":"c","qty":3}}`
		every := map[string]string{"create": filled, "replace": filled, "patch": filled, "": filled}
		goValues := `{"lines":[{"sku":"a","qty":0}],"by_key":{"k":{"sku":"b","qty":0}},"settings":{"theme":""},"ship":{"sku":"c","qty":3}}`
		refusedEverywhere := func(reason string) map[string]string {
			refused := map[string]string{"create": reason, "replace": reason, "patch": reason}
			return refused
		}
		table := ruleTable{name: "mr_order", column: document, seed: seed}
		// A merge into a map's entry or a pointer's target, which may be
		// absent, names each of its members: one with a default too, which
		// would overwrite a stored one.
		entryMerge := map[string]mrStored{"merge into NULL": {refused: map[string]string{"patch": `must supply member "qty"`}}}
		checkMemberRules[mrOrder](t, b, table, []mrStored{
			{body: `{"lines":[{"sku":"a"}],"by_key":{"k":{"sku":"b"}},"ship":{"sku":"c","qty":3}}`, stored: map[string]string{
				"create": filled, "replace": filled, "patch": filled, "": goValues,
			}, paths: entryMerge},
			{body: filled, stored: every},
			{body: `{"lines":[{"qty":2}]}`, refused: refusedEverywhere(`member "sku" at /lines/0/sku is required on`),
				stored: map[string]string{"": `{"lines":[{"sku":"","qty":2}],"by_key":null,"settings":{"theme":""},"ship":null}`}},
			// A merge's null deletes the entry.
			{body: `{"by_key":{"k":null}}`, refused: refusedEverywhere(`member "sku" at /by_key/k/sku is required on`),
				stored: map[string]string{"": `{"lines":null,"by_key":{"k":{"sku":"","qty":0}},"settings":{"theme":""},"ship":null}`},
				paths: map[string]mrStored{
					"merge into NULL": {stored: map[string]string{"patch": `{"lines":null,"by_key":{},"settings":{"theme":"light"},"ship":null}`}},
				}},
			{body: `{"ship":{}}`, refused: refusedEverywhere(`member "sku" at /ship/sku is required on`),
				stored: map[string]string{"": `{"lines":null,"by_key":null,"settings":{"theme":""},"ship":{"sku":"","qty":0}}`}, paths: entryMerge},
		})

		members := ruleTable{name: "mr_order_members", column: document, opts: []quarry.Option{memberPaths()}, seed: seed}
		checkMemberWrites[mrOrder](t, b, members, []memberWrite{
			{"a map's value in part", `[{"op":"add","path":"/v/by_key/k","value":{"sku":"x"}}]`,
				withMember(t, seed, "/by_key", `{"a":{"sku":"s","qty":5},"k":{"sku":"x","qty":1}}`)},
			{"a struct held by value, empty", `[{"op":"replace","path":"/v/settings","value":{}}]`,
				withMember(t, seed, "/settings", `{"theme":"light"}`)},
			{"a pointer's target in part", `[{"op":"add","path":"/v/ship","value":{"sku":"x"}}]`,
				withMember(t, seed, "/ship", `{"sku":"x","qty":1}`)},
			{"a member's null", `[{"op":"replace","path":"/v/by_key/a/qty","value":null}]`,
				withMember(t, seed, "/by_key", `{"a":{"sku":"s","qty":1}}`)},
		})
		// SQL writes no element of a list below a document; the Go applier
		// does.
		t.Run("a list's element in part", func(t *testing.T) {
			r, db := ruleRows[mrOrder](t, b, members)
			w := ruleWriter[mrOrder]{b: b, db: db, r: r, table: members}
			parsed, err := r.ParsePatch([]byte(`[{"op":"add","path":"/v/lines/0","value":{"sku":"x"}}]`))
			require.NoError(t, err)
			applied, err := r.ApplyValidatedPatch(parsed, w.decoded(t, seed))
			require.NoError(t, err)
			assert.Equal(t, []mrLine{{SKU: "x", Qty: 1}, {SKU: "s", Qty: 5}}, applied.V.Lines)
		})
		refused := ruleTable{name: "mr_order_refused", column: document, opts: []quarry.Option{memberPaths()}, seed: seed}
		checkMemberRefusals[mrOrder](t, b, refused, []memberRefusal{
			{"a list's element without its required member", `[{"op":"add","path":"/v/lines/0","value":{"qty":2}}]`, "/v/lines/0/sku"},
			{"a map's value without its required member", `[{"op":"add","path":"/v/by_key/k","value":{}}]`, "/v/by_key/k/sku"},
			{"a map's value sent as null", `[{"op":"add","path":"/v/by_key/k","value":null}]`, "/v/by_key/k/sku"},
			{"a required member's null", `[{"op":"replace","path":"/v/lines/0/sku","value":null}]`, "/v/lines/0/sku"},
		})
	})
}

// memberRulesKeepPatchRequiredMembers refuses a patch that removes a member
// required on patch or sets it to null, by a JSON Patch remove, a replace
// or an add of null, or a merge's null, whether the member holds null or
// not, as a finding with its member under WithPatchFindings. A patch that
// names other members leaves them as they are.
func memberRulesKeepPatchRequiredMembers(t *testing.T, engine Engine) {
	runOn(t, engine, func(t *testing.T, b sqlBackend) {
		document := column[map[string]any]("v")
		seed := `{"title":"t","ref":"r","note":"n"}`
		table := ruleTable{name: "mr_titled", column: document, opts: []quarry.Option{memberPaths()}, seed: seed}
		checkPatchRefusals[mrTitled](t, b, table, []memberRefusal{
			{"a remove of a member that holds null", `[{"op":"remove","path":"/v/ref"}]`, "/v/ref"},
			{"a null for a member that holds it", `[{"op":"replace","path":"/v/ref","value":null}]`, "/v/ref"},
			{"an add of null", `[{"op":"add","path":"/v/ref","value":null}]`, "/v/ref"},
			{"a merge's null for a member that holds it", `{"v":{"ref":null}}`, "/v/ref"},
			{"a remove of a member left out when empty", `[{"op":"remove","path":"/v/title"}]`, "/v/title"},
			{"a null for a member that holds none", `[{"op":"replace","path":"/v/title","value":null}]`, "/v/title"},
			{"a merge's null for a member left out when empty", `{"v":{"title":null}}`, "/v/title"},
		})
		checkMemberWrites[mrTitled](t, b, ruleTable{name: "mr_titled_kept", column: document, opts: []quarry.Option{memberPaths()}, seed: seed}, []memberWrite{
			{"another member's replace", `[{"op":"replace","path":"/v/note","value":"x"}]`, withMember(t, seed, "/note", `"x"`)},
			{"a merge of another member", `{"v":{"note":"x"}}`, withMember(t, seed, "/note", `"x"`)},
			{"a required member's value", `[{"op":"replace","path":"/v/ref","value":"q"}]`, withMember(t, seed, "/ref", `"q"`)},
		})
	})
}

// checkPatchRefusals holds each refusal's patch, a JSON Patch or a merge
// patch, on the seeded row a, to E2077 at parse, and under
// WithPatchFindings to the same finding with the member at fault, and
// nothing is written.
func checkPatchRefusals[V any](t *testing.T, b sqlBackend, table ruleTable, refusals []memberRefusal) {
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
				assert.Contains(t, refused.Message, "required on patch")
				parsed, err := w.parse(refusal.operations, quarry.WithPatchFindings())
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

// memberRulesMergeIntoNullFollowsPatch holds a merge patch into a typed
// document column to the patch's rules where it writes its object whole,
// into a NULL column: its defaults fill the members it leaves out, and a
// member it requires and the merge leaves out refuses the update with
// E2077, writing nothing, judged or not; the Go applier does the same.
// Into a stored document the same merge merges, filling and requiring
// nothing. An update batch, which decides no row's document, takes the
// merge that refuses nowhere and refuses the other (E2070).
func memberRulesMergeIntoNullFollowsPatch(t *testing.T, engine Engine) {
	runOn(t, engine, func(t *testing.T, b sqlBackend) {
		seed := `{"title":"t","mode":"m","note":"n"}`
		table := ruleTable{name: "mr_signed", column: column[map[string]any]("v"), seed: seed}
		r, db := ruleRows[*mrSigned](t, b, table)
		w := ruleWriter[*mrSigned]{b: b, db: db, r: r, table: table}
		judge := &judgments[ruleRow[*mrSigned]]{}
		updates := []struct {
			name string
			opts []quarry.UpdateOption
		}{
			{"an update", nil},
			{"an update skipping unchanged rows", []quarry.UpdateOption{quarry.SkipUnchanged()}},
			{"a judged update", []quarry.UpdateOption{quarry.Judge(judge.judge)}},
		}

		filled, err := r.ParseMergePatch([]byte(`{"v":{"title":"x"}}`))
		require.NoError(t, err)
		partial, err := r.ParseMergePatch([]byte(`{"v":{"note":"x"}}`))
		require.NoError(t, err)
		for _, update := range updates {
			t.Run(update.name+" into NULL fills the patch's defaults", func(t *testing.T) {
				w.hold(t, ruleStored{id: "a"})
				_, err := r.Update(t.Context(), filled, quarry.ByID("a"), quarry.Scope{}, update.opts...)
				require.NoError(t, err)
				assert.JSONEq(t, `{"title":"x","mode":"auto","note":""}`, w.held(t).read)
			})
			t.Run(update.name+" into NULL refuses a required member left out", func(t *testing.T) {
				w.hold(t, ruleStored{id: "a"})
				_, err := r.Update(t.Context(), partial, quarry.ByID("a"), quarry.Scope{}, update.opts...)
				assertRefused(t, err, `member "title" is required on patch`)
				assert.Equal(t, "null", w.held(t).read, "nothing is written")
			})
			t.Run(update.name+" into a stored document merges", func(t *testing.T) {
				w.reset(t, true)
				_, err := r.Update(t.Context(), partial, quarry.ByID("a"), quarry.Scope{}, update.opts...)
				require.NoError(t, err)
				assert.JSONEq(t, `{"title":"t","mode":"m","note":"x"}`, w.held(t).read)
			})
		}
		t.Run("an update batch", func(t *testing.T) {
			w.hold(t, ruleStored{id: "a"}, ruleStored{id: "b", v: seed})
			rows := []quarry.RowUpdate{{Key: quarry.Key{"a"}, Patch: filled}, {Key: quarry.Key{"b"}, Patch: filled}}
			_, err := r.UpdateBatch(t.Context(), rows, quarry.Scope{})
			require.NoError(t, err)
			assert.JSONEq(t, `{"title":"x","mode":"auto","note":""}`, w.heldBy(t, "a").read)
			assert.JSONEq(t, `{"title":"x","mode":"m","note":"n"}`, w.heldBy(t, "b").read)
			// Only the stored row tells whether the merge writes its object
			// whole, which a batch compiles for no row.
			rows = []quarry.RowUpdate{{Key: quarry.Key{"b"}, Patch: partial}}
			_, err = r.UpdateBatch(t.Context(), rows, quarry.Scope{})
			refusal, ok := errors.AsType[*core.Error](err)
			require.True(t, ok, "a request's error: %v", err)
			assert.Equal(t, patch.ECodeOpNotSQLCompilable.String(), refusal.Code, refusal.Message)
		})
		t.Run("ApplyValidatedPatch", func(t *testing.T) {
			applied, err := r.ApplyValidatedPatch(filled, ruleRow[*mrSigned]{ID: "a"})
			require.NoError(t, err)
			assert.Equal(t, &mrSigned{Title: "x", Mode: "auto"}, applied.V)
			_, err = r.ApplyValidatedPatch(partial, ruleRow[*mrSigned]{ID: "a"})
			assertRefused(t, err, `member "title" is required on patch`)
			stored := &mrSigned{Title: "t", Mode: "m", Note: "n"}
			applied, err = r.ApplyValidatedPatch(partial, ruleRow[*mrSigned]{ID: "a", V: stored})
			require.NoError(t, err)
			assert.Equal(t, &mrSigned{Title: "t", Mode: "m", Note: "x"}, applied.V)
		})
	})
}

// mrViolation is a body that breaks constraint of the member at member,
// whose limit is limit. wholly marks one a merge cannot send: its null
// deletes the member.
type mrViolation struct {
	name, body, member, constraint, limit string
	wholly                                bool
}

// memberRulesHoldConstraintsOnEveryPath holds a document's members to
// their constraint tags, as a column's, on every write that sets one: a
// create, a replace, a JSON Patch of the column and a Go value of each,
// ServerMergePatchMap's included, set it whole; a merge sets the members
// it names, and a JSON Patch below the document the member it names. A member a write leaves out, or a type
// leaves out when empty, is not checked. Each is E2077 naming the member's
// path, the constraint error a column's is, and nothing is written; under
// WithPatchFindings a patch's is a finding of the constraint.
func memberRulesHoldConstraintsOnEveryPath(t *testing.T, engine Engine) {
	runOn(t, engine, func(t *testing.T, b sqlBackend) {
		document := column[map[string]any]("v")
		seed := `{"mode":"auto","tags":["a"],"inner":{"level":1}}`
		table := ruleTable{name: "mr_bounded", column: document, opts: []quarry.Option{memberPaths()}, seed: seed}
		r, db := ruleRows[mrBounded](t, b, table)
		w := ruleWriter[mrBounded]{b: b, db: db, r: r, table: table}

		t.Run("within the constraints", func(t *testing.T) {
			whole := `{"mode":"manual","code":"ab","count":9,"tags":["b","c"],"inner":{"level":3},"lines":[{"level":1},{"level":3}]}`
			for _, path := range mrPaths[mrBounded]() {
				t.Run(path.name, func(t *testing.T) {
					w.reset(t, path.seeded)
					require.NoError(t, path.write(t, w, whole))
					assert.JSONEq(t, whole, w.held(t).read)
				})
			}
		})

		violations := []mrViolation{
			{name: "enum", body: `{"mode":"x","tags":["a"]}`, member: "/v/mode", constraint: core.ConstraintEnum, limit: "auto,manual"},
			{name: "minlen", body: `{"code":"a","tags":["a"]}`, member: "/v/code", constraint: core.ConstraintMinLen, limit: "2"},
			{name: "maxlen", body: `{"code":"abcde","tags":["a"]}`, member: "/v/code", constraint: core.ConstraintMaxLen, limit: "4"},
			{name: "min", body: `{"count":-1,"tags":["a"]}`, member: "/v/count", constraint: core.ConstraintMin, limit: "1"},
			{name: "max", body: `{"count":10,"tags":["a"]}`, member: "/v/count", constraint: core.ConstraintMax, limit: "9"},
			{name: "minitems", body: `{"tags":[]}`, member: "/v/tags", constraint: core.ConstraintMinItems, limit: "1"},
			{name: "minitems of a null", body: `{"tags":null}`, member: "/v/tags", constraint: core.ConstraintMinItems, limit: "1", wholly: true},
			{name: "maxitems", body: `{"tags":["a","b","c"]}`, member: "/v/tags", constraint: core.ConstraintMaxItems, limit: "2"},
			{name: "an element's enum", body: `{"tags":["z"]}`, member: "/v/tags", constraint: core.ConstraintEnum, limit: "a,b,c"},
			{name: "a nested member's max", body: `{"tags":["a"],"inner":{"level":4}}`, member: "/v/inner/level", constraint: core.ConstraintMax, limit: "3"},
			{name: "minitems of a list of structs", body: `{"tags":["a"],"lines":[{"level":1}]}`, member: "/v/lines", constraint: core.ConstraintMinItems, limit: "2"},
			{name: "maxitems of a list of structs", body: `{"tags":["a"],"lines":[{"level":1},{"level":1},{"level":1},{"level":1}]}`, member: "/v/lines", constraint: core.ConstraintMaxItems, limit: "3"},
		}
		for _, violation := range violations {
			t.Run(violation.name, func(t *testing.T) {
				for _, path := range mrPaths[mrBounded]() {
					if violation.wholly && path.name == "merge into NULL" {
						continue
					}
					t.Run(path.name, func(t *testing.T) {
						w.reset(t, path.seeded)
						before := w.count(t)
						err := path.write(t, w, violation.body)
						assertViolation(t, err, violation)
						assert.Equal(t, before, w.count(t), "nothing is written")
						switch {
						case path.name == "merge into NULL":
							assert.Equal(t, "NULL", w.held(t).text, "nothing is written")
						case path.seeded:
							assert.JSONEq(t, seed, w.held(t).read, "nothing is written")
						}
					})
				}
				t.Run("ServerMergePatchMap of a Go value", func(t *testing.T) {
					w.reset(t, true)
					_, err := r.ServerMergePatchMap(map[string]any{"v": w.decoded(t, violation.body).V})
					assertViolation(t, err, violation)
				})
				writes := []struct{ name, body string }{{"JSON Patch below the document", memberPatch(t, violation)}}
				if !violation.wholly {
					writes = append(writes, struct{ name, body string }{"merge", `{"v":` + violation.body + `}`})
				}
				for _, write := range writes {
					t.Run(write.name, func(t *testing.T) {
						w.reset(t, true)
						before := w.held(t)
						err := w.patchRow(t, write.body)
						assertViolation(t, err, violation)
						assert.Equal(t, before, w.held(t), "nothing is written")
						parsed, err := w.parse(write.body, quarry.WithPatchFindings())
						require.NoError(t, err)
						findings := parsed.Findings()
						require.Len(t, findings, 1)
						assert.Equal(t, violation.constraint, findings[0].Constraint)
						assert.Equal(t, violation.limit, findings[0].Limit)
						assert.Equal(t, violation.member, findings[0].Err.Path)
						assert.Empty(t, findings[0].Member)
					})
				}
			})
		}
	})
}

// memberPatch is the JSON Patch that replaces the member violation names
// with the value its body gives it.
func memberPatch(t *testing.T, violation mrViolation) string {
	t.Helper()
	tokens, err := core.ParsePointer(violation.member)
	require.NoError(t, err)
	value := spelled(t, violation.body)
	for _, token := range tokens[1:] {
		object, ok := value.(map[string]any)
		require.True(t, ok)
		value = object[token]
	}
	text, err := json.Marshal(value)
	require.NoError(t, err)
	operations := `[{"op":"replace","path":"` + violation.member + `","value":` + string(text) + `}]`
	return operations
}

// assertViolation holds err to the E2077 of violation: its member's path,
// and a constraint error of its constraint and limit.
func assertViolation(t *testing.T, err error, violation mrViolation) {
	t.Helper()
	refusal, ok := errors.AsType[*core.Error](err)
	require.True(t, ok, "a request's error: %v", err)
	assert.Equal(t, patch.ECodePatchValueInvalid.String(), refusal.Code, refusal.Message)
	assert.Equal(t, violation.member, refusal.Path, refusal.Message)
	broken, ok := errors.AsType[*patch.ConstraintError](err)
	require.True(t, ok, "a constraint error: %v", err)
	assert.Equal(t, violation.constraint, broken.Constraint)
	assert.Equal(t, violation.limit, broken.Limit)
}

// memberRulesNeedADateValue refuses a whole write that leaves out a member
// whose zero value a document holds by no value, a core.Date's, or sends
// it as null, as a member that needs a value, and as a finding with its
// member under WithPatchFindings; its default, a date's text as written,
// is its value where it has one.
func memberRulesNeedADateValue(t *testing.T, engine Engine) {
	runOn(t, engine, func(t *testing.T, b sqlBackend) {
		document := column[map[string]any]("v")
		seed := `{"name":"s","when":"2026-01-01","due":"2026-02-01"}`
		dated := `{"name":"n","when":"2026-12-18","due":"2027-01-01"}`
		needs := map[string]string{
			"create": `member "when" needs a value`, "replace": `member "when" needs a value`, "patch": `member "when" needs a value`,
		}
		// A Go value holds a date's zero value, which neither encodes nor
		// decodes from null; a merge decodes the null it sends.
		checkMemberRules[mrDated](t, b, ruleTable{name: "mr_dated", column: document, seed: seed}, []mrStored{
			{body: `{"name":"n","when":"2026-12-18"}`, stored: map[string]string{"create": dated, "replace": dated, "patch": dated},
				refused: map[string]string{"": "invalid civil date"}},
			{body: `{"name":"n"}`, refused: withGoValue(needs, "invalid civil date")},
			{body: `{"name":"n","when":null}`, refused: needs, skip: []string{""},
				paths: map[string]mrStored{"merge into NULL": {refused: map[string]string{"patch": "a civil date cannot be null"}}}},
		})
		refused := ruleTable{name: "mr_dated_refused", column: document, opts: []quarry.Option{memberPaths()}, seed: seed}
		checkMemberRefusals[mrDated](t, b, refused, []memberRefusal{
			{"a whole write without it", `[{"op":"replace","path":"/v","value":{"name":"n"}}]`, "/v/when"},
			{"a null for it", `[{"op":"replace","path":"/v/when","value":null}]`, "/v/when"},
		})
	})
}

// mrStamped holds members whose zero value a document holds by no value: a
// date, an address and a code of its own, at its top and in a struct held
// by value, a pointer's target and a map's entry.
type mrStamped struct {
	Name  string                    `json:"name"`
	When  core.Date                 `json:"when"`
	Addr  core.Inet                 `json:"addr"`
	Code  mrCode                    `json:"code"`
	Inner mrStampedInner            `json:"inner"`
	Extra *mrStampedInner           `json:"extra"`
	ByKey map[string]mrStampedInner `json:"by_key"`
}

// mrStampedInner holds them below mrStamped.
type mrStampedInner struct {
	Note string    `json:"note"`
	When core.Date `json:"when"`
	Addr core.Inet `json:"addr"`
	Code mrCode    `json:"code"`
}

// mrCode is a code whose own JSON refuses its zero value, as a type that
// checks what it writes does.
type mrCode string

func (c mrCode) MarshalJSON() ([]byte, error) {
	if c == "" {
		err := errors.New("a code is empty")
		return nil, err
	}
	data, err := json.Marshal(string(c))
	return data, err
}

// memberRulesMergeLeavesWhatItDoesNotName holds a merge patch into a stored
// typed document to the members it names: it writes those, at any depth,
// and leaves the rest as stored, though a member it leaves out has a zero
// value no document holds, declared JSON or not. Every Go applier leaves
// what the update stores. A merge into a pointer's target or a map's entry,
// which may be absent, names each member its type writes, those among
// them, as a finding with the member under WithPatchFindings. A merge into
// a NULL document writes its object whole, so a member it leaves out needs
// a value there, and nothing is written.
func memberRulesMergeLeavesWhatItDoesNotName(t *testing.T, engine Engine) {
	runOn(t, engine, func(t *testing.T, b sqlBackend) {
		document := column[map[string]any]("v")
		inner := `{"note":"x","when":"2027-01-01","addr":"192.0.2.9","code":"z"}`
		seed := `{"name":"s","when":"2026-01-01","addr":"192.0.2.1","code":"c","inner":{"note":"n","when":"2026-01-02","addr":"192.0.2.2","code":"d"},` +
			`"extra":null,"by_key":{"a":{"note":"n","when":"2026-01-03","addr":"192.0.2.3","code":"e"}}}`
		merges := func(seed string) []memberWrite {
			writes := []memberWrite{
				{"a member at the top", `{"v":{"name":"x"}}`, withMember(t, seed, "/name", `"x"`)},
				{"each kind at the top", `{"v":{"when":"2027-01-01","addr":"192.0.2.9","code":"z"}}`,
					withMember(t, withMember(t, withMember(t, seed, "/when", `"2027-01-01"`), "/addr", `"192.0.2.9"`), "/code", `"z"`)},
				{"a member of a struct held by value", `{"v":{"inner":{"note":"x"}}}`, withMember(t, seed, "/inner/note", `"x"`)},
				{"a pointer's target, whole", `{"v":{"extra":` + inner + `}}`, withMember(t, seed, "/extra", inner)},
				{"a map's entry, whole", `{"v":{"by_key":{"b":` + inner + `}}}`, withMember(t, seed, "/by_key/b", inner)},
			}
			return writes
		}
		declared := []quarry.Option{quarry.ColumnType("v", core.SQLJSONB)}
		checkStoredMerges[mrStamped](t, b, ruleTable{name: "mr_stamped", column: document, seed: seed}, merges(seed))
		checkStoredMerges[mrStamped](t, b, ruleTable{name: "mr_stamped_declared", column: document, opts: declared, seed: seed}, merges(seed))

		t.Run("a part of what may be absent", func(t *testing.T) {
			table := ruleTable{name: "mr_stamped_absent", column: document, seed: seed}
			r, db := ruleRows[mrStamped](t, b, table)
			w := ruleWriter[mrStamped]{b: b, db: db, r: r, table: table}
			for _, tt := range []struct{ name, merge, member string }{
				{"a pointer's target", `{"v":{"extra":{"note":"x"}}}`, "/v/extra/addr"},
				{"a map's entry", `{"v":{"by_key":{"a":{"note":"x"}}}}`, "/v/by_key/a/addr"},
			} {
				t.Run(tt.name, func(t *testing.T) {
					w.reset(t, true)
					before := w.held(t)
					err := w.patchRow(t, tt.merge)
					assertRefused(t, err, `must supply member "addr"`)
					parsed, err := w.parse(tt.merge, quarry.WithPatchFindings())
					require.NoError(t, err)
					findings := parsed.Findings()
					require.NotEmpty(t, findings)
					assert.Equal(t, tt.member, findings[0].Member)
					assert.Equal(t, before, w.held(t), "nothing is written")
				})
			}
		})

		t.Run("into NULL", func(t *testing.T) {
			table := ruleTable{name: "mr_stamped_null", column: document, seed: seed}
			r, db := ruleRows[*mrStamped](t, b, table)
			w := ruleWriter[*mrStamped]{b: b, db: db, r: r, table: table}
			w.hold(t, ruleStored{id: "a"})
			err := w.patchRow(t, `{"v":{"name":"x"}}`)
			assertRefused(t, err, `member "addr" needs a value`)
			assert.Equal(t, "NULL", w.held(t).text, "nothing is written")
			whole := withMember(t, withMember(t, seed, "/name", `"x"`), "/extra", inner)
			require.NoError(t, w.patchRow(t, `{"v":`+whole+`}`))
			assert.JSONEq(t, whole, w.held(t).read)
		})
	})
}

// checkStoredMerges merges each write's merge patch into v of the seeded
// row a and holds what the update stores to what a replace of v with the
// write's whole document stores, the row's note kept. ApplyValidatedPatch
// of the seeded row and ComposedPatch.Apply of its document leave what the
// update stores. A batch decides no row's document, so it refuses a merge
// whose object, written whole into a NULL document, would be refused
// (E2070), and writes nothing.
func checkStoredMerges[V any](t *testing.T, b sqlBackend, table ruleTable, writes []memberWrite) {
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
				parsed, err := w.parse(write.operations)
				require.NoError(t, err)
				_, err = r.Update(t.Context(), parsed, quarry.ByID("a"), quarry.Scope{})
				require.NoError(t, err)
				patched := w.held(t)
				assert.Equal(t, spelled(t, replaced.text), spelled(t, patched.text), "it stores what a replace does: %s", patched.text)
				assert.Equal(t, replaced.read, patched.read)
				assert.Equal(t, ruleNote, w.note(t), "it leaves the member it does not name")

				stored, err := r.Get(t.Context(), nil, quarry.Key{"a"}, quarry.Scope{})
				require.NoError(t, err)
				applied, err := r.ApplyValidatedPatch(parsed, seeded)
				require.NoError(t, err)
				assert.Equal(t, stored.Item, applied, "ApplyValidatedPatch leaves the row the update stores")
				composed, err := patch.ComposePatch(parsed)
				require.NoError(t, err)
				rowWrite, err := composed.Apply(func(string) (any, bool) { return table.seed, true })
				require.NoError(t, err)
				require.Len(t, rowWrite.Values, 1)
				text, ok := rowWrite.Values[0].(string)
				require.True(t, ok, "%T is no document text", rowWrite.Values[0])
				assert.Equal(t, spelled(t, patched.text), spelled(t, text), "ComposedPatch.Apply writes what the update stores")

				w.reset(t, true)
				before := w.held(t)
				_, err = r.UpdateBatch(t.Context(), []quarry.RowUpdate{{Key: quarry.Key{"a"}, Patch: parsed}}, quarry.Scope{})
				refusal, ok := errors.AsType[*core.Error](err)
				require.True(t, ok, "a request's error: %v", err)
				assert.Equal(t, patch.ECodeOpNotSQLCompilable.String(), refusal.Code, refusal.Message)
				assert.Equal(t, before, w.held(t), "nothing is written")
			})
		}
	})
}

// withGoValue is refused with a Go value's refusal, reason.
func withGoValue(refused map[string]string, reason string) map[string]string {
	all := maps.Clone(refused)
	all[""] = reason
	return all
}

// memberRulesDefineRefusals refuses, as the resource is declared, a
// document whose member rules no write could follow: a default that does
// not decode into its member, that breaks its constraints, or that leaves
// out a member its own type requires; a member required and defaulted on
// one operation; an operation that is none; default_on without a default;
// a constraint the member's type cannot hold, and one quarry cannot read.
func memberRulesDefineRefusals(t *testing.T, engine Engine) {
	runOn(t, engine, func(t *testing.T, b sqlBackend) {
		provider, db := b.open(t)
		b.create(t, db, sqlTable{name: "mr_refused", key: []string{"id"}, columns: []sqlColumn{
			column[string]("id").required(), column[map[string]any]("v"), column[*string]("note"),
		}})
		type (
			notJSON struct {
				Limit int `json:"limit" default:"ten"`
			}
			notDecoded struct {
				Limit int `json:"limit" default:"\"10\""`
			}
			breaksEnum struct {
				Mode string `json:"mode" enum:"a,b" default:"c"`
			}
			breaksMax struct {
				Count int `json:"count" max:"5" default:"6"`
			}
			leavesOutRequired struct {
				Line mrLine `json:"line" default:"{\"qty\":2}"`
			}
			requiredAndDefaulted struct {
				Name string `json:"name" required:"create,replace" default:"n" default_on:"replace"`
			}
			unknownOperation struct {
				Name string `json:"name" required:"delete"`
			}
			emptyOperations struct {
				Name string `json:"name" default:"n" default_on:""`
			}
			scopedWithoutDefault struct {
				Name string `json:"name" default_on:"create"`
			}
			enumOnNumber struct {
				Count int `json:"count" enum:"1,2"`
			}
			lengthOnNumber struct {
				Count int `json:"count" minlen:"1"`
			}
			countOnMap struct {
				Lines map[string]mrLine `json:"lines" minitems:"1"`
			}
			unreadableBound struct {
				Count int `json:"count" min:"abc"`
			}
		)
		cases := []struct {
			name, want string
			new        func() error
		}{
			{"a default that is no JSON", `default:"ten"`, func() error {
				_, err := quarry.New[ruleRow[notJSON]](provider, "mr_refused")
				return err
			}},
			{"a default that does not decode", `cannot unmarshal`, func() error {
				_, err := quarry.New[ruleRow[notDecoded]](provider, "mr_refused")
				return err
			}},
			{"a default that breaks an enum", `value "c" is not one of: a, b`, func() error {
				_, err := quarry.New[ruleRow[breaksEnum]](provider, "mr_refused")
				return err
			}},
			{"a default that breaks a bound", `6 is greater than the maximum 5`, func() error {
				_, err := quarry.New[ruleRow[breaksMax]](provider, "mr_refused")
				return err
			}},
			{"a default that leaves out a required member", `member "sku" at /line/sku is required on create`, func() error {
				_, err := quarry.New[ruleRow[leavesOutRequired]](provider, "mr_refused")
				return err
			}},
			{"a member required and defaulted on one operation", `both required and defaulted on replace`, func() error {
				_, err := quarry.New[ruleRow[requiredAndDefaulted]](provider, "mr_refused")
				return err
			}},
			{"an unknown operation", `unknown operation "delete"`, func() error {
				_, err := quarry.New[ruleRow[unknownOperation]](provider, "mr_refused")
				return err
			}},
			{"no operation", `an operation is empty`, func() error {
				_, err := quarry.New[ruleRow[emptyOperations]](provider, "mr_refused")
				return err
			}},
			{"default_on without a default", `default_on:"create" lists the operations of a default, but there is no default tag`, func() error {
				_, err := quarry.New[ruleRow[scopedWithoutDefault]](provider, "mr_refused")
				return err
			}},
			{"an enum on a number", `enum lists strings`, func() error {
				_, err := quarry.New[ruleRow[enumOnNumber]](provider, "mr_refused")
				return err
			}},
			{"a length bound on a number", `minlen and maxlen bound strings`, func() error {
				_, err := quarry.New[ruleRow[lengthOnNumber]](provider, "mr_refused")
				return err
			}},
			{"an element count on a map", `minitems and maxitems bound arrays, not json`, func() error {
				_, err := quarry.New[ruleRow[countOnMap]](provider, "mr_refused")
				return err
			}},
			{"a bound quarry cannot read", `min: "abc" is not a decimal number`, func() error {
				_, err := quarry.New[ruleRow[unreadableBound]](provider, "mr_refused")
				return err
			}},
		}
		for _, c := range cases {
			t.Run(c.name, func(t *testing.T) {
				err := c.new()
				require.Error(t, err)
				assert.Contains(t, err.Error(), c.want)
			})
		}
	})
}
