//go:build unit

package quarry_test

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/quarry"
	"github.com/ashtonian/pkg/quarry/core"
	"github.com/ashtonian/pkg/quarry/filter"
	"github.com/ashtonian/pkg/quarry/internal/backend"
	"github.com/ashtonian/pkg/quarry/internal/quarrytest"
	"github.com/ashtonian/pkg/quarry/quarryhttp"
)

// A statement's failure names its resource's table once, and its stage
// with the relation an include reads; a transaction's own statement names
// no table.
func TestStatementFailed(t *testing.T) {
	cause := assert.AnError
	for _, tc := range []struct {
		name, table string
		stage       quarry.StageName
		relation    string
		statement   string
		want        string
	}{
		{"a resource's include", "widgets", quarry.StageInclude, "tags", "include tags", "quarry: widgets: include tags: " + cause.Error()},
		{"a resource's page", "widgets", quarry.StagePage, "", "page", "quarry: widgets: page: " + cause.Error()},
		{"a transaction's own statement", "", quarry.StageCommit, "", "commit", "commit: " + cause.Error()},
	} {
		t.Run(tc.name, func(t *testing.T) {
			require.NoError(t, quarry.StatementFailed(tc.table, tc.stage, tc.relation, nil))
			err := quarry.StatementFailed(tc.table, tc.stage, tc.relation, cause)
			require.ErrorIs(t, err, cause)
			require.EqualError(t, err, tc.want)
			failed, ok := errors.AsType[*quarry.StatementError](err)
			require.True(t, ok)
			assert.Equal(t, tc.table, failed.Table)
			assert.Equal(t, tc.statement, failed.Statement)
		})
	}
}

// A resource scoped to a wrapped transaction of its kind of provider is on
// its provider and is a view; one of another kind of provider, or none, is
// refused before it is used. A transaction a provider began, or another
// provider of the kind, needs a database: the corpus's
// In_TransactionsOfItsProvider.
func TestIn_RefusesATransactionOfAnotherKind(t *testing.T) {
	r := quarrytest.ExecItems(onSQLite)
	assert.Same(t, onSQLite, r.Provider())

	scoped, err := r.In(quarry.NewTx(backend.Transaction{Provider: "sqlite"}))
	require.NoError(t, err)
	assert.Same(t, onSQLite, scoped.Provider())
	err = scoped.Relate("again", quarry.HasMany(r, "id"))
	require.ErrorContains(t, err, `quarry: exec_items: relation "again": a view (WithPaths, In) declares no relations`)

	_, err = r.In(quarry.NewTx(backend.Transaction{Provider: "postgres"}))
	require.ErrorIs(t, err, quarry.ErrProviderMismatch)
	require.ErrorContains(t, err, "quarry: exec_items: postgres transaction for a resource on sqlite")
	_, err = r.In(nil)
	require.ErrorContains(t, err, "quarry: exec_items: nil transaction")

	devices := quarry.MustNew[quarrytest.UntenantedDevice](onPostgres, "devices")
	_, err = devices.In(quarry.NewTx(backend.Transaction{Provider: "sqlite"}))
	require.ErrorIs(t, err, quarry.ErrProviderMismatch)
	require.ErrorContains(t, err, "quarry: devices: sqlite transaction for a resource on postgres")
}

type faultLabel struct {
	ID       string `json:"id"        db:"id"        quarry:"filter"`
	TenantID string `json:"-"         db:"tenant_id"`
	DeviceID int    `json:"device_id" db:"device_id" quarry:"filter"`
	Name     string `json:"name"      db:"name"      quarry:"filter"`
}

type faultDevice struct {
	ID       int    `json:"id"        db:"id"        quarry:"filter"`
	TenantID string `json:"-"         db:"tenant_id"`
	Name     string `json:"name"      db:"name"      quarry:"filter"`
}

type faultBoard struct {
	ID   int    `json:"id"   db:"id"   quarry:"filter"`
	Name string `json:"name" db:"name" quarry:"filter"`
}

type unsignedRow struct {
	ID string `json:"id" db:"id"`
	N  uint64 `json:"n"  db:"n"  quarry:"filter"`
}

