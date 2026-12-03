//go:build integration

package corpus

import (
	"encoding/json"
	"net/url"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/quarry"
	"github.com/ashtonian/pkg/quarry/core"
	"github.com/ashtonian/pkg/quarry/filter"
	"github.com/ashtonian/pkg/quarry/internal/quarrytest"
)

// A get reaches a row exactly when a list in the same scope would: its
// tenant's, or its governance's; live rows unless the scope includes
// deleted ones; those its policy admits. Any other key is ErrNotFound,
// whether no row has it or the scope hides it. A get of many keys reads
// each row once, in the order its key was first named, and names the keys
// it reaches no row for.
func getReachesWhatAListReaches(t *testing.T, engine Engine) {
	runOn(t, engine, func(t *testing.T, b sqlBackend) {
		p, _ := loadGadgets(t, b)
		r := quarrytest.Gadgets(t, p)
		t1 := quarry.Scope{Tenant: "t1"}
		named := func(t *testing.T, key quarry.Key, s quarry.Scope) string {
			t.Helper()
			row, err := r.Get(t.Context(), nil, key, s)
			require.NoError(t, err)
			assert.Empty(t, row.Relations)
			assert.Empty(t, row.Expanded)
			return row.Item.Name
		}
		assert.Equal(t, "one", named(t, quarry.Key{"g1"}, t1))
		for _, tc := range []struct {
			name  string
			key   string
			scope quarry.Scope
		}{
			{"no row has the key", "nope", t1},
			{"another tenant's row", "h1", t1},
			{"a deleted row", "g3", t1},
			{"a row the policy refuses", "g1", quarry.Scope{Tenant: "t1", Policy: &filter.PolicyConstraints{
				Constraints: []*filter.PolicyConstraint{{Field: "name", Operator: filter.OpEq, Value: "two"}},
			}}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				_, err := r.Get(t.Context(), nil, quarry.Key{tc.key}, tc.scope)
				require.ErrorIs(t, err, quarry.ErrNotFound)
				_, err = r.GetPartial(t.Context(), nil, quarry.Key{tc.key}, tc.scope)
				require.ErrorIs(t, err, quarry.ErrNotFound)
			})
		}
		assert.Equal(t, "three", named(t, quarry.Key{"g3"}, quarry.Scope{Tenant: "t1", IncludeDeleted: true}))
		governed := quarry.Scope{Governance: &filter.PolicyConstraints{Or: []*filter.PolicyConstraints{quarrytest.GovEq("tenant_id", "t1"), quarrytest.GovEq("tenant_id", "t2")}}}
		assert.Equal(t, "other", named(t, quarry.Key{"h1"}, governed))

		t.Run("many keys", func(t *testing.T) {
			res, err := r.GetMany(t.Context(), nil, []quarry.Key{{"g2"}, {"h1"}, {"g1"}, {"nope"}, {"g2"}, {"h1"}}, t1)
			require.NoError(t, err)
			ids := make([]string, len(res.Found))
			for i, g := range res.Found {
				ids[i] = g.ID
			}
			assert.Equal(t, []string{"g2", "g1"}, ids, "in the order first named, each once")
			assert.Equal(t, []quarry.Key{{"h1"}, {"nope"}}, res.Missing)

			none, err := r.GetMany(t.Context(), nil, nil, t1)
			require.NoError(t, err)
			assert.Empty(t, none.Found)
			assert.Empty(t, none.Missing)
		})

		t.Run("in a transaction", func(t *testing.T) {
			tx, err := p.Begin(t.Context())
			require.NoError(t, err)
			defer func() { assert.NoError(t, tx.Rollback(t.Context())) }()
			scoped, err := r.In(tx)
			require.NoError(t, err)
			rename, err := r.ParseMergePatch([]byte(`{"name":"renamed"}`))
			require.NoError(t, err)
			_, err = scoped.Update(t.Context(), rename, quarry.ByID("g1"), t1)
			require.NoError(t, err)
			row, err := scoped.Get(t.Context(), nil, quarry.Key{"g1"}, t1)
			require.NoError(t, err)
			assert.Equal(t, "renamed", row.Item.Name, "the transaction's own write")
		})
	})
}

