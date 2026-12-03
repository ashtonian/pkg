//go:build integration

package main

import (
	"encoding/json"
	"maps"
	"net/http"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/quarry/client"
)

// answer is an answer's status, header and body.
type answer struct {
	status int
	header http.Header
	body   json.RawMessage
}

// exchangeRow sends method to path with body as application/json, when it
// has one, and the header fields header names, under srv's bearer token.
func exchangeRow(t *testing.T, srv *apiServer, method, path, body string, header http.Header) answer {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), method, srv.URL+path, strings.NewReader(body))
	require.NoError(t, err)
	maps.Copy(req.Header, header)
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	if srv.token != "" {
		req.Header.Set("Authorization", "Bearer "+srv.token)
	}
	res, err := srv.Client().Do(req)
	require.NoError(t, err)
	defer func() { assert.NoError(t, res.Body.Close()) }()
	var raw json.RawMessage
	if res.StatusCode != http.StatusNotModified {
		require.NoError(t, json.NewDecoder(res.Body).Decode(&raw))
	}
	got := answer{status: res.StatusCode, header: res.Header, body: raw}
	return got
}

// decoded is a's body as T.
func decoded[T any](t *testing.T, a answer) T {
	t.Helper()
	var v T
	require.NoError(t, json.Unmarshal(a.body, &v), "%s", a.body)
	return v
}

// ifMatch is the If-Match field naming etag.
func ifMatch(etag string) http.Header {
	header := http.Header{"If-Match": {etag}}
	return header
}

// errorCode is the E-code of a's problem.
func errorCode(t *testing.T, a answer) client.Code {
	t.Helper()
	problem := decoded[client.Error](t, a)
	return problem.Code
}

const createdP14 = `{"id":"p14","supplier_id":"s02","name":"Linen Shirt","category":"clothing","price":35}`

