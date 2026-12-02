//go:build unit

package quarry_test

import (
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/quarry"
	"github.com/ashtonian/pkg/quarry/core"
	"github.com/ashtonian/pkg/quarry/filter"
	"github.com/ashtonian/pkg/quarry/internal/quarrytest"
)

// modelInOrder declares rels in a model in order, or reversed: the
// tenant graph's checks hold whichever relation a model declares first.
func modelInOrder(ownerFirst bool, rels ...quarry.ModelRelation) (*quarry.Model, error) {
	if !ownerFirst {
		rels = slices.Clone(rels)
		slices.Reverse(rels)
	}
	model, err := quarry.NewModel(rels...)
	return model, err
}

func declarationOrders(t *testing.T, run func(t *testing.T, ownerFirst bool)) {
	t.Run("owner first", func(t *testing.T) { run(t, true) })
	t.Run("target first", func(t *testing.T) { run(t, false) })
}

// boundTenanted is table, its tenant column tenant_id, bound alone.
func boundTenanted[T any](t *testing.T, table string) *quarry.Resource[T] {
	t.Helper()
	def := quarrytest.Tenanted[T](table)
	r, err := def.Bind(onPostgres)
	require.NoError(t, err)
	return r
}

// listThrough builds a model of rels, in order or reversed, binds it and
// returns owner's page statement's arguments for filterJSON under a tenant.
func listThrough[T any](t *testing.T, owner *quarry.Definition[T], filterJSON string, ownerFirst bool, rels ...quarry.ModelRelation) (func(t *testing.T, tenant string) ([]any, error), error) {
	t.Helper()
	model, err := modelInOrder(ownerFirst, rels...)
	if err != nil {
		return nil, err
	}
	bound := quarrytest.BindModel(t, model, onPostgres)
	r := quarry.Of(bound, owner)
	list := func(t *testing.T, tenant string) ([]any, error) {
		args, listErr := listArgs(t, r, filterJSON, tenant)
		return args, listErr
	}
	return list, nil
}

// listArgs is the page statement's arguments for filterJSON under tenant.
func listArgs[T any](t *testing.T, r *quarry.Resource[T], filterJSON, tenant string) ([]any, error) {
	t.Helper()
	req, err := r.ParseListInput(quarry.ListInput{Filter: filterJSON})
	require.NoError(t, err)
	plan, err := r.BuildList(req, quarry.Scope{Tenant: tenant})
	if err != nil {
		return nil, err
	}
	return plan.Page.Args, nil
}

