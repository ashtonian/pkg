package pgxconn

import (
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Limits are a pool's limits, the pool settings of both providers' Config.
type Limits struct {
	MaxConns          int32
	MinConns          int32
	MaxConnLifetime   time.Duration
	MaxConnIdleTime   time.Duration
	HealthCheckPeriod time.Duration
	ConnectTimeout    time.Duration
}

// PoolConfig is the pool configuration for dsn, a connection string pgx
// reads, with limits as the pool's limits. It refuses, naming the setting
// by its configuration key, a limit out of its range and a DSN that sets
// the pool's limits itself (pool_max_conns and the other pool_*
// parameters), so the settings are the one place they are set. A DSN pgx
// cannot read is refused without pgx's error, which quotes it.
func PoolConfig(dsn string, limits Limits) (*pgxpool.Config, error) {
	switch {
	case limits.MaxConns < 1:
		return nil, fmt.Errorf("max_conns: %d: must be at least 1", limits.MaxConns)
	case limits.MinConns < 0 || limits.MinConns > limits.MaxConns:
		return nil, fmt.Errorf("min_conns: %d: must be from 0 to max_conns (%d)", limits.MinConns, limits.MaxConns)
	case limits.MaxConnLifetime <= 0:
		return nil, fmt.Errorf("max_conn_lifetime: %s: must be positive", limits.MaxConnLifetime)
	case limits.MaxConnIdleTime <= 0:
		return nil, fmt.Errorf("max_conn_idle_time: %s: must be positive", limits.MaxConnIdleTime)
	case limits.HealthCheckPeriod <= 0:
		return nil, fmt.Errorf("health_check_period: %s: must be positive", limits.HealthCheckPeriod)
	case limits.ConnectTimeout <= 0:
		return nil, fmt.Errorf("connect_timeout: %s: must be positive", limits.ConnectTimeout)
	}
	errUnread := errors.New("dsn: not a PostgreSQL connection string pgx reads")
	connConfig, err := pgx.ParseConfig(dsn)
	if err != nil {
		return nil, errUnread
	}
	for param := range connConfig.RuntimeParams {
		if strings.HasPrefix(param, "pool_") {
			return nil, fmt.Errorf("dsn: %s: the pool is set by the max_conns, min_conns and other pool settings", param)
		}
	}
	poolConfig, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		return nil, errUnread
	}
	poolConfig.MaxConns = limits.MaxConns
	poolConfig.MinConns = limits.MinConns
	poolConfig.MaxConnLifetime = limits.MaxConnLifetime
	poolConfig.MaxConnIdleTime = limits.MaxConnIdleTime
	poolConfig.HealthCheckPeriod = limits.HealthCheckPeriod
	poolConfig.ConnConfig.ConnectTimeout = limits.ConnectTimeout
	return poolConfig, nil
}