// A product's version names its state: each one-row answer sends it as the
// ETag, a read naming it in If-None-Match is 304, and a write is held to
// the state its If-Match names, under the row's lock, refused 412 with
// nothing written once another write moved it. Quarry stamps the creation
// and deletion times on the resource's clock, and a restore brings the row
// back as the delete left it.
func TestServer_RowWritesNameTheirState(t *testing.T) {
	eachBackend(t, func(t *testing.T, b backend) {
		srv := b.server(t)
		type created struct {
			Created []Product `json:"created"`
		}
		type updated struct {
			Updated []Product `json:"updated"`
		}
		type deleted struct {
			Deleted []Product `json:"deleted"`
		}

		create := exchangeRow(t, srv, http.MethodPost, "/api/products", createdP14, nil)
		require.Equal(t, http.StatusCreated, create.status, "%s", create.body)
		assert.Equal(t, `"1"`, create.header.Get("ETag"))
		assert.Equal(t, "/api/products/p14", create.header.Get("Location"))
		made := decoded[created](t, create).Created
		require.Len(t, made, 1)
		assert.Equal(t, map[string]any{}, made[0].Labels, "labels left out take their default")
		assert.True(t, testClock().Equal(made[0].CreatedAt), "the resource clock stamps the creation: %v", made[0].CreatedAt)
		assert.Equal(t, int64(1), made[0].Version)
		assert.Nil(t, made[0].DeletedAt)

		get := exchangeRow(t, srv, http.MethodGet, "/api/products/p14", "", nil)
		require.Equal(t, http.StatusOK, get.status, "%s", get.body)
		assert.Equal(t, `"1"`, get.header.Get("ETag"))
		assert.Equal(t, "Linen Shirt", decoded[Product](t, get).Name)
		fresh := exchangeRow(t, srv, http.MethodGet, "/api/products/p14", "", http.Header{"If-None-Match": {`"1"`}})
		assert.Equal(t, http.StatusNotModified, fresh.status)

		row := decoded[Product](t, get)
		row.Price = 32
		body, err := json.Marshal(row)
		require.NoError(t, err)
		replace := exchangeRow(t, srv, http.MethodPut, "/api/products/p14", string(body), ifMatch(`"1"`))
		require.Equal(t, http.StatusOK, replace.status, "%s", replace.body)
		assert.Equal(t, `"2"`, replace.header.Get("ETag"))
		assert.InDelta(t, 32.0, decoded[updated](t, replace).Updated[0].Price, 0)

		stale := exchangeRow(t, srv, http.MethodPatch, "/api/products/p14", `{"price":1}`, ifMatch(`"1"`))
		assert.Equal(t, http.StatusPreconditionFailed, stale.status, "%s", stale.body)
		assert.Equal(t, client.CodePreconditionFailed, errorCode(t, stale))
		after := exchangeRow(t, srv, http.MethodGet, "/api/products/p14", "", nil)
		assert.InDelta(t, 32.0, decoded[Product](t, after).Price, 0, "the refused patch wrote nothing")

		del := exchangeRow(t, srv, http.MethodDelete, "/api/products/p14", "", ifMatch(`"2"`))
		require.Equal(t, http.StatusOK, del.status, "%s", del.body)
		gone := decoded[deleted](t, del).Deleted
		require.Len(t, gone, 1)
		require.NotNil(t, gone[0].DeletedAt)
		assert.True(t, testClock().Equal(*gone[0].DeletedAt), "the resource clock stamps the deletion: %v", gone[0].DeletedAt)
		missing := exchangeRow(t, srv, http.MethodGet, "/api/products/p14", "", nil)
		assert.Equal(t, http.StatusNotFound, missing.status)
		assert.Equal(t, client.CodeNotFound, errorCode(t, missing))

		restore := exchangeRow(t, srv, http.MethodPost, "/api/products/p14/restore", "", nil)
		require.Equal(t, http.StatusOK, restore.status, "%s", restore.body)
		back := decoded[updated](t, restore).Updated
		require.Len(t, back, 1)
		assert.Nil(t, back[0].DeletedAt)
		assert.InDelta(t, 32.0, back[0].Price, 0, "the row comes back as the delete left it")
		assert.Equal(t, strconv.Quote(strconv.FormatInt(back[0].Version, 10)), restore.header.Get("ETag"))
	})
}

// A batch create writes every row or none, in the body's order, and its
// answer names no single row's state or URL; a batch delete reports each
// key that reached no row as a failed item.
func TestServer_BatchCreateAndDelete(t *testing.T) {
	eachBackend(t, func(t *testing.T, b backend) {
		srv := b.server(t)
		rows := `[{"id":"p15","supplier_id":"s01","name":"Kettle","category":"home","price":25},` +
			`{"id":"p16","supplier_id":"s03","name":"Notebook","category":"books","price":4.5}]`
		create := exchangeRow(t, srv, http.MethodPost, "/api/products", rows, nil)
		require.Equal(t, http.StatusCreated, create.status, "%s", create.body)
		assert.Empty(t, create.header.Get("ETag"))
		assert.Empty(t, create.header.Get("Location"))
		made := decoded[struct {
			Created []Product `json:"created"`
		}](t, create).Created
		require.Len(t, made, 2)
		assert.Equal(t, []string{"p15", "p16"}, []string{made[0].ID, made[1].ID})

		dup := exchangeRow(t, srv, http.MethodPost, "/api/products",
			`[{"id":"p17","supplier_id":"s01","name":"Mug","category":"home","price":9},{"id":"p15","supplier_id":"s01","name":"Kettle","category":"home","price":25}]`, nil)
		assert.Equal(t, http.StatusConflict, dup.status, "%s", dup.body)
		absent := exchangeRow(t, srv, http.MethodGet, "/api/products/p17", "", nil)
		assert.Equal(t, http.StatusNotFound, absent.status, "a refused batch writes none of its rows")

		del := exchangeRow(t, srv, http.MethodDelete, "/api/products?id[]=p15&id[]=zz", "", nil)
		require.Equal(t, http.StatusOK, del.status, "%s", del.body)
		answer := decoded[client.DeleteAnswer[Product]](t, del)
		require.Len(t, answer.Deleted, 1)
		assert.Equal(t, "p15", answer.Deleted[0].ID)
		require.Len(t, answer.Failed, 1)
		assert.Equal(t, "zz", answer.Failed[0].ID)
		assert.Equal(t, string(client.CodeNotFound), answer.Failed[0].Code)
	})
}