func TestTenantKey_EveryDepthBindsOneType(t *testing.T) {
	t.Run("a depth-two tenant column of another type is refused", func(t *testing.T) {
		tests := []struct {
			name      string
			relations func() []quarry.ModelRelation
		}{
			{"integer owner, string at depth two", func() []quarry.ModelRelation {
				devices, commands, logs := quarrytest.Tenanted[quarrytest.GraphDevice[int]]("devices"), quarrytest.Global[quarrytest.UntenantedCommand]("commands"), quarrytest.Tenanted[quarrytest.GraphLog[string]]("logs")
				rels := []quarry.ModelRelation{
					quarry.Related(devices, "commands", quarry.HasMany(commands, "device_id", quarry.Indexed())),
					quarry.Related(commands, "logs", quarry.HasMany(logs, "command_id", quarry.Indexed())),
				}
				return rels
			}},
			{"string owner, integer at depth two", func() []quarry.ModelRelation {
				devices, commands, logs := quarrytest.Tenanted[quarrytest.GraphDevice[string]]("devices"), quarrytest.Global[quarrytest.UntenantedCommand]("commands"), quarrytest.Tenanted[quarrytest.GraphLog[int]]("logs")
				rels := []quarry.ModelRelation{
					quarry.Related(devices, "commands", quarry.HasMany(commands, "device_id", quarry.Indexed())),
					quarry.Related(commands, "logs", quarry.HasMany(logs, "command_id", quarry.Indexed())),
				}
				return rels
			}},
			{"through a policy-scoped target's relations", func() []quarry.ModelRelation {
				devices, commands, logs := quarrytest.Tenanted[quarrytest.GraphDevice[int]]("devices"), quarrytest.Tenanted[quarrytest.GraphCommand[string]]("commands"), quarrytest.Tenanted[quarrytest.GraphLog[string]]("logs")
				rels := []quarry.ModelRelation{
					quarry.Related(devices, "commands", quarry.HasMany(commands, "device_id", quarry.PolicyScoped(), quarry.Indexed())),
					quarry.Related(commands, "logs", quarry.HasMany(logs, "command_id", quarry.Indexed())),
				}
				return rels
			}},
			{"through a cycle", func() []quarry.ModelRelation {
				devices, commands, logs := quarrytest.Tenanted[quarrytest.GraphDevice[int]]("devices"), quarrytest.Global[quarrytest.UntenantedCommand]("commands"), quarrytest.Tenanted[quarrytest.GraphLog[string]]("logs")
				rels := []quarry.ModelRelation{
					quarry.Related(devices, "commands", quarry.HasMany(commands, "device_id", quarry.Indexed())),
					quarry.Related(commands, "device", quarry.BelongsTo(devices, "device_id")),
					quarry.Related(commands, "logs", quarry.HasMany(logs, "command_id", quarry.Indexed())),
				}
				return rels
			}},
		}
		for _, tt := range tests {
			t.Run(tt.name, func(t *testing.T) {
				declarationOrders(t, func(t *testing.T, ownerFirst bool) {
					_, err := modelInOrder(ownerFirst, tt.relations()...)
					assert.ErrorContains(t, err, "hold different types")
				})
			})
		}
	})

	t.Run("a refused model leaves its definitions as they were", func(t *testing.T) {
		devices, commands := quarrytest.Tenanted[quarrytest.GraphDevice[int]]("devices"), quarrytest.Global[quarrytest.UntenantedCommand]("commands")
		uuidLogs, int32Logs := quarrytest.Tenanted[quarrytest.GraphLog[uuid.UUID]]("logs"), quarrytest.Tenanted[quarrytest.GraphLog[int32]]("logs")
		toCommands := quarry.Related(devices, "commands", quarry.HasMany(commands, "device_id", quarry.Indexed()))
		_, err := quarry.NewModel(toCommands, quarry.Related(commands, "logs", quarry.HasMany(uuidLogs, "command_id", quarry.Indexed())))
		require.Error(t, err)

		assert.NotContains(t, commands.Schema().Filter.Fields, "logs", "the refused relation is not declared")
		alone := quarry.MustModel(toCommands)
		aloneSet := quarrytest.BindModel(t, alone, onPostgres)
		commandsAlone := quarry.Of(aloneSet, commands)
		_, err = listArgs(t, commandsAlone, "", "t-44")
		require.NoError(t, err, "commands reaches no UUID column")
		model, err := quarry.NewModel(toCommands, quarry.Related(commands, "logs", quarry.HasMany(int32Logs, "command_id", quarry.Indexed())))
		require.NoError(t, err, "the refused target is not reached")
		bound := quarrytest.BindModel(t, model, onPostgres)
		devicesBound := quarry.Of(bound, devices)
		args, err := listArgs(t, devicesBound, quarrytest.DepthTwoFilter, "44")
		require.NoError(t, err)
		assert.Contains(t, args, "44")
	})

	t.Run("an owner without a tenant binds a depth-two column's type", func(t *testing.T) {
		declarationOrders(t, func(t *testing.T, ownerFirst bool) {
			devicesDef, commands, logs := quarrytest.Global[quarrytest.UntenantedDevice]("devices"), quarrytest.Global[quarrytest.UntenantedCommand]("commands"), quarrytest.Tenanted[quarrytest.GraphLog[int]]("logs")
			model, err := modelInOrder(ownerFirst,
				quarry.Related(devicesDef, "commands", quarry.HasMany(commands, "device_id", quarry.Indexed())),
				quarry.Related(commands, "logs", quarry.HasMany(logs, "command_id", quarry.Indexed())))
			require.NoError(t, err)
			bound := quarrytest.BindModel(t, model, onPostgres)
			devices := quarry.Of(bound, devicesDef)

			args, err := listArgs(t, devices, quarrytest.DepthTwoFilter, "44")
			require.NoError(t, err)
			assert.Contains(t, args, "44", "the tenant binds as the integer's canonical text")
			_, err = listArgs(t, devices, quarrytest.DepthTwoFilter, "t-44")
			assert.ErrorIs(t, err, quarry.ErrTenantInvalid)
		})
	})
}

