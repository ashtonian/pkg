//go:build unit

package exchange

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/quarry"
	"github.com/ashtonian/pkg/quarry/client"
	"github.com/ashtonian/pkg/quarry/core"
	"github.com/ashtonian/pkg/quarry/internal/providertest"
)

// An empty create batch makes nothing and reaches no database: 200 with
// {"created": []}, or 204 under return=minimal, never 201, which says a
// row was made (RFC 9110 §15.3.2). A batch of one row reaches the
// database, which this provider lacks.
func TestRoutes_AnEmptyCreateMakesNothing(t *testing.T) {
	items, err := quarry.New[viewItem](onSQLite, "items")
	require.NoError(t, err)
	routes, err := Routes(items, unscoped)
	require.NoError(t, err)
	create := func(body string, header http.Header) (Response, error) {
		req := Request{Collection: "/items", Header: header, Media: "application/json", Body: strings.NewReader(body)}
		res, err := serve(t, routes, http.MethodPost, "", req)
		return res, err
	}

	res, err := create(`[]`, nil)
	require.NoError(t, err)
	assert.Equal(t, http.StatusOK, res.Status)
	answer, ok := res.Body.(client.CreateAnswer[viewItem])
	require.True(t, ok, "a create's answer: %#v", res.Body)
	assert.Empty(t, answer.Created)
	assert.Empty(t, res.Header.Location)

	res, err = create(`[]`, http.Header{"Prefer": {"return=minimal"}})
	require.NoError(t, err)
	assert.Equal(t, http.StatusNoContent, res.Status)
	assert.Nil(t, res.Body)

	_, err = create(`[{"id":"a"}]`, nil)
	require.ErrorIs(t, err, providertest.ErrNoDatabase)
}

// A create naming a key no item path carries is refused before it reaches
// the database: the row would have no item URL, and its Location would
// name the collection.
func TestRoutes_ACreateRefusesAKeyWithNoItemPath(t *testing.T) {
	items, err := quarry.New[viewItem](onSQLite, "items")
	require.NoError(t, err)
	routes, err := Routes(items, unscoped)
	require.NoError(t, err)
	for _, body := range []string{`{"id":""}`, `[{"id":"a"},{"id":"."}]`} {
		req := Request{Collection: "/items", Media: "application/json", Body: strings.NewReader(body)}
		res := served(t, routes, http.MethodPost, "", req)
		assert.Equal(t, http.StatusUnprocessableEntity, res.Status, body)
		problem, ok := res.Body.(client.Error)
		require.True(t, ok, "a problem answer: %#v", res.Body)
		assert.Equal(t, client.CodePatchValueInvalid, problem.Code, body)
		assert.Equal(t, "/id", problem.Path, body)
	}
}

type conflictItem struct {
	ID       string `json:"id"        db:"id"        quarry:"filter,sort"`
	TenantID string `json:"tenant_id" db:"tenant_id"`
	Code     string `json:"code"      db:"code"      quarry:"filter,patch"`
}

