//go:build unit

package quarry_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"maps"
	"net/url"
	"os"
	"slices"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/quarry"
	"github.com/ashtonian/pkg/quarry/core"
	"github.com/ashtonian/pkg/quarry/filter"
	"github.com/ashtonian/pkg/quarry/internal/quarrytest"
	"github.com/ashtonian/pkg/quarry/patch"
)

func TestSchemaRegistry_Register(t *testing.T) {
	reg := quarry.NewSchemaRegistry()
	quarry.MustRegister[TestDevice](reg)

	fs, ok := reg.FilterSchema("test_devices")
	if !ok {
		t.Fatal("expected filter schema")
	}
	_, found := fs.Fields["status"]
	if !found {
		t.Error("expected status field")
	}

	ps, ok := reg.PatchSchema("test_devices")
	if !ok {
		t.Fatal("expected patch schema")
	}
	_, ok = ps.Path("/name")
	if !ok {
		t.Error("expected /name path")
	}
}

// TestResourceNamesSorted verifies the registry returns resource names in
// a deterministic (sorted) order rather than Go's random map-iteration order,
// so a schema-index API listing is stable.
func TestResourceNamesSorted(t *testing.T) {
	type Zebra struct {
		Name string `json:"name" quarry:"filter" filter_ops:"eq"`
	}
	type Alpha struct {
		Name string `json:"name" quarry:"filter" filter_ops:"eq"`
	}
	type Mango struct {
		Name string `json:"name" quarry:"filter" filter_ops:"eq"`
	}
	type Delta struct {
		Name string `json:"name" quarry:"filter" filter_ops:"eq"`
	}
	reg := quarry.NewSchemaRegistry()
	quarry.MustRegister[Zebra](reg)
	quarry.MustRegister[Alpha](reg)
	quarry.MustRegister[Mango](reg)
	quarry.MustRegister[Delta](reg)
	names := reg.ResourceNames()
	if !slices.IsSorted(names) {
		t.Errorf("ResourceNames not sorted: %v", names)
	}
}

func TestSchemaRegistry_SchemaFor(t *testing.T) {
	type Product struct {
		Name     string `json:"name"     quarry:"filter,patch,search" filter_ops:"eq" patch_ops:"replace" label:"Name"`
		Category string `json:"category" quarry:"filter,facet" filter_ops:"eq" facet:"terms" enum:"a,b"`
	}

	reg := quarry.NewSchemaRegistry()
	quarry.MustRegister[Product](reg)

	resp := reg.SchemaFor("products")
	if resp == nil {
		t.Fatal("expected schema")
	}
	if resp.Filter == nil {
		t.Error("expected filter")
	}
	if resp.Patch == nil {
		t.Error("expected patch")
	}
	if resp.Search == nil {
		t.Error("expected search")
	}
	if resp.Filter.Fields["name"].Label != "Name" {
		t.Error("expected label")
	}
	if !resp.Filter.Fields["category"].Facetable {
		t.Error("expected facetable")
	}
}

func TestSchemaRegistry_NotFound(t *testing.T) {
	reg := quarry.NewSchemaRegistry()
	schemaFor := reg.SchemaFor("nope")
	if schemaFor != nil {
		t.Error("expected nil for unregistered resource")
	}
}

// A schema registered without a resource gives each field the verbs its
// tag word lets a client write it with, and the create and replace bodies
// those fields make.
func TestSchemaRegistry_WritableFromTags(t *testing.T) {
	type Entity struct {
		ID    string `json:"id"    quarry:"filter"`
		Name  string `json:"name"  quarry:"filter,patch,required"`
		Kind  string `json:"kind"  quarry:"filter,create"`
		Token string `json:"token" quarry:"filter,server"`
	}
	reg := quarry.NewSchemaRegistry(core.WithSQLTableName("entities"))
	quarry.MustRegister[Entity](reg)
	resp := reg.SchemaFor("entities")
	require.NotNil(t, resp)
	fields := resp.Filter.Fields
	assert.Empty(t, fields["id"].Writable, "an untagged field")
	assert.Equal(t, []quarry.Operation{quarry.OperationCreate, quarry.OperationReplace, quarry.OperationUpdate}, fields["name"].Writable)
	assert.Equal(t, []quarry.Operation{quarry.OperationCreate}, fields["kind"].Writable)
	assert.Empty(t, fields["token"].Writable, "a field only the server writes")

	require.NotNil(t, resp.Create)
	assert.ElementsMatch(t, []string{"name", "kind"}, slices.Collect(maps.Keys(resp.Create.Fields)))
	assert.True(t, resp.Create.Fields["name"].Required)
	assert.False(t, resp.Create.Fields["kind"].Required)
	require.NotNil(t, resp.Replace)
	assert.ElementsMatch(t, []string{"name"}, slices.Collect(maps.Keys(resp.Replace.Fields)))
	assert.Empty(t, resp.Operations, "a schema without a resource states no operations")
	assert.Empty(t, resp.KeySource)
}