// A write reaches only the principal's tenant's products, as a read does,
// and its body is held to the role's write policy and to what each member
// lets a body write: the supplier is named once, at creation, and must be
// one of the tenant's, which the foreign key holds on a SQL provider and
// the memory provider holds itself.
func TestServer_WritesAreHeldToTheTenantRoleAndFields(t *testing.T) {
	eachBackend(t, func(t *testing.T, b backend) {
		srv := b.server(t)
		globex := srv.as(t, principal{Tenant: tenantGlobex, User: "gus", Role: roleEditor})
		for _, rt := range []struct{ method, path, body string }{
			{http.MethodGet, "/api/products/p01", ""},
			{http.MethodPut, "/api/products/p01", `{"name":"Laptop","category":"electronics","price":1}`},
			{http.MethodDelete, "/api/products/p01", ""},
			{http.MethodPost, "/api/products/p01/restore", ""},
		} {
			got := exchangeRow(t, globex, rt.method, rt.path, rt.body, nil)
			assert.Equal(t, http.StatusNotFound, got.status, "%s %s: %s", rt.method, rt.path, got.body)
			assert.Equal(t, client.CodeNotFound, errorCode(t, got), "%s %s", rt.method, rt.path)
		}
		still := exchangeRow(t, srv, http.MethodGet, "/api/products/p01", "", nil)
		assert.Equal(t, http.StatusOK, still.status, "acme's product is untouched")

		pricing := srv.as(t, principal{Tenant: tenantAcme, User: "pat", Role: rolePricing})
		refused := exchangeRow(t, pricing, http.MethodPost, "/api/products", createdP14, nil)
		assert.Equal(t, http.StatusUnprocessableEntity, refused.status, "%s", refused.body)
		assert.Equal(t, client.CodePatchPolicyForbidden, errorCode(t, refused))

		moved := exchangeRow(t, srv, http.MethodPut, "/api/products/p01", `{"supplier_id":"s02","name":"Gaming Laptop","category":"electronics","price":1299.99}`, nil)
		assert.Equal(t, http.StatusConflict, moved.status, "%s", moved.body)
		assert.Equal(t, client.CodeStoredValueDiffers, errorCode(t, moved))

		versioned := exchangeRow(t, srv, http.MethodPost, "/api/products", `{"id":"p18","supplier_id":"s01","name":"Lamp","category":"home","price":5,"version":7}`, nil)
		assert.Equal(t, http.StatusUnprocessableEntity, versioned.status, "%s", versioned.body)
		assert.Equal(t, client.CodeMemberNotWritable, errorCode(t, versioned), "quarry writes the version")

		for _, supplier := range []string{"s04", "s99"} {
			body := `{"id":"p19","supplier_id":"` + supplier + `","name":"Lamp","category":"home","price":5}`
			unnamed := exchangeRow(t, srv, http.MethodPost, "/api/products", body, nil)
			assert.Equal(t, http.StatusConflict, unnamed.status, "%s: %s", supplier, unnamed.body)
			assert.Equal(t, client.CodeReferenceViolated, errorCode(t, unnamed), "%s is no supplier of acme's", supplier)
		}
		absent := exchangeRow(t, srv, http.MethodGet, "/api/products/p19", "", nil)
		assert.Equal(t, http.StatusNotFound, absent.status, "nothing of a refused create is written")
	})
}
