//go:build unit

package quarryopenapi

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/textproto"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/quarry"
	"github.com/ashtonian/pkg/quarry/client"
	"github.com/ashtonian/pkg/quarry/core"
	"github.com/ashtonian/pkg/quarry/exchange"
	"github.com/ashtonian/pkg/quarry/exchange/rowtag"
	"github.com/ashtonian/pkg/quarry/filter"
	"github.com/ashtonian/pkg/quarry/internal/providertest"
	"github.com/ashtonian/pkg/quarry/patch"
)

type parityTag struct {
	ID   int64  `json:"id"   db:"id"`
	Name string `json:"name" db:"name" quarry:"filter"`
}

// parityItem declares a member for each refusal a route reads from its
// request: a key of one integer column, a UUID, an enum, both geo
// storages, patch paths a JSON Patch moves, tests and removes, a document,
// a list only appended to, a member no column stores, and the lifecycle
// columns a tagger and a restore read.
type parityItem struct {
	ID        int64          `json:"id"       db:"id"       quarry:"filter,sort"`
	Owner     uuid.UUID      `json:"owner"    db:"owner"    quarry:"filter"`
	Name      string         `json:"name"     db:"name"     quarry:"filter,sort,patch" required:"create,replace" patch_ops:"replace,test,move"`
	Note      *string        `json:"note"     db:"note"     quarry:"patch" patch_ops:"replace,remove,move"`
	Status    string         `json:"status"   db:"status"   quarry:"filter,patch,facet" enum:"active,offline" facet:"terms:5"`
	Rank      int64          `json:"rank"     db:"rank"     quarry:"filter,sort,patch"`
	Memo      *string        `json:"memo"     db:"memo"     quarry:"patch"`
	Labels    map[string]any `json:"labels"   db:"labels"   quarry:"patch"`
	Log       []string       `json:"log"      db:"log"      quarry:"patch" patch_ops:"add"`
	Score     float64        `json:"score"    db:"-"`
	Location  map[string]any `json:"location" db:"location" quarry:"filter" filter_ops:"near,within" geo:"jsonb"`
	Spot      map[string]any `json:"spot"     db:"spot"     quarry:"filter" filter_ops:"near" geo:"geography"`
	Version   int64          `json:"version"  db:"version"`
	DeletedAt *time.Time     `json:"-"        db:"deleted_at"`
}

// parityConflictItem is the row of a create's conflict target refusals.
type parityConflictItem struct {
	ID       string `json:"id"        db:"id"        quarry:"filter,sort"`
	Code     string `json:"code"      db:"code"      quarry:"filter,patch"`
	TenantID string `json:"tenant_id" db:"tenant_id"`
}

// parityMaxRows bounds the items' multi-row writes.
const parityMaxRows = 3

// parityAPI holds the routes the parity test serves requests through, all
// compiled for SQLite on providers that run no statement.
type parityAPI struct {
	// items are every route of items, untagged, each write's body held to
	// a policy that forbids /memo and allows /status only "active".
	items []exchange.Route
	// tagged are items' routes tagged by version, each one-row write
	// requiring If-Match.
	tagged []exchange.Route
	// tenanted are items' routes under a scope naming a tenant, which
	// items, declaring no tenancy, cannot hold.
	tenanted []exchange.Route
	// schemas are the schema routes of a registry holding items, and
	// viewed those of a registry whose view function fails.
	schemas, viewed []exchange.Route
	// handBuilt are items' routes with a relation path whose hand-built
	// schema (quarry.CustomizeSchemas) allows test.
	handBuilt []exchange.Route
	// unscoped are the routes of a tenant-scoped resource keyed by id
	// alone, and filled those of one whose key the database fills.
	unscoped, filled []exchange.Route
	// refused are items' routes on a database that answers every
	// statement with the verdict given.
	refused func(verdict error) []exchange.Route
}

