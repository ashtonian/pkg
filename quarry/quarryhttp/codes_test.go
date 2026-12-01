//go:build unit

package quarryhttp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/quarry"
	"github.com/ashtonian/pkg/quarry/core"
	"github.com/ashtonian/pkg/quarry/filter"
	"github.com/ashtonian/pkg/quarry/patch"
)

type codeTag struct {
	ID   int64  `json:"id"   db:"id"`
	Name string `json:"name" db:"name" quarry:"filter"`
}

type codeItem struct {
	ID       int64          `json:"id"       db:"id"       quarry:"filter,sort"`
	Owner    uuid.UUID      `json:"owner"    db:"owner"    quarry:"filter"`
	Name     string         `json:"name"     db:"name"     quarry:"filter,sort,patch" patch_ops:"replace,test,move"`
	Note     *string        `json:"note"     db:"note"     quarry:"patch" patch_ops:"replace,remove,move"`
	Status   string         `json:"status"   db:"status"   quarry:"filter,patch" enum:"active,offline"`
	Rank     int64          `json:"rank"     db:"rank"     quarry:"filter,sort,patch"`
	Location map[string]any `json:"location" db:"location" quarry:"filter" filter_ops:"near,within" geo:"jsonb"`
	Spot     map[string]any `json:"spot"     db:"spot"     quarry:"filter" filter_ops:"near" geo:"geography"`
}

func codeItems(t *testing.T) *quarry.Resource[codeItem] {
	t.Helper()
	tags, err := quarry.New[codeTag](onSQLite, "tags")
	require.NoError(t, err)
	items, err := quarry.New[codeItem](onSQLite, "items")
	require.NoError(t, err)
	require.NoError(t, items.Relate("tags", quarry.ManyToMany(tags, quarry.Through("item_tags", "item_id", "tag_id"), quarry.Writable())))
	return items
}

// relationTestSchema is a hand-built patch schema whose relation path
// admits test, an operation no junction statement expresses.
func relationTestSchema(t *testing.T) *patch.PatchSchema {
	t.Helper()
	s, err := patch.NewPatchSchema("items", map[string]*patch.PathSchema{
		"/tags": {
			AllowedOps: []patch.PatchOp{patch.PatchOpTest},
			DataType:   core.FieldTypeArray, GoType: reflect.TypeFor[[]string](),
			Relation: &core.RelationSchema{JoinTable: "item_tags", SourceColumns: []string{"item_id"}, TargetColumns: []string{"tag_id"}},
		},
	})
	require.NoError(t, err)
	return s
}

func repeated(n int, item, sep string) string {
	parts := make([]string, n)
	for i := range parts {
		parts[i] = strings.ReplaceAll(item, "%d", fmt.Sprint(i))
	}
	joined := strings.Join(parts, sep)
	return joined
}