func TestTenantKey_IntegersAreRangeCheckedAgainstEveryColumn(t *testing.T) {
	const viaCommands = `{"commands":{"$some":{"status":"sent"}}}`
	tests := []struct {
		name string
		// declare relates integer tenant columns of two kinds and returns
		// the owner's list through a relation.
		declare func(t *testing.T, ownerFirst bool) (list func(t *testing.T, tenant string) ([]any, error), err error)
		refused []string
	}{
		{
			name: "int64 owner, int32 target",
			declare: func(t *testing.T, ownerFirst bool) (func(*testing.T, string) ([]any, error), error) {
				devices, commands := quarrytest.Tenanted[quarrytest.GraphDevice[int64]]("devices"), quarrytest.Tenanted[quarrytest.GraphCommand[int32]]("commands")
				list, err := listThrough(t, devices, viaCommands, ownerFirst,
					quarry.Related(devices, "commands", quarry.HasMany(commands, "device_id", quarry.Indexed())))
				return list, err
			},
			refused: []string{"3000000000", "-2147483649"},
		},
		{
			name: "an owner without a tenant, int32 and int64 targets",
			declare: func(t *testing.T, ownerFirst bool) (func(*testing.T, string) ([]any, error), error) {
				devices := quarrytest.Global[quarrytest.UntenantedDevice]("devices")
				narrow, wide := quarrytest.Tenanted[quarrytest.GraphCommand[int32]]("commands"), quarrytest.Tenanted[quarrytest.GraphCommand[int64]]("jobs")
				list, err := listThrough(t, devices, `{"jobs":{"$some":{"status":"sent"}}}`, ownerFirst,
					quarry.Related(devices, "commands", quarry.HasMany(narrow, "device_id", quarry.Indexed())),
					quarry.Related(devices, "jobs", quarry.HasMany(wide, "device_id", quarry.Indexed())))
				return list, err
			},
			refused: []string{"3000000000"},
		},
		{
			name: "int64 owner, int32 at depth two",
			declare: func(t *testing.T, ownerFirst bool) (func(*testing.T, string) ([]any, error), error) {
				devices, commands, logs := quarrytest.Tenanted[quarrytest.GraphDevice[int64]]("devices"), quarrytest.Global[quarrytest.UntenantedCommand]("commands"), quarrytest.Tenanted[quarrytest.GraphLog[int32]]("logs")
				list, err := listThrough(t, devices, quarrytest.DepthTwoFilter, ownerFirst,
					quarry.Related(devices, "commands", quarry.HasMany(commands, "device_id", quarry.Indexed())),
					quarry.Related(commands, "logs", quarry.HasMany(logs, "command_id", quarry.Indexed())))
				return list, err
			},
			refused: []string{"3000000000"},
		},
		{
			name: "uint64 owner, int32 target",
			declare: func(t *testing.T, ownerFirst bool) (func(*testing.T, string) ([]any, error), error) {
				devices, commands := quarrytest.Tenanted[quarrytest.GraphDevice[uint64]]("devices"), quarrytest.Tenanted[quarrytest.GraphCommand[int32]]("commands")
				list, err := listThrough(t, devices, viaCommands, ownerFirst,
					quarry.Related(devices, "commands", quarry.HasMany(commands, "device_id", quarry.Indexed())))
				return list, err
			},
			refused: []string{"-1", "3000000000", "+44"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			declarationOrders(t, func(t *testing.T, ownerFirst bool) {
				list, err := tt.declare(t, ownerFirst)
				require.NoError(t, err, "integer columns of different widths agree")
				for _, tenant := range tt.refused {
					_, err := list(t, tenant)
					require.ErrorIs(t, err, quarry.ErrTenantInvalid, tenant)
				}
				args, err := list(t, "44")
				require.NoError(t, err)
				assert.Contains(t, args, "44")
			})
		})
	}
}