func newParityAPI(t *testing.T) parityAPI {
	t.Helper()
	policy, err := patch.NewPatchPolicyConstraints(patch.ForbidPaths("/memo"), patch.ConstrainValues("/status", patch.ValueConstraint{AllowedValues: []any{"active"}}))
	require.NoError(t, err)
	patchOptions := func(context.Context, exchange.Request) ([]quarry.PatchOption, error) {
		opts := []quarry.PatchOption{quarry.WithPatchConstraints(policy)}
		return opts, nil
	}
	unscopedOf := func(context.Context, exchange.Request) (quarry.Scope, error) {
		return quarry.Scope{}, nil
	}
	tenantOf := func(context.Context, exchange.Request) (quarry.Scope, error) {
		scope := quarry.Scope{Tenant: "t1"}
		return scope, nil
	}
	itemsOn := func(t *testing.T, p *quarry.Provider, opts ...quarry.ResourceOption) *quarry.Resource[parityItem] {
		t.Helper()
		tags := quarry.MustDefine[parityTag]("parity_tags")
		opts = append(opts, quarry.VersionColumn("version"), quarry.DeletedColumn("deleted_at"),
			quarry.Unique("parity_items_name", "name"), quarry.WriteLimits(quarry.Limits{MaxRows: parityMaxRows}))
		itemsDef := quarry.MustDefine[parityItem]("parity_items", opts...)
		model := quarry.MustModel(quarry.Related(itemsDef, "tags", quarry.ManyToMany(tags, quarry.Through("parity_item_tags", "item_id", "tag_id"), quarry.Writable())))
		bound, bindErr := model.Bind(p)
		require.NoError(t, bindErr)
		items := quarry.Of(bound, itemsDef)
		return items
	}
	routesOn := func(t *testing.T, items *quarry.Resource[parityItem], scopeOf exchange.ScopeFunc, opts ...exchange.Option) []exchange.Route {
		t.Helper()
		opts = append(opts, exchange.WithPatchOptions(patchOptions))
		routes, routesErr := exchange.Routes(items, scopeOf, opts...)
		require.NoError(t, routesErr)
		return routes
	}
	compiled := providertest.Compile(filter.SQLiteDialect{})
	items := itemsOn(t, compiled)
	tagger, err := rowtag.Version(items)
	require.NoError(t, err)

	links := quarry.CustomizeSchemas(func(s quarry.Schemas) error {
		rel := &core.RelationSchema{Kind: core.ManyToMany, JoinTable: "parity_item_tags", SourceColumns: []string{"item_id"}, TargetColumns: []string{"tag_id"}}
		ps := &patch.PathSchema{AllowedOps: []patch.PatchOp{patch.PatchOpReplace, patch.PatchOpTest}, DataType: core.FieldTypeArray, Relation: rel}
		err := s.Patch.AddPath("/links", ps)
		return err
	})
	handBuilt := itemsOn(t, compiled, links)

	reg := quarry.NewSchemaRegistry()
	require.NoError(t, quarry.RegisterResource(reg, items))
	schemas, err := exchange.SchemaRoutes(reg)
	require.NoError(t, err)
	failing := quarry.NewSchemaRegistry()
	require.NoError(t, quarry.RegisterResourceViews(failing, items, func(context.Context) (*quarry.Resource[parityItem], error) {
		viewErr := errors.New("loading the tenant's fields")
		return nil, viewErr
	}))
	viewed, err := exchange.SchemaRoutes(failing)
	require.NoError(t, err)

	unscopedItems, err := quarry.New[parityConflictItem](compiled, "parity_conflicts", quarry.TenantColumn("tenant_id"))
	require.NoError(t, err)
	unscoped, err := exchange.Routes(unscopedItems, tenantOf)
	require.NoError(t, err)
	filledItems, err := quarry.New[parityConflictItem](compiled, "parity_filled", quarry.DatabaseKeys())
	require.NoError(t, err)
	filled, err := exchange.Routes(filledItems, unscopedOf)
	require.NoError(t, err)

	api := parityAPI{
		items:     routesOn(t, items, unscopedOf),
		tagged:    routesOn(t, items, unscopedOf, exchange.WithTagger[parityItem](tagger), exchange.RequirePreconditions()),
		tenanted:  routesOn(t, items, tenantOf),
		schemas:   schemas,
		viewed:    viewed,
		handBuilt: routesOn(t, handBuilt, unscopedOf),
		unscoped:  unscoped,
		filled:    filled,
		refused: func(verdict error) []exchange.Route {
			refusing := itemsOn(t, providertest.Refusing(filter.SQLiteDialect{}, verdict))
			routes := routesOn(t, refusing, unscopedOf)
			return routes
		},
	}
	return api
}

// call is one request to the route of method and path.
type call struct {
	method, path string
	params       []string
	query        string
	header       map[string]string
	media, body  string
}

