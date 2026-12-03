//go:build unit

package quarry_test

import (
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/quarry"
	"github.com/ashtonian/pkg/quarry/core"
	"github.com/ashtonian/pkg/quarry/filter"
	"github.com/ashtonian/pkg/quarry/internal/providertest"
	"github.com/ashtonian/pkg/quarry/internal/quarrytest"
	"github.com/ashtonian/pkg/quarry/patch"
)

func TestReadExpr_Columns(t *testing.T) {
	for _, tt := range computedDialects() {
		t.Run(tt.dialect.Name(), func(t *testing.T) {
			_, accounts, _, _ := quarrytest.NewComputedResources(t, providertest.Compile(tt.dialect))
			assert.Equal(t, []string{
				`"accounts"."id"`,
				`"accounts"."tenant_id"`,
				`"accounts"."name"`,
				"(" + tt.email + `) AS "email"`,
				"(" + quarrytest.MemberCountExpr + `) AS "member_count"`,
				"(" + tt.groupIDs + `) AS "group_ids"`,
				"(" + tt.contact + `) AS "contact"`,
			}, accounts.Columns())
			assert.Equal(t, []string{"id", "tenant_id", "name", "email", "member_count", "group_ids", "contact"}, accounts.ColumnNames())
		})
	}

	type window struct {
		ID   int           `json:"id"   db:"id"`
		Idle core.Interval `json:"idle" db:"idle"`
	}
	windows, err := quarry.New[window](onPostgres, "windows", quarry.ReadExpr("idle", quarry.SQL("windows.ends - windows.starts")))
	require.NoError(t, err)
	cols := windows.Columns()
	assert.Contains(t, cols[1], "(windows.ends - windows.starts)", "a declared read cast applies to the expression")
	assert.Contains(t, cols[1], ` AS "idle"`)
}

// A resource compiles its statements against its provider's dialect's
// expressions; its schemas and their document name the column.
func TestReadExpr_SchemasCompileAgainstEachDialectsExpression(t *testing.T) {
	for _, tt := range computedDialects() {
		t.Run(tt.dialect.Name(), func(t *testing.T) {
			_, accounts, _, _ := quarrytest.NewComputedResources(t, providertest.Compile(tt.dialect))
			req, err := accounts.ParseList(url.Values{
				filter.ParamFilter:       {`{"member_count":{"$gte":1},"email":{"$ne":""}}`},
				filter.ParamSort:         {"-member_count,email"},
				filter.ParamFacets:       {"member_count"},
				filter.ParamSearch:       {"example"},
				filter.ParamIncludeTotal: {"exact"},
			})
			require.NoError(t, err)
			plan, err := accounts.BuildList(req, quarry.Scope{Tenant: "t1"})
			require.NoError(t, err)
			memberCount, email := "("+quarrytest.MemberCountExpr+")", "("+tt.email+")"
			assert.Contains(t, plan.Page.SQL, memberCount+" >= ")
			assert.Contains(t, plan.Page.SQL, email+" <> ")
			assert.Contains(t, plan.Page.SQL, "ORDER BY "+memberCount+" DESC")
			assert.Contains(t, plan.Page.SQL, tt.dialect.CodePointOrder(email))
			assert.Contains(t, plan.Count.SQL, memberCount+" >= ")
			assert.Contains(t, plan.Count.SQL, email, "search")
			assert.Contains(t, plan.Facets.SQL, memberCount)
			for _, other := range computedDialects() {
				name := other.dialect.Name()
				dialect := tt.dialect.Name()
				if name != dialect {
					assert.NotContains(t, plan.Page.SQL, other.email)
				}
			}

			p, err := accounts.ParseFilter(`{"email":"a@example.com"}`)
			require.NoError(t, err)
			update, err := accounts.BuildUpdate(computedPatch(t, accounts, `{"name":"x"}`), quarry.ByFilter(p), quarry.Scope{Tenant: "t1"})
			require.NoError(t, err)
			assert.Contains(t, ownerOf(t, update, quarry.Key{int64(1)}).SQL, "WHERE ("+email+" = ")

			assert.Equal(t, `"accounts"."member_count"`, filter.FieldExpr(filter.PostgresDialect{}, accounts.FilterSchema().Fields["member_count"]), "the schema names the column")
			assert.Empty(t, accounts.SortSchema().Fields["email"].Expr, "the schema names the column")
		})
	}
}

