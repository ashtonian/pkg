package pgxconn

import (
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// PoolSettings are a pool's limits: the pool settings both pgx providers'
// Config embed, squashed, so each is a key of the provider's own in
// configuration (github.com/ashtonian/pkg/config). The type is internal, so
// code outside quarry sets each field by assignment (cfg.MaxConns = 20),
// never in a composite literal. Its tags are config's.
type PoolSettings struct {
	MaxConns        int32         `koanf:"max_conns" default:"10" validate:"min=1" desc:"Most connections the pool opens"`
	MinConns        int32         `koanf:"min_conns" default:"0" validate:"min=0" desc:"Connections the pool keeps open while idle; at most max_conns"`
	MaxConnLifetime time.Duration `koanf:"max_conn_lifetime" default:"1h" validate:"gt=0" desc:"Age at which the pool closes a connection once it is released"`
	// MaxConnLifetimeJitter spreads the connections' closing, so those a
	// pool opened together, as after a rolling restart, do not all close
	// and reconnect at once.
	MaxConnLifetimeJitter time.Duration `koanf:"max_conn_lifetime_jitter" default:"5m" validate:"gte=0" desc:"Most time past max_conn_lifetime the pool adds at random to each connection's age limit; 0 adds none"`
	MaxConnIdleTime       time.Duration `koanf:"max_conn_idle_time" default:"30m" validate:"gt=0" desc:"Idle time after which the pool closes a connection"`
	HealthCheckPeriod     time.Duration `koanf:"health_check_period" default:"1m" validate:"gt=0" desc:"How often the pool checks idle connections and closes expired ones"`
	ConnectTimeout        time.Duration `koanf:"connect_timeout" default:"5s" validate:"gt=0" desc:"Bound on opening one connection, its TLS and authentication included"`
}

// check refuses a setting out of its range, naming it by its configuration
// key.
func (s PoolSettings) check() error {
	switch {
	case s.MaxConns < 1:
		err := fmt.Errorf("max_conns: %d: must be at least 1", s.MaxConns)
		return err
	case s.MinConns < 0 || s.MinConns > s.MaxConns:
		err := fmt.Errorf("min_conns: %d: must be from 0 to max_conns (%d)", s.MinConns, s.MaxConns)
		return err
	case s.MaxConnLifetime <= 0:
		err := fmt.Errorf("max_conn_lifetime: %s: must be positive", s.MaxConnLifetime)
		return err
	case s.MaxConnLifetimeJitter < 0:
		err := fmt.Errorf("max_conn_lifetime_jitter: %s: must not be negative", s.MaxConnLifetimeJitter)
		return err
	case s.MaxConnIdleTime <= 0:
		err := fmt.Errorf("max_conn_idle_time: %s: must be positive", s.MaxConnIdleTime)
		return err
	case s.HealthCheckPeriod <= 0:
		err := fmt.Errorf("health_check_period: %s: must be positive", s.HealthCheckPeriod)
		return err
	case s.ConnectTimeout <= 0:
		err := fmt.Errorf("connect_timeout: %s: must be positive", s.ConnectTimeout)
		return err
	}
	return nil
}

// PoolConfig is the pool configuration for dsn, a connection string pgx
// reads, with settings as the pool's limits. It refuses, naming the setting
// by its configuration key, a limit out of its range and a DSN that sets
// the pool's limits itself (pool_max_conns and the other pool_*
// parameters), so the settings are the one place they are set. A DSN pgx
// cannot read is refused without pgx's error, which quotes it.
func PoolConfig(dsn string, settings PoolSettings) (*pgxpool.Config, error) {
	err := settings.check()
	if err != nil {
		return nil, err
	}
	errUnread := errors.New("dsn: not a PostgreSQL connection string pgx reads")
	connConfig, err := pgx.ParseConfig(dsn)
	if err != nil {
		return nil, errUnread
	}
	for param := range connConfig.RuntimeParams {
		if strings.HasPrefix(param, "pool_") {
			err = fmt.Errorf("dsn: %s: the pool is set by the max_conns, min_conns and other pool settings", param)
			return nil, err
		}
	}
	poolConfig, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		return nil, errUnread
	}
	poolConfig.MaxConns = settings.MaxConns
	poolConfig.MinConns = settings.MinConns
	poolConfig.MaxConnLifetime = settings.MaxConnLifetime
	poolConfig.MaxConnLifetimeJitter = settings.MaxConnLifetimeJitter
	poolConfig.MaxConnIdleTime = settings.MaxConnIdleTime
	poolConfig.HealthCheckPeriod = settings.HealthCheckPeriod
	poolConfig.ConnConfig.ConnectTimeout = settings.ConnectTimeout
	return poolConfig, nil
}