// Every code in the catalog is one a request can provoke, answered on the
// wire with its code and the status the table gives it. A code nothing
// raises has no case and fails here; a code added to the table fails until a
// request raises it.
func TestEveryCodeIsAnsweredWithItsStatus(t *testing.T) {
	items := codeItems(t)
	reg := quarry.NewSchemaRegistry()
	require.NoError(t, quarry.RegisterResource(reg, items))
	get := httptest.NewRequest(http.MethodGet, "/items", nil)
	def := core.DefaultConfig()

	answer := func(err error) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		if !WriteError(rec, get, err) {
			rec.Code = -1
			rec.Body.WriteString(fmt.Sprintf("not a ParseError: %v", err))
		}
		return rec
	}
	filterErr := func(f string) error {
		_, err := items.ParseFilterWithCost(f, 1<<20)
		return err
	}
	list := func(in quarry.ListInput) error {
		_, err := items.ParseListInput(in)
		return err
	}
	build := func(f string) error {
		req, err := items.ParseListInput(quarry.ListInput{Filter: f})
		if err != nil {
			return err
		}
		_, err = items.BuildList(req, quarry.Scope{})
		return err
	}
	jsonPatch := func(body string, opts ...quarry.PatchOption) error {
		_, err := items.ParsePatch([]byte(body), opts...)
		return err
	}
	update := func(body string) error {
		parsed, err := items.ParsePatch([]byte(body))
		if err != nil {
			return err
		}
		_, err = items.BuildUpdate(parsed, quarry.ByID(int64(1)), quarry.Scope{})
		return err
	}
	policy := func(opt patch.PolicyOption) quarry.PatchOption {
		pc, err := patch.NewPatchPolicyConstraints(opt)
		require.NoError(t, err)
		policy := quarry.WithPatchConstraints(pc)
		return policy
	}

	cases := map[quarry.Code]func() *httptest.ResponseRecorder{
		filter.ECodeQueryTooExpensive: func() *httptest.ResponseRecorder {
			_, err := items.ParseFilterWithCost(`{"$or":[{"name":"a"},{"name":"b"}]}`, 1)
			responseRecorder := answer(err)
			return responseRecorder
		},
		filter.ECodeInvalidArray: func() *httptest.ResponseRecorder {
			responseRecorder := answer(filterErr(`{"name":{"$in":"a"}}`))
			return responseRecorder
		},
		filter.ECodeInputTooLarge: func() *httptest.ResponseRecorder {
			responseRecorder := answer(filterErr(`{"name":"` + strings.Repeat("x", def.MaxInputSize) + `"}`))
			return responseRecorder
		},
		patch.ECodeOpNotAllowed: func() *httptest.ResponseRecorder {
			responseRecorder := answer(jsonPatch(`[{"op":"remove","path":"/name"}]`))
			return responseRecorder
		},
		filter.ECodeCursorTooLarge: func() *httptest.ResponseRecorder {
			req, err := items.ParseListInput(quarry.ListInput{Sort: "name", PageSize: 1})
			require.NoError(t, err)
			plan, err := items.BuildList(req, quarry.Scope{})
			require.NoError(t, err)
			long := strings.Repeat("n", 8192)
			_, err = items.Page([]codeItem{{ID: 1, Name: long}, {ID: 2, Name: long + "z"}}, plan)
			responseRecorder := answer(err)
			return responseRecorder
		},
		patch.ECodeTooManyOps: func() *httptest.ResponseRecorder {
			responseRecorder := answer(jsonPatch(`[` + repeated(patch.DefaultMaxOperations+1, `{"op":"replace","path":"/name","value":"v%d"}`, ",") + `]`))
			return responseRecorder
		},
		filter.ECodeInvalidListParam: func() *httptest.ResponseRecorder {
			_, err := items.ParseList(map[string][]string{filter.ParamPageSize: {"many"}})
			responseRecorder := answer(err)
			return responseRecorder
		},
		patch.ECodeTestOpSQL: func() *httptest.ResponseRecorder {
			responseRecorder := answer(update(`[{"op":"test","path":"/name","value":"x"}]`))
			return responseRecorder
		},
		patch.ECodeOpNotSQLCompilable: func() *httptest.ResponseRecorder {
			responseRecorder := answer(update(`[{"op":"move","from":"/note","path":"/name"}]`))
			return responseRecorder
		},
		filter.ECodeUnknownField: func() *httptest.ResponseRecorder {
			responseRecorder := answer(filterErr(`{"colour":"red"}`))
			return responseRecorder
		},
		filter.ECodeInvalidOperator: func() *httptest.ResponseRecorder {
			responseRecorder := answer(filterErr(`{"rank":{"$like":"1%"}}`))
			return responseRecorder
		},
		filter.ECodeValueTypeMismatch: func() *httptest.ResponseRecorder {
			responseRecorder := answer(filterErr(`{"rank":"high"}`))
			return responseRecorder
		},
		filter.ECodeDepthExceeded: func() *httptest.ResponseRecorder {
			f := `{"name":"a"}`
			for range def.MaxDepth + 1 {
				f = `{"$and":[` + f + `]}`
			}
			responseRecorder := answer(filterErr(f))
			return responseRecorder
		},
		patch.ECodeInvalidPatchOp: func() *httptest.ResponseRecorder {
			responseRecorder := answer(jsonPatch(`[{"op":"upsert","path":"/name","value":"x"}]`))
			return responseRecorder
		},
		patch.ECodePatchFieldNotFound: func() *httptest.ResponseRecorder {
			responseRecorder := answer(jsonPatch(`[{"op":"replace","path":"/colour","value":"x"}]`))
			return responseRecorder
		},
		patch.ECodePatchValueInvalid: func() *httptest.ResponseRecorder {
			responseRecorder := answer(jsonPatch(`[{"op":"replace","path":"/name","value":5}]`))
			return responseRecorder
		},
		quarry.ECodeSchemaNotFound: func() *httptest.ResponseRecorder {
			mux := http.NewServeMux()
			mux.HandleFunc("GET /api/{resource}/schema", SchemaHandler(reg))
			rec := httptest.NewRecorder()
			mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/gadgets/schema", nil))
			return rec
		},
		filter.ECodeSortFieldNotAllowed: func() *httptest.ResponseRecorder {
			responseRecorder := answer(list(quarry.ListInput{Sort: "status"}))
			return responseRecorder
		},
		filter.ECodeSortFieldLimit: func() *httptest.ResponseRecorder {
			responseRecorder := answer(list(quarry.ListInput{Sort: repeated(32, "name", ",")}))
			return responseRecorder
		},
		filter.ECodeInvalidCursor: func() *httptest.ResponseRecorder {
			// The cursor is opaque until the list is built under its keyset.
			req, err := items.ParseListInput(quarry.ListInput{Sort: "name", Cursor: "not-a-cursor"})
			require.NoError(t, err)
			_, err = items.BuildList(req, quarry.Scope{})
			responseRecorder := answer(err)
			return responseRecorder
		},
		filter.ECodeInvalidRelation: func() *httptest.ResponseRecorder {
			responseRecorder := answer(list(quarry.ListInput{Include: []string{"name"}}))
			return responseRecorder
		},
		patch.ECodePatchPolicyForbidden: func() *httptest.ResponseRecorder {
			responseRecorder := answer(jsonPatch(`[{"op":"replace","path":"/name","value":"x"}]`, policy(patch.ForbidPaths("/name"))))
			return responseRecorder
		},
		patch.ECodePatchPolicyValue: func() *httptest.ResponseRecorder {
			responseRecorder := answer(jsonPatch(`[{"op":"replace","path":"/name","value":"x"}]`,
				policy(patch.ConstrainValues("/name", patch.ValueConstraint{AllowedValues: []any{"y"}}))))
			return responseRecorder
		},
		filter.ECodeInvalidJSON: func() *httptest.ResponseRecorder {
			responseRecorder := answer(filterErr(`{"name":`))
			return responseRecorder
		},
		filter.ECodeInvalidEnumValue: func() *httptest.ResponseRecorder {
			responseRecorder := answer(filterErr(`{"status":"lost"}`))
			return responseRecorder
		},
		filter.ECodeArrayTooLarge: func() *httptest.ResponseRecorder {
			responseRecorder := answer(filterErr(`{"name":{"$in":[` + repeated(def.MaxArraySize+1, `"v%d"`, ",") + `]}}`))
			return responseRecorder
		},
		filter.ECodeMaxConditions: func() *httptest.ResponseRecorder {
			responseRecorder := answer(filterErr(`{"$or":[` + repeated(def.MaxConditions+1, `{"name":"v%d"}`, ",") + `]}`))
			return responseRecorder
		},
		filter.ECodeInvalidGeoCoords: func() *httptest.ResponseRecorder {
			responseRecorder := answer(filterErr(`{"location":{"$near":{"lat":999,"lon":-74.006,"distance":"5km"}}}`))
			return responseRecorder
		},
		filter.ECodeInvalidDistance: func() *httptest.ResponseRecorder {
			responseRecorder := answer(filterErr(`{"location":{"$near":{"lat":40.71,"lon":-74.00,"distance":"5parsecs"}}}`))
			return responseRecorder
		},
		filter.ECodeInvalidGeoPolygon: func() *httptest.ResponseRecorder {
			responseRecorder := answer(filterErr(`{"location":{"$within":{"points":[{"lat":40.77,"lon":-73.98},{"lat":40.73,"lon":-74.02}]}}}`))
			return responseRecorder
		},
		filter.ECodeGeoNotSupported: func() *httptest.ResponseRecorder {
			// The items compile for SQLite, which has no geography.
			responseRecorder := answer(build(`{"spot":{"$near":{"lat":40.71,"lon":-74.00,"distance":"5km"}}}`))
			return responseRecorder
		},
		filter.ECodeInvalidUUID: func() *httptest.ResponseRecorder {
			responseRecorder := answer(filterErr(`{"owner":"not-a-uuid"}`))
			return responseRecorder
		},
		patch.ECodeRelationVerbNotAllowed: func() *httptest.ResponseRecorder {
			parsed, err := patch.NewParser(relationTestSchema(t), nil).Parse([]byte(`[{"op":"test","path":"/tags","value":["a"]}]`))
			require.NoError(t, err)
			_, err = patch.BuildPatchSQL(parsed, filter.SQLiteDialect{})
			responseRecorder := answer(err)
			return responseRecorder
		},
		patch.ECodeRelationValueInvalid: func() *httptest.ResponseRecorder {
			responseRecorder := answer(jsonPatch(`[{"op":"add","path":"/tags","value":[]}]`))
			return responseRecorder
		},
		patch.ECodeRelationPatchTooLarge: func() *httptest.ResponseRecorder {
			responseRecorder := answer(jsonPatch(`[{"op":"add","path":"/tags","value":[` + repeated(patch.DefaultMaxRelationValues+1, "%d", ",") + `]}]`))
			return responseRecorder
		},
		quarry.ECodeRequiredMember: func() *httptest.ResponseRecorder {
			_, err := items.ParseCreate([]byte(`{"name":"a"}`))
			responseRecorder := answer(err)
			return responseRecorder
		},
		quarry.ECodeMemberNotWritable: func() *httptest.ResponseRecorder {
			_, err := items.ParseCreate([]byte(`{"id":1,"owner":"00000000-0000-0000-0000-000000000001"}`))
			responseRecorder := answer(err)
			return responseRecorder
		},
		quarry.ECodeTooManyCreateRows: func() *httptest.ResponseRecorder {
			_, err := items.ParseCreateBatch([]byte(`[` + repeated(quarry.DefaultMaxRows+1, `{"id":%d}`, ",") + `]`))
			responseRecorder := answer(err)
			return responseRecorder
		},
		quarry.ECodeDuplicateBatchRows: func() *httptest.ResponseRecorder {
			rows, err := items.ParseCreateBatch([]byte(`[{"id":1},{"id":1}]`))
			require.NoError(t, err)
			_, err = items.BuildCreate(t.Context(), rows, quarry.Scope{})
			responseRecorder := answer(err)
			return responseRecorder
		},
		// Replace raises it once it reads the stored row under its lock,
		// which no store here runs; the corpus raises it on every provider
		// and answers it through WriteError.
		quarry.ECodeStoredValueDiffers: func() *httptest.ResponseRecorder {
			judged := core.NewError(quarry.ECodeStoredValueDiffers, `member "owner" is not written by a replace, and its value is not the stored one`,
				core.WithPath("/owner"), core.WithField("owner"))
			err := fmt.Errorf("quarry: items: %w", judged)
			responseRecorder := answer(err)
			return responseRecorder
		},
		quarry.ECodeSchemaEncodingFailed: func() *httptest.ResponseRecorder {
			rec := httptest.NewRecorder()
			newOptions(nil).serveSchema(rec, get, http.StatusOK, unencodableSchema{})
			return rec
		},
		quarry.ECodeSchemaViewFailed: func() *httptest.ResponseRecorder {
			reg := quarry.NewSchemaRegistry()
			require.NoError(t, quarry.RegisterResourceViews(reg, items, func(context.Context) (*quarry.Resource[codeItem], error) {
				err := errors.New("loading the tenant's fields")
				return nil, err
			}))
			rec := httptest.NewRecorder()
			SchemaListHandler(reg).ServeHTTP(rec, get)
			return rec
		},
	}

	for _, code := range quarry.Codes() {
		t.Run(code.String(), func(t *testing.T) {
			provoke, ok := cases[code]
			require.True(t, ok, "no request raises %s", code)
			rec := provoke()
			var body Body
			require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body), rec.Body.String())
			assert.Equal(t, code.String(), body.Code, body.Message)
			assert.Equal(t, Status(code), rec.Code, body.Message)
		})
	}
	assert.Len(t, cases, len(quarry.Codes()), "a case for a code the table does not define")
}

// The table is the catalog, and each grammar lists the codes it raises:
// together with schema discovery's, a create's and a replace's they are the
// table, and none lists a code outside it.
func TestCodes_TheGrammarsListTheTable(t *testing.T) {
	table := quarry.Codes()
	assert.True(t, slices.IsSorted(table))
	discovery := []quarry.Code{quarry.ECodeSchemaNotFound, quarry.ECodeSchemaEncodingFailed, quarry.ECodeSchemaViewFailed}
	create := []quarry.Code{quarry.ECodeRequiredMember, quarry.ECodeMemberNotWritable, quarry.ECodeTooManyCreateRows, quarry.ECodeDuplicateBatchRows}
	replace := []quarry.Code{quarry.ECodeStoredValueDiffers}
	listed := slices.Concat(filter.Codes(), patch.Codes(), discovery, create, replace)
	for _, code := range listed {
		assert.Contains(t, table, code, "listed and not in the table")
	}
	for _, code := range table {
		assert.Contains(t, listed, code, "in the table and listed by nothing")
	}
}