// The resource's ListQuery compiles its computed columns as BuildList does.
func TestReadExpr_ListQueryCompilesTheDialectsExpression(t *testing.T) {
	for _, tt := range computedDialects() {
		t.Run(tt.dialect.Name(), func(t *testing.T) {
			_, accounts, _, _ := quarrytest.NewComputedResources(t, providertest.Compile(tt.dialect))
			lq, err := accounts.ListQuery()
			require.NoError(t, err)
			res, err := lq.Build(filter.ListFilter(`{"member_count":{"$gte":1}}`), filter.ListSort("-member_count"))
			require.NoError(t, err)
			assert.Contains(t, res.Where, "("+quarrytest.MemberCountExpr+") >= ")
			assert.Contains(t, res.OrderBy, "("+quarrytest.MemberCountExpr+") DESC")
		})
	}
}

// A column mapper writes each field's SQL, so a computed column's fields are
// found by their column, not by table.column text: its filters, sorts,
// facets and search still compile against the expression, never the
// mapper's SQL for a column the table does not hold.
func TestReadExpr_UnderAColumnMapper(t *testing.T) {
	type tally struct {
		ID    string `json:"id"    db:"id"    quarry:"filter,sort"`
		Name  string `json:"name"  db:"name"  quarry:"filter"`
		Label string `json:"label" db:"label" quarry:"filter,sort,facet,search"`
	}
	tallies, err := quarry.New[tally](onSQLite, "tallies", mappedColumns(), quarry.ReadExpr("label", quarry.SQL("upper(tallies.name)")))
	require.NoError(t, err)
	req, err := tallies.ParseList(url.Values{
		filter.ParamFilter:       {`{"label":{"$ne":""}}`},
		filter.ParamSort:         {"label"},
		filter.ParamFacets:       {"label"},
		filter.ParamSearch:       {"x"},
		filter.ParamIncludeTotal: {"exact"},
	})
	require.NoError(t, err)
	plan, err := tallies.BuildList(req, quarry.Scope{})
	require.NoError(t, err)
	label := "(upper(tallies.name))"
	assert.Contains(t, plan.Page.SQL, label+" <> ")
	assert.Contains(t, plan.Page.SQL, "ORDER BY "+label)
	assert.Contains(t, plan.Count.SQL, label, "search")
	assert.Contains(t, plan.Facets.SQL, label)
	for _, sql := range []string{plan.Page.SQL, plan.Count.SQL, plan.Facets.SQL} {
		assert.NotContains(t, sql, `"tallies"."label"`)
	}
}

// A resource compiles under its provider's dialect settings: on two
// PostgreSQL providers one expression orders by each one's collation.
func TestReadExpr_DialectSettingsApplyPerProvider(t *testing.T) {
	email := "(" + quarrytest.PgEmailExpr + ")"
	for _, d := range []filter.PostgresDialect{{}, {Collation: filter.CollationC}} {
		_, accounts, _, _ := quarrytest.NewComputedResources(t, providertest.Compile(d))
		req, err := accounts.ParseList(url.Values{filter.ParamSort: {"email"}})
		require.NoError(t, err)
		plan, err := accounts.BuildList(req, quarry.Scope{Tenant: "t1"})
		require.NoError(t, err)
		assert.Contains(t, plan.Page.SQL, "ORDER BY "+d.CodePointOrder(email)+" ASC")
	}
}