// A resource that writes no member still serves a replace, which holds
// each member a response carries: its schema document states them, as the
// parser accepts them, and a schema without a resource holds none.
func TestSchemaRegistry_StatesWhatAReplaceWritingNothingHolds(t *testing.T) {
	type Owner struct {
		ID   string `json:"id"   db:"id"   quarry:"filter,sort"`
		Name string `json:"name" db:"name" quarry:"filter,sort"`
	}
	res := quarry.MustNew[Owner](onSQLite, "owners", quarry.PrimaryKey("id", "name"))
	reg := quarry.NewSchemaRegistry()
	require.NoError(t, quarry.RegisterResource(reg, res))
	resp := reg.SchemaFor("owners")
	require.NotNil(t, resp.Replace)
	assert.Empty(t, resp.Replace.Fields)
	assert.Equal(t, []string{"id", "name"}, resp.Replace.Held)
	for _, body := range []string{`{}`, `{"id":"a"}`, `{"id":"a","name":"b"}`} {
		_, err := res.ParseReplace([]byte(body))
		require.NoError(t, err, body)
	}
	_, err := res.ParseReplace([]byte(`{"other":1}`))
	require.Error(t, err, "a member the section neither writes, refuses nor holds")

	type Bare struct {
		ID string `json:"id" quarry:"filter"`
	}
	bare := quarry.NewSchemaRegistry(core.WithSQLTableName("bare"))
	quarry.MustRegister[Bare](bare)
	assert.Nil(t, bare.SchemaFor("bare").Replace)
}

// A resource whose server fills every column writes no member at a
// create, and refuses each a response carries: its schema document states
// them, as the parser refuses them.
func TestSchemaRegistry_StatesWhatACreateWritingNothingRefuses(t *testing.T) {
	type Stamp struct {
		ID   int64  `json:"id"   db:"id"   quarry:"filter,sort"`
		Note string `json:"note" db:"note"`
	}
	res := quarry.MustNew[Stamp](onSQLite, "stamps", quarry.DatabaseKeys(), quarry.DatabaseDefault("note"))
	reg := quarry.NewSchemaRegistry()
	require.NoError(t, quarry.RegisterResource(reg, res))
	resp := reg.SchemaFor("stamps")
	require.NotNil(t, resp.Create)
	assert.Empty(t, resp.Create.Fields)
	assert.Equal(t, []string{"id", "note"}, resp.Create.Refused)
	_, err := res.ParseCreate([]byte(`{}`))
	require.NoError(t, err)
	for _, member := range resp.Create.Refused {
		_, err := res.ParseCreate([]byte(`{"` + member + `":1}`))
		requireFieldCode(t, err, quarry.ECodeMemberNotWritable, member)
	}
}

func TestSchemaRegistrySnapshotOwnership(t *testing.T) {
	r := quarry.NewSchemaRegistry(core.WithSQLTableName("items"))
	quarry.MustRegister[registrySnapshotEntity](r)
	response := r.SchemaFor("items")
	response.Filter.Fields["name"].Operators[0] = filter.OpNe
	response.Filter.Fields["name"].EnumValues[0] = "changed"
	response.Patch.Paths["/name"].AllowedOps[0] = patch.PatchOpRemove
	got := r.SchemaFor("items")
	if got.Filter.Fields["name"].Operators[0] != filter.OpEq || got.Filter.Fields["name"].EnumValues[0] != "a" || got.Patch.Paths["/name"].AllowedOps[0] != patch.PatchOpReplace {
		t.Fatal("editing a discovery response changed registered validation metadata")
	}
}

// A name is registered once: a second registration under it, by type or by
// resource, is refused and leaves the first as it was.
func TestSchemaRegistry_RefusesATakenName(t *testing.T) {
	type plain struct {
		ID   string `json:"id"   db:"id"`
		Name string `json:"name" db:"name" quarry:"filter,patch"`
	}
	r := quarry.NewSchemaRegistry(core.WithSQLTableName("items"))
	quarry.MustRegister[registrySnapshotEntity](r)
	require.ErrorIs(t, quarry.Register[plain](r), quarry.ErrRegistered)
	items, err := quarry.New[plain](onSQLite, "items")
	require.NoError(t, err)
	err = quarry.RegisterResource(r, items)
	require.ErrorIs(t, err, quarry.ErrRegistered)
	require.EqualError(t, err, "quarry: items: already registered")
	require.Error(t, quarry.Register[int](r))

	got := r.SchemaFor("items")
	require.NotNil(t, got)
	assert.NotNil(t, got.Sort, "the first registration's capabilities stay")
	assert.NotNil(t, got.Search)
	assert.Equal(t, []string{"items"}, r.ResourceNames())

	assert.PanicsWithError(t, "quarry: items: already registered", func() { quarry.MustRegister[plain](r) })
	assert.PanicsWithError(t, "quarry: items: already registered", func() { quarry.MustRegisterResource(r, items) })
}

// Two resources over one table register under one name: the registry holds
// the first, never the wider of the two.
func TestRegisterResource_TwoResourcesOverOneTable(t *testing.T) {
	type narrow struct {
		ID   string `json:"id"   db:"id"   quarry:"filter"`
		Name string `json:"name" db:"name" quarry:"filter"`
	}
	type wide struct {
		ID     string `json:"id"     db:"id"     quarry:"filter"`
		Name   string `json:"name"   db:"name"   quarry:"filter"`
		Secret string `json:"secret" db:"secret" quarry:"filter"`
	}
	r := quarry.NewSchemaRegistry()
	quarry.MustRegisterResource(r, quarry.MustNew[narrow](onSQLite, "users"))
	require.ErrorIs(t, quarry.RegisterResource(r, quarry.MustNew[wide](onSQLite, "users")), quarry.ErrRegistered)
	assert.NotContains(t, r.SchemaFor("users").Filter.Fields, "secret")
}