func TestTenantKey_StringBesideUUIDBindsTheCanonicalUUID(t *testing.T) {
	const given, canonical = "3F2504E0-4F89-41D3-9A0C-0305E82C3301", "3f2504e0-4f89-41d3-9a0c-0305e82c3301"
	const viaCommands = `{"commands":{"$some":{"status":"sent"}}}`
	tests := []struct {
		name    string
		declare func(t *testing.T, ownerFirst bool) (func(t *testing.T, tenant string) ([]any, error), error)
	}{
		{"uuid owner, string target", func(t *testing.T, ownerFirst bool) (func(*testing.T, string) ([]any, error), error) {
			devices, commands := quarrytest.Tenanted[quarrytest.GraphDevice[uuid.UUID]]("devices"), quarrytest.Tenanted[quarrytest.GraphCommand[string]]("commands")
			list, err := listThrough(t, devices, viaCommands, ownerFirst,
				quarry.Related(devices, "commands", quarry.HasMany(commands, "device_id", quarry.Indexed())))
			return list, err
		}},
		{"string owner, uuid target", func(t *testing.T, ownerFirst bool) (func(*testing.T, string) ([]any, error), error) {
			devices, commands := quarrytest.Tenanted[quarrytest.GraphDevice[string]]("devices"), quarrytest.Tenanted[quarrytest.GraphCommand[uuid.UUID]]("commands")
			list, err := listThrough(t, devices, viaCommands, ownerFirst,
				quarry.Related(devices, "commands", quarry.HasMany(commands, "device_id", quarry.Indexed())))
			return list, err
		}},
		{"string owner, uuid at depth two", func(t *testing.T, ownerFirst bool) (func(*testing.T, string) ([]any, error), error) {
			devices, commands, logs := quarrytest.Tenanted[quarrytest.GraphDevice[string]]("devices"), quarrytest.Global[quarrytest.UntenantedCommand]("commands"), quarrytest.Tenanted[quarrytest.GraphLog[uuid.UUID]]("logs")
			list, err := listThrough(t, devices, quarrytest.DepthTwoFilter, ownerFirst,
				quarry.Related(devices, "commands", quarry.HasMany(commands, "device_id", quarry.Indexed())),
				quarry.Related(commands, "logs", quarry.HasMany(logs, "command_id", quarry.Indexed())))
			return list, err
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			declarationOrders(t, func(t *testing.T, ownerFirst bool) {
				list, err := tt.declare(t, ownerFirst)
				require.NoError(t, err, "a string column holds a UUID's text")
				args, err := list(t, given)
				require.NoError(t, err)
				assert.Contains(t, args, canonical)
				assert.NotContains(t, args, given, "every tenant column binds the canonical text")
				_, err = list(t, "t-44")
				assert.ErrorIs(t, err, quarry.ErrTenantInvalid, "a UUID column is reached")
			})
		})
	}

	t.Run("an integer beside a UUID is refused", func(t *testing.T) {
		devices, commands := quarrytest.Tenanted[quarrytest.GraphDevice[uuid.UUID]]("devices"), quarrytest.Tenanted[quarrytest.GraphCommand[int]]("commands")
		_, err := quarry.NewModel(quarry.Related(devices, "commands", quarry.HasMany(commands, "device_id", quarry.Indexed())))
		assert.ErrorContains(t, err, "hold different types")
	})
}

func TestTenantKey_PairTablesBindTheResourceKey(t *testing.T) {
	pairs := quarry.Junction{Table: "device_tags", Source: []string{"device_id"}, Target: []string{"tag_id"}, Tenant: "tenant_id"}

	t.Run("an owner without a tenant binds its typed key into every pair table", func(t *testing.T) {
		tests := []struct {
			name  string
			typed func(devices *quarry.Definition[quarrytest.UntenantedDevice]) []quarry.ModelRelation
		}{
			{"a typed target", func(devices *quarry.Definition[quarrytest.UntenantedDevice]) []quarry.ModelRelation {
				commands := quarrytest.Tenanted[quarrytest.GraphCommand[int]]("commands")
				rels := []quarry.ModelRelation{quarry.Related(devices, "commands", quarry.HasMany(commands, "device_id", quarry.Indexed()))}
				return rels
			}},
			{"a typed column at depth two", func(devices *quarry.Definition[quarrytest.UntenantedDevice]) []quarry.ModelRelation {
				commands := quarrytest.Global[quarrytest.UntenantedCommand]("commands")
				logs := quarrytest.Tenanted[quarrytest.GraphLog[int]]("logs")
				rels := []quarry.ModelRelation{
					quarry.Related(commands, "logs", quarry.HasMany(logs, "command_id", quarry.Indexed())),
					quarry.Related(devices, "commands", quarry.HasMany(commands, "device_id", quarry.Indexed())),
				}
				return rels
			}},
		}
		for _, tt := range tests {
			t.Run(tt.name, func(t *testing.T) {
				declarationOrders(t, func(t *testing.T, ownerFirst bool) {
					devices := quarrytest.Global[quarrytest.UntenantedDevice]("devices")
					tags := quarrytest.Global[quarrytest.UntenantedTag]("tags")
					toTags := quarry.Related(devices, "tags", quarry.ManyToMany(tags, pairs, quarry.Indexed()))
					rels := tt.typed(devices)
					rels = append(rels, toTags)
					list, err := listThrough(t, devices, `{"tags":20}`, ownerFirst, rels...)
					require.NoError(t, err)

					args, err := list(t, "44")
					require.NoError(t, err)
					assert.Contains(t, args, "44", "the pair table's tenant is the request's one tenant")
					_, err = list(t, "t-44")
					assert.ErrorIs(t, err, quarry.ErrTenantInvalid, "the pair table's tenant is read as the typed column's")
				})
			})
		}
	})

	t.Run("a graph without a typed tenant column binds the text", func(t *testing.T) {
		devices := quarrytest.Global[quarrytest.UntenantedDevice]("devices")
		tags := quarrytest.Global[quarrytest.UntenantedTag]("tags")
		list, err := listThrough(t, devices, `{"tags":20}`, true, quarry.Related(devices, "tags", quarry.ManyToMany(tags, pairs, quarry.Indexed())))
		require.NoError(t, err)
		args, err := list(t, "t-44")
		require.NoError(t, err)
		assert.Contains(t, args, "t-44")
	})
}

