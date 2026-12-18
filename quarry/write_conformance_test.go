//go:build unit

package quarry_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"slices"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/quarry"
	"github.com/ashtonian/pkg/quarry/client"
	"github.com/ashtonian/pkg/quarry/core"
)

// Go⇔TS create and replace conformance corpora. The Go parsers are
// authoritative: each body below is parsed against confWrite's resource, a
// create by ParseCreateRequest and a replace by ParseReplace, and its
// verdict recorded in testdata/create_conformance.json and
// replace_conformance.json, with the schema document whose create and
// replace members a client validates a body against. quarry/client's
// conformance tests classify every case, and the TypeScript SDK's
// src/patch/body.conformance.test.ts validates each.
//
// Regenerate after an intentional change:
//
//	go test -tags=unit -run 'TestEmitWriteConformance' -update ./

const (
	createConformancePath  = "testdata/create_conformance.json"
	replaceConformancePath = "testdata/replace_conformance.json"
)

// confWrite is the resource the write corpora create and replace rows of:
// a key the client gives, a required member, an enum with a default,
// bounds, a member that holds no NULL and has no default, a nullable
// member, a nullable member a patch may set but never clear, a
// create-only and a server-only member, a read-only column, a writable
// relation, a member the service fills, which no column stores, an
// append-only array, which no body writes, and a nullable list of structs
// with element counts.
type confWrite struct {
	ID     string      `json:"id"     db:"id"`
	Name   string      `json:"name"   db:"name"   quarry:"patch" required:"create,replace" maxlen:"8"`
	Status string      `json:"status" db:"status" quarry:"patch" enum:"open,closed"`
	Rank   int32       `json:"rank"   db:"rank"   quarry:"patch" min:"0" max:"9"`
	Note   *string     `json:"note"   db:"note"   quarry:"patch"`
	Pin    *string     `json:"pin"    db:"pin"    quarry:"patch" patch_ops:"replace"`
	Kind   *string     `json:"kind"   db:"kind"   quarry:"create"`
	Secret *string     `json:"secret" db:"secret" quarry:"server"`
	Seen   int64       `json:"seen"   db:"seen"`
	Tags   []string    `json:"tags"   db:"-"      quarry:"patch" relation:"conf_write_tags,write_id,tag_id"`
	Score  float64     `json:"score"  db:"-"`
	Log    []string    `json:"log"    db:"log"    quarry:"patch" patch_ops:"array_append"`
	Stops  *[]confLine `json:"stops" db:"stops" quarry:"patch" minitems:"1" maxitems:"2"`
}

// confWriteMaxRows is the most rows a create batch of confWrite holds.
const confWriteMaxRows = 3

// writeCase is one body of a write corpus and the server's verdict on it:
// the error's code, and the index of the batch row it refuses.
type writeCase struct {
	Name       string          `json:"name"`
	Input      json.RawMessage `json:"input"`
	Valid      bool            `json:"valid"`
	ErrorCode  string          `json:"errorCode,omitempty"`
	ErrorIndex *int            `json:"errorIndex,omitempty"`
}

type writeCorpus struct {
	Schema *client.Schema `json:"schema"`
	Cases  []writeCase    `json:"cases"`
}

// writeInput is a case's name and body.
type writeInput struct {
	name, body string
}

