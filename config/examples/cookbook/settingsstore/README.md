# Settings a service writes

[Cookbook](../README.md) · [config](../../../README.md) · [Guides](../../../README.md#guides)

When the service writes the table itself — an admin API, a settings page — store each key as `config.CanonicalKey` spells it and load the table through `config.WithOverrideEntries`, so the writer and the loader share one key grammar. [`settingsstore/main.go`](main.go) has the `PUT /admin/settings` handler, behind a bearer token, and the `main` that serves it. Its tests run every path on SQLite and on PostgreSQL ([Build and test](../README.md#build-and-test)): two replicas writing at once among them, and on PostgreSQL a write that waits on the lock row and then reads what the write holding it committed, on a session whose default isolation is `SERIALIZABLE`. The table holds each value as JSON text, unlike the [database recipe](../database/README.md)'s.

## Keys and rows

- **One grammar.** Keys are spelled `limits.max`, `upstreams["api.internal"].timeout` (a map key holding a dot) and `routes[1].path`. Every spelling of a key — a former name in an `alias` tag, another letter case — writes the one row.
- **A write replaces what is beneath it.** `Key.Within` finds the rows beneath a key, which its write replaces and its `null` deletes.
- **A write cuts into a row above it.** A row stored above a key — `limits` holding `{"max": 300}` when `limits.max` is written — has the key cut out of its value, under any spelling the value holds it by, in the same transaction and checked by the same load, so a set or a `null` beneath a row takes effect. A row left setting nothing is deleted.
- **Not a key and a key within it.** One write may not name both `limits` and `limits.max`: which wins would be the load's merge to decide, so the write is refused naming both, and the client sends the parent with the child folded in.
- **Lists and scalars are written whole.** A list or a scalar cannot be cut into, so a key beneath one a row stores, `routes[0].path` beneath a stored `routes` list, is refused: write the row's key whole.
- **Rows a release left behind stop no load.** A release that removes a field leaves rows, or parts of rows' values, at keys the schema no longer reads. The table's source is under `config.WithUnknownEntries`, which claims the keys no field reads that only the table sets, by the decoder's own rules: the service still starts, reloads and writes, and each load that finds any logs them at `Warn`. A key another source sets stays the load's, and fails it as before. A write's check claims them the same way, but refuses the write as unknown when one lies within a key the write sets.
- **A `null` deletes them.** Such a key may still be written as `null`: that deletes the rows stored at and beneath it that the schema does not read either. Any other value for such a key, a `null` with no such row stored, or a key holding `[*]`, which names no one key, is refused as unknown, and a spelling the schema refuses never deletes a row it reads.

## Checking a write

The writer previews the proposed rows against this replica's last successful load. It rereads the lower sources and applies the same file rules as a live reload. An optional file can be absent at startup. Once loaded, removing it fails both reload and write validation. Restore the file before retrying a 503. A rejected write never changes the live load history.

The database transaction covers the rows. Files, environment and other replicas can differ by the time a reload runs. Each replica validates again and keeps its last good configuration on failure.

## The API

`PUT /admin/settings` takes one JSON object of keys and values, all written or none, with `Authorization: Bearer` and the admin token. A key set to `null` is deleted.

- **204.** The transaction committed. The local reloader gets a signal that can coalesce with another change. Publication can still be pending or fail.
- **400 `the body is not one JSON object`.** Nothing is read.
- **401 `unauthorized`.** No bearer token, or the wrong one; nothing is read.
- **413 `too large`.** The body is larger than `SETTINGS_MAX_BODY_BYTES`.
- **422.** Refused, and nothing changes. The body names the client's own keys, never a value, and its `reason`:
  - `unknown`: a key names nothing the service reads.
  - `repeated`: one key spelled two ways.
  - `invalid`: the settings the write leaves do not load.
  - `full`: the table would pass its cap.
  - `enclosed`: a key lies inside a list or a scalar a stored row sets.
  - `overlap`: the write names a key and a key within it.
  - `too many`: the write names more keys than `SETTINGS_MAX_WRITE_KEYS`; `keys` is empty.
  - `too long`: a key, as it would be stored, is longer than `SETTINGS_MAX_KEY_BYTES`.

  `too many` and `too long` are refused before the write waits for its turn, so a write past them holds up no other.
- **503 `busy`, with a `Retry-After` of the query timeout.** The write ran out of time. Retrying is safe: a write sets its keys to their values, so a retry after a commit the deadline cut short, which the database may have completed, sets them again.
- **503 `unavailable`.** The settings fail to load without the write as well, so the fault is beneath it — in the file, the environment or a row already stored — or the database failed, or the client went away. See [troubleshooting](#troubleshooting).

## Writers on every replica

- **Writes take turns.** Each updates one lock row as its first statement, which the database holds until the write ends, so each reads the table the one before it left.
- **At `READ COMMITTED`.** The transaction runs at `READ COMMITTED` whatever the server's default: the level at which a write that waited reads what the one before it committed. SQLite's driver ignores the level, since its transactions are serializable and the lock row's update takes its write lock.
- **Bounded.** Configured caps bound the table in rows and in bytes, and each write in keys and in the bytes of each key. Values are read with `UseNumber`, so integers keep every digit.
- **Linear.** While a write holds the lock row it reads each stored key once and finds the rows at, above and beneath each of its keys by the key's depth, so its work grows with the table and with the write, never with their product.

## The code

<!-- excerpt: main.go -->

```go
// Sources are how the service loads AppConfig: Options builds the options,
// the table read through entries under the table's source options, and
// Beneath names the sources beneath the table, for an operator to check
// when the settings fail to load.
type Sources struct {
	Options func(entries Entries, table ...config.SourceOption) []config.Option
	Beneath string
}

// appSources layers the table over the file and APP_* variables.
func appSources(file string, logger *slog.Logger) Sources {
	sources := Sources{
		Options: func(entries Entries, table ...config.SourceOption) []config.Option {
			options := []config.Option{
				config.WithFile(file),
				config.WithEnvPrefix("APP"),
				config.WithOverrideEntries(entries, table...),
				config.WithLogger(logger),
			}
			return options
		},
		Beneath: file + " and the APP_* variables",
	}
	return sources
}
```

<!-- excerpt: main.go -->

```go
// Write applies edits to the table, all or nothing, and returns the keys it
// wrote: each key, spelled canonically, set to its value and replacing the
// rows stored beneath it, or, set to nil, deleted with them, and in either
// case cut out of the values of the rows stored above it. A key the
// schema does not read may be set only to nil, to delete the rows a release
// that removed its field left. A write naming more keys than its limits
// allow, or a longer key, is refused before it waits for its turn. Unless
// the table the write leaves loads with the service's options, and fits the
// caps or is no larger than before, the write is refused with a
// *RefusedError and nothing changes. A write whose time runs out, waiting
// for its turn or once it has it, is ErrBusy.
func (s *Settings) Write(ctx context.Context, edits map[string]any) ([]string, error) {
	if len(edits) > s.writeLimits.Keys {
		err := &RefusedError{Reason: ReasonTooMany, Keys: []string{}}
		return nil, err
	}
	writes, unread, err := canonical[AppConfig](edits, s.writeLimits.KeyBytes)
	if err != nil || len(writes) == 0 && len(unread) == 0 {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, s.timeout)
	defer cancel()
	keys, err := s.store(ctx, writes, unread)
	// Whichever step the deadline cut short, the client retries the write,
	// so every one is ErrBusy; a refusal stands, as no retry changes it.
	_, refused := errors.AsType[*RefusedError](err)
	timedOut := err != nil && !refused && errors.Is(ctx.Err(), context.DeadlineExceeded)
	if timedOut {
		err = fmt.Errorf("%w: %w", ErrBusy, err)
		return nil, err
	}
	return keys, err
}

// store makes the write in its turn: it waits for this replica's other
// write and for the lock row, then reads the table, checks the table the
// write leaves and commits it.
func (s *Settings) store(ctx context.Context, writes map[string]any, unread []string) ([]string, error) {
	select {
	case s.writing <- struct{}{}:
		defer func() { <-s.writing }()
	case <-ctx.Done():
		err := fmt.Errorf("waiting for this replica's other settings write: %w", context.Cause(ctx))
		return nil, err
	}
	// At READ COMMITTED each statement reads what committed before it, so a
	// write that waited for the lock row reads the table the write before it
	// left; at REPEATABLE READ or SERIALIZABLE, a server default some
	// deployments set, Postgres refuses the waiting write's update instead.
	// SQLite's driver ignores the level: its transactions are serializable,
	// and updating the lock row takes the database's write lock.
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		err = fmt.Errorf("beginning a settings write: %w", err)
		return nil, err
	}
	defer func() { _ = tx.Rollback() }() // after Commit, a no-op
	// Updating the lock row is the write's first statement: the database
	// holds the row until the write ends, so writes from every replica take
	// turns, and each reads the table the one before it left.
	locked, err := tx.ExecContext(ctx, "UPDATE settings_lock SET writes = writes + 1 WHERE id = 1")
	if err != nil {
		err = fmt.Errorf("taking the settings lock: %w", err)
		return nil, err
	}
	n, err := locked.RowsAffected()
	if err != nil {
		err = fmt.Errorf("taking the settings lock: %w", err)
		return nil, err
	}
	if n != 1 {
		err = errors.New("taking the settings lock: settings_lock has no row 1; run `settingsstore migrate`")
		return nil, err
	}
	stored, err := readRows(ctx, tx, s.limits.read())
	if err != nil {
		return nil, err
	}
	c, err := apply[AppConfig](stored.values, writes, unread)
	if err != nil {
		return nil, err
	}
	keys := append(slices.Collect(maps.Keys(writes)), unread...)
	slices.Sort(keys)
	texts, err := encode(writes, c.rewritten)
	if err != nil {
		return nil, err
	}
	after := tableSize{rows: len(c.table)}
	for key := range c.table {
		text, ok := texts[key]
		if ok {
			after.bytes += int64(len(key) + len(text))
		} else {
			after.bytes += stored.sizes[key]
		}
	}
	size := stored.size()
	if s.limits.refuses(size, after) {
		err = &RefusedError{Reason: ReasonFull, Keys: keys}
		return nil, err
	}
	err = s.check(ctx, stored.values, c.table, writes, keys)
	if err != nil {
		return nil, err
	}
	for _, key := range c.deleted {
		_, err = tx.ExecContext(ctx, "DELETE FROM settings WHERE key = $1", key)
		if err != nil {
			err = fmt.Errorf("deleting %s: %w", key, err)
			return nil, err
		}
	}
	for _, key := range slices.Sorted(maps.Keys(texts)) {
		_, err = tx.ExecContext(ctx,
			"INSERT INTO settings (key, value) VALUES ($1, $2) ON CONFLICT (key) DO UPDATE SET value = excluded.value",
			key, texts[key])
		if err != nil {
			err = fmt.Errorf("storing %s: %w", key, err)
			return nil, err
		}
	}
	err = tx.Commit()
	if err != nil {
		err = fmt.Errorf("committing a settings write: %w", err)
		return nil, err
	}
	return keys, nil
}
```

<!-- excerpt: main.go -->

```go
// load is the replica's reloader callback. Only the serialized live loads
// advance the file history. A transaction previews its table against the
// same history without publishing the result.
func (s *Settings) load(ctx context.Context) (*AppConfig, error) {
	previous := s.last.Load()
	loaded, err := s.next(ctx, previous)
	if err != nil {
		return nil, err
	}
	s.last.Store(loaded)
	return loaded.Snapshot.Config, nil
}

func (s *Settings) next(ctx context.Context, previous *config.Loaded[AppConfig]) (*config.Loaded[AppConfig], error) {
	if previous == nil {
		loaded, err := s.loader.Load(ctx)
		return loaded, err
	}
	loaded, err := previous.Reload(ctx)
	return loaded, err
}
```

<!-- excerpt: main.go -->

```go
// check loads after, the table a write of writes leaves, with the service's
// options. A table that does not load refuses the write, as does a key no
// field reads inside a value the write sets; one a stored row holds is
// tolerated, as loads tolerate it. The write is not refused when before,
// the table stored now, does not load either: then the fault lies in a
// source beneath the table or in a row already stored, and no client can
// fix it by retrying.
func (s *Settings) check(ctx context.Context, before, after, writes map[string]any, keys []string) error {
	previous := s.last.Load()
	proposed := context.WithValue(ctx, previewKey{}, preview{rows: after, writes: writes})
	_, err := s.next(proposed, previous)
	if err == nil || !errors.Is(err, config.ErrValidation) && !errors.Is(err, config.ErrKey) {
		return err
	}
	stored := context.WithValue(ctx, previewKey{}, preview{rows: before})
	_, storedErr := s.next(stored, previous)
	if storedErr != nil {
		err = fmt.Errorf("the settings fail to load without this write; check %s and the settings table: %w", s.beneath, storedErr)
		return err
	}
	reason := ReasonInvalid
	_, ok := errors.AsType[*writtenUnknownError](err)
	if ok {
		reason = ReasonUnknown
	}
	err = &RefusedError{Reason: reason, Keys: keys, Err: err}
	return err
}
```

## Run

| Command | Does |
|---|---|
| `settingsstore migrate` | Applies `Schema`, which creates only what is missing, and exits. Run it once per release, before the replicas start, with a role that may create tables. |
| `settingsstore` | Serves the admin API. It runs no DDL, so its role needs only `SELECT`, `INSERT`, `UPDATE` and `DELETE` on `settings` and `settings_lock`, and replicas never race one another creating tables, which Postgres can refuse with a unique violation. Started against a database without the schema, it exits naming the migrate step. |

Both commands read the variables below: the pool, the request timeouts and caps, and the log level, `warn` by default, at which the service writes its one startup entry and nothing else while healthy.

| Variable | Type | Default | Description |
|---|---|---|---|
| `SETTINGS_DATABASE_DRIVER` | `pgx`, `sqlite` | `pgx` | `pgx` for PostgreSQL, `sqlite` for [SQLite](../README.md#sqlite) |
| `SETTINGS_DATABASE_URL` | string | required | The driver's connection string; sensitive, shown in the startup entry only as `set` or `unset` |
| `SETTINGS_CONFIG_FILE` | path | `config.yaml` | The optional file beneath the environment and the table |
| `SETTINGS_ADDR` | address | `:8080` | The admin API's listen address |
| `SETTINGS_ADMIN_TOKEN` | string | required to serve | The bearer token `PUT /admin/settings` requires; sensitive, shown in the startup entry only as `set` or `unset`. `migrate` reads none |
| `SETTINGS_LOG_LEVEL` | `trace`, `debug`, `info`, `warn`, `error` | `warn` | The JSON log's level; `info` adds one entry per write, written or refused, with its `key_count`; `debug` adds the `keys` to it, a key whose field is sensitive shown as its field's pattern (`tokens[*]`), since a sensitive map's entries may be named by secrets |
| `SETTINGS_MAX_OPEN_CONNS` | int | `4` | The pool's open connections |
| `SETTINGS_MAX_IDLE_CONNS` | int | `2` | The pool's idle connections, at most the open ones |
| `SETTINGS_CONN_MAX_IDLE_TIME` | duration | `5m` | How long a connection idles before it closes |
| `SETTINGS_CONN_MAX_LIFETIME` | duration | `30m` | How long a connection lives |
| `SETTINGS_QUERY_TIMEOUT` | duration | `5s` | The bound on a read of the table, and on a write with its wait for its turn |
| `SETTINGS_POLL_INTERVAL` | duration | `30s` | How often the reloader reads the table besides after a write |
| `SETTINGS_MAX_ROWS` | int, at most `1000000` | `1000` | The table's row cap: a write that would grow the table past it is refused. A read accepts up to twice the cap, so a cap lowered beneath the table leaves it readable, and fails past that, so what a read holds stays bounded |
| `SETTINGS_MAX_TABLE_BYTES` | int, at most `1073741824` | `1048576` | The table's byte cap, counting every row's key and its value's JSON text in bytes, by the row cap's rule: a write that would grow the table past it is refused, and a read accepts up to twice it. The database sends a row's key and value only while the running total of the rows' bytes, in key order, is within twice the cap, so one read holds at most twice the cap in keys and values however large a row another writer stored |
| `SETTINGS_MAX_WRITE_KEYS` | int, at most `1000000` | `SETTINGS_MAX_ROWS` | The most keys one write may name; more is a 422 `too many`, refused before the write waits for its turn. Unset, the row cap |
| `SETTINGS_MAX_KEY_BYTES` | int, at most `2048` | `1024` | The longest key a write may name, in bytes, spelled as it is stored; longer is a 422 `too long`, refused before the write waits for its turn. The bound stays beneath the largest entry PostgreSQL's btree index on `key` takes, about 2.7 KB. A row stored under a longer key, the cap since lowered, is deleted by a `null` at a key above it, or after raising the cap |
| `SETTINGS_MAX_BODY_BYTES` | int | `1048576` | The largest request body; a larger one is a 413 |
| `SETTINGS_READ_HEADER_TIMEOUT`, `SETTINGS_READ_TIMEOUT` | duration | `5s`, `10s` | The server's bounds on reading a request's headers, and the whole request |
| `SETTINGS_WRITE_TIMEOUT` | duration | `15s` | The server's bound on a response; longer than the query timeout |
| `SETTINGS_IDLE_TIMEOUT` | duration | `60s` | How long a keep-alive connection idles |
| `SETTINGS_SHUTDOWN_TIMEOUT` | duration | `10s` | The drain deadline on `SIGTERM` |

```bash
export SETTINGS_DATABASE_URL="$COOKBOOK_POSTGRES_DSN"
bin/settingsstore migrate
SETTINGS_ADMIN_TOKEN=… bin/settingsstore
curl -X PUT -H "Authorization: Bearer $SETTINGS_ADMIN_TOKEN" -d '{"limits.max": 200}' localhost:8080/admin/settings
```

```txt
{"time":"…","level":"INFO","msg":"starting","service":"settingsstore","version":"…","log_level":"WARN","command":"serve","config":{"addr":":8080","admin_token":"set","database_url":"set",…}}
```

## Security

- **A bearer token guards the API.** `settingsstore` refuses to serve without `SETTINGS_ADMIN_TOKEN`, and answers 401 to a request whose `Authorization` header is not `Bearer` and that token, compared in constant time. The token travels in clear text: serve the API on a private network or behind TLS.
- **The token and the URL stay out of the logs.** Both are sensitive fields; the startup entry shows each only as `set` or `unset`.
- **No value is echoed.** A 422's body and every log entry name keys, never values; at `debug`, a key whose field is sensitive is shown as its field's pattern.
- **Least privilege.** Serving runs no DDL, so its database role needs no privilege to create tables.

## Troubleshooting

- **`settings write timed out` at `Warn`, a 503 `busy`.** The write ran out of time waiting for its turn — behind another write of the same replica, for a pooled connection, or for the lock row another replica holds — or once it had it, reading the table, checking the write or storing it. Frequent ones mean writes take too long or arrive too fast for `SETTINGS_QUERY_TIMEOUT`: the entry's error says which step the deadline cut short.
- **`settings write abandoned` at `Warn`, a 503 `unavailable`.** The client's request ended before the write did. Nothing on the server needs fixing.
- **`writing settings` at `Error`, naming `the settings fail to load without this write`.** The service's own settings do not load even with the write left out, so no client is at fault. The entry names what to check — `SETTINGS_CONFIG_FILE`, the `APP_*` variables and the settings table — and the wrapped error names the key that fails. Fix the file or the variable and redeploy, or fix or delete the row — a row whose field a release removed is deleted by writing its key as `null`, as is a hand-written row whose key does not parse (`key "limits[x]" does not parse`), by its text — and the next poll recovers. Until then every reload fails and the service keeps its previous config.
- **`writing settings` at `Error`, naming `taking the settings lock`.** The lock row is gone: run `settingsstore migrate`, which restores it. Any other `writing settings` error is the database's.
- **`settings table over its cap` at `Warn`, on every read.** `SETTINGS_MAX_ROWS` or `SETTINGS_MAX_TABLE_BYTES` was lowered beneath the table; the entry gives the table's `rows` and `bytes` beside each cap. The service still loads the table and takes every write that does not grow it past a cap, deletes among them, and refuses one that does as `full`: delete rows through the API until the warning stops.
- **`the table holds more than N rows` or `more than N bytes`.** The table is past twice a cap, so every read fails: reloads keep the previous config, writes fail and restarts fail. Raise that cap to at least half the table's size, delete rows through the API, then lower it. Lower a cap by at most half at a time.
- **`settings the schema does not read left out of the load` at `Warn`, on every load that finds one.** `keys` names what a removed field left: write each key as `null` to delete its row, or, for a part of a row's value such as `limits.old` inside the `limits` row, write the row's key whole again.
- **`serving the admin API: SETTINGS_ADMIN_TOKEN is unset`.** Set the token; `migrate` needs none.
- **`checking the settings schema; run settingsstore migrate`.** `settingsstore` started against a database without the schema: run the migrate step.