// RegisterResources registers every resource a model bound, all or none:
// a table already registered, or two members over one table, leaves the
// registry as it was.
func TestRegisterResources_RegistersAllOrNone(t *testing.T) {
	items := quarry.MustDefine[viewedItem]("viewed_items")
	tags := quarry.MustDefine[viewedTag]("viewed_tags")
	model := quarry.MustModel(quarry.Related(items, "tags", quarry.HasMany(tags, "item_id")))
	bound := quarrytest.BindModel(t, model, onSQLite)

	reg := quarry.NewSchemaRegistry()
	require.NoError(t, quarry.RegisterResources(reg, bound))
	assert.Equal(t, []string{"viewed_items", "viewed_tags"}, reg.ResourceNames())
	assert.Contains(t, reg.SchemaFor("viewed_items").Filter.Fields, "tags", "the model's relation")

	taken := quarry.NewSchemaRegistry()
	alone, err := tags.Bind(onSQLite)
	require.NoError(t, err)
	quarry.MustRegisterResource(taken, alone)
	err = quarry.RegisterResources(taken, bound)
	require.ErrorIs(t, err, quarry.ErrRegistered)
	require.EqualError(t, err, "quarry: viewed_tags: already registered")
	assert.Equal(t, []string{"viewed_tags"}, taken.ResourceNames(), "the registry is unchanged")
	assert.PanicsWithError(t, err.Error(), func() { quarry.MustRegisterResources(taken, bound) })

	moreTags := quarry.MustDefine[viewedTag]("viewed_tags")
	twice := quarry.MustModel(
		quarry.Related(items, "tags", quarry.HasMany(tags, "item_id")),
		quarry.Related(items, "more_tags", quarry.HasMany(moreTags, "item_id")),
	)
	twiceBound, err := twice.Bind(onSQLite)
	require.NoError(t, err)
	empty := quarry.NewSchemaRegistry()
	err = quarry.RegisterResources(empty, twiceBound)
	require.ErrorIs(t, err, quarry.ErrRegistered, "two members over one table")
	assert.Empty(t, empty.ResourceNames(), "the registry is unchanged")

	err = quarry.RegisterResources(empty, nil)
	assert.EqualError(t, err, "quarry: registering nil resources")
}

// The registry serves a resource's search schema as a copy, like its other
// three; a view is not registered.
func TestSchemaRegistry_SearchSchemaAndViews(t *testing.T) {
	r := quarry.NewSchemaRegistry()
	items := quarry.MustNew[registrySnapshotEntity](onSQLite, "items")
	quarry.MustRegisterResource(r, items)
	search, ok := r.SearchSchema("items")
	require.True(t, ok)
	require.Len(t, search.Fields, 1)
	search.Fields[0].Name = "changed"
	again, _ := r.SearchSchema("items")
	assert.Equal(t, "name", again.Fields[0].Name)
	_, ok = r.SearchSchema("unknown")
	assert.False(t, ok)

	view, err := items.WithPaths()
	require.NoError(t, err)
	assert.ErrorContains(t, quarry.RegisterResource(quarry.NewSchemaRegistry(), view), "quarry: items: a view (WithPaths, In) is a value for one request and is not registered")
}

// viewedItem has a JSON document a request's view declares paths into.
type viewedItem struct {
	ID    string          `json:"id"    db:"id"    quarry:"filter,sort"`
	Attrs json.RawMessage `json:"attrs" db:"attrs" quarry:"filter"`
}

// viewedTag is a row of viewedItem's has-many relation.
type viewedTag struct {
	ID     string `json:"id"      db:"id"      quarry:"filter"`
	ItemID string `json:"item_id" db:"item_id" quarry:"filter"`
}

type viewTenant struct{}

// A resource registered with its views serves, to a request, the document
// of the view its function picks for the request's context, and to
// SchemaFor its own.
func TestRegisterResourceViews_ServesTheRequestsView(t *testing.T) {
	items := quarry.MustNew[viewedItem](onSQLite, "viewed_items")
	tier := filter.PathDecl{Path: "attrs.tier", Type: core.FieldTypeString, Sort: true, Facet: &filter.FacetSchema{Type: filter.FacetTerms}}
	reg := quarry.NewSchemaRegistry()
	require.NoError(t, quarry.RegisterResourceViews(reg, items, func(ctx context.Context) (*quarry.Resource[viewedItem], error) {
		v := ctx.Value(viewTenant{})
		if v == nil {
			return items, nil
		}
		view, err := items.WithPaths(tier)
		return view, err
	}))

	base := reg.SchemaFor("viewed_items")
	require.NotNil(t, base)
	assert.NotContains(t, base.Filter.Fields, "attrs.tier")
	plain, err := reg.SchemaForContext(t.Context(), "viewed_items")
	require.NoError(t, err)
	assert.Equal(t, base, plain, "the function picked the resource itself")

	ctx := context.WithValue(t.Context(), viewTenant{}, "t1")
	viewed, err := reg.SchemaForContext(ctx, "viewed_items")
	require.NoError(t, err)
	assert.Equal(t, "viewed_items", viewed.Resource)
	require.Contains(t, viewed.Filter.Fields, "attrs.tier")
	assert.True(t, viewed.Filter.Fields["attrs.tier"].Facetable)
	assert.Contains(t, viewed.Sort.Fields, "attrs.tier")
	assert.Equal(t, base.Patch, viewed.Patch, "a view shares its base's patch schema")
	assert.NotEqual(t, base.Revision, viewed.Revision)

	view, err := items.WithPaths(tier)
	require.NoError(t, err)
	q := url.Values{"filter": {`{"attrs.tier":{"$eq":"gold"}}`}, "sort": {"attrs.tier"}}
	_, err = view.ParseList(q)
	require.NoError(t, err, "the view the document describes parses what the document lists")
	_, err = items.ParseList(q)
	require.Error(t, err)

	_, err = reg.SchemaForContext(t.Context(), "nope")
	require.ErrorIs(t, err, quarry.ECodeSchemaNotFound)
	var pe *core.Error
	require.ErrorAs(t, err, &pe)
	assert.Equal(t, map[string]any{"resource": "nope"}, pe.Details)

	require.NoError(t, quarry.RegisterResource(reg, quarry.MustNew[viewedItem](onSQLite, "plain_items")))
	assert.True(t, reg.HasViews("viewed_items"))
	assert.False(t, reg.HasViews("plain_items"))
	assert.False(t, reg.HasViews("nope"))
}