func (c call) request(t *testing.T) exchange.Request {
	t.Helper()
	query, err := exchange.ParseQuery(c.query)
	require.NoError(t, err, c.query)
	header := textproto.MIMEHeader{}
	for name, value := range c.header {
		header.Set(name, value)
	}
	req := exchange.Request{Method: c.method, Collection: "/items", Params: c.params, Query: query, Header: header, Media: c.media}
	if c.body != "" {
		req.Body = strings.NewReader(c.body)
	}
	return req
}

// The requests each kind of route is served: a list's query string, a
// query's body, a one-row write's path and body.
func listCall(query string) call {
	listed := call{method: "GET", path: "", query: query}
	return listed
}

func queryCall(body string) call {
	queried := call{method: "POST", path: pathQuery, media: "application/json", body: body}
	return queried
}

func itemCall(method, id string) call {
	item := call{method: method, path: "{id}", params: []string{id}}
	return item
}

func withBody(c call, media, body string) call {
	c.media, c.body = media, body
	return c
}

func withHeader(c call, name, value string) call {
	c.header = map[string]string{name: value}
	return c
}

func withQuery(c call, query string) call {
	c.query = query
	return c
}

// strictPrefer asks for a preference no route applies, strictly.
const strictPrefer = "handling=strict, respond-async"

// raised is a code a route of one kind answers: served through the route
// call names, or stated with why no request here provokes it (unserved),
// such as a code a route raises only once it has read rows, which no
// database here holds.
type raised struct {
	code core.Code
	on   []exchange.Route
	call call
	// kind and unserved state a code no request here provokes.
	kind     routeKind
	unserved string
}

func repeat(n int, item, sep string) string {
	parts := make([]string, n)
	for i := range parts {
		parts[i] = strings.ReplaceAll(item, "%d", fmt.Sprint(i))
	}
	joined := strings.Join(parts, sep)
	return joined
}

// filterRefusals are a filter document for each code the filter grammar
// raises from the filter alone.
func filterRefusals() map[core.Code]string {
	def := core.DefaultConfig()
	deep := `{"name":"a"}`
	for range def.MaxDepth + 1 {
		deep = `{"$and":[` + deep + `]}`
	}
	refusals := map[core.Code]string{
		filter.ECodeQueryTooExpensive: `{"$or":[` + repeat(def.MaxConditions, `{"name":{"$ilike":"%d%"}}`, ",") + `]}`,
		filter.ECodeInvalidArray:      `{"name":{"$in":"a"}}`,
		filter.ECodeUnknownField:      `{"colour":"red"}`,
		filter.ECodeInvalidOperator:   `{"rank":{"$like":"1%"}}`,
		filter.ECodeValueTypeMismatch: `{"rank":"high"}`,
		filter.ECodeDepthExceeded:     deep,
		filter.ECodeInvalidEnumValue:  `{"status":"lost"}`,
		filter.ECodeArrayTooLarge:     `{"name":{"$in":[` + repeat(def.MaxArraySize+1, `"v%d"`, ",") + `]}}`,
		filter.ECodeMaxConditions:     `{"$or":[` + repeat(def.MaxConditions+1, `{"name":"v%d"}`, ",") + `]}`,
		filter.ECodeInvalidGeoCoords:  `{"location":{"$near":{"lat":999,"lon":-74.006,"distance":"5km"}}}`,
		filter.ECodeInvalidDistance:   `{"location":{"$near":{"lat":40.71,"lon":-74.00,"distance":"5parsecs"}}}`,
		filter.ECodeInvalidGeoPolygon: `{"location":{"$within":{"points":[{"lat":40.77,"lon":-73.98},{"lat":40.73,"lon":-74.02}]}}}`,
		// The items compile for SQLite, which has no geography.
		filter.ECodeGeoNotSupported: `{"spot":{"$near":{"lat":40.71,"lon":-74.00,"distance":"5km"}}}`,
		filter.ECodeInvalidUUID:     `{"owner":"not-a-uuid"}`,
	}
	return refusals
}