func createInputs() []writeInput {
	inputs := []writeInput{
		{"required_members", `{"id":"w1","name":"a","rank":1}`},
		{"every_member_written", `{"id":"w1","name":"a","status":"closed","rank":9,"note":"n","kind":"k","tags":["t1","t2"]}`},
		{"null_clears_nullable", `{"id":"w1","name":"a","rank":1,"note":null}`},
		{"null_of_a_member_that_takes_no_clear", `{"id":"w1","name":"a","pin":null}`},
		{"left_out_takes_the_default", `{"id":"w1","name":"a"}`},
		{"empty_relation", `{"id":"w1","name":"a","tags":[]}`},
		{"err_required_left_out", `{"id":"w1","rank":1}`},
		{"err_key_left_out", `{"name":"a","rank":1}`},
		{"err_required_null", `{"id":"w1","name":null}`},
		{"err_server_member", `{"id":"w1","name":"a","secret":"s"}`},
		{"err_read_only_member", `{"id":"w1","name":"a","seen":1}`},
		{"err_unstored_member", `{"id":"w1","name":"a","score":1}`},
		{"err_unknown_member", `{"id":"w1","name":"a","colour":"red"}`},
		{"err_append_only_member", `{"id":"w1","name":"a","log":["e"]}`},
		{"err_enum", `{"id":"w1","name":"a","status":"busy"}`},
		{"err_int_max", `{"id":"w1","name":"a","rank":10}`},
		{"err_int_type", `{"id":"w1","name":"a","rank":"1"}`},
		{"err_maxlen", `{"id":"w1","name":"abcdefghi"}`},
		{"err_relation_not_a_list", `{"id":"w1","name":"a","tags":"t1"}`},
		{"err_not_an_object", `"w1"`},
		{"batch", `[{"id":"w1","name":"a"},{"id":"w2","name":"b","tags":["t1"]}]`},
		{"batch_at_the_maximum", `[{"id":"w1","name":"a"},{"id":"w2","name":"b"},{"id":"w3","name":"c"}]`},
		{"err_batch_past_the_maximum", `[{"id":"w1","name":"a"},{"id":"w2","name":"b"},{"id":"w3","name":"c"},{"id":"w4","name":"d"}]`},
		{"err_batch_row_refused", `[{"id":"w1","name":"a"},{"id":"w2"}]`},
		{"err_batch_element_not_an_object", `[{"id":"w1","name":"a"},"w2"]`},
		{"list_of_structs_items_bounds", `{"id":"w1","name":"a","stops":[{"sku":"a","qty":1},{"sku":"b","qty":2}]}`},
		{"err_list_of_structs_items_min", `{"id":"w1","name":"a","stops":[]}`},
		{"err_list_of_structs_items_max", `{"id":"w1","name":"a","stops":[{"sku":"a","qty":1},{"sku":"b","qty":2},{"sku":"c","qty":3}]}`},
	}
	return inputs
}

func replaceInputs() []writeInput {
	inputs := []writeInput{
		{"the_row_as_read", `{"id":"w1","name":"a","status":"open","rank":1,"note":null,"pin":null,"kind":"k","secret":null,"seen":0,"tags":["t1"],"log":["e"],"stops":null}`},
		{"writable_members_alone", `{"name":"a","status":"closed","rank":1,"note":"n","pin":"p","tags":[]}`},
		{"left_out_writable_members_reset", `{"name":"a","rank":1,"pin":null}`},
		{"null_relation_empties_it", `{"name":"a","rank":1,"pin":null,"tags":null}`},
		{"err_required_left_out", `{"rank":1,"pin":null}`},
		{"err_value_member_left_out", `{"name":"a","pin":null}`},
		{"err_member_that_takes_no_clear_left_out", `{"name":"a","rank":1}`},
		{"err_unstored_member", `{"name":"a","rank":1,"pin":null,"score":1}`},
		{"err_unknown_member", `{"name":"a","rank":1,"pin":null,"colour":"red"}`},
		{"err_enum", `{"id":"w1","name":"a","status":"busy","rank":1,"note":null,"pin":null,"kind":"k","secret":null,"seen":0,"tags":["t1"],"stops":null}`},
		{"err_int_max", `{"id":"w1","name":"a","status":"open","rank":10,"note":null,"pin":null,"kind":"k","secret":null,"seen":0,"tags":["t1"],"stops":null}`},
		{"err_maxlen", `{"id":"w1","name":"abcdefghi","status":"open","rank":1,"note":null,"pin":null,"kind":"k","secret":null,"seen":0,"tags":["t1"],"stops":null}`},
		{"err_not_an_object", `["w1"]`},
		{"err_list_of_structs_items_min", `{"id":"w1","name":"a","status":"open","rank":1,"note":null,"pin":null,"kind":"k","secret":null,"seen":0,"tags":["t1"],"stops":[]}`},
		{"err_list_of_structs_items_max", `{"id":"w1","name":"a","status":"open","rank":1,"note":null,"pin":null,"kind":"k","secret":null,"seen":0,"tags":["t1"],"stops":[{"sku":"a","qty":1},{"sku":"b","qty":2},{"sku":"c","qty":3}]}`},
	}
	return inputs
}

// confWrites is confWrite's resource and the schema document it registers.
func confWrites(t *testing.T) (*quarry.Resource[confWrite], *client.Schema) {
	t.Helper()
	res := quarry.MustNew[confWrite](onSQLite, "conf_writes", quarry.ClientKeys(), quarry.Default("status", "open"),
		quarry.WriteLimits(quarry.Limits{MaxRows: confWriteMaxRows}))
	reg := quarry.NewSchemaRegistry()
	require.NoError(t, quarry.RegisterResource(reg, res))
	schema := reg.SchemaFor("conf_writes")
	return res, schema
}

