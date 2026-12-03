# quarry/quarryprovider

## Overview

Opens the one quarry provider an application's configuration names, among the providers its binary links, once, at startup. Each provider is a module of its own that owns its settings and how it opens: SQLite in [`quarrysql`](../quarrysql/README.md) (`quarrysql.Config`, `quarrysql.Open`), PostgreSQL in [`quarrypgx`](../quarrypgx/README.md) (`quarrypgx.Config`, `quarrypgx.Open`), CockroachDB in [`quarrycrdb`](../quarrycrdb/README.md) (`quarrycrdb.Config`, `quarrycrdb.Open`) and the in-process memory provider in [`quarrymem`](../quarrymem/README.md) (`quarrymem.Config`, `quarrymem.Open`). `main` hands `Open` a `Choice` for each provider it links, built from that provider's settings (`quarrysql.Choice`, `quarrypgx.Choice`, `quarrycrdb.Choice`, `quarrymem.Choice`), and the configured name; `Open` opens that one and returns it as a `Database`. This package imports no provider and no driver, so a binary carries only the drivers of the providers it passes: one that runs on SQLite alone requires `quarrysql` and never links pgx.

The providers are alternatives with one API, for different runtime requirements ([choosing a provider](../docs/providers.md)): nothing here moves data between them, migrates from one to the other, or runs one beside another. An application that runs on one provider only needs no selector: it calls that provider's `Open`.

```go
type Settings struct {
	DB struct {
		Provider    string             `koanf:"provider"    default:"sqlite" validate:"oneof=sqlite postgres cockroachdb memory"`
		SQLite      quarrysql.Config    `koanf:"sqlite"`
		Postgres    quarrypgx.Config    `koanf:"postgres"`
		CockroachDB quarrycrdb.Config   `koanf:"cockroachdb"`
		Memory      quarrymem.Config `koanf:"memory"`
	} `koanf:"db"`
	// …
}

settings, err := config.Load[Settings](ctx, config.WithEnvPrefix("APP"))
db, err := quarryprovider.Open(ctx, settings.DB.Provider,
	quarrysql.Choice(settings.DB.SQLite), quarrypgx.Choice(settings.DB.Postgres),
	quarrycrdb.Choice(settings.DB.CockroachDB), quarrymem.Choice(settings.DB.Memory))
defer db.Close() // after the HTTP server has drained
devices, err := quarry.New[Device](db.Provider(), "devices", quarry.TenantColumn("tenant_id"))
page, err := devices.List(ctx, req, scope)
```

With no setting given the defaults open an in-memory SQLite database; `APP_DB_PROVIDER=postgres APP_DB_POSTGRES_DSN=postgres://…` runs the same binary on PostgreSQL, `APP_DB_PROVIDER=cockroachdb APP_DB_COCKROACHDB_DSN=cockroach://…` on CockroachDB, and `APP_DB_PROVIDER=memory` on the memory provider, whose tables the resources declare as they are built. `quarrypgx.Config`'s and `quarrycrdb.Config`'s DSNs have no default and no `validate` tag, so the settings load on SQLite with them unset; each provider's `Open` refuses its own empty.

## Configuration

This package has no settings of its own. The application holds the provider's name and each linked provider's `Config` where it chooses (`db.` above):