// listRefusals are what the list and query routes raise: each filter
// refusal, in the query string's filter or the body's, and the other list
// parameters' refusals in each transport.
func listRefusals(api parityAPI) []raised {
	def := core.DefaultConfig()
	var out []raised
	for code, f := range filterRefusals() {
		out = append(out,
			raised{code: code, on: api.items, call: listCall("filter=" + url.QueryEscape(f))},
			raised{code: code, on: api.items, call: queryCall(`{"filter":` + f + `}`)},
		)
	}
	sortLimit := repeat(32, "name", ",")
	out = append(out,
		raised{code: exchange.ECodePreferenceRefused, on: api.items, call: withHeader(listCall(""), "Prefer", strictPrefer)},
		raised{code: exchange.ECodePreferenceRefused, on: api.items, call: withHeader(queryCall(`{}`), "Prefer", strictPrefer)},
		raised{code: filter.ECodeInvalidListParam, on: api.items, call: listCall("page_size=many")},
		raised{code: filter.ECodeInvalidListParam, on: api.items, call: withQuery(queryCall(`{}`), "page_size=1")},
		raised{code: quarry.ECodeTenantUnbound, on: api.tenanted, call: listCall("")},
		raised{code: quarry.ECodeTenantUnbound, on: api.tenanted, call: queryCall(`{}`)},
		raised{code: filter.ECodeInputTooLarge, on: api.items, call: listCall("filter=" + url.QueryEscape(`{"name":"`+strings.Repeat("x", def.MaxInputSize)+`"}`))},
		raised{code: filter.ECodeInputTooLarge, on: api.items, call: queryCall(`{"filter":{"name":"` + strings.Repeat("x", 2*def.MaxInputSize) + `"}}`)},
		raised{code: filter.ECodeInvalidJSON, on: api.items, call: listCall("filter=" + url.QueryEscape(`{"name":`))},
		raised{code: filter.ECodeInvalidJSON, on: api.items, call: queryCall(`{"filter":`)},
		raised{code: filter.ECodeSortFieldNotAllowed, on: api.items, call: listCall("sort=status")},
		raised{code: filter.ECodeSortFieldNotAllowed, on: api.items, call: queryCall(`{"sort":"status"}`)},
		raised{code: filter.ECodeSortFieldLimit, on: api.items, call: listCall("sort=" + sortLimit)},
		raised{code: filter.ECodeSortFieldLimit, on: api.items, call: queryCall(`{"sort":"` + sortLimit + `"}`)},
		raised{code: filter.ECodeInvalidCursor, on: api.items, call: listCall("sort=name&cursor=not-a-cursor")},
		raised{code: filter.ECodeInvalidCursor, on: api.items, call: queryCall(`{"sort":"name","cursor":"not-a-cursor"}`)},
		raised{code: filter.ECodeInvalidRelation, on: api.items, call: listCall("include=name")},
		raised{code: filter.ECodeInvalidRelation, on: api.items, call: queryCall(`{"include":["name"]}`)},
		raised{code: quarry.ECodeUnsupportedMediaType, on: api.items, call: withBody(queryCall(""), "text/plain", `{}`)},
	)
	for _, c := range out {
		if c.call.method == "POST" && c.call.path == pathQuery {
			c.call.method = "QUERY"
			c.call.path = ""
			out = append(out, c)
		}
	}
	for _, kind := range []routeKind{kindList, kindQuery, kindHTTPQuery} {
		out = append(out,
			raised{code: exchange.ECodePreconditionFailed, kind: kind, unserved: "a list's If-Match is held to the page it read"},
			raised{code: filter.ECodeCursorTooLarge, kind: kind, unserved: "the next page's cursor is built from the last row read"},
		)
	}
	return out
}

// The verdicts a database gives a write, each matched to its code.
func constraintVerdicts() map[core.Code]error {
	verdicts := map[core.Code]error{
		quarry.ECodeConflict:          &core.ConstraintError{Table: "parity_items", Kind: core.ConstraintUnique, Key: true, Index: -1},
		quarry.ECodeReferenceViolated: &core.ConstraintError{Table: "parity_items", Kind: core.ConstraintReference, Constraint: "parity_items_owner_fkey", Index: -1},
		quarry.ECodeCheckViolated:     &core.ConstraintError{Table: "parity_items", Kind: core.ConstraintCheck, Constraint: "parity_items_rank_check", Index: -1},
	}
	return verdicts
}

// tooManyTags is a tags member past the relation's bound.
func tooManyTags() string {
	tags := "[" + repeat(patch.DefaultMaxRelationValues+1, "%d", ",") + "]"
	return tags
}

