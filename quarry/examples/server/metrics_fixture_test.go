//go:build unit || integration

package main

import (
	"crypto/rand"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// testMetrics are the example's metrics on a registry of their own, timing
// stages on a clock that moves a millisecond each time it is read.
func testMetrics(t *testing.T) (*metrics, *prometheus.Registry) {
	t.Helper()
	reg, err := newRegistry()
	require.NoError(t, err)
	var ticks atomic.Int64
	ticking := func() time.Time {
		tick := ticks.Add(1)
		read := testClock().Add(time.Duration(tick) * time.Millisecond)
		return read
	}
	m, err := newMetrics(reg, ticking)
	require.NoError(t, err)
	return m, reg
}

// testMetricsOnly are testMetrics, for a server whose metrics the test
// does not read.
func testMetricsOnly(t *testing.T) *metrics {
	t.Helper()
	m, _ := testMetrics(t)
	return m
}

// scraped is a scrape of the metrics endpoint: each sample's value by its
// series, its name and labels as the text format writes them.
type scraped map[string]float64

// value is the sample of series, which the scrape must hold.
func (s scraped) value(t *testing.T, series string) float64 {
	t.Helper()
	v, ok := s[series]
	require.True(t, ok, "the scrape holds %s", series)
	return v
}

// listThenScrape serves one list of acme's products on the database cfg
// names, its provider observed and its pools collected as serve wires
// them, then scrapes the metrics endpoint.
func listThenScrape(t *testing.T, cfg dbSettings) scraped {
	t.Helper()
	m, reg := testMetrics(t)
	db, err := openDB(t.Context(), cfg, testClock, m.stages)
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, db.Close()) })
	require.NoError(t, registerDatabase(reg, db.Database))
	discard := slog.New(slog.DiscardHandler)
	api, err := newServer(db, db.catalog, testTokens(t), discard, 5*time.Second, rand.Text, m)
	require.NoError(t, err)
	token, err := testTokens(t).mint(principal{Tenant: tenantAcme, User: "ana", Role: roleEditor}, time.Hour)
	require.NoError(t, err)
	list := httptest.NewRequestWithContext(t.Context(), http.MethodGet, productsPath, nil)
	list.Header.Set("Authorization", "Bearer "+token)
	listed := httptest.NewRecorder()
	api.ServeHTTP(listed, list)
	require.Equal(t, http.StatusOK, listed.Code, listed.Body.String())

	scrape := httptest.NewRecorder()
	newMetricsHandler(reg, discard, 5*time.Second).ServeHTTP(scrape, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/metrics", nil))
	require.Equal(t, http.StatusOK, scrape.Code, scrape.Body.String())
	samples := scraped{}
	for line := range strings.Lines(scrape.Body.String()) {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		cut := strings.LastIndexByte(line, ' ')
		require.Positive(t, cut, line)
		v, err := strconv.ParseFloat(line[cut+1:], 64)
		require.NoError(t, err, line)
		samples[line[:cut]] = v
	}
	return samples
}