| Key | Type | Default | Description |
|---|---|---|---|
| `provider` (the application's) | string | the application's | The provider to open: a `Choice`'s name, `quarrysql.Name` (`sqlite`), `quarrypgx.Name` (`postgres`), `quarrycrdb.Name` (`cockroachdb`) or `quarrymem.Name` (`memory`). `Open` refuses one no choice has, listing those the binary links. |
| `sqlite.*` | `quarrysql.Config` | in-memory SQLite | [quarrysql's settings](../quarrysql/README.md#configuration): `dsn`, `max_open_conns`, `busy_timeout`, `settle_timeout`, `catalog_timeout`, `skip_catalog_check`, `no_foreign_keys`, `reader_max_open_conns`, `statement_cache_size`. |
| `postgres.*` | `quarrypgx.Config` | no DSN | [quarrypgx's settings](../quarrypgx/README.md#configuration): `dsn`, `settle_timeout`, `catalog_timeout`, `collation`, `containment_max_values`, `max_attempts`, `retry_backoff`, `retry_backoff_max`, the pool's limits and `connect_timeout`, and the reader's DSN and limits under `reader.*`. |
| `cockroachdb.*` | `quarrycrdb.Config` | no DSN | [quarrycrdb's settings](../quarrycrdb/README.md#configuration): `dsn`, `settle_timeout`, `catalog_timeout`, `containment_max_values`, `max_attempts`, `retry_backoff`, `retry_backoff_max`, `follower_read_staleness`, the pool's limits and `connect_timeout`, and the reader's DSN and limits under `reader.*`. |
| `memory.*` | `quarrymem.Config` | `max_rows` 100000 | [quarrymem's settings](../quarrymem/README.md#configuration): `max_rows`. |

Only the named provider's settings are read: the others' `Open` never runs, so an unset PostgreSQL DSN beside a SQLite configuration is not an error. Each provider checks its own settings in `Open`, naming the key it refuses (`quarrysql: max_open_conns: 2: …`).

## External Dependencies

None of its own: the root module (`github.com/ashtonian/pkg/quarry`), which requires no database driver. The drivers come with the provider modules the application requires: `modernc.org/sqlite` through `quarrysql`, `github.com/jackc/pgx/v5` through `quarrypgx` and `quarrycrdb`; `quarrymem` links no driver, only `github.com/tidwall/btree`.

## API

- `Choice{Name, Open}`: a provider the binary links, by its name in configuration (`quarry.Provider.Name`), and how it opens from the settings it was built with. `quarrysql.Choice(cfg)`, `quarrypgx.Choice(cfg)`, `quarrycrdb.Choice(cfg)` and `quarrymem.Choice(cfg)` build them; a `Choice` of another provider module, or one the application wraps (to seed a database it opens, say), is any `Open` that returns a `Database`.
- `Open(ctx, name, choices...) (Database, error)`: opens the choice named `name` under `ctx` and returns what its `Open` returned, or its error as it is. It refuses, before opening anything, no choices, a choice with no name or no `Open`, a name given twice, and a name no choice has.
- `Database`: what every provider's opened database is: `Provider() *quarry.Provider`, to build every resource on (`quarry.New`); `Ping(ctx) error`, for a readiness probe; `Close() error`, once the work on it is done. Each provider's own type (`*quarrysql.Database`, `*quarrypgx.Database`, `*quarrycrdb.Database`) also hands out its handle for the application's own SQL (`DB() *sql.DB`, `Pool() *pgxpool.Pool`): its schema, its own statements, a transaction it shares with quarry through `quarrysql.Tx`, `quarrypgx.Tx` or `quarrycrdb.Tx` and `Resource.In`; `*quarrymem.Database` has its writes instead (`Put`, `Delete`, `Begin`, shared through `quarrymem.Tx`). Code that needs the handle asserts the type the configuration chose (the [example server](../examples/server/main.go)'s `seed`).

## Build and test

From the quarry module directory:

```sh
go test -tags unit ./quarryprovider/
```

The tests run the selector over compile-only providers (`internal/providertest`): the named choice opens, its error returns as it is, and every refusal. Each provider's `Open` and `Choice` are tested in its own module (`quarrysql`'s, `quarrypgx`'s and `quarrycrdb`'s `open_test.go`, `quarrypgx`'s and `quarrycrdb`'s `open_integration_test.go` on a PostgreSQL and a CockroachDB server, and `quarrymem`'s `TestOpen_DefaultAndRange` and `TestChoice_OpensByName`).

## Operations

- *Health*: the opened `Database`'s `Ping` for readiness. The selector does nothing after `Open` returns.
- *Metrics and logs*: none. Log the opened provider's name (`db.Provider().Name()`) at startup.
- *Shutdown*: close the `Database` after the HTTP server has drained, so no request is still using a connection; a PostgreSQL pool's `Close` blocks until every connection is released, and the memory provider's drops every row.
- *Failure modes*:
  - `quarryprovider: provider: "mysql": this binary links postgres, sqlite`: the configured name is no linked provider's. Check the setting, or require and pass the provider's module (`quarrycrdb.Choice` for `cockroachdb`). MySQL is not a provider.
  - `quarryprovider: no provider to choose from`, `quarryprovider: choice 0: no name`, `quarryprovider: choice "sqlite": no Open`, `quarryprovider: choice "sqlite": given twice`: `main` built its choices wrong; the configuration is not at fault.
  - Any other error is the chosen provider's `Open`, returned as it is: `quarrysql: …` ([quarrysql operations](../quarrysql/README.md#operations)), `quarrypgx: …` ([quarrypgx operations](../quarrypgx/README.md#operations)), `quarrycrdb: …` ([quarrycrdb operations](../quarrycrdb/README.md#operations)) or `quarrymem: …` ([quarrymem operations](../quarrymem/README.md#operations)).

## Security

The selector reads no credentials and quotes no setting: the name it refuses is the configured provider name, never a DSN. Each provider's DSN is `sensitive` in its `Config`, redacted from config printouts, and never quoted in its errors.

## Code Map

| File | Responsibility |
|------|----------------|
| [`quarryprovider.go`](quarryprovider.go) | `Database`, `Choice`, `Open` and its refusals |
| [`quarryprovider_test.go`](quarryprovider_test.go) | The named choice opens, its error returns as it is, every refusal |