// documentRefusals are what a create's or a replace's document raises,
// each sent as c sends a body; members are what every valid document of c
// holds but its status.
func documentRefusals(api parityAPI, c call, members string) []raised {
	def := core.DefaultConfig()
	sent := func(more string) call {
		bodied := withBody(c, mediaJSON, "{"+members+","+more+"}")
		return bodied
	}
	valid := sent(`"status":"active"`)
	out := []raised{
		{code: exchange.ECodePreferenceRefused, on: api.items, call: withHeader(valid, "Prefer", strictPrefer)},
		{code: quarry.ECodeTenantUnbound, on: api.tenanted, call: valid},
		{code: patch.ECodeInputTooLarge, on: api.items, call: sent(`"note":"` + strings.Repeat("x", def.MaxInputSize) + `"`)},
		{code: patch.ECodePatchFieldNotFound, on: api.items, call: sent(`"status":"active","colour":"x"`)},
		{code: patch.ECodePatchValueInvalid, on: api.items, call: sent(`"status":"active","note":5`)},
		{code: patch.ECodePatchPolicyForbidden, on: api.items, call: sent(`"status":"active","memo":"x"`)},
		{code: patch.ECodePatchPolicyValue, on: api.items, call: sent(`"status":"offline"`)},
		{code: patch.ECodeInvalidJSON, on: api.items, call: withBody(c, mediaJSON, `{`)},
		{code: quarry.ECodeUnsupportedMediaType, on: api.items, call: withBody(c, "text/plain", "{"+members+`,"status":"active"}`)},
		{code: patch.ECodeRelationValueInvalid, on: api.items, call: sent(`"status":"active","tags":[null]`)},
		{code: patch.ECodeRelationPatchTooLarge, on: api.items, call: sent(`"status":"active","tags":` + tooManyTags())},
		{code: quarry.ECodeRequiredMember, on: api.items, call: withBody(c, mediaJSON, `{"id":1,"status":"active"}`)},
		{code: quarry.ECodeMemberNotWritable, on: api.items, call: sent(`"status":"active","score":1`)},
	}
	for code, verdict := range constraintVerdicts() {
		out = append(out, raised{code: code, on: api.refused(verdict), call: valid})
	}
	return out
}

// patchRefusals are what a patch body raises, each refused body sent as c
// sends a body.
func patchRefusals(api parityAPI, c call) []raised {
	def := core.DefaultConfig()
	merge := func(body string) call {
		bodied := withBody(c, mediaMergePatch, body)
		return bodied
	}
	jsonPatch := func(body string) call {
		bodied := withBody(c, mediaJSONPatch, body)
		return bodied
	}
	valid := merge(`{"name":"n"}`)
	out := []raised{
		{code: exchange.ECodePreferenceRefused, on: api.items, call: withHeader(valid, "Prefer", strictPrefer)},
		{code: quarry.ECodeTenantUnbound, on: api.tenanted, call: valid},
		{code: patch.ECodeInputTooLarge, on: api.items, call: merge(`{"name":"` + strings.Repeat("x", def.MaxInputSize) + `"}`)},
		{code: patch.ECodeOpNotAllowed, on: api.items, call: jsonPatch(`[{"op":"remove","path":"/name"}]`)},
		{code: patch.ECodePathTooDeep, on: api.items, call: jsonPatch(`[{"op":"replace","path":"/` + repeat(def.MaxDepth+2, "a", "/") + `","value":1}]`)},
		{code: patch.ECodeTooManyOps, on: api.items, call: jsonPatch(`[` + repeat(patch.DefaultMaxOperations+1, `{"op":"replace","path":"/name","value":"v%d"}`, ",") + `]`)},
		{code: patch.ECodeTooManyOps, on: api.items, call: merge(`{"labels":{` + repeat(patch.DefaultMaxOperations+1, `"m%d":{"a":1}`, ",") + `}}`)},
		{code: patch.ECodeInvalidPatchOp, on: api.items, call: jsonPatch(`[{"op":"upsert","path":"/name","value":"x"}]`)},
		{code: patch.ECodePatchFieldNotFound, on: api.items, call: jsonPatch(`[{"op":"replace","path":"/colour","value":"x"}]`)},
		{code: patch.ECodePatchValueInvalid, on: api.items, call: jsonPatch(`[{"op":"replace","path":"/name","value":5}]`)},
		{code: patch.ECodePatchPolicyForbidden, on: api.items, call: merge(`{"memo":"x"}`)},
		{code: patch.ECodePatchPolicyValue, on: api.items, call: merge(`{"status":"offline"}`)},
		{code: patch.ECodeInvalidJSON, on: api.items, call: merge(`{`)},
		{code: quarry.ECodeUnsupportedMediaType, on: api.items, call: withBody(c, "text/plain", `{"name":"n"}`)},
		{code: patch.ECodeRelationValueInvalid, on: api.items, call: jsonPatch(`[{"op":"add","path":"/tags","value":[]}]`)},
		{code: patch.ECodeRelationPatchTooLarge, on: api.items, call: jsonPatch(`[{"op":"add","path":"/tags","value":` + tooManyTags() + `}]`)},
		{code: patch.ECodeTestOpSQL, on: api.items, call: jsonPatch(`[{"op":"test","path":"/name","value":"x"}]`)},
		{code: patch.ECodeOpNotSQLCompilable, on: api.items, call: jsonPatch(`[{"op":"move","from":"/note","path":"/name"}]`)},
		{code: patch.ECodeRelationVerbNotAllowed, on: api.handBuilt, call: jsonPatch(`[{"op":"test","path":"/links","value":[1]}]`)},
	}
	for code, verdict := range constraintVerdicts() {
		out = append(out, raised{code: code, on: api.refused(verdict), call: valid})
	}
	return out
}