func TestBuildUpdateBatch_RefusesAnInvalidTenantBeforeItsRows(t *testing.T) {
	devices := boundTenanted[quarrytest.GraphDevice[int32]](t, "devices")
	duplicate := func() []quarry.RowUpdate {
		p, err := devices.ParseMergePatch([]byte(`{"name":"renamed"}`))
		require.NoError(t, err)
		rows := []quarry.RowUpdate{{Key: quarry.Key{1}, Patch: p}, {Key: quarry.Key{1}, Patch: p}}
		return rows
	}
	tests := []struct {
		name string
		rows []quarry.RowUpdate
	}{
		{"no rows", nil},
		{"rows the batch would refuse", duplicate()},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := devices.BuildUpdateBatch(tt.rows, quarry.Scope{Tenant: "t-44"})
			assert.ErrorIs(t, err, quarry.ErrTenantInvalid)
		})
	}
}

func TestTenantKey_ErrorsNameEachPartOnce(t *testing.T) {
	type floatTenant struct {
		ID       int     `json:"id" db:"id"`
		TenantID float64 `json:"-"  db:"tenant_id"`
	}
	tests := []struct {
		name string
		err  func() error
		want string
	}{
		{
			name: "the resource's own column",
			err: func() error {
				devices := boundTenanted[quarrytest.GraphDevice[int32]](t, "devices")
				_, err := listArgs(t, devices, "", "abc")
				return err
			},
			want: `quarry: devices: Scope.Tenant is not a value of the tenant column's type: tenant_id: "abc" is not a decimal integer`,
		},
		{
			name: "a related column",
			err: func() error {
				devices, commands := quarrytest.Tenanted[quarrytest.GraphDevice[int64]]("devices"), quarrytest.Tenanted[quarrytest.GraphCommand[int32]]("commands")
				list, err := listThrough(t, devices, "", true, quarry.Related(devices, "commands", quarry.HasMany(commands, "device_id", quarry.Indexed())))
				require.NoError(t, err)
				_, err = list(t, "3000000000")
				return err
			},
			want: `quarry: devices: Scope.Tenant is not a value of the tenant column's type: commands.tenant_id: 3000000000 overflows int32`,
		},
		{
			name: "beyond 64 bits",
			err: func() error {
				devices := boundTenanted[quarrytest.GraphDevice[uint64]](t, "devices")
				_, err := listArgs(t, devices, "", "18446744073709551616")
				return err
			},
			want: `quarry: devices: Scope.Tenant is not a value of the tenant column's type: tenant_id: 18446744073709551616 overflows uint64`,
		},
		{
			name: "a type that is no tenant key",
			err: func() error {
				_, err := quarry.New[floatTenant](onPostgres, "readings", quarry.TenantColumn("tenant_id"))
				return err
			},
			want: `quarry: readings: tenant column tenant_id is float; a tenant key is a string, a UUID or an integer`,
		},
		{
			name: "a target of another type",
			err: func() error {
				devices, commands := quarrytest.Tenanted[quarrytest.GraphDevice[int]]("devices"), quarrytest.Tenanted[quarrytest.GraphCommand[string]]("commands")
				_, err := quarry.NewModel(quarry.Related(devices, "commands", quarry.HasMany(commands, "device_id", quarry.Indexed())))
				return err
			},
			want: `quarry: devices: relation "commands": tenant columns tenant_id (int) and commands.tenant_id (string) hold different types, but one request binds its tenant to both`,
		},
		{
			name: "a dependant reaching another type",
			err: func() error {
				devices, commands, logs := quarrytest.Tenanted[quarrytest.GraphDevice[int]]("devices"), quarrytest.Global[quarrytest.UntenantedCommand]("commands"), quarrytest.Tenanted[quarrytest.GraphLog[string]]("logs")
				_, err := quarry.NewModel(
					quarry.Related(devices, "commands", quarry.HasMany(commands, "device_id", quarry.Indexed())),
					quarry.Related(commands, "logs", quarry.HasMany(logs, "command_id", quarry.Indexed())))
				return err
			},
			want: `quarry: commands: relation "logs": devices binds one request's tenant to tenant columns devices.tenant_id (int) and logs.tenant_id (string), which hold different types`,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.EqualError(t, tt.err(), tt.want)
		})
	}
}