// A get's request includes and expands relations as a list's does, and
// the row carries what it reaches of its own: each relation's related keys
// and each expansion's rows, which encode after the row's own members. A
// get of many keys carries them by owner, as a page does. Under a field
// mask the row carries the mask's fields alone.
func getCarriesIncludesAndExpansions(t *testing.T, engine Engine) {
	runOn(t, engine, func(t *testing.T, b sqlBackend) {
		p, _ := loadRelations(t, b)
		r := quarrytest.RelationResources(t, p)
		scope := quarrytest.RelationScopeT1()
		req, err := r.Devices.ParseGet(url.Values{filter.ParamInclude: {"tags"}, filter.ParamExpand: {"commands,type"}, filter.ExpandFieldsParam("commands"): {"status"}})
		require.NoError(t, err)

		row, err := r.Devices.Get(t.Context(), req, quarry.Key{"d1"}, scope)
		require.NoError(t, err)
		assert.Equal(t, "pump", row.Item.Name)
		assert.Equal(t, map[string][]string{"tags": {"red"}, "commands": {"c1", "c2"}, "type": {"pt"}}, row.Relations)
		assert.Empty(t, row.Truncated)
		commands, err := quarry.ExpandedRowsOf[quarrytest.RelCommand](row.Expanded, "commands")
		require.NoError(t, err)
		require.Len(t, commands, 2)
		assert.Equal(t, "failed", commands["c2"].Item.Status)
		assert.False(t, commands["c2"].Has("attempts"), "the relation's own mask")
		encoded, err := json.Marshal(row)
		require.NoError(t, err)
		assert.JSONEq(t, `{"id":"d1","tenant_id":"t1","name":"pump","type_id":"pt","deleted_at":null,
			"_relations":{"tags":["red"],"commands":["c1","c2"],"type":["pt"]},
			"_expanded":{"commands":{"c1":{"status":"pending"},"c2":{"status":"failed"}},"type":{"pt":{"id":"pt","tenant_id":null,"name":"pump-type"}}}}`, string(encoded))

		bare, err := r.Devices.Get(t.Context(), req, quarry.Key{"d4"}, scope)
		require.NoError(t, err)
		assert.Empty(t, bare.Relations, "d4 has no command, type or tag t1 may see")
		encoded, err = json.Marshal(bare)
		require.NoError(t, err)
		assert.JSONEq(t, `{"id":"d4","tenant_id":"t1","name":"spare","type_id":null,"deleted_at":null}`, string(encoded), "the row alone")

		t.Run("many keys", func(t *testing.T) {
			res, err := r.Devices.GetMany(t.Context(), req, []quarry.Key{{"d2"}, {"d1"}, {"e1"}}, scope)
			require.NoError(t, err)
			require.Len(t, res.Found, 2)
			assert.Equal(t, "d2", res.Found[0].ID)
			assert.Equal(t, []quarry.Key{{"e1"}}, res.Missing)
			assert.Equal(t, map[string]map[string][]string{
				"tags":     {"d1": {"red"}}, // d2's tag is deleted
				"commands": {"d1": {"c1", "c2"}, "d2": {"c3"}},
				"type":     {"d1": {"pt"}, "d2": {"t1x"}},
			}, res.Relations)
			commands, err := quarry.ExpandedRowsOf[quarrytest.RelCommand](res.Expanded, "commands")
			require.NoError(t, err)
			assert.Len(t, commands, 3, "each owner's, each once")
		})

		t.Run("under a field mask", func(t *testing.T) {
			masked, err := r.Devices.ParseGet(url.Values{filter.ParamFields: {"name"}, filter.ParamExpand: {"commands"}, filter.ExpandFieldsParam("commands"): {"id"}})
			require.NoError(t, err)
			partial, err := r.Devices.GetPartial(t.Context(), masked, quarry.Key{"d1"}, scope)
			require.NoError(t, err)
			assert.Equal(t, []string{"name"}, partial.Item.Fields())
			assert.Empty(t, partial.Item.Item.TenantID, "a column the mask leaves out is not read")
			encoded, err := json.Marshal(partial)
			require.NoError(t, err)
			assert.JSONEq(t, `{"name":"pump","_relations":{"commands":["c1","c2"]},"_expanded":{"commands":{"c1":{"id":"c1"},"c2":{"id":"c2"}}}}`, string(encoded))

			whole, err := r.Devices.Get(t.Context(), masked, quarry.Key{"d1"}, scope)
			require.NoError(t, err)
			assert.Equal(t, "t1", whole.Item.TenantID, "Get reads every column whatever the mask names")
		})

		t.Run("one snapshot", func(t *testing.T) {
			got, err := r.Devices.Get(t.Context(), req, quarry.Key{"d1"}, scope, quarry.OneSnapshot())
			require.NoError(t, err)
			assert.Equal(t, row.Relations, got.Relations)
		})
	})
}