// A dialect an expression refuses fails Bind on a provider of that
// dialect, naming the table, the column and the dialect; the definition
// itself needs no dialect. On a provider of a dialect it serves, the
// resource builds every statement, and so do the relations that compile
// its schema.
func TestReadExpr_RefusedDialect(t *testing.T) {
	postgresOnly := func(d filter.Dialect) (string, error) {
		_, ok := d.(filter.PostgresDialect)
		if !ok {
			return "", filter.ErrUnsupportedDialect
		}
		return quarrytest.PgGroupIDsExpr, nil
	}
	refused, err := quarry.Define[quarrytest.ComputedAccount]("accounts", quarrytest.ComputedAccountOptions(postgresOnly)...)
	require.NoError(t, err)
	_, err = refused.Bind(onSQLite)
	require.ErrorIs(t, err, filter.ErrUnsupportedDialect)
	require.ErrorContains(t, err, `quarry: accounts: computed column "group_ids" for dialect sqlite`)
	blank, err := quarry.Define[quarrytest.ComputedAccount]("accounts", quarrytest.ComputedAccountOptions(quarry.SQL(" "))...)
	require.NoError(t, err)
	_, err = blank.Bind(onSQLite)
	require.ErrorContains(t, err, `quarry: accounts: computed column "group_ids" for dialect sqlite: no expression`)

	defs := quarrytest.NewComputedDefinitions(postgresOnly)
	model := quarry.MustModel(defs.Relations()...)
	bound := quarrytest.BindModel(t, model, onPostgres)
	accounts := quarry.Of(bound, defs.Accounts)
	req, err := accounts.ParseList(url.Values{
		filter.ParamFilter:       {`{"member_count":{"$gte":1}}`},
		filter.ParamFacets:       {"member_count"},
		filter.ParamInclude:      {"groups"},
		filter.ParamIncludeTotal: {"exact"},
	})
	require.NoError(t, err)
	scope := quarry.Scope{Tenant: "t1"}
	rename, groups := computedPatch(t, accounts, `{"name":"x"}`), computedPatch(t, accounts, `{"groups":[30]}`)
	assert.Contains(t, strings.Join(accounts.Columns(), ", "), "("+quarrytest.PgGroupIDsExpr+`) AS "group_ids"`)
	entryPoints := []struct {
		name  string
		build func() error
	}{
		{"BuildList", func() error { _, err := accounts.BuildList(req, scope); return err }},
		{"BuildList of a first page", func() error { _, err := accounts.BuildList(nil, scope); return err }},
		{"BuildUpdate", func() error {
			_, err := accounts.BuildUpdate(rename, quarry.ByID(1), scope)
			return err
		}},
		{"BuildUpdate of relations", func() error {
			_, err := accounts.BuildUpdate(groups, quarry.ByID(1), scope, quarry.SkipUnchanged())
			return err
		}},
		{"BuildUpdateBatch", func() error {
			_, err := accounts.BuildUpdateBatch([]quarry.RowUpdate{{Key: quarry.Key{1}, Patch: rename}}, scope)
			return err
		}},
	}
	for _, tt := range entryPoints {
		t.Run(tt.name, func(t *testing.T) {
			assert.NoError(t, tt.build())
		})
	}

	tenants := quarry.Of(bound, defs.Tenants)
	for _, tt := range []struct {
		name  string
		query url.Values
		scope quarry.Scope
	}{
		{"a relation filter", url.Values{filter.ParamFilter: {`{"accounts":{"$some":{"name":"a"}}}`}}, scope},
		{"a relation include", url.Values{filter.ParamInclude: {"accounts"}}, scope},
		{"a relation facet", url.Values{filter.ParamFacets: {"accounts"}}, scope},
		{"a target policy", url.Values{filter.ParamFilter: {`{"shared_accounts":{"$some":{}}}`}}, quarry.Scope{Tenant: "t1", Related: map[string]*filter.PolicyConstraints{
			"accounts": {Constraints: []*filter.PolicyConstraint{{Field: "member_count", Operator: filter.OpGte, Value: 1}}},
		}}},
	} {
		t.Run("owner's "+tt.name, func(t *testing.T) {
			req, err := tenants.ParseList(tt.query)
			require.NoError(t, err)
			_, err = tenants.BuildList(req, tt.scope)
			assert.NoError(t, err)
		})
	}

	t.Run("owner's membership change", func(t *testing.T) {
		groupsDef := quarry.MustDefine[quarrytest.AccessGroup]("access_groups", quarry.TenantColumn("tenant_id"))
		writable := quarry.MustModel(quarry.Related(groupsDef, "accounts", quarry.ManyToMany(defs.Accounts, quarry.Through("account_groups", "group_id", "account_id"), quarry.Writable())))
		writableBound := quarrytest.BindModel(t, writable, onPostgres)
		groups := quarry.Of(writableBound, groupsDef)
		p, err := groups.ParseMergePatch([]byte(`{"accounts":[1]}`))
		require.NoError(t, err)
		_, err = groups.BuildUpdate(p, quarry.ByID(20), scope)
		assert.NoError(t, err)
	})
}

