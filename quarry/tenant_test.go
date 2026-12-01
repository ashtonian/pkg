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

// relateInOrder declares relations in order, or reversed, and returns the
// first refusal.
func relateInOrder(ownerFirst bool, relate ...func() error) error {
	if !ownerFirst {
		relate = slices.Clone(relate)
		slices.Reverse(relate)
	}
	for _, f := range relate {
		err := f()
		if err != nil {
			return err
		}
	}
	return nil
}

func declarationOrders(t *testing.T, run func(t *testing.T, ownerFirst bool)) {
	t.Run("owner first", func(t *testing.T) { run(t, true) })
	t.Run("target first", func(t *testing.T) { run(t, false) })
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
			name    string
			declare func(ownerFirst bool) error
		}{
			{"integer owner, string at depth two", func(ownerFirst bool) error {
				devices, commands, logs := quarrytest.Tenanted[quarrytest.GraphDevice[int]](onPostgres, "devices"), quarry.MustNew[quarrytest.UntenantedCommand](onPostgres, "commands"), quarrytest.Tenanted[quarrytest.GraphLog[string]](onPostgres, "logs")
				err := relateInOrder(ownerFirst,
					func() error {
						err := devices.Relate("commands", quarry.HasMany(commands, "device_id", quarry.Indexed()))
						return err
					},
					func() error {
						err := commands.Relate("logs", quarry.HasMany(logs, "command_id", quarry.Indexed()))
						return err
					})
				return err
			}},
			{"string owner, integer at depth two", func(ownerFirst bool) error {
				devices, commands, logs := quarrytest.Tenanted[quarrytest.GraphDevice[string]](onPostgres, "devices"), quarry.MustNew[quarrytest.UntenantedCommand](onPostgres, "commands"), quarrytest.Tenanted[quarrytest.GraphLog[int]](onPostgres, "logs")
				err := relateInOrder(ownerFirst,
					func() error {
						err := devices.Relate("commands", quarry.HasMany(commands, "device_id", quarry.Indexed()))
						return err
					},
					func() error {
						err := commands.Relate("logs", quarry.HasMany(logs, "command_id", quarry.Indexed()))
						return err
					})
				return err
			}},
			{"through a policy-scoped target's relations", func(ownerFirst bool) error {
				devices, commands, logs := quarrytest.Tenanted[quarrytest.GraphDevice[int]](onPostgres, "devices"), quarrytest.Tenanted[quarrytest.GraphCommand[string]](onPostgres, "commands"), quarrytest.Tenanted[quarrytest.GraphLog[string]](onPostgres, "logs")
				err := relateInOrder(ownerFirst,
					func() error {
						err := devices.Relate("commands", quarry.HasMany(commands, "device_id", quarry.PolicyScoped(), quarry.Indexed()))
						return err
					},
					func() error {
						err := commands.Relate("logs", quarry.HasMany(logs, "command_id", quarry.Indexed()))
						return err
					})
				return err
			}},
			{"through a cycle", func(ownerFirst bool) error {
				devices, commands, logs := quarrytest.Tenanted[quarrytest.GraphDevice[int]](onPostgres, "devices"), quarry.MustNew[quarrytest.UntenantedCommand](onPostgres, "commands"), quarrytest.Tenanted[quarrytest.GraphLog[string]](onPostgres, "logs")
				err := relateInOrder(ownerFirst,
					func() error {
						err := devices.Relate("commands", quarry.HasMany(commands, "device_id", quarry.Indexed()))
						return err
					},
					func() error {
						err := commands.Relate("device", quarry.BelongsTo(devices, "device_id"))
						return err
					},
					func() error {
						err := commands.Relate("logs", quarry.HasMany(logs, "command_id", quarry.Indexed()))
						return err
					})
				return err
			}},
		}
		for _, tt := range tests {
			t.Run(tt.name, func(t *testing.T) {
				declarationOrders(t, func(t *testing.T, ownerFirst bool) {
					assert.ErrorContains(t, tt.declare(ownerFirst), "hold different types")
				})
			})
		}
	})

	t.Run("a refused relation leaves the graph as it was", func(t *testing.T) {
		devices, commands := quarrytest.Tenanted[quarrytest.GraphDevice[int]](onPostgres, "devices"), quarry.MustNew[quarrytest.UntenantedCommand](onPostgres, "commands")
		devices.MustRelate("commands", quarry.HasMany(commands, "device_id", quarry.Indexed()))
		require.Error(t, commands.Relate("logs", quarry.HasMany(quarrytest.Tenanted[quarrytest.GraphLog[uuid.UUID]](onPostgres, "logs"), "command_id", quarry.Indexed())))

		_, err := commands.ParseListInput(quarry.ListInput{Filter: `{"logs":{"$some":{}}}`})
		require.Error(t, err, "the refused relation is not declared")
		_, err = listArgs(t, commands, "", "t-44")
		assert.NoError(t, err, "commands reaches no UUID column")
		require.NoError(t, commands.Relate("logs", quarry.HasMany(quarrytest.Tenanted[quarrytest.GraphLog[int32]](onPostgres, "logs"), "command_id", quarry.Indexed())),
			"the refused target is not reached")
		args, err := listArgs(t, devices, quarrytest.DepthTwoFilter, "44")
		require.NoError(t, err)
		assert.Contains(t, args, "44")
	})

	t.Run("an owner without a tenant binds a depth-two column's type", func(t *testing.T) {
		declarationOrders(t, func(t *testing.T, ownerFirst bool) {
			devices, commands, logs := quarry.MustNew[quarrytest.UntenantedDevice](onPostgres, "devices"), quarry.MustNew[quarrytest.UntenantedCommand](onPostgres, "commands"), quarrytest.Tenanted[quarrytest.GraphLog[int]](onPostgres, "logs")
			require.NoError(t, relateInOrder(ownerFirst,
				func() error {
					err := devices.Relate("commands", quarry.HasMany(commands, "device_id", quarry.Indexed()))
					return err
				},
				func() error {
					err := commands.Relate("logs", quarry.HasMany(logs, "command_id", quarry.Indexed()))
					return err
				}))

			args, err := listArgs(t, devices, quarrytest.DepthTwoFilter, "44")
			require.NoError(t, err)
			assert.Contains(t, args, "44", "the tenant binds as the integer's canonical text")
			_, err = listArgs(t, devices, quarrytest.DepthTwoFilter, "t-44")
			assert.ErrorIs(t, err, quarry.ErrTenantInvalid)
		})
	})
}

