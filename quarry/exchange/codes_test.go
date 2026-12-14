//go:build unit

package exchange

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/textproto"
	"net/url"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/quarry"
	"github.com/ashtonian/pkg/quarry/client"
	"github.com/ashtonian/pkg/quarry/core"
	"github.com/ashtonian/pkg/quarry/filter"
	"github.com/ashtonian/pkg/quarry/internal/providertest"
	"github.com/ashtonian/pkg/quarry/internal/quarrytest"
	"github.com/ashtonian/pkg/quarry/patch"
)

// onSQLite is the provider the tests' resources compile for: the routes
// under test refuse their requests before any statement runs.
var onSQLite = providertest.Compile(filter.SQLiteDialect{}) //nolint:gochecknoglobals // one provider every test's resources compile on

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
	tags, err := quarry.Define[codeTag]("tags")
	require.NoError(t, err)
	itemsDef, err := quarry.Define[codeItem]("items")
	require.NoError(t, err)
	model, err := quarry.NewModel(quarry.Related(itemsDef, "tags", quarry.ManyToMany(tags, quarry.Through("item_tags", "item_id", "tag_id"), quarry.Writable())))
	require.NoError(t, err)
	bound := quarrytest.BindModel(t, model, onSQLite)
	items := quarry.Of(bound, itemsDef)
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

// codeRoutes are items' routes, each row tagged and a one-row write
// required to name its tag, and the schema routes of a registry holding
// items.
func codeRoutes(t *testing.T, items *quarry.Resource[codeItem]) ([]Route, []Route) {
	t.Helper()
	reg := quarry.NewSchemaRegistry()
	require.NoError(t, quarry.RegisterResource(reg, items))
	schemas, err := SchemaRoutes(reg)
	require.NoError(t, err)
	tagger := TagFunc[codeItem](func(codeItem) (string, error) { return "t", nil })
	routes, err := Routes(items, unscoped, WithTagger[codeItem](tagger), RequirePreconditions())
	require.NoError(t, err)
	return routes, schemas
}

// unscoped is a scope function that admits every request.
func unscoped(context.Context, Request) (quarry.Scope, error) {
	return quarry.Scope{}, nil
}

// served is the answer the route of method and path in routes gives req.
func served(t *testing.T, routes []Route, method, path string, req Request) Response {
	t.Helper()
	res, err := serve(t, routes, method, path, req)
	require.NoError(t, err)
	return res
}

// serve is what the route of method and path in routes returns for req.
func serve(t *testing.T, routes []Route, method, path string, req Request) (Response, error) {
	t.Helper()
	at := slices.IndexFunc(routes, func(r Route) bool {
		matched := r.Method == method && r.Path == path
		return matched
	})
	require.GreaterOrEqual(t, at, 0, "no route %s %q", method, path)
	req.Method = method
	res, err := routes[at].Serve(t.Context(), req)
	return res, err
}