func TestReadExpr_Refusals(t *testing.T) {
	tests := []struct {
		name string
		opt  quarry.ResourceOption
		want string
	}{
		{"not a column", quarry.ReadExpr("nope", quarry.SQL("1")), `computed column "nope": is not a column`},
		{"declared twice", quarry.ReadExpr("email", quarry.SQL("accounts.email")), `computed column "email": is declared twice`},
		{"no expression", quarry.ReadExpr("name", nil), `computed column "name": has no expression`},
		{"the key", quarry.ReadExpr("id", quarry.SQL("1")), `computed column "id": is the key, tenant or deleted column`},
		{"the tenant", quarry.ReadExpr("tenant_id", quarry.SQL("'t1'")), `computed column "tenant_id": is the key, tenant or deleted column`},
		{"not read", quarry.ReadColumns("id", "tenant_id", "name", "email", "group_ids"), `computed column "member_count": is not read`},
		{"patched", quarry.ReadExpr("name", quarry.SQL("upper(accounts.name)")), `computed column "name": is patched at /name`},
		{"customized", quarry.CustomizeSchemas(func(s quarry.Schemas) error {
			s.Filter.Computed = []filter.ComputedColumn{{Column: "name", SQL: "1"}}
			return nil
		}), "computed columns are declared with ReadExpr"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			opts := quarrytest.ComputedAccountOptions(quarrytest.GroupIDsExpr, tt.opt)
			_, err := quarry.New[quarrytest.ComputedAccount](onSQLite, "accounts", newOptions(opts...)...)
			assert.ErrorContains(t, err, tt.want)
		})
	}

	type document struct {
		ID    int            `json:"id"    db:"id"`
		Attrs map[string]any `json:"attrs" db:"attrs" quarry:"filter" paths:"color:string"`
	}
	_, err := quarry.New[document](onPostgres, "documents", quarry.ReadExpr("attrs", quarry.SQL("jsonb_build_object('color', 'red')")))
	require.ErrorContains(t, err, "declares document paths")

	type untagged struct {
		ID    int            `json:"id"    db:"id"`
		Attrs map[string]any `json:"attrs" db:"attrs" quarry:"filter"`
	}
	computedDocs, err := quarry.New[untagged](onPostgres, "documents", quarry.ReadExpr("attrs", quarry.SQL("jsonb_build_object('color', 'red')")))
	require.NoError(t, err)
	for _, decl := range []filter.PathDecl{
		{Path: "attrs.color", Type: core.FieldTypeString},
		{Path: "attrs.color", Type: core.FieldTypeString, Sort: true},
	} {
		_, err = computedDocs.WithPaths(decl)
		require.ErrorContains(t, err, `quarry: documents: computed column "attrs": declares document paths, which read a stored document`, "a request's paths as the tags'")
	}
	storedDocs := quarry.MustNew[untagged](onPostgres, "documents")
	_, err = storedDocs.WithPaths(filter.PathDecl{Path: "attrs.color", Type: core.FieldTypeString, Sort: true})
	require.NoError(t, err)

	type membership struct {
		ID        int `json:"id"         db:"id"         quarry:"filter"`
		AccountID int `json:"account_id" db:"account_id" quarry:"filter"`
	}
	memberships := quarry.MustDefine[membership]("memberships", quarry.ReadExpr("account_id", quarry.SQL("1")))
	defs := quarrytest.NewComputedDefinitions(quarrytest.GroupIDsExpr)
	_, err = quarry.NewModel(quarry.Related(defs.Accounts, "memberships", quarry.HasMany(memberships, "account_id")))
	require.ErrorContains(t, err, `correlates on memberships's computed column "account_id"`)

	type labelledAccount struct {
		ID       int     `json:"id"        db:"id"`
		OwnerKey int     `json:"owner_key" db:"owner_key"`
		Labels   []int64 `json:"labels"    db:"-" quarry:"filter" relation:"account_labels,account_key,label_id,owner_key"`
	}
	_, err = quarry.New[labelledAccount](onSQLite, "accounts")
	require.NoError(t, err)
	_, err = quarry.New[labelledAccount](onSQLite, "accounts", quarry.ReadExpr("owner_key", quarry.SQL("accounts.id * 10")))
	assert.ErrorContains(t, err, `quarry: accounts: relation "labels" correlates on computed column "owner_key"`, "a relation tag as a model's relation")
}

