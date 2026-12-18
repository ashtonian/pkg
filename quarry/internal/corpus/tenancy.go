//go:build integration

package corpus

import (
	"database/sql"
	"errors"
	"net/url"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/quarry"
	"github.com/ashtonian/pkg/quarry/filter"
	"github.com/ashtonian/pkg/quarry/internal/quarrytest"
)

// tenancyDevice is a row of tn_devices, which a tenancy fixture's three
// resources declare three ways.
type tenancyDevice struct {
	ID        string     `json:"id"         db:"id"         quarry:"filter,sort"`
	TenantID  *string    `json:"-"          db:"tenant_id"`
	Name      string     `json:"name"       db:"name"       quarry:"filter,patch,facet" required:"create,replace" facet:"terms:10"`
	DeletedAt *time.Time `json:"deleted_at" db:"deleted_at"`
}

// tenancyLog is a row of tn_logs, a device's log entry, each one tenant's.
type tenancyLog struct {
	ID       string `json:"id"        db:"id"        quarry:"filter,sort"`
	TenantID string `json:"-"         db:"tenant_id"`
	DeviceID string `json:"device_id" db:"device_id" quarry:"filter"`
	Level    string `json:"level"     db:"level"     quarry:"filter"`
}

// tenancyFixture is a fresh database of tn_devices, d1 ("one") of tenant
// a and d2 ("two") of b, live, and d3 of a and d4 of b, soft-deleted; and
// of tn_logs, l1 of a on d1, l2 of b on d1 and l3 of b on d2. Its
// resources over tn_devices declare TenantColumn (tenanted), Global
// (global, whose logs relation reaches tn_logs' tenant column) and
// neither (undeclared).
type tenancyFixture struct {
	db                           *sql.DB
	tenanted, global, undeclared *quarry.Resource[tenancyDevice]
}

// openTenancy opens a tenancy fixture on b.
func openTenancy(t *testing.T, b sqlBackend) tenancyFixture {
	t.Helper()
	p, db := b.open(t)
	loadTenancy(t, b, db)

	clock := quarry.WithClock(func() time.Time { return createClock })
	deleted := quarry.DeletedColumn("deleted_at")
	tenanted, err := quarry.New[tenancyDevice](p, "tn_devices", quarry.TenantColumn("tenant_id"), deleted, clock)
	require.NoError(t, err)
	undeclared, err := quarry.New[tenancyDevice](p, "tn_devices", deleted, clock)
	require.NoError(t, err)
	globalDef := quarry.MustDefine[tenancyDevice]("tn_devices", quarry.Global(), deleted)
	logsDef := quarrytest.Tenanted[tenancyLog]("tn_logs")
	model := quarry.MustModel(quarry.Related(globalDef, "logs", quarry.HasMany(logsDef, "device_id", quarry.Indexed(), quarry.Includable(), quarry.OnDelete(quarry.Orphan))))
	bound := quarrytest.BindModel(t, model, p, clock)
	require.NoError(t, p.Check(t.Context()))
	f := tenancyFixture{db: db, tenanted: tenanted, global: quarry.Of(bound, globalDef), undeclared: undeclared}
	return f
}

// loadTenancy creates and fills a tenancy fixture's tables in db.
func loadTenancy(t *testing.T, b sqlBackend, db *sql.DB) {
	t.Helper()
	at := createClock
	devices := sqlTable{name: "tn_devices", key: []string{"id"}, columns: []sqlColumn{
		column[string]("id"), column[string]("tenant_id"), column[string]("name").required(), column[time.Time]("deleted_at"),
	}}
	b.load(t, db, devices, [][]any{{"d1", "a", "one", nil}, {"d2", "b", "two", nil}, {"d3", "a", "three", at}, {"d4", "b", "four", at}})
	logs := sqlTable{name: "tn_logs", key: []string{"id"}, columns: []sqlColumn{
		column[string]("id"), column[string]("tenant_id").required(), column[string]("device_id").required(), column[string]("level").required(),
	}}
	b.load(t, db, logs, [][]any{{"l1", "a", "d1", "error"}, {"l2", "b", "d1", "info"}, {"l3", "b", "d2", "error"}})
}

