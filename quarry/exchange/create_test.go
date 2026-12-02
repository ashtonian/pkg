//go:build unit

package exchange

import (
	"net/http"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/quarry"
	"github.com/ashtonian/pkg/quarry/client"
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