func TestTenantKey_IntegersAreRangeCheckedAgainstEveryColumn(t *testing.T) {
	tests := []struct {
		name string
		// declare relates integer tenant columns of two kinds and returns
		// the owner's list through a relation.
		declare func(ownerFirst bool) (list func(t *testing.T, tenant string) ([]any, error), err error)
		refused []string
	}{
		{
			name: "int64 owner, int32 target",
			declare: func(ownerFirst bool) (func(*testing.T, string) ([]any, error), error) {
				devices, commands := quarrytest.Tenanted[quarrytest.GraphDevice[int64]](onPostgres, "devices"), quarrytest.Tenanted[quarrytest.GraphCommand[int32]](onPostgres, "commands")
				err := devices.Relate("commands", quarry.HasMany(commands, "device_id", quarry.Indexed()))
				declare := func(t *testing.T, tenant string) ([]any, error) {
					declare, listArgsErr := listArgs(t, devices, `{"commands":{"$some":{"status":"sent"}}}`, tenant)
					return declare, listArgsErr
				}
				return declare, err
			},
			refused: []string{"3000000000", "-2147483649"},
		},
		{
			name: "an owner without a tenant, int32 and int64 targets",
			declare: func(ownerFirst bool) (func(*testing.T, string) ([]any, error), error) {
				devices := quarry.MustNew[quarrytest.UntenantedDevice](onPostgres, "devices")
				narrow, wide := quarrytest.Tenanted[quarrytest.GraphCommand[int32]](onPostgres, "commands"), quarrytest.Tenanted[quarrytest.GraphCommand[int64]](onPostgres, "jobs")
				err := relateInOrder(ownerFirst,
					func() error {
						err := devices.Relate("commands", quarry.HasMany(narrow, "device_id", quarry.Indexed()))
						return err
					},
					func() error {
						err := devices.Relate("jobs", quarry.HasMany(wide, "device_id", quarry.Indexed()))
						return err
					})
				declare := func(t *testing.T, tenant string) ([]any, error) {
					declare, listArgsErr := listArgs(t, devices, `{"jobs":{"$some":{"status":"sent"}}}`, tenant)
					return declare, listArgsErr
				}
				return declare, err
			},
			refused: []string{"3000000000"},
		},
		{
			name: "int64 owner, int32 at depth two",
			declare: func(ownerFirst bool) (func(*testing.T, string) ([]any, error), error) {
				devices, commands, logs := quarrytest.Tenanted[quarrytest.GraphDevice[int64]](onPostgres, "devices"), quarry.MustNew[quarrytest.UntenantedCommand](onPostgres, "commands"), quarrytest.Tenanted[quarrytest.GraphLog[int32]](onPostgres, "logs")
				err := relateInOrder(ownerFirst,
					func() error {
						err := devices.Relate("commands", quarry.HasMany(commands, "device_id", quarry.Indexed()))
						return err
					},
					func() error {
						err := commands.Relate("logs", quarry.HasMany(logs, "command_id", quarry.Indexed()))
						return err
					})
				declare := func(t *testing.T, tenant string) ([]any, error) {
					declare, listArgsErr := listArgs(t, devices, quarrytest.DepthTwoFilter, tenant)
					return declare, listArgsErr
				}
				return declare, err
			},
			refused: []string{"3000000000"},
		},
		{
			name: "uint64 owner, int32 target",
			declare: func(ownerFirst bool) (func(*testing.T, string) ([]any, error), error) {
				devices, commands := quarrytest.Tenanted[quarrytest.GraphDevice[uint64]](onPostgres, "devices"), quarrytest.Tenanted[quarrytest.GraphCommand[int32]](onPostgres, "commands")
				err := devices.Relate("commands", quarry.HasMany(commands, "device_id", quarry.Indexed()))
				declare := func(t *testing.T, tenant string) ([]any, error) {
					declare, listArgsErr := listArgs(t, devices, `{"commands":{"$some":{"status":"sent"}}}`, tenant)
					return declare, listArgsErr
				}
				return declare, err
			},
			refused: []string{"-1", "3000000000", "+44"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			declarationOrders(t, func(t *testing.T, ownerFirst bool) {
				list, err := tt.declare(ownerFirst)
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
	tests := []struct {
		name    string
		declare func(ownerFirst bool) (func(t *testing.T, tenant string) ([]any, error), error)
	}{
		{"uuid owner, string target", func(bool) (func(*testing.T, string) ([]any, error), error) {
			devices, commands := quarrytest.Tenanted[quarrytest.GraphDevice[uuid.UUID]](onPostgres, "devices"), quarrytest.Tenanted[quarrytest.GraphCommand[string]](onPostgres, "commands")
			err := devices.Relate("commands", quarry.HasMany(commands, "device_id", quarry.Indexed()))
			fn := func(t *testing.T, tenant string) ([]any, error) {
				args, listArgsErr := listArgs(t, devices, `{"commands":{"$some":{"status":"sent"}}}`, tenant)
				return args, listArgsErr
			}
			return fn, err
		}},
		{"string owner, uuid target", func(bool) (func(*testing.T, string) ([]any, error), error) {
			devices, commands := quarrytest.Tenanted[quarrytest.GraphDevice[string]](onPostgres, "devices"), quarrytest.Tenanted[quarrytest.GraphCommand[uuid.UUID]](onPostgres, "commands")
			err := devices.Relate("commands", quarry.HasMany(commands, "device_id", quarry.Indexed()))
			fn := func(t *testing.T, tenant string) ([]any, error) {
				args, listArgsErr := listArgs(t, devices, `{"commands":{"$some":{"status":"sent"}}}`, tenant)
				return args, listArgsErr
			}
			return fn, err
		}},
		{"string owner, uuid at depth two", func(ownerFirst bool) (func(*testing.T, string) ([]any, error), error) {
			devices, commands, logs := quarrytest.Tenanted[quarrytest.GraphDevice[string]](onPostgres, "devices"), quarry.MustNew[quarrytest.UntenantedCommand](onPostgres, "commands"), quarrytest.Tenanted[quarrytest.GraphLog[uuid.UUID]](onPostgres, "logs")
			err := relateInOrder(ownerFirst,
				func() error {
					err := devices.Relate("commands", quarry.HasMany(commands, "device_id", quarry.Indexed()))
					return err
				},
				func() error {
					err := commands.Relate("logs", quarry.HasMany(logs, "command_id", quarry.Indexed()))
					return err
				})
			fn := func(t *testing.T, tenant string) ([]any, error) {
				args, listArgsErr := listArgs(t, devices, quarrytest.DepthTwoFilter, tenant)
				return args, listArgsErr
			}
			return fn, err
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			declarationOrders(t, func(t *testing.T, ownerFirst bool) {
				list, err := tt.declare(ownerFirst)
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
		devices, commands := quarrytest.Tenanted[quarrytest.GraphDevice[uuid.UUID]](onPostgres, "devices"), quarrytest.Tenanted[quarrytest.GraphCommand[int]](onPostgres, "commands")
		assert.ErrorContains(t, devices.Relate("commands", quarry.HasMany(commands, "device_id", quarry.Indexed())), "hold different types")
	})
}

func TestTenantKey_PairTablesBindTheResourceKey(t *testing.T) {
	pairs := quarry.Junction{Table: "device_tags", Source: []string{"device_id"}, Target: []string{"tag_id"}, Tenant: "tenant_id"}

	t.Run("an owner without a tenant binds its typed key into every pair table", func(t *testing.T) {
		tests := []struct {
			name  string
			typed func(devices *quarry.Resource[quarrytest.UntenantedDevice]) func() error
		}{
			{"a typed target", func(devices *quarry.Resource[quarrytest.UntenantedDevice]) func() error {
				fn := func() error {
					err := devices.Relate("commands", quarry.HasMany(quarrytest.Tenanted[quarrytest.GraphCommand[int]](onPostgres, "commands"), "device_id", quarry.Indexed()))
					return err
				}
				return fn
			}},
			{"a typed column at depth two", func(devices *quarry.Resource[quarrytest.UntenantedDevice]) func() error {
				commands := quarry.MustNew[quarrytest.UntenantedCommand](onPostgres, "commands")
				commands.MustRelate("logs", quarry.HasMany(quarrytest.Tenanted[quarrytest.GraphLog[int]](onPostgres, "logs"), "command_id", quarry.Indexed()))
				fn := func() error {
					err := devices.Relate("commands", quarry.HasMany(commands, "device_id", quarry.Indexed()))
					return err
				}
				return fn
			}},
		}
		for _, tt := range tests {
			t.Run(tt.name, func(t *testing.T) {
				declarationOrders(t, func(t *testing.T, ownerFirst bool) {
					devices := quarry.MustNew[quarrytest.UntenantedDevice](onPostgres, "devices")
					tags := quarry.MustNew[quarrytest.UntenantedTag](onPostgres, "tags")
					require.NoError(t, relateInOrder(ownerFirst,
						tt.typed(devices),
						func() error {
							err := devices.Relate("tags", quarry.ManyToMany(tags, pairs, quarry.Indexed()))
							return err
						}))

					args, err := listArgs(t, devices, `{"tags":20}`, "44")
					require.NoError(t, err)
					assert.Contains(t, args, "44", "the pair table's tenant is the request's one tenant")
					_, err = listArgs(t, devices, `{"tags":20}`, "t-44")
					assert.ErrorIs(t, err, quarry.ErrTenantInvalid, "the pair table's tenant is read as the typed column's")
				})
			})
		}
	})

	t.Run("a graph without a typed tenant column binds the text", func(t *testing.T) {
		devices := quarry.MustNew[quarrytest.UntenantedDevice](onPostgres, "devices")
		devices.MustRelate("tags", quarry.ManyToMany(quarry.MustNew[quarrytest.UntenantedTag](onPostgres, "tags"), pairs, quarry.Indexed()))
		args, err := listArgs(t, devices, `{"tags":20}`, "t-44")
		require.NoError(t, err)
		assert.Contains(t, args, "t-44")
	})
}

func TestBuildUpdateBatch_RefusesAnInvalidTenantBeforeItsRows(t *testing.T) {
	devices := quarrytest.Tenanted[quarrytest.GraphDevice[int32]](onPostgres, "devices")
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
				_, err := listArgs(t, quarrytest.Tenanted[quarrytest.GraphDevice[int32]](onPostgres, "devices"), "", "abc")
				return err
			},
			want: `quarry: devices: Scope.Tenant is not a value of the tenant column's type: tenant_id: "abc" is not a decimal integer`,
		},
		{
			name: "a related column",
			err: func() error {
				devices := quarrytest.Tenanted[quarrytest.GraphDevice[int64]](onPostgres, "devices")
				devices.MustRelate("commands", quarry.HasMany(quarrytest.Tenanted[quarrytest.GraphCommand[int32]](onPostgres, "commands"), "device_id", quarry.Indexed()))
				_, err := listArgs(t, devices, "", "3000000000")
				return err
			},
			want: `quarry: devices: Scope.Tenant is not a value of the tenant column's type: commands.tenant_id: 3000000000 overflows int32`,
		},
		{
			name: "beyond 64 bits",
			err: func() error {
				_, err := listArgs(t, quarrytest.Tenanted[quarrytest.GraphDevice[uint64]](onPostgres, "devices"), "", "18446744073709551616")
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
				devices := quarrytest.Tenanted[quarrytest.GraphDevice[int]](onPostgres, "devices")
				err := devices.Relate("commands", quarry.HasMany(quarrytest.Tenanted[quarrytest.GraphCommand[string]](onPostgres, "commands"), "device_id", quarry.Indexed()))
				return err
			},
			want: `quarry: devices: relation "commands": tenant columns tenant_id (int) and commands.tenant_id (string) hold different types, but one request binds its tenant to both`,
		},
		{
			name: "a dependant reaching another type",
			err: func() error {
				devices, commands := quarrytest.Tenanted[quarrytest.GraphDevice[int]](onPostgres, "devices"), quarry.MustNew[quarrytest.UntenantedCommand](onPostgres, "commands")
				devices.MustRelate("commands", quarry.HasMany(commands, "device_id", quarry.Indexed()))
				err := commands.Relate("logs", quarry.HasMany(quarrytest.Tenanted[quarrytest.GraphLog[string]](onPostgres, "logs"), "command_id", quarry.Indexed()))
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
	return plan.Page, *plan.Count, update.Owner, nil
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

func TestRelate_TenantKeysAgree(t *testing.T) {
	commands := quarry.MustNew[quarrytest.TenantKeyCommand](onPostgres, "commands", quarry.TenantColumn("tenant_id"))
	labels := quarry.MustNew[tenantKeyLabel](onPostgres, "labels", quarry.TenantColumn("tenant_id"))

	t.Run("a target holding the tenant as another type is refused", func(t *testing.T) {
		devices := quarry.MustNew[int32TenantDevice](onPostgres, "devices", quarry.TenantColumn("tenant_id"))
		err := devices.Relate("labels", quarry.HasMany(labels, "device_id"))
		assert.ErrorContains(t, err, "tenant columns tenant_id (int) and labels.tenant_id (string) hold different types")
	})

	t.Run("a policy-scoped target's tenancy is its policy's", func(t *testing.T) {
		devices := quarry.MustNew[int32TenantDevice](onPostgres, "devices", quarry.TenantColumn("tenant_id"))
		require.NoError(t, devices.Relate("labels", quarry.HasMany(labels, "device_id", quarry.PolicyScoped())))
	})

	t.Run("an owner without a tenant takes its target's key type", func(t *testing.T) {
		devices := quarry.MustNew[quarrytest.UntenantedDevice](onPostgres, "devices")
		devices.MustRelate("commands", quarry.HasMany(commands, "device_id", quarry.Indexed()))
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
		devices := quarry.MustNew[int32TenantDevice](onPostgres, "devices", quarry.TenantColumn("tenant_id"))
		devices.MustRelate("commands", quarry.ManyToMany(commands, junction, quarry.Includable(), quarry.Writable()))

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