// states are tn_devices' rows, each its id, name and tenant, and
// " deleted" after a soft-deleted row, sorted.
func (f tenancyFixture) states(t *testing.T, b sqlBackend) []string {
	t.Helper()
	var states []string
	for _, row := range b.tableRows(t, f.db, "tn_devices", "id", "name", "tenant_id", "deleted_at") {
		state := columnText(t, row[0]) + " " + columnText(t, row[1]) + "@"
		if row[2] != nil {
			state += columnText(t, row[2])
		}
		if row[3] != nil {
			state += " deleted"
		}
		states = append(states, state)
	}
	slices.Sort(states)
	return states
}

// deviceIDs are devices' ids, sorted.
func deviceIDs(devices []tenancyDevice) []string {
	ids := make([]string, len(devices))
	for i, d := range devices {
		ids[i] = d.ID
	}
	slices.Sort(ids)
	return ids
}

// tenancyVerb is a verb run on one of a tenancy fixture's resources under
// a scope, returning what it reached: held is that under tenant a's
// floor, and every that with no floor.
type tenancyVerb struct {
	name        string
	run         func(t *testing.T, r *quarry.Resource[tenancyDevice], s quarry.Scope) ([]string, error)
	held, every []string
}

// tenancyVerbs are the verbs in the order they run on one fixture, each
// seeing the writes before it: the reads first, so no write changes
// what they reach, and the delete last.
func tenancyVerbs() []tenancyVerb {
	keys := quarry.ByKeys(quarry.Key{"d1"}, quarry.Key{"d2"})
	verbs := []tenancyVerb{
		{name: "list", held: []string{"d1"}, every: []string{"d1", "d2"},
			run: func(t *testing.T, r *quarry.Resource[tenancyDevice], s quarry.Scope) ([]string, error) {
				req, err := r.ParseListInput(quarry.ListInput{})
				require.NoError(t, err)
				page, err := r.List(t.Context(), req, s)
				if err != nil {
					return nil, err
				}
				ids := deviceIDs(page.Items)
				return ids, nil
			}},
		{name: "typed page", held: []string{"d1"}, every: []string{"d1", "d2"},
			run: func(t *testing.T, r *quarry.Resource[tenancyDevice], s quarry.Scope) ([]string, error) {
				q := r.Query()
				page, err := q.Page(t.Context(), s)
				if err != nil {
					return nil, err
				}
				ids := deviceIDs(page.Items)
				return ids, nil
			}},
		{name: "typed count", held: []string{"1"}, every: []string{"2"},
			run: func(t *testing.T, r *quarry.Resource[tenancyDevice], s quarry.Scope) ([]string, error) {
				q := r.Query()
				count, err := q.Count(t.Context(), s)
				if err != nil {
					return nil, err
				}
				key := strconv.FormatInt(count.N, 10)
				answer := []string{key}
				return answer, nil
			}},
		{name: "facets", held: []string{"one"}, every: []string{"one", "two"},
			run: func(t *testing.T, r *quarry.Resource[tenancyDevice], s quarry.Scope) ([]string, error) {
				req, err := r.ParseFacets(url.Values{filter.ParamFacets: {"name"}})
				require.NoError(t, err)
				facets, err := r.Facets(t.Context(), req, s)
				if err != nil {
					return nil, err
				}
				var names []string
				for _, bucket := range facets["name"] {
					names = append(names, bucket.Key)
				}
				slices.Sort(names)
				return names, nil
			}},
		{name: "get", held: []string{"d1"}, every: []string{"d1", "d2"},
			run: func(t *testing.T, r *quarry.Resource[tenancyDevice], s quarry.Scope) ([]string, error) {
				req, err := r.ParseGetInput(quarry.GetInput{})
				require.NoError(t, err)
				var ids []string
				for _, id := range []string{"d1", "d2"} {
					row, getErr := r.Get(t.Context(), req, quarry.Key{id}, s)
					if errors.Is(getErr, quarry.ErrNotFound) {
						continue
					}
					if getErr != nil {
						return nil, getErr
					}
					ids = append(ids, row.Item.ID)
				}
				return ids, nil
			}},
		// A created row takes the scope's tenant where the resource has a
		// tenant column, and none otherwise.
		{name: "create", held: []string{"n1@a"}, every: []string{"n1@"},
			run: func(t *testing.T, r *quarry.Resource[tenancyDevice], s quarry.Scope) ([]string, error) {
				row, err := r.ParseCreate([]byte(`{"id":"n1","name":"new"}`))
				require.NoError(t, err)
				res, err := r.Create(t.Context(), []*quarry.CreateRequest{row}, s)
				if err != nil {
					return nil, err
				}
				var created []string
				for _, d := range res.Created {
					tenant := ""
					if d.TenantID != nil {
						tenant = *d.TenantID
					}
					created = append(created, d.ID+"@"+tenant)
				}
				return created, nil
			}},
		{name: "update", held: []string{"d1"}, every: []string{"d1", "d2"},
			run: func(t *testing.T, r *quarry.Resource[tenancyDevice], s quarry.Scope) ([]string, error) {
				p, err := r.ParsePatch([]byte(`[{"op":"replace","path":"/name","value":"renamed"}]`))
				require.NoError(t, err)
				res, err := r.Update(t.Context(), p, keys, s)
				if err != nil {
					return nil, err
				}
				ids := deviceIDs(res.Changed)
				return ids, nil
			}},
		{name: "replace", held: []string{"d1"}, every: []string{"d1", "d2"},
			run: func(t *testing.T, r *quarry.Resource[tenancyDevice], s quarry.Scope) ([]string, error) {
				req, err := r.ParseReplace([]byte(`{"name":"replaced"}`))
				require.NoError(t, err)
				var ids []string
				for _, id := range []string{"d1", "d2"} {
					res, replaceErr := r.Replace(t.Context(), req, quarry.Key{id}, s)
					if errors.Is(replaceErr, quarry.ErrNotFound) {
						continue
					}
					if replaceErr != nil {
						return nil, replaceErr
					}
					ids = append(ids, deviceIDs(res.Changed)...)
				}
				return ids, nil
			}},
		{name: "restore", held: []string{"d3"}, every: []string{"d3", "d4"},
			run: func(t *testing.T, r *quarry.Resource[tenancyDevice], s quarry.Scope) ([]string, error) {
				res, err := r.Restore(t.Context(), quarry.ByKeys(quarry.Key{"d3"}, quarry.Key{"d4"}), s)
				if err != nil {
					return nil, err
				}
				ids := deviceIDs(res.Changed)
				return ids, nil
			}},
		{name: "delete", held: []string{"d1"}, every: []string{"d1", "d2"},
			run: func(t *testing.T, r *quarry.Resource[tenancyDevice], s quarry.Scope) ([]string, error) {
				res, err := r.Delete(t.Context(), keys, s)
				if err != nil {
					return nil, err
				}
				ids := deviceIDs(res.Deleted)
				return ids, nil
			}},
	}
	return verbs
}

