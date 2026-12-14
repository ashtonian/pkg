//go:build unit

package pgxconn

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A DSN's session parameters, the server-side bounds among them, reach the
// connection configuration the pool opens every connection with, so each
// connection's startup sets them on the server.
func TestPoolConfig_PassesSessionParametersToEveryConnection(t *testing.T) {
	want := map[string]string{
		"statement_timeout":                   "6s",
		"idle_in_transaction_session_timeout": "6s",
		"client_connection_check_interval":    "2s",
	}
	tests := []struct {
		name string
		dsn  string
	}{
		{"a URL", "postgres://app@db.example.com/app?statement_timeout=6s&idle_in_transaction_session_timeout=6s&client_connection_check_interval=2s"},
		{"a keyword/value string", "host=db.example.com user=app dbname=app statement_timeout=6s idle_in_transaction_session_timeout=6s client_connection_check_interval=2s"},
	}
	settings := PoolSettings{
		MaxConns: 4, MaxConnLifetime: time.Hour, MaxConnIdleTime: time.Minute,
		HealthCheckPeriod: time.Minute, ConnectTimeout: time.Second,
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg, err := PoolConfig(tt.dsn, settings, "")
			require.NoError(t, err)
			for param, value := range want {
				assert.Equal(t, value, cfg.ConnConfig.RuntimeParams[param], param)
			}
		})
	}
}