type int32TenantDevice struct {
	ID       int    `json:"id"   db:"id"   quarry:"filter,sort"`
	TenantID int32  `json:"-"    db:"tenant_id"`
	Name     string `json:"name" db:"name" quarry:"filter,sort,patch"`
}

type uint64TenantDevice struct {
	ID       int    `json:"id"   db:"id"   quarry:"filter,sort"`
	TenantID uint64 `json:"-"    db:"tenant_id"`
	Name     string `json:"name" db:"name" quarry:"filter,sort,patch"`
}

type uuidTenantDevice struct {
	ID       int       `json:"id"   db:"id"   quarry:"filter,sort"`
	TenantID uuid.UUID `json:"-"    db:"tenant_id"`
	Name     string    `json:"name" db:"name" quarry:"filter,sort,patch"`
}

type stringTenantDevice struct {
	ID       int    `json:"id"   db:"id"   quarry:"filter,sort"`
	TenantID string `json:"-"    db:"tenant_id"`
	Name     string `json:"name" db:"name" quarry:"filter,sort,patch"`
}

// tenantKeyCase builds a plan's statements for a resource with one tenant
// key type.
type tenantKeyCase struct {
	name  string
	build func(t *testing.T, tenant string) (list, count, update quarry.Statement, err error)
}

func tenantKeyStatements[T any](t *testing.T, tenant string) (quarry.Statement, quarry.Statement, quarry.Statement, error) {
	t.Helper()
	r, err := quarry.New[T](onPostgres, "devices", quarry.TenantColumn("tenant_id"))
	require.NoError(t, err)
	req, err := r.ParseListInput(quarry.ListInput{IncludeTotal: filter.TotalExact})
	require.NoError(t, err)
	plan, err := r.BuildList(req, quarry.Scope{Tenant: tenant})
	if err != nil {
		return quarry.Statement{}, quarry.Statement{}, quarry.Statement{}, err
	}
	p, err := r.ParseMergePatch([]byte(`{"name":"renamed"}`))
	require.NoError(t, err)
	update, err := r.BuildUpdate(p, quarry.ByID(1), quarry.Scope{Tenant: tenant})
	if err != nil {
		return quarry.Statement{}, quarry.Statement{}, quarry.Statement{}, err
	}
	owner := ownerOf(t, update)
	return plan.Page, *plan.Count, owner, nil
}

func tenantKeyCases() []tenantKeyCase {
	cases := []tenantKeyCase{
		{"int32", tenantKeyStatements[int32TenantDevice]},
		{"uint64", tenantKeyStatements[uint64TenantDevice]},
		{"uuid", tenantKeyStatements[uuidTenantDevice]},
		{"string", tenantKeyStatements[stringTenantDevice]},
	}
	return cases
}

func TestTenantColumn_BindsTheKeyType(t *testing.T) {
	want := map[string]struct {
		tenant string
		bound  any
	}{
		"int32":  {"44", "44"},
		"uint64": {"9223372036854775807", "9223372036854775807"},
		"uuid":   {"3F2504E0-4F89-41D3-9A0C-0305E82C3301", "3f2504e0-4f89-41d3-9a0c-0305e82c3301"},
		"string": {"t-44", "t-44"},
	}
	for _, tc := range tenantKeyCases() {
		t.Run(tc.name, func(t *testing.T) {
			w := want[tc.name]
			list, count, update, err := tc.build(t, w.tenant)
			require.NoError(t, err)
			for _, st := range []quarry.Statement{list, count, update} {
				assert.Contains(t, st.Args, w.bound, st.SQL)
				if w.bound != w.tenant {
					assert.NotContains(t, st.Args, w.tenant, "the text is normalized, never bound as given")
				}
			}
		})
	}

	// An unsigned tenant column holds only the integers every provider
	// stores, so a tenant beyond them is the server's mistake.
	_, _, _, err := tenantKeyStatements[uint64TenantDevice](t, "9223372036854775808")
	require.ErrorIs(t, err, quarry.ErrTenantInvalid)
	require.ErrorIs(t, err, core.ErrIntegerBeyondStorage)
}

func TestTenantColumn_RefusesTextTheKeyCannotHold(t *testing.T) {
	invalid := map[string][]string{
		"int32":  {"abc", "4.4", "1e3", " 44", "44 ", "0x2c", "2147483648", "-2147483649"},
		"uint64": {"-1", "18446744073709551616", "1.0"},
		"uuid":   {"not-a-uuid", "3f2504e0"},
	}
	for _, tc := range tenantKeyCases() {
		for _, tenant := range invalid[tc.name] {
			t.Run(tc.name+"/"+tenant, func(t *testing.T) {
				_, _, _, err := tc.build(t, tenant)
				assert.ErrorIs(t, err, quarry.ErrTenantInvalid)
			})
		}
		t.Run(tc.name+"/empty", func(t *testing.T) {
			_, _, _, err := tc.build(t, "")
			assert.ErrorIs(t, err, quarry.ErrTenantRequired)
		})
	}
}