// tenancyEachDeclarationAnswersEachScope holds #520's table cell by cell,
// on every verb: a resource with a tenant column is held to the scope's
// tenant and refuses a scope without one (ErrTenantRequired); a global
// resource reaches every row under either scope; a resource that
// declares neither reaches every row without a tenant and refuses one
// (ErrTenantUnbound, coded E2122). A refusal runs no statement and
// writes nothing.
func tenancyEachDeclarationAnswersEachScope(t *testing.T, engine Engine) {
	runOn(t, engine, func(t *testing.T, b sqlBackend) {
		a := quarry.Scope{Tenant: "a"}
		const held, every = "held", "every"
		for _, cell := range []struct {
			name     string
			resource func(f tenancyFixture) *quarry.Resource[tenancyDevice]
			scope    quarry.Scope
			reach    string
			refused  error
		}{
			{"TenantColumn, a tenant", tenancyTenanted, a, held, nil},
			{"TenantColumn, no tenant", tenancyTenanted, quarry.Scope{}, "", quarry.ErrTenantRequired},
			{"Global, a tenant", tenancyGlobal, a, every, nil},
			{"Global, no tenant", tenancyGlobal, quarry.Scope{}, every, nil},
			{"neither, a tenant", tenancyUndeclared, a, "", quarry.ErrTenantUnbound},
			{"neither, no tenant", tenancyUndeclared, quarry.Scope{}, every, nil},
		} {
			t.Run(cell.name, func(t *testing.T) {
				recorder := &stageRecorder{}
				f := openTenancy(t, b.with(observing(recorder)))
				r := cell.resource(f)
				before := f.states(t, b)
				for _, verb := range tenancyVerbs() {
					recorder.take(t)
					reached, err := verb.run(t, r, cell.scope)
					if cell.refused != nil {
						require.ErrorIs(t, err, cell.refused, verb.name)
						assert.Empty(t, recorder.take(t), "%s: no statement runs", verb.name)
						continue
					}
					require.NoError(t, err, verb.name)
					want := verb.every
					if cell.reach == held {
						want = verb.held
					}
					assert.Equal(t, want, reached, verb.name)
				}
				if cell.refused != nil {
					assert.Equal(t, before, f.states(t, b), "a refused verb writes nothing")
				}
			})
		}
	})
}