func TestRegisterResourceViews_Refusals(t *testing.T) {
	items := quarry.MustNew[viewedItem](onSQLite, "viewed_items")
	view, err := items.WithPaths()
	require.NoError(t, err)
	reg := quarry.NewSchemaRegistry()
	require.ErrorContains(t, quarry.RegisterResourceViews(reg, items, nil), "quarry: viewed_items: registering views without the function that picks a request's view")
	require.ErrorContains(t, quarry.RegisterResourceViews(reg, view, func(context.Context) (*quarry.Resource[viewedItem], error) { return view, nil }),
		"quarry: viewed_items: a view (WithPaths, In) is a value for one request and is not registered")
	require.ErrorContains(t, quarry.RegisterResourceViews[viewedItem](reg, nil, nil), "quarry: registering a nil resource")
	assert.PanicsWithError(t, "quarry: viewed_items: registering views without the function that picks a request's view", func() {
		quarry.MustRegisterResourceViews(reg, items, nil)
	})
	assert.Empty(t, reg.ResourceNames(), "a refused registration registers nothing")

	other := quarry.MustNew[viewedItem](onSQLite, "viewed_items")
	others := quarry.MustNew[viewedItem](onSQLite, "other_items")
	cause := errors.New("loading the tenant's fields")
	var pick *quarry.Resource[viewedItem]
	var pickErr error
	require.NoError(t, quarry.RegisterResourceViews(reg, items, func(context.Context) (*quarry.Resource[viewedItem], error) { return pick, pickErr }))
	require.ErrorIs(t, quarry.RegisterResource(reg, items), quarry.ErrRegistered)

	for name, tt := range map[string]struct {
		pick *quarry.Resource[viewedItem]
		err  error
		want string
	}{
		"an error":               {err: cause, want: "quarry: viewed_items: view: loading the tenant's fields"},
		"no resource":            {want: "quarry: viewed_items: view: the view function returned a resource that is neither viewed_items nor a view of it"},
		"another over its table": {pick: other, want: "neither viewed_items nor a view of it"},
		"another table":          {pick: others, want: "neither viewed_items nor a view of it"},
	} {
		t.Run(name, func(t *testing.T) {
			pick, pickErr = tt.pick, tt.err
			doc, err := reg.SchemaForContext(t.Context(), "viewed_items")
			assert.Nil(t, doc)
			require.ErrorContains(t, err, tt.want)
			if tt.err != nil {
				require.ErrorIs(t, err, tt.err)
			}
			assert.NotNil(t, reg.SchemaFor("viewed_items"), "SchemaFor reads no view")
		})
	}
}

// A document's revision is its content's: the same schemas give the same
// revision wherever they are built, and any change to them another.
func TestSchemaDocument_RevisionIdentifiesItsContent(t *testing.T) {
	doc := schemaDocument(t)
	assert.Regexp(t, "^[0-9a-f]{32}$", doc.Revision)
	assert.Equal(t, doc.Revision, schemaDocument(t).Revision, "built again, from new resources")

	data, err := json.Marshal(doc)
	require.NoError(t, err)
	var decoded quarry.SchemaResponse
	require.NoError(t, json.Unmarshal(data, &decoded))
	decoded.Revision = ""
	unrevised, err := json.Marshal(decoded)
	require.NoError(t, err)
	sum := sha256.Sum256(unrevised)
	assert.Equal(t, hex.EncodeToString(sum[:16]), doc.Revision, "the hash of the document's JSON without its revision")
}

// revisedItem is a resource the revision test varies one member of at a
// time.
type revisedItem struct {
	ID    string          `json:"id"    db:"id"    quarry:"filter,sort"`
	Name  string          `json:"name"  db:"name"  quarry:"filter,sort,patch"`
	Rank  int64           `json:"rank"  db:"rank"  quarry:"filter"`
	Attrs json.RawMessage `json:"attrs" db:"attrs" quarry:"filter"`
}