// writeRefusals are what the write routes raise.
func writeRefusals(api parityAPI) []raised {
	create := call{method: "POST", path: ""}
	createMembers := `"id":1,"name":"a"`
	validCreate := `{"id":1,"name":"a"}`
	created := func(body string) call {
		bodied := withBody(create, mediaJSON, body)
		return bodied
	}
	replace := itemCall("PUT", "1")
	replaceMembers := `"id":1,"name":"a","rank":1`
	validReplace := `{"id":1,"name":"a","rank":1,"status":"active"}`
	updateOne := itemCall("PATCH", "1")
	updateMany := call{method: "PATCH", path: "", query: "id[]=1"}
	tooMany := repeat(parityMaxRows+1, "id[]=%d", "&")
	deleteOne := itemCall("DELETE", "1")
	deleteMany := call{method: "DELETE", path: "", query: "id[]=1"}
	restore := call{method: "POST", path: "{id}" + pathRestore, params: []string{"1"}}
	verdicts := constraintVerdicts()
	unique := verdicts[quarry.ECodeConflict]
	reference := verdicts[quarry.ECodeReferenceViolated]
	check := verdicts[quarry.ECodeCheckViolated]

	// A create writes each member whole, so a document is bounded by its
	// depth, as a replace's is.
	deep := `1`
	for range core.DefaultConfig().MaxDocumentDepth + 1 {
		deep = `{"a":` + deep + `}`
	}
	out := documentRefusals(api, create, createMembers)
	out = append(out,
		raised{code: patch.ECodePathTooDeep, on: api.items, call: created(`{"id":1,"name":"a","labels":` + deep + `}`)},
		raised{code: filter.ECodeInvalidListParam, on: api.items, call: withQuery(created(validCreate), "x=1")},
		raised{code: exchange.ECodePreconditionFailed, on: api.items, call: withHeader(created(validCreate), "If-None-Match", "*")},
		raised{code: quarry.ECodeTooManyCreateRows, on: api.items, call: created(`[` + repeat(parityMaxRows+1, `{"id":%d,"name":"a%d"}`, ",") + `]`)},
		raised{code: quarry.ECodeDuplicateBatchRows, on: api.items, call: created(`[{"id":1,"name":"a"},{"id":1,"name":"b"}]`)},
		raised{code: quarry.ECodeConflictTargetUnscoped, on: api.unscoped, call: withQuery(created(`{"id":"a","code":"c"}`), "on_conflict=$key&resolution=skip")},
		raised{code: quarry.ECodeConflictTargetFilled, on: api.filled, call: withQuery(created(`{"code":"c"}`), "on_conflict=$key&resolution=skip")},
	)

	out = append(out, documentRefusals(api, replace, replaceMembers)...)
	out = append(out,
		raised{code: filter.ECodeInvalidListParam, on: api.items, call: withQuery(withBody(replace, mediaJSON, validReplace), "x=1")},
		raised{code: quarry.ECodeNotFound, on: api.items, call: withBody(itemCall("PUT", "abc"), mediaJSON, validReplace)},
		raised{code: exchange.ECodePreconditionRequired, on: api.tagged, call: withBody(replace, mediaJSON, validReplace)},
		raised{code: exchange.ECodePreconditionFailed, kind: kindReplace, unserved: "a one-row write's If-Match is held to the row it read"},
		raised{code: quarry.ECodeStoredValueDiffers, kind: kindReplace, unserved: "a member the replace does not write is held to the value read"},
		raised{code: patch.ECodeOpNotAllowed, kind: kindReplace, unserved: "a null member clears the value read only where its operations allow remove"},
	)

	out = append(out, patchRefusals(api, updateOne)...)
	out = append(out,
		raised{code: filter.ECodeInvalidListParam, on: api.items, call: withQuery(withBody(updateOne, mediaMergePatch, `{"name":"n"}`), "x=1")},
		raised{code: quarry.ECodeNotFound, on: api.items, call: withBody(itemCall("PATCH", "abc"), mediaMergePatch, `{"name":"n"}`)},
		raised{code: exchange.ECodePreconditionRequired, on: api.tagged, call: withBody(updateOne, mediaMergePatch, `{"name":"n"}`)},
		raised{code: exchange.ECodePreconditionFailed, kind: kindUpdateOne, unserved: "a one-row write's If-Match is held to the row it read"},
	)

	out = append(out, patchRefusals(api, updateMany)...)
	out = append(out,
		raised{code: filter.ECodeInvalidListParam, on: api.items, call: withQuery(withBody(updateMany, mediaMergePatch, `{"name":"n"}`), "")},
		raised{code: exchange.ECodePreconditionFailed, on: api.items, call: withHeader(withBody(updateMany, mediaMergePatch, `{"name":"n"}`), "If-None-Match", "*")},
		raised{code: quarry.ECodeTooManyRows, on: api.items, call: withQuery(withBody(updateMany, mediaMergePatch, `{"name":"n"}`), tooMany)},
	)

	out = append(out,
		raised{code: exchange.ECodePreferenceRefused, on: api.items, call: withHeader(deleteOne, "Prefer", strictPrefer)},
		raised{code: filter.ECodeInvalidListParam, on: api.items, call: withQuery(deleteOne, "x=1")},
		raised{code: quarry.ECodeTenantUnbound, on: api.tenanted, call: deleteOne},
		raised{code: quarry.ECodeNotFound, on: api.items, call: itemCall("DELETE", "abc")},
		raised{code: quarry.ECodeReferenceViolated, on: api.refused(reference), call: deleteOne},
		raised{code: exchange.ECodePreconditionRequired, on: api.tagged, call: deleteOne},
		raised{code: exchange.ECodePreconditionFailed, kind: kindDeleteOne, unserved: "a one-row write's If-Match is held to the row it read"},

		raised{code: exchange.ECodePreferenceRefused, on: api.items, call: withHeader(deleteMany, "Prefer", strictPrefer)},
		raised{code: filter.ECodeInvalidListParam, on: api.items, call: withQuery(deleteMany, "")},
		raised{code: exchange.ECodePreconditionFailed, on: api.items, call: withHeader(deleteMany, "If-None-Match", "*")},
		raised{code: quarry.ECodeTenantUnbound, on: api.tenanted, call: deleteMany},
		raised{code: quarry.ECodeTooManyRows, on: api.items, call: withQuery(deleteMany, tooMany)},
		raised{code: quarry.ECodeReferenceViolated, on: api.refused(reference), call: deleteMany},

		raised{code: exchange.ECodePreferenceRefused, on: api.items, call: withHeader(restore, "Prefer", strictPrefer)},
		raised{code: filter.ECodeInvalidListParam, on: api.items, call: withQuery(restore, "x=1")},
		raised{code: quarry.ECodeTenantUnbound, on: api.tenanted, call: restore},
		raised{code: quarry.ECodeNotFound, on: api.items, call: call{method: "POST", path: "{id}" + pathRestore, params: []string{"abc"}}},
		raised{code: quarry.ECodeConflict, on: api.refused(unique), call: restore},
		raised{code: quarry.ECodeCheckViolated, on: api.refused(check), call: restore},
		raised{code: exchange.ECodePreconditionFailed, kind: kindRestore, unserved: "a restore's If-Match holds only when the row it reads exists"},
	)
	return out
}