func tenancyTenanted(f tenancyFixture) *quarry.Resource[tenancyDevice]   { return f.tenanted }
func tenancyGlobal(f tenancyFixture) *quarry.Resource[tenancyDevice]     { return f.global }
func tenancyUndeclared(f tenancyFixture) *quarry.Resource[tenancyDevice] { return f.undeclared }

// tenancyUnboundIsTheServers: ErrTenantUnbound is coded E2122, the
// server's failure, under every verb's error, and a governed scope's
// tenant is not refused: governance, not the tenant, holds its rows, as it
// replaces a tenanted resource's floor.
func tenancyUnboundIsTheServers(t *testing.T, engine Engine) {
	runOn(t, engine, func(t *testing.T, b sqlBackend) {
		f := openTenancy(t, b)
		_, err := tenancyVerbs()[0].run(t, f.undeclared, quarry.Scope{Tenant: "a"})
		coded, ok := quarry.Coded(err)
		require.True(t, ok, "%v", err)
		assert.Equal(t, quarry.ECodeTenantUnbound.String(), coded.Code)
		assert.Equal(t, quarry.ECodeTenantUnbound.ErrorMessage(), coded.Message, "the catalog message alone")

		two := &filter.PolicyConstraints{Constraints: []*filter.PolicyConstraint{{Field: "name", Operator: filter.OpEq, Value: "two"}}}
		for _, tc := range []struct {
			name  string
			r     *quarry.Resource[tenancyDevice]
			scope quarry.Scope
		}{
			{"neither, a tenant and governance", f.undeclared, quarry.Scope{Tenant: "a", Governance: two}},
			{"TenantColumn, governance", f.tenanted, quarry.Scope{Governance: two}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				reached, err := tenancyVerbs()[0].run(t, tc.r, tc.scope)
				require.NoError(t, err)
				assert.Equal(t, []string{"d2"}, reached, "governance admits tenant b's row")
			})
		}
	})
}

// requiringTenancy opens a provider that refuses a resource declaring
// neither TenantColumn nor Global (Variant.RequireTenancy).
func requiringTenancy() sqlBackendOption {
	option := func(b *sqlBackend) { b.variant.RequireTenancy = true }
	return option
}