// writeVerdict is c with the verdict parse gives its input.
func writeVerdict(t *testing.T, c writeInput, parse func(body []byte) error) writeCase {
	t.Helper()
	out := writeCase{Name: c.name, Input: json.RawMessage(c.body)}
	err := parse([]byte(c.body))
	out.Valid = err == nil
	if err == nil {
		return out
	}
	pe, ok := errors.AsType[*core.Error](err)
	if !ok {
		t.Fatalf("case %s: not a parse error: %v", c.name, err)
	}
	out.ErrorCode = pe.Code
	out.ErrorIndex = pe.Index
	return out
}

func buildWriteCorpus(t *testing.T, inputs []writeInput, parse func(res *quarry.Resource[confWrite], body []byte) error) []byte {
	t.Helper()
	res, schema := confWrites(t)
	corpus := writeCorpus{Schema: schema}
	for _, c := range inputs {
		parsed := func(body []byte) error {
			err := parse(res, body)
			return err
		}
		corpus.Cases = append(corpus.Cases, writeVerdict(t, c, parsed))
	}
	data, err := json.MarshalIndent(corpus, "", "  ")
	require.NoError(t, err)
	data = append(data, '\n')
	return data
}

func TestEmitWriteConformance(t *testing.T) {
	creates := func(res *quarry.Resource[confWrite], body []byte) error {
		_, err := res.ParseCreateRequest("application/json", bytes.NewReader(body))
		return err
	}
	replaces := func(res *quarry.Resource[confWrite], body []byte) error {
		_, err := res.ParseReplace(body)
		return err
	}
	for _, tt := range []struct {
		path   string
		inputs []writeInput
		parse  func(*quarry.Resource[confWrite], []byte) error
	}{
		{createConformancePath, createInputs(), creates},
		{replaceConformancePath, replaceInputs(), replaces},
	} {
		t.Run(tt.path, func(t *testing.T) {
			got := buildWriteCorpus(t, tt.inputs, tt.parse)
			if *updateRendered {
				require.NoError(t, os.WriteFile(tt.path, got, 0o644))
				return
			}
			want, err := os.ReadFile(tt.path)
			require.NoError(t, err, "missing corpus; regenerate with -update")
			require.JSONEq(t, string(want), string(got), "%s is stale; regenerate with -update", tt.path)
		})
	}
}

// The create and replace sections of confWrite's schema document are the
// parsers' rules: each member a section refuses is E2091, each a replace
// holds is taken, and each field a replace leaves out is E2090 exactly when
// the section requires it.
func TestWriteSchema_StatesTheParsersRules(t *testing.T) {
	res, schema := confWrites(t)
	require.NotNil(t, schema.Create)
	require.NotNil(t, schema.Replace)
	asRead := map[string]any{"id": "w1", "name": "a", "status": "open", "rank": 1, "note": nil, "kind": "k",
		"secret": nil, "seen": 0, "tags": []any{"t1"}, "score": 1, "log": []any{"e"}}
	codeOf := func(err error) string {
		pe, ok := errors.AsType[*core.Error](err)
		if !ok {
			return ""
		}
		return pe.Code
	}
	bodyOf := func(members ...string) []byte {
		body := map[string]any{}
		for _, m := range members {
			body[m] = asRead[m]
		}
		data, err := json.Marshal(body)
		require.NoError(t, err)
		return data
	}

	for _, member := range schema.Create.Refused {
		_, err := res.ParseCreate(bodyOf("id", "name", member))
		require.Equal(t, "E2091", codeOf(err), "a create naming %s", member)
	}
	for member := range schema.Create.Fields {
		_, err := res.ParseCreate(bodyOf("id", "name", member))
		require.NoError(t, err, "a create naming %s", member)
	}

	var written []string
	for member := range schema.Replace.Fields {
		written = append(written, member)
	}
	for _, member := range schema.Replace.Held {
		_, err := res.ParseReplace(bodyOf(append(slices.Clone(written), member)...))
		require.NoError(t, err, "a replace carrying %s as read", member)
	}
	for _, member := range schema.Replace.Refused {
		_, err := res.ParseReplace(bodyOf(append(slices.Clone(written), member)...))
		require.Equal(t, "E2091", codeOf(err), "a replace naming %s", member)
	}
	for member, field := range schema.Replace.Fields {
		var others []string
		for _, m := range written {
			if m != member {
				others = append(others, m)
			}
		}
		_, err := res.ParseReplace(bodyOf(others...))
		if field.Required {
			require.Equal(t, "E2090", codeOf(err), "a replace leaving out %s", member)
			continue
		}
		require.NoError(t, err, "a replace leaving out %s", member)
	}
}
