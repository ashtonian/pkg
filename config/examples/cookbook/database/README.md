# Settings in a database

[Cookbook](../README.md) · [config](../../../README.md) · [Guides](../../../README.md#guides)

`NewMapProvider` turns a query into a source read on every load. Strict keys and validation apply to the table as to a file: a row naming no field, or a value out of range, fails that reload and the previous settings stay live. A poll picks up edits; code that writes the table calls `SourceChanged` to apply its change at once, and so can a `LISTEN` loop. The connection string and the pool come from a small `BootConfig` loaded first. Each value is text decoded as an environment variable's would be; the [settings store](../settingsstore/README.md)'s table holds JSON instead, so a table written for one does not load in the other.

<!-- excerpt: main.go -->

```go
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
```

**Run.** It needs a database and the table. For PostgreSQL, `eval "$(make -s cookbook-postgres-up)"` at the repository root starts a server in Docker and exports its URL as `COOKBOOK_POSTGRES_DSN`; for SQLite, see [SQLite](../README.md#sqlite).

```sql
CREATE TABLE settings (key TEXT PRIMARY KEY, value TEXT NOT NULL);
INSERT INTO settings VALUES ('rate_limit', '200'), ('features.export', 'true');
```

| Variable | Default | Description |
|---|---|---|
| `BOOT_DATABASE_DRIVER` | `pgx` | `pgx` for PostgreSQL, `sqlite` for [SQLite](../README.md#sqlite) |
| `BOOT_DATABASE_URL` | required | The driver's connection string; sensitive |
| `BOOT_MAX_OPEN_CONNS` | `2` | The pool's open connections |
| `BOOT_MAX_IDLE_CONNS` | `1` | The pool's idle connections, at most the open ones |
| `BOOT_CONN_MAX_IDLE_TIME` | `5m` | How long a connection idles before it closes |
| `BOOT_CONN_MAX_LIFETIME` | `30m` | How long a connection lives |
| `BOOT_QUERY_TIMEOUT` | `5s` | The bound on one read of the table |
| `BOOT_POLL_INTERVAL` | `30s`, at least `1s` | How often the table is read again |

```bash
BOOT_DATABASE_URL="$COOKBOOK_POSTGRES_DSN" bin/database
```

```txt
{"time":"…","level":"INFO","msg":"running","rate_limit":200}
{"time":"…","level":"INFO","msg":"config reloader started","file_watch":false,"poll_interval":30000000000,"signal_count":0}
```

A row naming no field, `INSERT INTO settings VALUES ('rate_limt', '10')`, fails each poll until it is deleted, and the settings stay as they were:

```txt
{"time":"…","level":"ERROR","msg":"config reload failed","trigger":"poll","error":"configuration reload failed: unmarshaling config: configuration validation failed: keys no field of main.AppConfig decodes: rate_limt (did you mean rate_limit?)"}
```