// What the server supplies and cannot build — a policy-scoped relation
// without its policy, a tenant-scoped pair table without a tenant, a policy
// naming a field the resource lacks or holding a value of the wrong shape —
// is the server's fault: a plain error matching its sentinel, which
// quarryhttp.WriteError declines without writing, so the handler logs it and
// answers its own 500 instead of telling the client its request was invalid.
func TestBuildList_ServerFaultsAreNoParseError(t *testing.T) {
	labels := quarry.MustNew[faultLabel](onPostgres, "labels", quarry.TenantColumn("tenant_id"))
	devices := quarry.MustNew[faultDevice](onPostgres, "devices", quarry.TenantColumn("tenant_id"))
	devices.MustRelate("labels", quarry.HasMany(labels, "device_id", quarry.PolicyScoped(), quarry.Indexed()))
	boards := quarry.MustNew[faultBoard](onPostgres, "boards")
	boards.MustRelate("labels", quarry.ManyToMany(labels,
		quarry.Junction{Table: "board_labels", Source: []string{"board_id"}, Target: []string{"label_id"}, Tenant: "tenant_id"}, quarry.Indexed()))

	build := func(t *testing.T, r interface {
		ParseListInput(quarry.ListInput) (*quarry.ListRequest, error)
		BuildList(*quarry.ListRequest, quarry.Scope) (*quarry.ListPlan, error)
	}, f string, scope quarry.Scope) error {
		t.Helper()
		req, err := r.ParseListInput(quarry.ListInput{Filter: f})
		require.NoError(t, err, "the request is valid")
		_, err = r.BuildList(req, scope)
		return err
	}
	policy := func(c *filter.PolicyConstraint) *filter.PolicyConstraints {
		constraints := &filter.PolicyConstraints{Constraints: []*filter.PolicyConstraint{c}}
		return constraints
	}
	for _, tt := range []struct {
		name     string
		err      func(t *testing.T) error
		sentinel error
	}{
		{"a policy-scoped relation built without the target's policy", func(t *testing.T) error {
			err := build(t, devices, `{"labels":{"$some":{"name":"x"}}}`, quarry.Scope{Tenant: "t1"})
			return err
		}, filter.ErrRelatedPolicyRequired},
		{"a tenant-scoped pair table on a resource built without a tenant", func(t *testing.T) error {
			err := build(t, boards, `{"labels":"l1"}`, quarry.Scope{})
			return err
		}, filter.ErrRelationTenantRequired},
		{"a policy naming a field the resource lacks", func(t *testing.T) error {
			err := build(t, devices, `{"name":"a"}`, quarry.Scope{Tenant: "t1", Policy: policy(&filter.PolicyConstraint{Field: "owner_org", Operator: filter.OpEq, Value: "o"})})
			return err
		}, filter.ErrPolicyInvalid},
		{"a policy $in with a scalar", func(t *testing.T) error {
			err := build(t, devices, `{"name":"a"}`, quarry.Scope{Tenant: "t1", Policy: policy(&filter.PolicyConstraint{Field: "name", Operator: filter.OpIn, Value: "a"})})
			return err
		}, filter.ErrPolicyInvalid},
		{"a policy operator the field's type does not take", func(t *testing.T) error {
			err := build(t, devices, `{"name":"a"}`, quarry.Scope{Tenant: "t1", Policy: policy(&filter.PolicyConstraint{Field: "id", Operator: filter.OpLike, Value: "a%"})})
			return err
		}, filter.ErrPolicyInvalid},
		{"a policy negating an empty group", func(t *testing.T) error {
			err := build(t, devices, `{"name":"a"}`, quarry.Scope{Tenant: "t1", Policy: &filter.PolicyConstraints{And: []*filter.PolicyConstraints{{Not: true}}}})
			return err
		}, filter.ErrPolicyInvalid},
	} {
		t.Run(tt.name, func(t *testing.T) {
			err := tt.err(t)
			require.ErrorIs(t, err, tt.sentinel)
			_, isParseError := errors.AsType[*core.ParseError](err)
			assert.False(t, isParseError, "%v", err)

			w := httptest.NewRecorder()
			assert.False(t, quarryhttp.WriteError(w, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/devices", nil), err))
			assert.Zero(t, w.Body.Len(), "nothing is written")
			assert.Empty(t, w.Header())
		})
	}
}

// A request value above the 64-bit signed integers every provider stores is
// the request's E2073, as a typed field's Go kind refuses one: an unsigned
// field parses it, and no row holds it.
func TestBuildList_AnUnsignedOperandNoProviderStores(t *testing.T) {
	for _, on := range []*quarry.Provider{onSQLite, onPostgres} {
		rows := quarry.MustNew[unsignedRow](on, "rows")
		for _, f := range []string{
			`{"n":18446744073709551615}`,
			`{"n":{"$gt":9223372036854775808}}`,
			`{"n":{"$in":[1,18446744073709551615]}}`,
		} {
			req, err := rows.ParseListInput(quarry.ListInput{Filter: f})
			require.NoError(t, err, f)
			_, err = rows.BuildList(req, quarry.Scope{})
			require.ErrorIs(t, err, filter.ECodeValueTypeMismatch, f)
			require.ErrorIs(t, err, core.ErrIntegerBeyondStorage, f)
			pe, ok := errors.AsType[*core.ParseError](err)
			require.True(t, ok, f)
			assert.Equal(t, "n", pe.Details[core.DetailField], f)
		}
	}
}