// readRefusals are what the get and schema routes raise.
func readRefusals(api parityAPI) []raised {
	get := itemCall("GET", "1")
	schema := call{method: "GET", path: pathSchema, params: []string{"parity_items"}}
	schemas := call{method: "GET", path: pathSchemas}
	unencodable := "a document that does not encode: every document built from a declaration encodes, so only a defect in quarry reaches it"
	out := []raised{
		{code: exchange.ECodePreferenceRefused, on: api.items, call: withHeader(get, "Prefer", strictPrefer)},
		{code: filter.ECodeInvalidListParam, on: api.items, call: withQuery(get, "page_size=1")},
		{code: quarry.ECodeTenantUnbound, on: api.tenanted, call: get},
		{code: quarry.ECodeNotFound, on: api.items, call: itemCall("GET", "abc")},
		{code: filter.ECodeUnknownField, on: api.items, call: withQuery(get, "fields=colour")},
		{code: filter.ECodeInvalidRelation, on: api.items, call: withQuery(get, "include=name")},
		{code: exchange.ECodePreconditionFailed, kind: kindGet, unserved: "a get's If-Match is held to the row it read"},

		{code: exchange.ECodePreferenceRefused, on: api.schemas, call: withHeader(schema, "Prefer", strictPrefer)},
		{code: filter.ECodeInvalidListParam, on: api.schemas, call: withHeader(schema, "If-Match", "unquoted")},
		{code: exchange.ECodePreconditionFailed, on: api.schemas, call: withHeader(schema, "If-Match", `"stale"`)},
		{code: quarry.ECodeSchemaNotFound, on: api.schemas, call: call{method: "GET", path: pathSchema, params: []string{"gadgets"}}},
		{code: quarry.ECodeSchemaViewFailed, on: api.viewed, call: schema},
		{code: quarry.ECodeSchemaEncodingFailed, kind: kindSchema, unserved: unencodable},

		{code: exchange.ECodePreferenceRefused, on: api.schemas, call: withHeader(schemas, "Prefer", strictPrefer)},
		{code: quarry.ECodeSchemaViewFailed, on: api.viewed, call: schemas},
		{code: quarry.ECodeSchemaEncodingFailed, kind: kindSchemas, unserved: unencodable},
	}
	return out
}