// Equal grammars built separately have equal revisions, and changing any
// one member of the document gives another.
func TestSchemaDocument_EachMemberChangesTheRevision(t *testing.T) {
	customized := func(fn func(quarry.Schemas) error) func(*testing.T) *quarry.SchemaResponse {
		customized := func(t *testing.T) *quarry.SchemaResponse {
			customized := registeredDocument(t, quarry.MustNew[revisedItem](onSQLite, "revised_items", quarry.CustomizeSchemas(fn)))
			return customized
		}
		return customized
	}
	variants := map[string]func(*testing.T) *quarry.SchemaResponse{
		"the base": func(t *testing.T) *quarry.SchemaResponse {
			document := registeredDocument(t, quarry.MustNew[revisedItem](onSQLite, "revised_items"))
			return document
		},
		"the resource name": func(t *testing.T) *quarry.SchemaResponse {
			document := registeredDocument(t, quarry.MustNew[revisedItem](onSQLite, "revised_things"))
			return document
		},
		"the key": func(t *testing.T) *quarry.SchemaResponse {
			document := registeredDocument(t, quarry.MustNew[revisedItem](onSQLite, "revised_items", quarry.PrimaryKey("id", "rank")))
			return document
		},
		"a field's operators": customized(func(s quarry.Schemas) error {
			s.Filter.Fields["rank"].AllowedOperators = []filter.FilterOperator{filter.OpEq}
			return nil
		}),
		"a field's label": customized(func(s quarry.Schemas) error {
			s.Filter.Fields["name"].Label = "Name"
			return nil
		}),
		"a sort field": customized(func(s quarry.Schemas) error {
			delete(s.Sort.Fields, "name")
			return nil
		}),
		"a patch path's bounds": customized(func(s quarry.Schemas) error {
			maxLen := 64
			err := s.Patch.UpdatePath("/name", func(p *patch.PathSchema) { p.Bounds.MaxLen = &maxLen })
			return err
		}),
		"a relation": func(t *testing.T) *quarry.SchemaResponse {
			itemsDef := quarry.MustDefine[revisedItem]("revised_items")
			tags := quarry.MustDefine[viewedTag]("viewed_tags")
			model := quarry.MustModel(quarry.Related(itemsDef, "tags", quarry.HasMany(tags, "item_id")))
			bound := quarrytest.BindModel(t, model, onSQLite)
			items := quarry.Of(bound, itemsDef)
			document := registeredDocument(t, items)
			return document
		},
		"a declared path": func(t *testing.T) *quarry.SchemaResponse {
			items := quarry.MustNew[revisedItem](onSQLite, "revised_items")
			view, err := items.WithPaths(filter.PathDecl{Path: "attrs.tier", Type: core.FieldTypeString})
			require.NoError(t, err)
			reg := quarry.NewSchemaRegistry()
			require.NoError(t, quarry.RegisterResourceViews(reg, items, func(context.Context) (*quarry.Resource[revisedItem], error) { return view, nil }))
			doc, err := reg.SchemaForContext(t.Context(), "revised_items")
			require.NoError(t, err)
			return doc
		},
	}
	byRevision := map[string]string{}
	for name, build := range variants {
		doc := build(t)
		require.Regexp(t, "^[0-9a-f]{32}$", doc.Revision, name)
		assert.Equal(t, doc.Revision, build(t).Revision, "%s, built again from new resources", name)
		other, taken := byRevision[doc.Revision]
		assert.False(t, taken, "%s has the revision of %s", name, other)
		byRevision[doc.Revision] = name
	}
}

// registeredDocument is res's schema document from a registry of its own.
func registeredDocument[T any](t *testing.T, res *quarry.Resource[T]) *quarry.SchemaResponse {
	t.Helper()
	reg := quarry.NewSchemaRegistry()
	require.NoError(t, quarry.RegisterResource(reg, res))
	doc := reg.SchemaFor(res.Table())
	require.NotNil(t, doc)
	return doc
}

// encodedJSON is doc's JSON, as WriteTo writes it.
func encodedJSON(t *testing.T, doc quarry.EncodedSchema) []byte {
	t.Helper()
	var buf bytes.Buffer
	n, err := doc.WriteTo(&buf)
	require.NoError(t, err)
	require.Equal(t, int64(doc.Len()), n)
	bufBytes := buf.Bytes()
	return bufBytes
}

// The encoded document is the one SchemaForContext builds, encoded once:
// later requests share it and allocate nothing, while SchemaFor and
// SchemaForContext still hand each caller a document of its own.
func TestEncodedSchema_IsTheDocumentEncodedOnce(t *testing.T) {
	items := quarry.MustNew[viewedItem](onSQLite, "viewed_items")
	view, err := items.WithPaths(filter.PathDecl{Path: "attrs.tier", Type: core.FieldTypeString, Sort: true})
	require.NoError(t, err)
	reg := quarry.NewSchemaRegistry()
	require.NoError(t, quarry.RegisterResourceViews(reg, items, func(ctx context.Context) (*quarry.Resource[viewedItem], error) {
		v := ctx.Value(viewTenant{})
		if v == nil {
			return items, nil
		}
		return view, nil
	}))
	quarry.MustRegister[TestDevice](reg)
	tenant := context.WithValue(t.Context(), viewTenant{}, "t1")

	for name, tt := range map[string]struct {
		ctx      context.Context
		resource string
	}{
		"a resource":                {t.Context(), "viewed_items"},
		"a view the function holds": {tenant, "viewed_items"},
		"a registered type":         {t.Context(), "test_devices"},
	} {
		t.Run(name, func(t *testing.T) {
			enc, err := reg.EncodedSchemaForContext(tt.ctx, tt.resource)
			require.NoError(t, err)
			doc, err := reg.SchemaForContext(tt.ctx, tt.resource)
			require.NoError(t, err)
			want, err := json.Marshal(doc)
			require.NoError(t, err)
			assert.Equal(t, string(want), string(encodedJSON(t, enc)))
			assert.Equal(t, doc.Revision, enc.Revision())
			assert.Equal(t, `"`+doc.Revision+`"`, enc.ETag())

			allocs := testing.AllocsPerRun(100, func() {
				_, err := reg.EncodedSchemaForContext(tt.ctx, tt.resource)
				if err != nil {
					panic(err)
				}
			})
			assert.Zero(t, allocs, "a request after the first builds and encodes nothing")

			again, err := reg.SchemaForContext(tt.ctx, tt.resource)
			require.NoError(t, err)
			assert.NotSame(t, doc, again)
			assert.NotSame(t, doc.Filter, again.Filter)
			doc.Revision = "changed"
			clear(doc.Filter.Fields)
			doc.Sort = nil
			after, err := reg.SchemaForContext(tt.ctx, tt.resource)
			require.NoError(t, err)
			assert.Equal(t, again, after, "changing a document changes no later one")
			assert.Equal(t, string(want), string(encodedJSON(t, enc)), "nor the encoded one")
		})
	}
	assert.Equal(t, reg.SchemaFor("viewed_items").Revision, func() string {
		enc, err := reg.EncodedSchemaForContext(t.Context(), "viewed_items")
		require.NoError(t, err)
		revision := enc.Revision()
		return revision
	}())

	_, err = reg.EncodedSchemaForContext(t.Context(), "nope")
	require.ErrorIs(t, err, quarry.ECodeSchemaNotFound)
}