// tenancyRequiredRefusesTheUndeclared: a provider opened to require
// tenancy refuses a resource that declares neither TenantColumn nor
// Global at New, Definition.Bind and Model.Bind, naming its table, and
// binds and serves the resources that declare either; a provider opened
// without it binds the undeclared resource, which serves the scope with
// no tenant.
func tenancyRequiredRefusesTheUndeclared(t *testing.T, engine Engine) {
	clock := quarry.WithClock(func() time.Time { return createClock })
	deleted := quarry.DeletedColumn("deleted_at")
	list := tenancyVerbs()[0]
	runOn(t, engine, func(t *testing.T, b sqlBackend) {
		t.Run("required", func(t *testing.T) {
			p, db := b.with(requiringTenancy()).open(t)
			loadTenancy(t, b, db)
			refusal := "quarry: tn_devices: " + quarry.ErrTenancyUndeclared.Error()

			_, err := quarry.New[tenancyDevice](p, "tn_devices", deleted, clock)
			require.ErrorIs(t, err, quarry.ErrTenancyUndeclared)
			require.EqualError(t, err, refusal, "New")
			undeclaredDef := quarry.MustDefine[tenancyDevice]("tn_devices", deleted)
			_, err = undeclaredDef.Bind(p, clock)
			require.ErrorIs(t, err, quarry.ErrTenancyUndeclared)
			require.EqualError(t, err, refusal, "Definition.Bind")
			logsDef := quarrytest.Tenanted[tenancyLog]("tn_logs")
			model := quarry.MustModel(quarry.Related(undeclaredDef, "logs", quarry.HasMany(logsDef, "device_id")))
			_, err = model.Bind(p, clock)
			require.ErrorIs(t, err, quarry.ErrTenancyUndeclared)
			require.EqualError(t, err, refusal, "Model.Bind")

			tenanted, err := quarry.New[tenancyDevice](p, "tn_devices", quarry.TenantColumn("tenant_id"), deleted, clock)
			require.NoError(t, err)
			globalDef := quarry.MustDefine[tenancyDevice]("tn_devices", quarry.Global(), deleted)
			global, err := globalDef.Bind(p, clock)
			require.NoError(t, err)
			require.NoError(t, p.Check(t.Context()))
			reached, err := list.run(t, tenanted, quarry.Scope{Tenant: "a"})
			require.NoError(t, err)
			assert.Equal(t, list.held, reached, "TenantColumn holds the tenant's rows")
			reached, err = list.run(t, global, quarry.Scope{Tenant: "a"})
			require.NoError(t, err)
			assert.Equal(t, list.every, reached, "Global reaches every row")
		})
		t.Run("not required", func(t *testing.T) {
			p, db := b.open(t)
			loadTenancy(t, b, db)
			undeclared, err := quarry.New[tenancyDevice](p, "tn_devices", deleted, clock)
			require.NoError(t, err)
			require.NoError(t, p.Check(t.Context()))
			reached, err := list.run(t, undeclared, quarry.Scope{})
			require.NoError(t, err)
			assert.Equal(t, list.every, reached, "the undeclared resource serves the scope with no tenant")
		})
	})
}

// tenancyGlobalHoldsItsRelationsToTheTenant: a global resource reaches
// every row under a tenant scope, and its relation to a tenant-scoped
// target is held to the tenant, in an include and in a filter.
func tenancyGlobalHoldsItsRelationsToTheTenant(t *testing.T, engine Engine) {
	runOn(t, engine, func(t *testing.T, b sqlBackend) {
		f := openTenancy(t, b)
		include, err := f.global.ParseListInput(quarry.ListInput{Include: []string{"logs"}})
		require.NoError(t, err)
		errorLogs, err := f.global.ParseListInput(quarry.ListInput{Filter: `{"logs":{"$some":{"level":"error"}}}`})
		require.NoError(t, err)
		for _, tc := range []struct {
			tenant   string
			logs     map[string][]string
			erroring []string
		}{
			{"a", map[string][]string{"d1": {"l1"}}, []string{"d1"}},
			{"b", map[string][]string{"d1": {"l2"}, "d2": {"l3"}}, []string{"d2"}},
		} {
			t.Run("tenant "+tc.tenant, func(t *testing.T) {
				s := quarry.Scope{Tenant: tc.tenant}
				page, err := f.global.List(t.Context(), include, s)
				require.NoError(t, err)
				assert.Equal(t, []string{"d1", "d2"}, deviceIDs(page.Items), "every device")
				assert.Equal(t, tc.logs, page.Relations["logs"], "the tenant's logs alone")
				page, err = f.global.List(t.Context(), errorLogs, s)
				require.NoError(t, err)
				assert.Equal(t, tc.erroring, deviceIDs(page.Items), "a device with an error log of the tenant's")
			})
		}
	})
}