func TestRouteKinds_DocumentEveryCodeTheirRoutesRaise(t *testing.T) {
	api := newParityAPI(t)
	cases := slices.Concat(listRefusals(api), readRefusals(api), writeRefusals(api))

	provoked := make(map[routeKind][]core.Code)
	requires := make(map[routeKind]bool)
	for _, c := range cases {
		if c.unserved != "" {
			assert.Contains(t, c.kind.codes(true), c.code, "%s %s: %s", c.kind.verb(), c.code, c.unserved)
			provoked[c.kind] = append(provoked[c.kind], c.code)
			continue
		}
		at := slices.IndexFunc(c.on, func(r exchange.Route) bool {
			matched := r.Method == c.call.method && r.Path == c.call.path
			return matched
		})
		require.GreaterOrEqual(t, at, 0, "no route %s %q", c.call.method, c.call.path)
		route := c.on[at]
		kind, err := resourceKind(route)
		if err != nil {
			kind, err = schemaKind(route)
		}
		require.NoError(t, err)
		// A coded server failure answers with its problem and reports an
		// error; any other error is a request no refusal answered.
		res, serveErr := route.Serve(t.Context(), c.call.request(t))
		body, ok := res.Body.(client.Error)
		answered := assert.True(t, ok, "%s %s: answered %d, no problem: %v", kind.verb(), c.code, res.Status, serveErr)
		if !answered {
			continue
		}
		assert.Equal(t, client.Code(c.code), body.Code, "%s %s %s: %s", kind.verb(), c.call.method, c.call.query, body.Message)
		assert.Contains(t, kind.codes(route.RequiresPrecondition), c.code, "%s answers %s, which its operation does not list", kind.verb(), c.code)
		provoked[kind] = append(provoked[kind], c.code)
		requires[kind] = requires[kind] || route.RequiresPrecondition
	}
	every := []routeKind{
		kindList, kindQuery, kindHTTPQuery, kindGet, kindCreate, kindReplace, kindUpdateOne, kindUpdateMany,
		kindDeleteOne, kindDeleteMany, kindRestore, kindSchema, kindSchemas,
	}
	assert.Equal(t, every, slices.Sorted(maps.Keys(provoked)), "every kind of route is served its refusals")
	for _, kind := range every {
		got := sortedCodes(provoked[kind])
		assert.Equal(t, kind.codes(requires[kind]), got, "%s lists exactly the codes its routes answer", kind.verb())
	}
}