// A view of a resource a model bound carries the model's relations, a
// writable relation's membership path included, as the resource does.
func TestEncodedSchema_AViewCarriesTheModelsRelations(t *testing.T) {
	itemsDef := quarry.MustDefine[viewedItem]("viewed_items")
	tags := quarry.MustDefine[viewedTag]("viewed_tags")
	model := quarry.MustModel(quarry.Related(itemsDef, "tags", quarry.ManyToMany(tags, quarry.Through("viewed_item_tags", "item_id", "tag_id"), quarry.Writable())))
	bound := quarrytest.BindModel(t, model, onSQLite)
	items := quarry.Of(bound, itemsDef)
	view, err := items.WithPaths(filter.PathDecl{Path: "attrs.tier", Type: core.FieldTypeString})
	require.NoError(t, err)
	reg := quarry.NewSchemaRegistry()
	require.NoError(t, quarry.RegisterResourceViews(reg, items, func(ctx context.Context) (*quarry.Resource[viewedItem], error) {
		v := ctx.Value(viewTenant{})
		if v == nil {
			return items, nil
		}
		return view, nil
	}))
	tenant := context.WithValue(t.Context(), viewTenant{}, "t1")
	encode := func(ctx context.Context) (quarry.EncodedSchema, *quarry.SchemaResponse) {
		enc, err := reg.EncodedSchemaForContext(ctx, "viewed_items")
		require.NoError(t, err)
		doc, err := reg.SchemaForContext(ctx, "viewed_items")
		require.NoError(t, err)
		want, err := json.Marshal(doc)
		require.NoError(t, err)
		require.Equal(t, string(want), string(encodedJSON(t, enc)), "the encoded document is the one built afresh")
		return enc, doc
	}
	baseEncoded, base := encode(t.Context())
	viewEncoded, viewed := encode(tenant)
	assert.Contains(t, base.Filter.Fields, "tags")
	assert.Contains(t, base.Patch.Paths, "/tags")
	assert.Contains(t, viewed.Filter.Fields, "tags", "the view's filter")
	assert.Contains(t, viewed.Patch.Paths, "/tags", "the view's patch schema")
	assert.NotEqual(t, baseEncoded.Revision(), viewEncoded.Revision(), "the view's declared path is its own")
}

const schemaDocumentPath = "testdata/schema_document.json"

// schemaDocEntity exercises every member of the schema document: field metadata,
// enums, bounds, facets, search, geo, JSON paths, array elements, a junction
// relation, a declared relation (schemaDocPart), patch paths of every kind,
// create and replace bodies with required members, a default, members a
// replace holds and members each refuses (Rating, which the service
// fills), the version field, the write bounds and a unique constraint,
// whose tenant column the document leaves out.
type schemaDocEntity struct {
	ID       string          `json:"id"        db:"id"        quarry:"filter,sort" indexed:"true"`
	TenantID string          `json:"tenant_id" db:"tenant_id"`
	Name     string          `json:"name"      db:"name"      quarry:"filter,sort,facet,search,patch" facet:"terms:10" label:"Name" description:"Display name" minlen:"1" maxlen:"64"`
	Status   string          `json:"status"    db:"status"    quarry:"filter,patch" enum:"active,offline" patch_ops:"replace"`
	Rank     int32           `json:"rank"      db:"rank"      quarry:"filter,sort,patch" min:"0" max:"100"`
	Note     *string         `json:"note"      db:"note"      quarry:"patch"`
	Scores   []int16         `json:"scores"    db:"scores"    quarry:"patch"`
	Location map[string]any  `json:"location"  db:"location"  quarry:"filter" filter_ops:"near,within" geo:"jsonb" geo_srid:"4326"`
	Meta     map[string]any  `json:"meta"      db:"meta"      quarry:"filter" paths:"region:string"`
	Lines    []schemaDocLine `json:"lines"     db:"lines"     quarry:"filter"`
	Tags     []string        `json:"tags"      db:"-"         quarry:"filter,include,patch" relation:"doc_tags,entity_id,tag_id,id,tenant_id"`
	Serial   int64           `json:"serial,string" db:"serial" quarry:"filter,sort,patch"`
	Code     string          `json:"code"      db:"code"      quarry:"filter,create,required"`
	Version  int64           `json:"version"   db:"version"`
	Rating   float64         `json:"rating"    db:"-"`
}

type schemaDocLine struct {
	SKU string `json:"sku" quarry:"filter" filter_ops:"eq,in"`
	Qty int    `json:"qty" quarry:"filter" filter_ops:"eq,gt"`
}

// schemaDocLabel is the target of a writable relation whose key travels as
// a JSON string, so its membership path's keys do too.
type schemaDocLabel struct {
	ID       int64  `json:"id,string" db:"id"`
	TenantID string `json:"tenant_id" db:"tenant_id"`
}

type schemaDocPart struct {
	ID       string `json:"id"        db:"id"        quarry:"filter,sort"`
	TenantID string `json:"tenant_id" db:"tenant_id"`
	EntityID string `json:"entity_id" db:"entity_id"`
	State    string `json:"state"     db:"state"     quarry:"filter" enum:"ok,worn"`
}

