//go:build unit

package main

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/config"
)

// After one list on SQLite, the metrics endpoint serves the list's page
// stage, timed on the metrics' clock; the connection pool's statistics,
// whose wait is SQLite's pool saturation; the statement cache's counts;
// and both verdicts at zero.
func TestMetrics_ServeTheStagesAndPoolsOfARequestOnSQLite(t *testing.T) {
	cfg, err := config.Decode[dbSettings](t.Context(), map[string]any{})
	require.NoError(t, err)
	samples := listThenScrape(t, *cfg)

	page := `{operation="list",outcome="ok",pool="writer",stage="page"}`
	assert.InDelta(t, 1, samples.value(t, "quarry_example_stage_duration_seconds_count"+page), 0)
	assert.Positive(t, samples.value(t, "quarry_example_stage_duration_seconds_sum"+page))
	assert.InDelta(t, 1, samples.value(t, `go_sql_max_open_connections{db_name="writer"}`), 0)
	assert.Contains(t, samples, `go_sql_wait_duration_seconds_total{db_name="writer"}`)
	assert.Positive(t, samples.value(t, `quarry_example_sqlite_statements_total{cache="miss"}`))
	assert.InDelta(t, 0, samples.value(t, `quarry_example_transaction_verdicts_total{verdict="serialization_failure"}`), 0)
	assert.InDelta(t, 0, samples.value(t, `quarry_example_transaction_verdicts_total{verdict="commit_unknown"}`), 0)
	for series := range samples {
		assert.NotContains(t, series, "pgxpool", "SQLite has no pgx pool")
	}
}
