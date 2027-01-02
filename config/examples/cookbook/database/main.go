// Command database keeps its runtime settings in a database table and
// reloads them on a poll, validated like any other source: a row naming no
// key, or a value out of range, keeps the last valid settings live. Each
// value is text, decoded as an environment variable's would be, not JSON.
//
//	CREATE TABLE settings (key TEXT PRIMARY KEY, value TEXT NOT NULL);
//	INSERT INTO settings VALUES ('rate_limit', '200'), ('features.export', 'true');
package main

import (
	"context"
	"database/sql"
	"errors"
	"log/slog"
	"os"
	"os/signal"
	"syscall"
	"time"

	_ "github.com/jackc/pgx/v5/stdlib" // the "pgx" database/sql driver
	_ "modernc.org/sqlite"             // the "sqlite" one, for a service on one host

	"github.com/ashtonian/pkg/config"
	"github.com/ashtonian/pkg/config/reload"
	"github.com/ashtonian/pkg/slogx"
)

// BootConfig is what the process needs before it can read the table, from
// the BOOT_* variables.
type BootConfig struct {
	DatabaseDriver  string        `config:"database_driver" default:"pgx" validate:"oneof=pgx sqlite"`
	DatabaseURL     string        `config:"database_url" validate:"required" sensitive:"true"`
	MaxOpenConns    int           `config:"max_open_conns" default:"2" validate:"min=1"`
	MaxIdleConns    int           `config:"max_idle_conns" default:"1" validate:"min=0,ltefield=MaxOpenConns"`
	ConnMaxIdleTime time.Duration `config:"conn_max_idle_time" default:"5m" validate:"min=1s"`
	ConnMaxLifetime time.Duration `config:"conn_max_lifetime" default:"30m" validate:"min=1s"`
	QueryTimeout    time.Duration `config:"query_timeout" default:"5s" validate:"min=1ms"`
	PollInterval    time.Duration `config:"poll_interval" default:"30s" validate:"min=1s"`
}

type AppConfig struct {
	RateLimit   int             `config:"rate_limit" default:"100" validate:"min=1"`
	Maintenance bool            `config:"maintenance"`
	Features    map[string]bool `config:"features"`
}

// settings reads the settings table on every load: one row per key in the
// package's dotted grammar, each value text that decodes as an environment
// variable's would.
func settings(db *sql.DB, timeout time.Duration) (config.ContextProvider, error) {
	mapProvider, err := config.NewMapProvider(func(ctx context.Context) (_ map[string]any, err error) {
		ctx, cancel := context.WithTimeout(ctx, timeout)
		defer cancel()
		rows, err := db.QueryContext(ctx, "SELECT key, value FROM settings")
		if err != nil {
			return nil, err
		}
		defer func() { err = errors.Join(err, rows.Close()) }()
		out := map[string]any{}
		for rows.Next() {
			var key, value string
			err = rows.Scan(&key, &value)
			if err != nil {
				return nil, err
			}
			out[key] = value
		}
		err = rows.Err()
		if err != nil {
			return nil, err
		}
		return out, nil
	}, ".")
	return mapProvider, err
}

// newReloader layers the table over config.yaml and the environment and
// reads it again every poll interval. Code that writes the table calls
// SourceChanged to apply its change without waiting for the poll. A refused
// reload is logged through logger, in the program's own stream.
func newReloader(ctx context.Context, db *sql.DB, boot *BootConfig, logger *slog.Logger) (*reload.Reloader[AppConfig], error) {
	table, err := settings(db, boot.QueryTimeout)
	if err != nil {
		return nil, err
	}
	loader := config.NewLoader[AppConfig](
		config.WithFile("config.yaml"),
		config.WithEnvPrefix("APP"),
		config.WithOverrideProvider(table, nil),
		config.WithLogger(logger),
	)
	reloader, err := reload.New(ctx, loader, logger, reload.WithPollInterval(boot.PollInterval))
	return reloader, err
}

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	logger := slogx.New(os.Stdout, new(slog.LevelVar))
	err := run(ctx, logger)
	stop()
	if err != nil {
		logger.Error("database settings", slog.Any("error", err))
		os.Exit(1)
	}
}

func run(ctx context.Context, logger *slog.Logger) (err error) {
	boot, err := config.Load[BootConfig](ctx, config.WithEnvPrefix("BOOT"), config.WithLogger(logger)) // BOOT_DATABASE_URL, ...
	if err != nil {
		return err
	}
	db, err := sql.Open(boot.DatabaseDriver, boot.DatabaseURL)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, db.Close()) }()
	db.SetMaxOpenConns(boot.MaxOpenConns)
	db.SetMaxIdleConns(boot.MaxIdleConns)
	db.SetConnMaxIdleTime(boot.ConnMaxIdleTime)
	db.SetConnMaxLifetime(boot.ConnMaxLifetime)

	reloader, err := newReloader(ctx, db, boot, logger)
	if err != nil {
		return err
	}
	done := make(chan error, 1)
	go func() { done <- reloader.Run(ctx) }()
	logger.InfoContext(ctx, "running", slog.Int("rate_limit", reloader.Config().RateLimit))

	<-ctx.Done()
	stopCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	err = reloader.Stop(stopCtx)
	if err != nil {
		return err
	}
	err = <-done
	if err != nil && !errors.Is(err, context.Canceled) {
		return err
	}
	return nil
}