func TestTenantColumn_RefusesTypesThatAreNoTenantKey(t *testing.T) {
	type floatTenant struct {
		ID       int     `json:"id" db:"id"`
		TenantID float64 `json:"-"  db:"tenant_id"`
	}
	type timeTenant struct {
		ID       int       `json:"id" db:"id"`
		TenantID time.Time `json:"-"  db:"tenant_id"`
	}
	_, err := quarry.New[floatTenant](onPostgres, "a", quarry.TenantColumn("tenant_id"))
	require.ErrorContains(t, err, "a tenant key is a string, a UUID or an integer")
	_, err = quarry.New[timeTenant](onPostgres, "b", quarry.TenantColumn("tenant_id"))
	assert.ErrorContains(t, err, "a tenant key is a string, a UUID or an integer")
}

type tenantKeyLabel struct {
	ID       string `json:"id"        db:"id"        quarry:"filter,sort"`
	TenantID string `json:"-"         db:"tenant_id"`
	DeviceID int    `json:"device_id" db:"device_id" quarry:"filter"`
	Label    string `json:"label"     db:"label"     quarry:"filter"`
}

func TestNewModel_TenantKeysAgree(t *testing.T) {
	commands := quarry.MustDefine[quarrytest.TenantKeyCommand]("commands", quarry.TenantColumn("tenant_id"))
	labels := quarry.MustDefine[tenantKeyLabel]("labels", quarry.TenantColumn("tenant_id"))

	t.Run("a target holding the tenant as another type is refused", func(t *testing.T) {
		devices := quarry.MustDefine[int32TenantDevice]("devices", quarry.TenantColumn("tenant_id"))
		_, err := quarry.NewModel(quarry.Related(devices, "labels", quarry.HasMany(labels, "device_id")))
		assert.ErrorContains(t, err, "tenant columns tenant_id (int) and labels.tenant_id (string) hold different types")
	})

	t.Run("a policy-scoped target's tenancy is its policy's", func(t *testing.T) {
		devices := quarry.MustDefine[int32TenantDevice]("devices", quarry.TenantColumn("tenant_id"))
		model, err := quarry.NewModel(quarry.Related(devices, "labels", quarry.HasMany(labels, "device_id", quarry.PolicyScoped())))
		require.NoError(t, err)
		quarrytest.BindModel(t, model, onPostgres)
	})

	t.Run("an owner without a tenant takes its target's key type", func(t *testing.T) {
		devicesDef := quarrytest.Global[quarrytest.UntenantedDevice]("devices")
		model := quarry.MustModel(quarry.Related(devicesDef, "commands", quarry.HasMany(commands, "device_id", quarry.Indexed())))
		bound := quarrytest.BindModel(t, model, onPostgres)
		devices := quarry.Of(bound, devicesDef)
		req, err := devices.ParseListInput(quarry.ListInput{Filter: `{"commands":{"$some":{"status":"pending"}}}`})
		require.NoError(t, err)
		plan, err := devices.BuildList(req, quarry.Scope{Tenant: "44"})
		require.NoError(t, err)
		assert.Contains(t, plan.Page.Args, "44")

		_, err = devices.BuildList(req, quarry.Scope{Tenant: "t-44"})
		assert.ErrorIs(t, err, quarry.ErrTenantInvalid)
	})

	t.Run("includes bind the typed key", func(t *testing.T) {
		junction := quarry.Junction{Table: "device_commands", Source: []string{"device_id"}, Target: []string{"command_id"}, Tenant: "tenant_id"}
		devicesDef := quarry.MustDefine[int32TenantDevice]("devices", quarry.TenantColumn("tenant_id"))
		model := quarry.MustModel(quarry.Related(devicesDef, "commands", quarry.ManyToMany(commands, junction, quarry.Includable(), quarry.Writable())))
		bound := quarrytest.BindModel(t, model, onPostgres)
		devices := quarry.Of(bound, devicesDef)

		req, err := devices.ParseListInput(quarry.ListInput{Include: []string{"commands"}})
		require.NoError(t, err)
		plan, err := devices.BuildList(req, quarry.Scope{Tenant: "44"})
		require.NoError(t, err)
		includes, err := devices.IncludeQueries(plan, []quarry.Key{{1}})
		require.NoError(t, err)
		require.Len(t, includes, 1)
		assert.Contains(t, includes[0].Args, "44")
		_, err = devices.BuildList(req, quarry.Scope{Tenant: "3000000000"})
		assert.ErrorIs(t, err, quarry.ErrTenantInvalid, "the junction's tenant is read as the int32 column's")
	})
}