// A relation's filter compiles its target's computed columns as the
// target's expressions for the owner's dialect: through a has-many, a
// many-to-many and a belongs-to, at depth 1 and 2, and in the target's
// policy (Scope.Related).
func TestReadExpr_RelationFiltersCompileTheTargetsExpressions(t *testing.T) {
	scope := quarry.Scope{Tenant: "t1"}
	memberCount, size := "("+quarrytest.MemberCountExpr+")", "("+quarrytest.GroupSizeExpr+")"
	for _, tt := range computedDialects() {
		t.Run(tt.dialect.Name(), func(t *testing.T) {
			groups, _, tenants, memberships := quarrytest.NewComputedResources(t, providertest.Compile(tt.dialect))
			email := "(" + tt.email + ")"
			tests := []struct {
				name, sql, want string
			}{
				{"has-many", pageSQL(t, tenants, `{"accounts":{"$some":{"email":""}}}`, scope), email + " = "},
				{"many-to-many", pageSQL(t, groups, `{"accounts":{"$some":{"member_count":{"$gte":2}}}}`, scope), memberCount + " >= "},
				{"belongs-to", pageSQL(t, memberships, `{"account":{"$is":{"email":""}}}`, scope), email + " = "},
				{"has-many, then many-to-many", pageSQL(t, tenants, `{"accounts":{"$some":{"groups":{"$some":{"size":2}}}}}`, scope), size + " = "},
				{"belongs-to, then many-to-many", pageSQL(t, memberships, `{"account":{"$is_not":{"groups":{"$some":{"size":2}}}}}`, scope), size + " = "},
				{"the target's policy", pageSQL(t, tenants, `{"shared_accounts":{"$some":{"name":"a"}}}`, quarry.Scope{Tenant: "t1", Related: map[string]*filter.PolicyConstraints{
					"accounts": {Constraints: []*filter.PolicyConstraint{{Field: "email", Operator: filter.OpEq, Value: ""}}},
				}}), email + " = "},
			}
			for _, c := range tests {
				assert.Contains(t, c.sql, c.want, c.name)
				for _, other := range computedDialects() {
					name := other.dialect.Name()
					dialect := tt.dialect.Name()
					if name != dialect {
						assert.NotContains(t, c.sql, other.email, c.name)
					}
				}
			}
			assert.Equal(t, `"accounts"."email"`, filter.FieldExpr(filter.PostgresDialect{}, tenants.FilterSchema().Fields["accounts"].Related.Fields["email"]), "the relation's schema names the column")
		})
	}
}

// Rebinding walks the filter, not the relation graph: around the
// groups–accounts cycle it ends where the filter does. Back at groups the
// subquery aliases the table, which a stored column follows and a computed
// column's expression, naming the table, cannot.
func TestReadExpr_RelationCycles(t *testing.T) {
	scope := quarry.Scope{Tenant: "t1"}
	for _, tt := range computedDialects() {
		groups, _, _, _ := quarrytest.NewComputedResources(t, providertest.Compile(tt.dialect))
		sql := pageSQL(t, groups, `{"accounts":{"$some":{"email":"","groups":{"$some":{"id":20}}}}}`, scope)
		assert.Contains(t, sql, `"access_groups_rel2__"."id" = `)
		assert.Contains(t, sql, "("+tt.email+") = ")

		req, err := groups.ParseList(url.Values{filter.ParamFilter: {`{"accounts":{"$some":{"groups":{"$some":{"size":2}}}}}`}})
		require.NoError(t, err)
		_, err = groups.BuildList(req, scope)
		assert.ErrorContains(t, err, "field size is not a column of access_groups and cannot be filtered through a relation")
	}
}

// pageSQL is the page statement r builds for filterJSON.
func pageSQL[T any](t *testing.T, r *quarry.Resource[T], filterJSON string, scope quarry.Scope) string {
	t.Helper()
	req, err := r.ParseList(url.Values{filter.ParamFilter: {filterJSON}})
	require.NoError(t, err)
	plan, err := r.BuildList(req, scope)
	require.NoError(t, err)
	return plan.Page.SQL
}