// A create reads its conflict target and resolution from the query, each
// named once and together, and refuses before any statement a target the
// resource does not declare, one reaching past the tenant (E2103), one the
// database fills (E2104), and a merge on a resource that serves no update.
// Any other parameter stays refused.
func TestRoutes_ACreateReadsItsConflictParameters(t *testing.T) {
	declare := func(opts ...quarry.Option) *quarry.Resource[conflictItem] {
		base := []quarry.Option{quarry.TenantColumn("tenant_id"), quarry.Unique("conflict_items_code", "tenant_id", "code")}
		items, err := quarry.New[conflictItem](onSQLite, "conflict_items", slices.Concat(base, opts)...)
		require.NoError(t, err)
		return items
	}
	inTenant := func(context.Context, Request) (quarry.Scope, error) {
		scope := quarry.Scope{Tenant: "t1"}
		return scope, nil
	}
	routesOf := func(items *quarry.Resource[conflictItem]) []Route {
		routes, err := Routes(items, inTenant)
		require.NoError(t, err)
		return routes
	}
	full := routesOf(declare())
	createOnly := routesOf(declare(quarry.Operations(quarry.OperationList, quarry.OperationCreate)))
	unscopedTarget := routesOf(declare(quarry.Unique("conflict_items_any_code", "code")))
	databaseKeys := routesOf(declare(quarry.DatabaseKeys()))

	for _, tc := range []struct {
		name      string
		routes    []Route
		query     url.Values
		code      client.Code
		parameter string
		// body is the create's body, a row naming its key when empty.
		body string
	}{
		{"a target without a resolution", full, url.Values{"on_conflict": {"$key"}}, client.CodeInvalidListParam, "resolution", ""},
		{"a resolution without a target", full, url.Values{"resolution": {"merge"}}, client.CodeInvalidListParam, "on_conflict", ""},
		{"two targets", full, url.Values{"on_conflict": {"$key", "conflict_items_code"}, "resolution": {"skip"}}, client.CodeInvalidListParam, "on_conflict", ""},
		{"an empty target", full, url.Values{"on_conflict": {""}, "resolution": {"skip"}}, client.CodeInvalidListParam, "on_conflict", ""},
		{"two resolutions", full, url.Values{"on_conflict": {"$key"}, "resolution": {"skip", "merge"}}, client.CodeInvalidListParam, "resolution", ""},
		{"another resolution", full, url.Values{"on_conflict": {"$key"}, "resolution": {"replace"}}, client.CodeInvalidListParam, "resolution", ""},
		{"another parameter", full, url.Values{"on_conflict": {"$key"}, "resolution": {"skip"}, "fields": {"id"}}, client.CodeInvalidListParam, "fields", ""},
		{"an undeclared target", full, url.Values{"on_conflict": {"conflict_items_serial"}, "resolution": {"skip"}}, client.CodeInvalidListParam, "on_conflict", ""},
		{"a merge where no update is served", createOnly, url.Values{"on_conflict": {"$key"}, "resolution": {"merge"}}, client.CodeInvalidListParam, "resolution", ""},
		{"a target past the tenant", unscopedTarget, url.Values{"on_conflict": {"conflict_items_any_code"}, "resolution": {"merge"}}, client.CodeConflictTargetUnscoped, "", ""},
		{"a key past the tenant", full, url.Values{"on_conflict": {"$key"}, "resolution": {"skip"}}, client.CodeConflictTargetUnscoped, "", ""},
		{"a key the database fills", databaseKeys, url.Values{"on_conflict": {"$key"}, "resolution": {"skip"}}, client.CodeConflictTargetFilled, "", `{"code":"c"}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body := tc.body
			if body == "" {
				body = `{"id":"a","code":"c"}`
			}
			req := Request{Collection: "/conflict_items", Query: tc.query, Media: "application/json", Body: strings.NewReader(body)}
			res := served(t, tc.routes, http.MethodPost, "", req)
			assert.Equal(t, http.StatusUnprocessableEntity, res.Status)
			problem, ok := res.Body.(client.Error)
			require.True(t, ok, "a problem answer: %#v", res.Body)
			assert.Equal(t, tc.code, problem.Code, problem.Message)
			if tc.parameter != "" {
				assert.Equal(t, tc.parameter, problem.Details[core.DetailParameter], problem.Message)
			}
		})
	}

	// An empty batch resolves nothing, and answers each part empty.
	req := Request{Collection: "/conflict_items", Query: url.Values{"on_conflict": {"conflict_items_code"}, "resolution": {"merge"}}, Media: "application/json", Body: strings.NewReader(`[]`)}
	res := served(t, full, http.MethodPost, "", req)
	assert.Equal(t, http.StatusOK, res.Status)
	answer, ok := res.Body.(client.CreateAnswer[conflictItem])
	require.True(t, ok, "a create's answer: %#v", res.Body)
	assert.Equal(t, &client.CreateIndexes{}, answer.Indexes)
	encoded, err := json.Marshal(answer)
	require.NoError(t, err)
	assert.JSONEq(t, `{"created":[],"updated":[],"existing":[],"indexes":{"created":[],"updated":[],"existing":[]}}`, string(encoded))
}