func TestDefine_RefusesGlobalWithTenantColumn(t *testing.T) {
	_, err := quarry.Define[quarrytest.GraphDevice[int]]("devices", quarry.Global(), quarry.TenantColumn("tenant_id"))
	assert.ErrorContains(t, err, `quarry: devices: Global and TenantColumn("tenant_id") exclude each other`)
}

// The schema document says whose rows a resource holds; a type registered
// without a resource says nothing of it.
func TestSchema_StatesTheTenancy(t *testing.T) {
	tests := []struct {
		name string
		doc  *quarry.SchemaResponse
		want quarry.Tenancy
	}{
		{"TenantColumn", quarrytest.Tenanted[quarrytest.GraphDevice[int]]("devices").Schema(), quarry.TenancyTenant},
		{"Global", quarrytest.Global[quarrytest.UntenantedDevice]("devices").Schema(), quarry.TenancyGlobal},
		{"neither", quarry.MustDefine[quarrytest.UntenantedDevice]("devices").Schema(), quarry.TenancyNone},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, tt.doc.Tenancy)
		})
	}
	reg := quarry.NewSchemaRegistry()
	require.NoError(t, quarry.Register[quarrytest.UntenantedDevice](reg))
	names := reg.ResourceNames()
	require.Len(t, names, 1)
	doc := reg.SchemaFor(names[0])
	require.NotNil(t, doc)
	assert.Empty(t, doc.Tenancy, "a type registered without a resource")
}

// unboundDevice is a device whose resource declares neither TenantColumn
// nor Global.
type unboundDevice struct {
	ID        int        `json:"id"         db:"id"         quarry:"filter,sort"`
	Name      string     `json:"name"       db:"name"       quarry:"filter,patch,facet" facet:"terms:10"`
	DeletedAt *time.Time `json:"deleted_at" db:"deleted_at"`
}

// Every builder refuses a scope naming a tenant on a resource that
// declares neither TenantColumn nor Global, as every verb does (the
// corpus's Tenancy cases); without a tenant, each builds.
func TestBuilders_RefuseAnUnboundTenant(t *testing.T) {
	devices := quarry.MustNew[unboundDevice](onPostgres, "devices", quarry.DeletedColumn("deleted_at"))
	list, err := devices.ParseListInput(quarry.ListInput{Facets: []string{"name"}})
	require.NoError(t, err)
	p, err := devices.ParseMergePatch([]byte(`{"name":"renamed"}`))
	require.NoError(t, err)
	row, err := devices.ParseCreate([]byte(`{"id":1,"name":"one"}`))
	require.NoError(t, err)
	target := quarry.ByID(1)
	builders := []struct {
		name  string
		build func(s quarry.Scope) error
	}{
		{"list", func(s quarry.Scope) error {
			_, buildErr := devices.BuildList(list, s)
			return buildErr
		}},
		{"facets", func(s quarry.Scope) error {
			_, buildErr := devices.BuildFacets(list, s)
			return buildErr
		}},
		{"create", func(s quarry.Scope) error {
			_, buildErr := devices.BuildCreate(t.Context(), []*quarry.CreateRequest{row}, s)
			return buildErr
		}},
		{"update", func(s quarry.Scope) error {
			_, buildErr := devices.BuildUpdate(p, target, s)
			return buildErr
		}},
		{"update batch", func(s quarry.Scope) error {
			_, buildErr := devices.BuildUpdateBatch([]quarry.RowUpdate{{Key: quarry.Key{1}, Patch: p}}, s)
			return buildErr
		}},
		{"delete", func(s quarry.Scope) error {
			_, buildErr := devices.BuildDelete(target, s)
			return buildErr
		}},
		{"restore", func(s quarry.Scope) error {
			_, buildErr := devices.BuildRestore(target, s)
			return buildErr
		}},
	}
	for _, b := range builders {
		t.Run(b.name, func(t *testing.T) {
			err := b.build(quarry.Scope{Tenant: "t-44"})
			require.ErrorIs(t, err, quarry.ErrTenantUnbound)
			require.ErrorContains(t, err, "quarry: devices: ")
			err = b.build(quarry.Scope{})
			assert.NoError(t, err, "no tenant")
		})
	}
}