// An update's stamp and counters write the table's own columns, which a
// computed column is not.
func TestReadExpr_UpdatesNeitherStampNorIncrementComputedColumns(t *testing.T) {
	scope := quarry.Scope{Tenant: "t1"}
	tests := []struct {
		name string
		opt  quarry.UpdateOption
		want string
	}{
		{"Increment", quarry.Increment("member_count"), `quarry: accounts: computed column "member_count": is incremented; an update writes the table's own columns`},
		{"Stamp", quarry.Stamp("email", time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)), `quarry: accounts: computed column "email": is stamped; an update writes the table's own columns`},
		{"StampSQL", quarry.StampSQL("email", "CURRENT_TIMESTAMP"), `quarry: accounts: computed column "email": is stamped; an update writes the table's own columns`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			for _, d := range computedDialects() {
				_, accounts, _, _ := quarrytest.NewComputedResources(t, providertest.Compile(d.dialect))
				rename := computedPatch(t, accounts, `{"name":"x"}`)
				_, err := accounts.BuildUpdate(rename, quarry.ByID(1), scope, tt.opt)
				require.ErrorContains(t, err, tt.want, "BuildUpdate %s", d.dialect.Name())
				_, err = accounts.BuildUpdateBatch([]quarry.RowUpdate{{Key: quarry.Key{1}, Patch: rename}}, scope, tt.opt)
				assert.ErrorContains(t, err, tt.want, "BuildUpdateBatch %s", d.dialect.Name())
			}
		})
	}
}

// A server policy names a computed column requests cannot filter by — a
// hidden one, by its column — and compiles it as the dialect's expression:
// on the resource's own lists and updates, and as a relation's target
// (Scope.Related).
func TestReadExpr_PolicyFieldsCompileAgainstEachDialectsExpression(t *testing.T) {
	contact := &filter.PolicyConstraints{Constraints: []*filter.PolicyConstraint{{Field: "contact", Operator: filter.OpEq, Value: "b"}}}
	for _, tt := range computedDialects() {
		t.Run(tt.dialect.Name(), func(t *testing.T) {
			_, accounts, tenants, _ := quarrytest.NewComputedResources(t, providertest.Compile(tt.dialect))
			_, err := accounts.ParseList(url.Values{filter.ParamFilter: {`{"contact":"b"}`}})
			var pe *core.Error
			require.ErrorAs(t, err, &pe, "requests cannot filter by it")
			assert.Equal(t, filter.ECodeUnknownField.String(), pe.Code)

			expr := "(" + tt.contact + ") = "
			plan, err := accounts.BuildList(nil, quarry.Scope{Tenant: "t1", Policy: contact})
			require.NoError(t, err)
			assert.Contains(t, plan.Page.SQL, expr)

			update, err := accounts.BuildUpdate(computedPatch(t, accounts, `{"name":"x"}`), quarry.ByID(2), quarry.Scope{Tenant: "t1", Policy: contact})
			require.NoError(t, err)
			assert.Contains(t, ownerOf(t, update).SQL, expr)

			sql := pageSQL(t, tenants, `{"shared_accounts":{"$some":{}}}`, quarry.Scope{Tenant: "t1", Related: map[string]*filter.PolicyConstraints{"accounts": contact}})
			assert.Contains(t, sql, expr, "the target's policy")

			for _, other := range computedDialects() {
				name := other.dialect.Name()
				dialect := tt.dialect.Name()
				if name != dialect {
					assert.NotContains(t, plan.Page.SQL+ownerOf(t, update).SQL+sql, other.contact)
				}
			}

			field, ok, err := accounts.FilterSchema().PolicyField("contact")
			require.NoError(t, err)
			require.True(t, ok)
			assert.Equal(t, `"accounts"."contact"`, filter.FieldExpr(filter.PostgresDialect{}, field), "the schema names the column")
		})
	}
}

func computedPatch(t *testing.T, accounts *quarry.Resource[quarrytest.ComputedAccount], body string) *patch.ParsedPatch {
	t.Helper()
	p, err := accounts.ParseMergePatch([]byte(body))
	require.NoError(t, err)
	return p
}