// A get's expansion is capped per owner as a list's is, and the row names
// the relations cut at the cap. A get of many keys shares the rows a read
// expands among its owners, and one of more keys than that share holds a
// row each for is ErrTooManyRows before anything is read, as is one of more
// keys than the resource's maximum page size.
func getBoundsItsReads(t *testing.T, engine Engine) {
	runOn(t, engine, func(t *testing.T, b sqlBackend) {
		owners := expandCapsResources(t, b, 4)
		req, err := owners.ParseGet(url.Values{filter.ParamExpand: {"items"}})
		require.NoError(t, err)
		row, err := owners.Get(t.Context(), req, quarry.Key{"o1"}, quarry.Scope{})
		require.NoError(t, err)
		assert.Equal(t, map[string][]string{"items": {"i1", "i2"}}, row.Relations, "the relation's ExpandLimit")
		assert.Equal(t, []string{"items"}, row.Truncated)

		res, err := owners.GetMany(t.Context(), req, []quarry.Key{{"o1"}, {"o2"}, {"o1"}}, quarry.Scope{})
		require.NoError(t, err)
		assert.Equal(t, map[string]map[string][]string{"items": {"o1": {"i1", "i2"}, "o2": {"i5"}}}, res.Relations, "two rows an owner of the four")
		assert.Equal(t, map[string][]string{"items": {"o1"}}, res.Truncated)

		_, err = owners.GetMany(t.Context(), req, []quarry.Key{{"o1"}, {"o2"}, {"o3"}, {"o4"}, {"o5"}}, quarry.Scope{})
		require.ErrorIs(t, err, quarry.ErrTooManyRows, "five owners of four rows")
		_, err = owners.GetMany(t.Context(), nil, make([]quarry.Key, 0), quarry.Scope{})
		require.NoError(t, err)

		p, _ := loadGadgets(t, b)
		small := quarry.MustNew[quarrytest.Gadget](p, "gadgets", quarry.TenantColumn("tenant_id"), quarry.DeletedColumn("deleted_at"), quarry.PageSize(1, 2))
		_, err = small.GetMany(t.Context(), nil, []quarry.Key{{"g1"}, {"g2"}, {"g3"}}, quarry.Scope{Tenant: "t1"})
		require.ErrorIs(t, err, quarry.ErrTooManyRows, "three keys of a page of two")
		res2, err := small.GetMany(t.Context(), nil, []quarry.Key{{"g1"}, {"g2"}, {"g1"}}, quarry.Scope{Tenant: "t1"})
		require.NoError(t, err, "a key named twice counts once")
		assert.Len(t, res2.Found, 2)
	})
}

// A get reports its list's stages under the get operation, the page and
// each include and expansion it reads.
func getReportsTheGetOperation(t *testing.T, engine Engine) {
	recorder := &stageRecorder{}
	runOn(t, engine, func(t *testing.T, b sqlBackend) {
		p, _ := loadRelations(t, b)
		r := quarrytest.RelationResources(t, p)
		scope := quarrytest.RelationScopeT1()
		require.NoError(t, p.Check(t.Context()))
		recorder.take(t)
		req, err := r.Devices.ParseGet(url.Values{filter.ParamInclude: {"tags"}, filter.ParamExpand: {"commands"}})
		require.NoError(t, err)
		_, err = r.Devices.Get(t.Context(), req, quarry.Key{"d1"}, scope)
		require.NoError(t, err)
		stages := recorder.take(t)
		names := make([]string, 0, len(stages))
		for _, s := range stages {
			assert.Equal(t, quarry.OperationGet, s.Operation, s.Statement())
			assert.Equal(t, "devices", s.Table, s.Statement())
			names = append(names, s.Statement())
		}
		assert.Subset(t, names, []string{string(core.StagePage), "include tags", "expand commands"})
	}, observing(recorder))
}

// A get by a composite key reads the one row its whole key names, though
// every row shares each key column with others, and GetMany the rows of
// the keys named.
func getCompositeKeys(t *testing.T, engine Engine) {
	runOn(t, engine, func(t *testing.T, b sqlBackend) {
		p, db := b.open(t)
		ckStockDB(t, b, db)
		r := ckStockResource(t, p)
		row, err := r.Get(t.Context(), nil, quarry.Key{"w2", "b"}, quarry.Scope{})
		require.NoError(t, err)
		assert.Equal(t, ckStock{WarehouseID: "w2", SKU: "b", Qty: 0, Name: "y"}, row.Item)
		_, err = r.Get(t.Context(), nil, quarry.Key{"w2", "z"}, quarry.Scope{})
		require.ErrorIs(t, err, quarry.ErrNotFound)

		res, err := r.GetMany(t.Context(), nil, []quarry.Key{{"w3", "a"}, {"w1", "c"}, {"w9", "a"}, {"w3", "a"}}, quarry.Scope{})
		require.NoError(t, err)
		keys := make([]string, len(res.Found))
		for i, s := range res.Found {
			keys[i] = s.WarehouseID + "/" + s.SKU
		}
		assert.Equal(t, []string{"w3/a", "w1/c"}, keys)
		assert.Equal(t, []quarry.Key{{"w9", "a"}}, res.Missing)
	})
}