func schemaDocument(t *testing.T) *quarry.SchemaResponse {
	t.Helper()
	entities, err := quarry.Define[schemaDocEntity]("doc_entities", quarry.TenantColumn("tenant_id"),
		quarry.Default("status", "active"), quarry.Unique("doc_entities_code", "tenant_id", "code"), quarry.TotalsUpTo(10_000))
	require.NoError(t, err)
	parts, err := quarry.Define[schemaDocPart]("doc_parts", quarry.TenantColumn("tenant_id"))
	require.NoError(t, err)
	labels, err := quarry.Define[schemaDocLabel]("doc_labels", quarry.TenantColumn("tenant_id"))
	require.NoError(t, err)
	model, err := quarry.NewModel(
		quarry.Related(entities, "parts", quarry.HasMany(parts, "entity_id", quarry.Includable(), quarry.Facetable(),
			quarry.Expandable(), quarry.ExpandLimit(5), quarry.Describe("Parts", "The entity's parts"))),
		quarry.Related(entities, "labels", quarry.ManyToMany(labels, quarry.Through("doc_entity_labels", "entity_id", "label_id"), quarry.Writable())),
	)
	require.NoError(t, err)
	bound := quarrytest.BindModel(t, model, onSQLite)
	reg := quarry.NewSchemaRegistry()
	require.NoError(t, quarry.RegisterResources(reg, bound))
	doc := reg.SchemaFor("doc_entities")
	require.NotNil(t, doc)
	return doc
}

// The schema document is a contract: its golden snapshot changes only with a
// deliberate format change, and a change that removes, renames or redefines a
// member increments SchemaVersion. Regenerate with -update.
// facetedRow has a terms facet and a range facet.
type facetedRow struct {
	ID       string  `json:"id"       db:"id"       quarry:"filter,sort"`
	Category string  `json:"category" db:"category" quarry:"filter,facet" facet:"terms"`
	Price    float64 `json:"price"    db:"price"    quarry:"filter,facet" facet:"range:0-50,50+"`
}

// The document lists a field facetable only where the resource serves
// facets, as its operations state them to a client, so a client offers no
// facet the list route refuses: a resource whose operations leave facets
// out has none, and one whose document lists no operations, whatever
// serves it being the application's own, keeps those it declares.
func TestSchemaDocument_OffersFacetsOnlyWhereTheResourceServesThem(t *testing.T) {
	cases := []struct {
		name   string
		opts   []quarry.ResourceOption
		facets bool
	}{
		{"every operation", nil, true},
		{"facets among the operations", []quarry.ResourceOption{quarry.Operations(quarry.OperationList, quarry.OperationFacets)}, true},
		{"operations without facets", []quarry.ResourceOption{quarry.Operations(quarry.OperationList, quarry.OperationGet)}, false},
		{"no operations listed", []quarry.ResourceOption{quarry.Operations()}, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			doc := quarry.MustDefine[facetedRow]("faceted_rows", tc.opts...).Schema()
			fields := doc.Filter.Fields
			assert.Equal(t, tc.facets, fields["category"].Facetable, "a terms facet")
			assert.Equal(t, tc.facets, fields["price"].Facetable, "a range facet")
			assert.Equal(t, tc.facets, fields["price"].RangeFacet, "its range labels describe facet buckets")
			encoded, err := json.Marshal(doc)
			require.NoError(t, err)
			assert.Equal(t, tc.facets, bytes.Contains(encoded, []byte(`"facetable"`)))
		})
	}
}

func TestSchemaDocument_MatchesItsGoldenSnapshot(t *testing.T) {
	got, err := json.MarshalIndent(schemaDocument(t), "", "  ")
	require.NoError(t, err)
	got = append(got, '\n')
	if *updateRendered {
		require.NoError(t, os.WriteFile(schemaDocumentPath, got, 0o644))
		return
	}
	want, err := os.ReadFile(schemaDocumentPath)
	require.NoError(t, err, "missing snapshot; regenerate with -update")
	assert.Equal(t, string(want), string(got), "the schema document changed; regenerate with -update and, for a breaking change, increment SchemaVersion")
}

func TestSchemaDocument_CarriesItsVersion(t *testing.T) {
	doc := schemaDocument(t)
	assert.Equal(t, quarry.SchemaVersion, doc.Version)

	data, err := json.Marshal(doc)
	require.NoError(t, err)
	var decoded quarry.SchemaResponse
	require.NoError(t, json.Unmarshal(data, &decoded))
	assert.Equal(t, doc, &decoded, "the document decodes to what was served")
}

// docThing has a key with no quarry tag, a tenant and a soft-delete column,
// an untagged and a hidden field, and relations of both directions.
type docThing struct {
	ID        string     `json:"id"         db:"id"`
	TenantID  string     `json:"tenant_id"  db:"tenant_id"`
	DeletedAt *time.Time `json:"deleted_at" db:"deleted_at"`
	Name      string     `json:"name"       db:"name"     quarry:"filter,sort"`
	Labels    []string   `json:"labels"     db:"labels"   quarry:"filter"`
	Rank      int        `json:"rank"       db:"rank"`
	Secret    string     `json:"-"          db:"secret"`
	OwnerID   int64      `json:"owner_id"   db:"owner_id"`
}

type docOwner struct {
	Key  int64  `json:"key"  db:"key"`
	Name string `json:"name" db:"name" quarry:"filter"`
}

