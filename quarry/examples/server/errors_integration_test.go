//go:build integration

package main

import (
	"bytes"
	"crypto/rand"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/quarry/client"
)

// backendNamed is the backend of that name.
func backendNamed(t *testing.T, name string) backend {
	t.Helper()
	for _, b := range backends() {
		if b.name == name {
			return b
		}
	}
	t.Fatalf("no backend %q", name)
	return backend{}
}

// A transaction the database aborts to keep transactions serializable
// kept nothing and may succeed if sent again: 503 E5005 with Retry-After,
// logged at WARN, no server fault. A trigger raises the abort (SQLSTATE
// 40001) on PostgreSQL, whose provider runs a write once by default
// (db.postgres.max_attempts).
func TestServer_ASerializationFailureMaySendAgain(t *testing.T) {
	cfg := backendNamed(t, "postgres").config(t)
	db := openAt(t, cfg)
	conn, err := pgx.Connect(t.Context(), cfg.Postgres.DSN)
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, conn.Close(t.Context())) })
	for _, stmt := range []string{
		`CREATE FUNCTION abort_serializable() RETURNS trigger LANGUAGE plpgsql AS $$
			BEGIN RAISE EXCEPTION 'aborted by the test' USING ERRCODE = 'serialization_failure'; END $$`,
		`CREATE TRIGGER abort_serializable BEFORE UPDATE ON products FOR EACH ROW
			WHEN (NEW.name = 'abort') EXECUTE FUNCTION abort_serializable()`,
	} {
		_, err = conn.Exec(t.Context(), stmt)
		require.NoError(t, err, stmt)
	}
	var logs bytes.Buffer
	h, err := newServer(db, db.catalog, testTokens(t), newLogger(&logs, slog.LevelDebug), 5*time.Second, rand.Text, testMetricsOnly(t))
	require.NoError(t, err)
	patch := func(body string) *httptest.ResponseRecorder {
		req := httptest.NewRequestWithContext(t.Context(), http.MethodPatch, "/api/products/p03", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		authorize(t, req, acmeEditor())
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}

	aborted := patch(`{"name":"abort"}`)
	assert.Equal(t, http.StatusServiceUnavailable, aborted.Code)
	assert.Equal(t, serializationRetryAfter, aborted.Header().Get("Retry-After"))
	var answer client.Error
	require.NoError(t, json.Unmarshal(aborted.Body.Bytes(), &answer), aborted.Body.String())
	assert.Equal(t, client.Code(codeSerialization), answer.Code)
	assert.NotContains(t, aborted.Body.String(), "aborted by the test", "no internals")
	assert.Contains(t, logs.String(), `"msg":"transaction aborted to keep transactions serializable"`)
	assert.NotContains(t, logs.String(), `"level":"ERROR"`)

	var name string
	err = conn.QueryRow(t.Context(), `SELECT name FROM products WHERE id = 'p03'`).Scan(&name)
	require.NoError(t, err)
	assert.NotEqual(t, "abort", name, "nothing was kept")
	assert.Equal(t, http.StatusOK, patch(`{"name":"renamed"}`).Code, "sent again, a write the database does not abort succeeds")
}