// Every code in the catalog is one a request can provoke, answered with its
// code and the status the table gives it: through a route where the route
// refuses the request itself, and otherwise as Problem answers the error
// quarry returns. A code nothing raises has no case and fails here; a code
// added to the catalog fails until a request raises it.
func TestEveryCodeIsAnsweredWithItsStatus(t *testing.T) {
	items := codeItems(t)
	routes, schemas := codeRoutes(t, items)
	def := core.DefaultConfig()

	answer := func(err error) Response {
		res, unanswered := Problem(err)
		if unanswered != nil {
			res.Status = -1
			res.Body = client.Error{Message: fmt.Sprintf("not coded: %v", unanswered)}
		}
		return res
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
	violated := func(ce *core.ConstraintError) error {
		err := &quarry.StatementError{Table: "items", Statement: "INSERT INTO items …", Err: ce}
		return err
	}

	cases := map[quarry.Code]func() Response{
		filter.ECodeQueryTooExpensive: func() Response {
			_, err := items.ParseFilterWithCost(`{"$or":[{"name":"a"},{"name":"b"}]}`, 1)
			res := answer(err)
			return res
		},
		filter.ECodeInvalidArray: func() Response {
			res := answer(filterErr(`{"name":{"$in":"a"}}`))
			return res
		},
		filter.ECodeInputTooLarge: func() Response {
			res := answer(filterErr(`{"name":"` + strings.Repeat("x", def.MaxInputSize) + `"}`))
			return res
		},
		patch.ECodeOpNotAllowed: func() Response {
			res := answer(jsonPatch(`[{"op":"remove","path":"/name"}]`))
			return res
		},
		filter.ECodeCursorTooLarge: func() Response {
			req, err := items.ParseListInput(quarry.ListInput{Sort: "name", PageSize: 1})
			require.NoError(t, err)
			plan, err := items.BuildList(req, quarry.Scope{})
			require.NoError(t, err)
			long := strings.Repeat("n", 8192)
			_, err = items.Page([]codeItem{{ID: 1, Name: long}, {ID: 2, Name: long + "z"}}, plan)
			res := answer(err)
			return res
		},
		patch.ECodeTooManyOps: func() Response {
			res := answer(jsonPatch(`[` + repeated(patch.DefaultMaxOperations+1, `{"op":"replace","path":"/name","value":"v%d"}`, ",") + `]`))
			return res
		},
		filter.ECodeInvalidListParam: func() Response {
			query, err := ParseQuery("page_size=many")
			require.NoError(t, err)
			res := served(t, routes, "GET", "", Request{Query: query})
			return res
		},
		patch.ECodeTestOpSQL: func() Response {
			res := answer(update(`[{"op":"test","path":"/name","value":"x"}]`))
			return res
		},
		patch.ECodeOpNotSQLCompilable: func() Response {
			res := answer(update(`[{"op":"move","from":"/note","path":"/name"}]`))
			return res
		},
		filter.ECodeUnknownField: func() Response {
			res := answer(filterErr(`{"colour":"red"}`))
			return res
		},
		filter.ECodeInvalidOperator: func() Response {
			res := answer(filterErr(`{"rank":{"$like":"1%"}}`))
			return res
		},
		filter.ECodeValueTypeMismatch: func() Response {
			res := answer(filterErr(`{"rank":"high"}`))
			return res
		},
		filter.ECodeDepthExceeded: func() Response {
			f := `{"name":"a"}`
			for range def.MaxDepth + 1 {
				f = `{"$and":[` + f + `]}`
			}
			res := answer(filterErr(f))
			return res
		},
		patch.ECodeInvalidPatchOp: func() Response {
			res := answer(jsonPatch(`[{"op":"upsert","path":"/name","value":"x"}]`))
			return res
		},
		patch.ECodePatchFieldNotFound: func() Response {
			res := answer(jsonPatch(`[{"op":"replace","path":"/colour","value":"x"}]`))
			return res
		},
		patch.ECodePatchValueInvalid: func() Response {
			res := answer(jsonPatch(`[{"op":"replace","path":"/name","value":5}]`))
			return res
		},
		quarry.ECodeSchemaNotFound: func() Response {
			res := served(t, schemas, "GET", "schemas/{resource}", Request{Params: []string{"gadgets"}})
			return res
		},
		filter.ECodeSortFieldNotAllowed: func() Response {
			res := answer(list(quarry.ListInput{Sort: "status"}))
			return res
		},
		filter.ECodeSortFieldLimit: func() Response {
			res := answer(list(quarry.ListInput{Sort: repeated(32, "name", ",")}))
			return res
		},
		filter.ECodeInvalidCursor: func() Response {
			// The cursor is opaque until the list is built under its keyset.
			req, err := items.ParseListInput(quarry.ListInput{Sort: "name", Cursor: "not-a-cursor"})
			require.NoError(t, err)
			_, err = items.BuildList(req, quarry.Scope{})
			res := answer(err)
			return res
		},
		filter.ECodeInvalidRelation: func() Response {
			res := answer(list(quarry.ListInput{Include: []string{"name"}}))
			return res
		},
		patch.ECodePatchPolicyForbidden: func() Response {
			res := answer(jsonPatch(`[{"op":"replace","path":"/name","value":"x"}]`, policy(patch.ForbidPaths("/name"))))
			return res
		},
		patch.ECodePatchPolicyValue: func() Response {
			res := answer(jsonPatch(`[{"op":"replace","path":"/name","value":"x"}]`,
				policy(patch.ConstrainValues("/name", patch.ValueConstraint{AllowedValues: []any{"y"}}))))
			return res
		},
		filter.ECodeInvalidJSON: func() Response {
			res := answer(filterErr(`{"name":`))
			return res
		},
		filter.ECodeInvalidEnumValue: func() Response {
			res := answer(filterErr(`{"status":"lost"}`))
			return res
		},
		filter.ECodeArrayTooLarge: func() Response {
			res := answer(filterErr(`{"name":{"$in":[` + repeated(def.MaxArraySize+1, `"v%d"`, ",") + `]}}`))
			return res
		},
		filter.ECodeMaxConditions: func() Response {
			res := answer(filterErr(`{"$or":[` + repeated(def.MaxConditions+1, `{"name":"v%d"}`, ",") + `]}`))
			return res
		},
		filter.ECodeInvalidGeoCoords: func() Response {
			res := answer(filterErr(`{"location":{"$near":{"lat":999,"lon":-74.006,"distance":"5km"}}}`))
			return res
		},
		filter.ECodeInvalidDistance: func() Response {
			res := answer(filterErr(`{"location":{"$near":{"lat":40.71,"lon":-74.00,"distance":"5parsecs"}}}`))
			return res
		},
		filter.ECodeInvalidGeoPolygon: func() Response {
			res := answer(filterErr(`{"location":{"$within":{"points":[{"lat":40.77,"lon":-73.98},{"lat":40.73,"lon":-74.02}]}}}`))
			return res
		},
		filter.ECodeGeoNotSupported: func() Response {
			// The items compile for SQLite, which has no geography.
			res := answer(build(`{"spot":{"$near":{"lat":40.71,"lon":-74.00,"distance":"5km"}}}`))
			return res
		},
		filter.ECodeInvalidUUID: func() Response {
			res := answer(filterErr(`{"owner":"not-a-uuid"}`))
			return res
		},
		patch.ECodeRelationVerbNotAllowed: func() Response {
			parsed, err := patch.NewParser(relationTestSchema(t), nil).Parse([]byte(`[{"op":"test","path":"/tags","value":["a"]}]`))
			require.NoError(t, err)
			_, err = patch.BuildPatchSQL(parsed, filter.SQLiteDialect{})
			res := answer(err)
			return res
		},
		patch.ECodeRelationValueInvalid: func() Response {
			res := answer(jsonPatch(`[{"op":"add","path":"/tags","value":[]}]`))
			return res
		},
		patch.ECodeRelationPatchTooLarge: func() Response {
			res := answer(jsonPatch(`[{"op":"add","path":"/tags","value":[` + repeated(patch.DefaultMaxRelationValues+1, "%d", ",") + `]}]`))
			return res
		},
		quarry.ECodeRequiredMember: func() Response {
			res := served(t, routes, "POST", "", Request{Media: "application/json", Body: strings.NewReader(`{"name":"a"}`)})
			return res
		},
		quarry.ECodeMemberNotWritable: func() Response {
			_, err := items.ParseCreate([]byte(`{"id":1,"owner":"00000000-0000-0000-0000-000000000001"}`))
			res := answer(err)
			return res
		},
		quarry.ECodeTooManyCreateRows: func() Response {
			_, err := items.ParseCreateBatch([]byte(`[` + repeated(quarry.DefaultMaxRows+1, `{"id":%d}`, ",") + `]`))
			res := answer(err)
			return res
		},
		quarry.ECodeDuplicateBatchRows: func() Response {
			rows, err := items.ParseCreateBatch([]byte(`[{"id":1},{"id":1}]`))
			require.NoError(t, err)
			_, err = items.BuildCreate(t.Context(), rows, quarry.Scope{})
			res := answer(err)
			return res
		},
		quarry.ECodeConflictTargetUnscoped: func() Response {
			// The key of a tenant-scoped resource keyed by id alone spans tenants.
			res := createOnConflict(t, `{"id":"a","code":"c"}`, quarry.TenantColumn("tenant_id"))
			return res
		},
		quarry.ECodeConflictTargetFilled: func() Response {
			// The database fills the key, so no row's value of it is known.
			res := createOnConflict(t, `{"code":"c"}`, quarry.DatabaseKeys())
			return res
		},
		// The codes below are raised once a store has read or written, which
		// no store here runs; the corpus raises each on every provider
		// (TestCorpus/SDKWire records them). Each is the error quarry returns.
		quarry.ECodeStoredValueDiffers: func() Response {
			judged := core.NewError(quarry.ECodeStoredValueDiffers, `member "owner" is not written by a replace, and its value is not the stored one`,
				core.WithPath("/owner"), core.WithField("owner"))
			res := answer(fmt.Errorf("quarry: items: %w", judged))
			return res
		},
		quarry.ECodeConflict: func() Response {
			res := answer(violated(&core.ConstraintError{Table: "items", Kind: core.ConstraintUnique, Key: true, Index: -1}))
			return res
		},
		quarry.ECodeTooManyRows: func() Response {
			res := answer(fmt.Errorf("quarry: items: %w", quarry.ErrTooManyRows))
			return res
		},
		quarry.ECodeReferenceViolated: func() Response {
			res := answer(violated(&core.ConstraintError{Table: "items", Kind: core.ConstraintReference, Constraint: "items_owner_fkey", Index: -1}))
			return res
		},
		quarry.ECodeCheckViolated: func() Response {
			res := answer(violated(&core.ConstraintError{Table: "items", Kind: core.ConstraintCheck, Constraint: "items_rank_check", Index: -1}))
			return res
		},
		quarry.ECodeNotFound: func() Response {
			res := answer(fmt.Errorf("quarry: items: %w", quarry.ErrNotFound))
			return res
		},
		ECodePreconditionFailed: func() Response {
			header := textproto.MIMEHeader{"If-Match": {`"stale"`}}
			res := served(t, routes, "POST", "", Request{Header: header, Media: "application/json", Body: strings.NewReader(`{"id":1}`)})
			return res
		},
		ECodePreconditionRequired: func() Response {
			res := served(t, routes, "PATCH", "{id}", Request{Params: []string{"1"}, Media: "application/merge-patch+json", Body: strings.NewReader(`{"name":"n"}`)})
			return res
		},
		ECodePreferenceRefused: func() Response {
			header := textproto.MIMEHeader{"Prefer": {"handling=strict, respond-async"}}
			res := served(t, routes, "GET", "", Request{Header: header})
			return res
		},
		quarry.ECodeUnsupportedMediaType: func() Response {
			res := served(t, routes, "POST", "", Request{Media: "text/plain", Body: strings.NewReader(`{"id":1}`)})
			return res
		},
		quarry.ECodeSchemaEncodingFailed: func() Response {
			res, err := schemaFailed(ResponseHeader{}, fmt.Errorf("encoding items: %w", quarry.ECodeSchemaEncodingFailed))
			require.Error(t, err, "the failure comes back for the binding to report")
			return res
		},
		quarry.ECodeTenantUnbound: func() Response {
			// items declares no tenancy, and the scope names a tenant.
			tenanted, err := Routes(items, func(context.Context, Request) (quarry.Scope, error) {
				scope := quarry.Scope{Tenant: "a"}
				return scope, nil
			})
			require.NoError(t, err)
			res, failure := serve(t, tenanted, "GET", "", Request{})
			require.ErrorIs(t, failure, quarry.ErrTenantUnbound, "the failure comes back for the binding to report")
			return res
		},
		quarry.ECodeSchemaViewFailed: func() Response {
			reg := quarry.NewSchemaRegistry()
			require.NoError(t, quarry.RegisterResourceViews(reg, items, func(context.Context) (*quarry.Resource[codeItem], error) {
				err := errors.New("loading the tenant's fields")
				return nil, err
			}))
			viewed, err := SchemaRoutes(reg)
			require.NoError(t, err)
			res, failure := viewed[1].Serve(t.Context(), Request{Method: "GET"})
			require.Error(t, failure, "the view's error comes back for the binding to report")
			return res
		},
	}

	for _, code := range quarry.Codes() {
		t.Run(code.String(), func(t *testing.T) {
			provoke, ok := cases[code]
			require.True(t, ok, "no request raises %s", code)
			res := provoke()
			body, ok := res.Body.(client.Error)
			require.True(t, ok, "%T is no problem", res.Body)
			assert.Equal(t, client.Code(code.String()), body.Code, body.Message)
			assert.Equal(t, Status(code), res.Status, body.Message)
			assert.Equal(t, res.Status, body.Status, "the body names its status")
		})
	}
	assert.Len(t, cases, len(quarry.Codes()), "a case for a code the catalog does not define")
}

// The catalog is the grammars' codes and those of the verbs, schema
// discovery and the protocol, and none lists a code outside it.
func TestCodes_TheGrammarsListTheCatalog(t *testing.T) {
	catalog := quarry.Codes()
	assert.True(t, slices.IsSorted(catalog))
	discovery := []quarry.Code{quarry.ECodeSchemaNotFound, quarry.ECodeSchemaEncodingFailed, quarry.ECodeSchemaViewFailed}
	create := []quarry.Code{
		quarry.ECodeRequiredMember, quarry.ECodeMemberNotWritable, quarry.ECodeTooManyCreateRows, quarry.ECodeDuplicateBatchRows,
		quarry.ECodeConflictTargetUnscoped, quarry.ECodeConflictTargetFilled,
	}
	replace := []quarry.Code{quarry.ECodeStoredValueDiffers}
	bodies := []quarry.Code{quarry.ECodeUnsupportedMediaType}
	store := []quarry.Code{quarry.ECodeConflict, quarry.ECodeTooManyRows, quarry.ECodeReferenceViolated, quarry.ECodeCheckViolated, quarry.ECodeNotFound, quarry.ECodeTenantUnbound}
	protocol := []quarry.Code{ECodePreconditionFailed, ECodePreconditionRequired, ECodePreferenceRefused}
	listed := slices.Concat(filter.Codes(), patch.Codes(), discovery, create, replace, bodies, store, protocol)
	for _, code := range listed {
		assert.Contains(t, catalog, code, "listed and not in the catalog")
	}
	for _, code := range catalog {
		assert.Contains(t, listed, code, "in the catalog and listed by nothing")
	}
}

// createOnConflict is the answer of the create route of conflict_items,
// declared with opts and served in tenant t1's scope, to body under
// on_conflict=$key and resolution=skip.
func createOnConflict(t *testing.T, body string, opts ...quarry.Option) Response {
	t.Helper()
	items, err := quarry.New[conflictItem](onSQLite, "conflict_items", opts...)
	require.NoError(t, err)
	routes, err := Routes(items, func(context.Context, Request) (quarry.Scope, error) {
		scope := quarry.Scope{Tenant: "t1"}
		return scope, nil
	})
	require.NoError(t, err)
	query := url.Values{"on_conflict": {quarry.KeyConflict}, "resolution": {"skip"}}
	req := Request{Collection: "/conflict_items", Query: query, Media: "application/json", Body: strings.NewReader(body)}
	res := served(t, routes, http.MethodPost, "", req)
	return res
}