type docPart struct {
	ID      string `json:"id"       db:"id"       quarry:"filter"`
	ThingID string `json:"thing_id" db:"thing_id"`
	State   string `json:"state"    db:"state"    quarry:"filter"`
}

// The schema document's filter section lists exactly the names a request
// filter may name, and for each exactly the operators the parser takes on
// it, on every resource the registry serves: the key included, untagged or
// not, and the tenant and soft-delete columns, untagged fields and hidden
// fields left out.
func TestSchemaDocument_ListsWhatTheParserAccepts(t *testing.T) {
	ownersDef := quarry.MustDefine[docOwner]("doc_owners", quarry.PrimaryKey("key"))
	partsDef := quarry.MustDefine[docPart]("doc_parts")
	thingsDef := quarry.MustDefine[docThing]("doc_things", quarry.TenantColumn("tenant_id"), quarry.DeletedColumn("deleted_at"))
	model := quarry.MustModel(
		quarry.Related(thingsDef, "owner", quarry.BelongsTo(ownersDef, "owner_id", quarry.Indexed())),
		quarry.Related(thingsDef, "parts", quarry.HasMany(partsDef, "thing_id", quarry.Indexed())),
	)
	bound := quarrytest.BindModel(t, model, onSQLite)
	owners := quarry.Of(bound, ownersDef)
	parts := quarry.Of(bound, partsDef)
	things := quarry.Of(bound, thingsDef)
	reg := quarry.NewSchemaRegistry()
	require.NoError(t, quarry.RegisterResources(reg, bound))

	parsers := map[string]func(string) error{
		"doc_things": func(doc string) error { _, err := things.ParseFilter(doc); return err },
		"doc_owners": func(doc string) error { _, err := owners.ParseFilter(doc); return err },
		"doc_parts":  func(doc string) error { _, err := parts.ParseFilter(doc); return err },
	}
	// Every name any of the resources' fields has, as JSON or as a column.
	candidates := []string{
		"id", "tenant_id", "deleted_at", "name", "labels", "rank", "secret", "owner_id", "owner", "parts",
		"key", "thing_id", "state", "Secret", "missing",
	}
	operators := append(filter.Operators(), filter.OpIs, filter.OpIsNot)
	require.ElementsMatch(t, slices.Collect(maps.Keys(parsers)), reg.ResourceNames())

	for _, resource := range reg.ResourceNames() {
		parseFilter := parsers[resource]
		listed := reg.SchemaFor(resource).Filter.Fields
		for _, name := range candidates {
			code := filterCode(t, parseFilter, name, filter.OpExists)
			_, documented := listed[name]
			assert.Equal(t, documented, code != filter.ECodeUnknownField.String(),
				"%s: the document lists %q: %v; the parser answers %q", resource, name, documented, code)
		}
		for name, field := range listed {
			for _, op := range operators {
				code := filterCode(t, parseFilter, name, op)
				assert.Equal(t, slices.Contains(field.Operators, op), code != filter.ECodeInvalidOperator.String(),
					"%s: %q lists $%s: %v; the parser answers %q", resource, name, op, slices.Contains(field.Operators, op), code)
			}
		}
	}
	key := reg.SchemaFor("doc_things").Filter.Fields["id"]
	require.NotNil(t, key, "the untagged key is listed")
	assert.Equal(t, core.FieldTypeString, key.DataType)
	assert.Equal(t, core.FieldTypeInt, reg.SchemaFor("doc_owners").Filter.Fields["key"].DataType, "a key of its own name and type")
}

// filterCode is the code quarry answers {name: {$op: operand}} with, "" when
// it accepts it. The operand need not suit the operator: whether the
// parser takes the operator on the field is decided first.
func filterCode(t *testing.T, parseFilter func(string) error, name string, op filter.FilterOperator) string {
	t.Helper()
	var operand any = "a"
	switch op {
	case filter.OpIn, filter.OpNin:
		operand = []any{"a"}
	case filter.OpNull, filter.OpNotNull, filter.OpExists:
		operand = true
	case filter.OpSome, filter.OpNone, filter.OpIs, filter.OpIsNot:
		operand = map[string]any{}
	}
	doc, err := json.Marshal(map[string]any{name: map[string]any{"$" + string(op): operand}})
	require.NoError(t, err)
	err = parseFilter(string(doc))
	if err == nil {
		return ""
	}
	pe, ok := errors.AsType[*core.Error](err)
	require.True(t, ok, "%s $%s: %v is no Error", name, op, err)
	return pe.Code
}

// The schema document marks a unique constraint among the live rows alone,
// so a client can tell that a deleted row's values are free.
func TestSchemaDocument_MarksALiveUnique(t *testing.T) {
	type badge struct {
		ID        string     `json:"id"         db:"id"`
		Code      string     `json:"code"       db:"code"       quarry:"create"`
		Serial    string     `json:"serial"     db:"serial"     quarry:"create"`
		DeletedAt *time.Time `json:"deleted_at" db:"deleted_at"`
	}
	badges := quarry.MustNew[badge](onSQLite, "schema_badges", quarry.DeletedColumn("deleted_at"),
		quarry.LiveUnique("schema_badges_code", "code"), quarry.Unique("schema_badges_serial", "serial"))
	reg := quarry.NewSchemaRegistry()
	quarry.MustRegisterResource(reg, badges)
	doc := reg.SchemaFor("schema_badges")
	require.NotNil(t, doc)
	assert.Equal(t, []quarry.UniqueSchemaResponse{
		{Name: "schema_badges_code", Fields: []string{"code"}, Live: true},
		{Name: "schema_badges_serial", Fields: []string{"serial"}},
	}, doc.Unique)
}
