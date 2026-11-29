package quarrysql

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/ashtonian/pkg/quarry"
	"github.com/ashtonian/pkg/quarry/internal/dialect"
	"github.com/ashtonian/pkg/quarry/quarryprovider"
)

// Config sets up the SQLite database Open opens. Its tags are
// github.com/ashtonian/pkg/config's: loaded through config, a zero setting
// takes its default, and the defaults open an in-memory database. Open
// checks every setting whichever way the Config was built. Open sets the
// busy timeout and begins every transaction IMMEDIATE (_txlock=immediate),
// the application's own on DB() included, the write transaction an update
// that reads before it writes needs, and has every connection enforce the
// schema's foreign keys (PRAGMA foreign_keys), which carry out a
// has-many's OnDelete, so the DSN sets none of them. ReaderMaxOpenConns
// above 0 opens a read-only pool of the same file beside the database
// (Reader), whose connections take the DSN's parameters and the busy
// timeout, begin their transactions DEFERRED and write nothing
// (PRAGMA query_only). Each connection of either pool keeps up to
// StatementCacheSize of the statements it prepares for the next run of the
// same SQL (Connector).
type Config struct {
	DSN              string        `koanf:"dsn" default:":memory:" validate:"required" sensitive:"true" desc:"SQLite database: a file path (absolute, ./ or ../, ending .db, .sqlite or .sqlite3), a file: URI or :memory:"`
	MaxOpenConns     int           `koanf:"max_open_conns" default:"1" validate:"min=1" desc:"Connections the database holds open, all kept idle and never recycled; an in-memory database without cache=shared is one database per connection and needs 1"`
	BusyTimeout      time.Duration `koanf:"busy_timeout" default:"5s" validate:"gte=0" desc:"How long a statement waits for another connection's write lock before failing with SQLITE_BUSY"`
	SettleTimeout    time.Duration `koanf:"settle_timeout" default:"10s" validate:"gt=0" desc:"Bound on each statement that settles a write in a transaction the application holds (savepoint release and rollback)"`
	CatalogTimeout   time.Duration `koanf:"catalog_timeout" default:"5s" validate:"gt=0" desc:"Bound on each read of the database's catalog that checks the tables, unique constraints and has-many rules the resources declare (Provider.Check, or a resource's first request), and its only bound: the read answers every request waiting on it"`
	SkipCatalogCheck bool          `koanf:"skip_catalog_check" default:"false" desc:"Read no catalog, for a database whose schema the connection cannot inspect: no table, declared unique constraint or has-many rule is checked (SkipCatalogCheck)"`
	NoForeignKeys    bool          `koanf:"no_foreign_keys" default:"false" desc:"Open connections that enforce no foreign key (PRAGMA foreign_keys off); the catalog check then refuses every has-many whose OnDelete is not Orphan"`
	// ReaderMaxOpenConns sizes the read-only pool Open opens on the
	// database's file for reads outside a transaction (Reader).
	ReaderMaxOpenConns int `koanf:"reader_max_open_conns" default:"0" validate:"min=0" desc:"Connections of a read-only pool on the database's file that lists, facets and gets outside a transaction read on, all kept idle and never recycled; 0 opens none and every read runs on the writer. Pays off on a file in WAL mode, where reads and the writer never wait for each other"`
	// StatementCacheSize bounds the prepared statements each connection
	// keeps, the writer's and the reader's (Connector).
	StatementCacheSize int `koanf:"statement_cache_size" default:"128" validate:"min=0" desc:"Prepared statements each connection, the writer's and the reader's, keeps for the next run of the same SQL, the least recently run finalized to keep another; 0 keeps none"`
}

// Database is the provider Open opened and the SQLite database under it,
// with the reader handle's pool when one was opened.
type Database struct {
	provider *quarry.Provider
	db       *sql.DB
	// connector opened db's connections.
	connector *Connector
	// reader is the reader handle's pool, and readerConnector opened its
	// connections; both nil for none.
	reader          *sql.DB
	readerConnector *Connector
}

// Provider is the provider to build resources on (quarry.New).
func (d *Database) Provider() *quarry.Provider { return d.provider }

// DB is the database, for the application's own SQL on it: its schema, its
// own statements, a transaction it shares with quarry (Tx). Its
// connections are a Connector's.
func (d *Database) DB() *sql.DB { return d.db }

// Reader is the reader handle's pool, for the application's own reads on
// it; nil when none was opened (Config.ReaderMaxOpenConns).
func (d *Database) Reader() *sql.DB { return d.reader }

// Statements counts how the statements run on the database's connections,
// and on its reader's when one was opened, were served
// (Connector.Statements).
func (d *Database) Statements() StatementStats {
	stats := d.connector.Statements()
	if d.readerConnector == nil {
		return stats
	}
	readerStats := d.readerConnector.Statements()
	stats = stats.add(readerStats)
	return stats
}

// Ping checks that the database answers, and its reader when one was
// opened, for a readiness probe.
func (d *Database) Ping(ctx context.Context) error {
	err := d.db.PingContext(ctx)
	if err != nil {
		err = fmt.Errorf("quarrysql: pinging the database: %w", err)
		return err
	}
	if d.reader == nil {
		return nil
	}
	err = d.reader.PingContext(ctx)
	if err != nil {
		err = fmt.Errorf("quarrysql: pinging the reader: %w", err)
		return err
	}
	return nil
}

// Close closes the database, and its reader, once the work on them is
// done.
func (d *Database) Close() error {
	err := closeAll(d.db, d.reader)
	return err
}

// closeAll closes db and reader, nil for none.
func closeAll(db, reader *sql.DB) error {
	err := db.Close()
	if err != nil {
		err = fmt.Errorf("quarrysql: closing the database: %w", err)
	}
	if reader == nil {
		return err
	}
	readerErr := reader.Close()
	if readerErr != nil {
		readerErr = fmt.Errorf("quarrysql: closing the reader: %w", readerErr)
	}
	joined := errors.Join(err, readerErr)
	return joined
}

// Choice is the SQLite provider opened from cfg and opts (Open), for
// quarryprovider.Open to choose among the providers a binary links.
func Choice(cfg Config, opts ...Option) quarryprovider.Choice {
	choice := quarryprovider.Choice{Name: Name, Open: func(ctx context.Context) (quarryprovider.Database, error) {
		db, err := Open(ctx, cfg, opts...)
		if err != nil {
			return nil, err
		}
		return db, nil
	}}
	return choice
}

// ownedParam is a DSN parameter Open sets, and what sets it.
type ownedParam struct {
	name  string
	setBy string
}

// ownedParams are the DSN parameters Open sets, in the order it refuses
// them.
func ownedParams() []ownedParam {
	params := []ownedParam{
		{"_txlock", "every transaction begins IMMEDIATE"},
		{"_busy_timeout", "the busy_timeout setting"},
		{"_timeout", "the busy_timeout setting"},
	}
	return params
}

// Open opens the SQLite database cfg.DSN names through a Connector, with
// quarry's SQL functions registered (Register), and the connection limits
// and statement cache cfg sets, a read-only pool of its file when
// cfg.ReaderMaxOpenConns is above 0, and the provider on them (New,
// Reader) under ctx, configured by cfg and then by opts, such as
// Observer. It refuses, naming the setting, a DSN of another database or
// of a form the driver does not open, a DSN that sets what a setting
// owns, a reader of an in-memory database, and a setting out of its
// range. Errors never quote the DSN.
func Open(ctx context.Context, cfg Config, opts ...Option) (*Database, error) {
	dsns, err := cfg.dsn()
	if err != nil {
		return nil, err
	}
	err = Register()
	if err != nil {
		return nil, err
	}
	db, connector, err := openPool(dsns.writer, cfg.MaxOpenConns, cfg.StatementCacheSize)
	if err != nil {
		err = fmt.Errorf("quarrysql: opening the database: %w", err)
		return nil, err
	}
	configured := []Option{SettleTimeout(cfg.SettleTimeout), CatalogTimeout(cfg.CatalogTimeout)}
	if cfg.SkipCatalogCheck {
		configured = append(configured, SkipCatalogCheck())
	}
	var reader *sql.DB
	var readerConnector *Connector
	if dsns.reader != "" {
		reader, readerConnector, err = openPool(dsns.reader, cfg.ReaderMaxOpenConns, cfg.StatementCacheSize)
		if err != nil {
			err = fmt.Errorf("quarrysql: opening the reader: %w", err)
			err = errors.Join(err, closeAll(db, nil))
			return nil, err
		}
		configured = append(configured, Reader(reader))
	}
	p, err := New(ctx, db, append(configured, opts...)...)
	if err != nil {
		err = errors.Join(err, closeAll(db, reader))
		return nil, err
	}
	opened := &Database{provider: p, db: db, connector: connector, reader: reader, readerConnector: readerConnector}
	return opened, nil
}

// openPool opens dsn through a Connector with conns connections, each
// keeping up to cacheSize statements. SQLite's connections are in-process
// handles on a file, with no server session or network path to refresh,
// and an in-memory database lives only while a connection to it is open:
// every connection stays.
func openPool(dsn string, conns, cacheSize int) (*sql.DB, *Connector, error) {
	connector, err := NewConnector(dsn, cacheSize)
	if err != nil {
		return nil, nil, err
	}
	db := sql.OpenDB(connector)
	db.SetMaxOpenConns(conns)
	db.SetMaxIdleConns(conns)
	db.SetConnMaxLifetime(0)
	db.SetConnMaxIdleTime(0)
	return db, connector, nil
}

// openDSNs are the DSNs Open opens: the writer's, and the reader's, ""
// for no reader.
type openDSNs struct {
	writer, reader string
}

// dsn checks cfg and returns the DSNs the driver opens: cfg.DSN with the
// transaction mode, busy timeout and foreign key enforcement Open sets,
// and, when cfg.ReaderMaxOpenConns is above 0, cfg.DSN with the busy
// timeout, DEFERRED transactions and no write (query_only).
func (cfg Config) dsn() (openDSNs, error) {
	switch {
	case cfg.DSN == "":
		err := errors.New("quarrysql: dsn: empty")
		return openDSNs{}, err
	case cfg.MaxOpenConns < 1:
		err := fmt.Errorf("quarrysql: max_open_conns: %d: must be at least 1", cfg.MaxOpenConns)
		return openDSNs{}, err
	case cfg.BusyTimeout < 0:
		err := fmt.Errorf("quarrysql: busy_timeout: %s: must not be negative", cfg.BusyTimeout)
		return openDSNs{}, err
	case cfg.SettleTimeout <= 0:
		err := fmt.Errorf("quarrysql: settle_timeout: %s: must be positive", cfg.SettleTimeout)
		return openDSNs{}, err
	case cfg.CatalogTimeout <= 0:
		err := fmt.Errorf("quarrysql: catalog_timeout: %s: must be positive", cfg.CatalogTimeout)
		return openDSNs{}, err
	case cfg.ReaderMaxOpenConns < 0:
		err := fmt.Errorf("quarrysql: reader_max_open_conns: %d: must not be negative", cfg.ReaderMaxOpenConns)
		return openDSNs{}, err
	case cfg.StatementCacheSize < 0:
		err := fmt.Errorf("quarrysql: statement_cache_size: %d: must not be negative", cfg.StatementCacheSize)
		return openDSNs{}, err
	}
	kind, err := dialect.KindOfDSN(cfg.DSN)
	if err != nil {
		err = fmt.Errorf("quarrysql: dsn: %w", err)
		return openDSNs{}, err
	}
	if kind != dialect.KindSQLite {
		err = fmt.Errorf("quarrysql: dsn: a %s connection string", kind)
		return openDSNs{}, err
	}
	// The driver splits the name from its parameters at the first ?, and
	// opens anything but a file: URI as a file name.
	if strings.HasPrefix(cfg.DSN, `\\?\`) {
		err = errors.New(`quarrysql: dsn: an extended-length path (\\?\), which the SQLite driver splits at its ?; write the path without the prefix`)
		return openDSNs{}, err
	}
	name, query, _ := strings.Cut(cfg.DSN, "?")
	scheme, _, isURL := strings.Cut(name, "://")
	if isURL && (strings.EqualFold(scheme, "sqlite") || strings.EqualFold(scheme, "sqlite3")) {
		err = fmt.Errorf("quarrysql: dsn: a %s:// URL, which the SQLite driver opens as a file name; write the path or a file: URI", scheme)
		return openDSNs{}, err
	}
	params, err := url.ParseQuery(query)
	if err != nil {
		err = errors.New("quarrysql: dsn: its parameters are no URL query")
		return openDSNs{}, err
	}
	for _, owned := range ownedParams() {
		if params.Has(owned.name) {
			err = fmt.Errorf("quarrysql: dsn: %s: Open sets it (%s)", owned.name, owned.setBy)
			return openDSNs{}, err
		}
	}
	for _, pragma := range params["_pragma"] {
		pragmaCall, _, _ := strings.Cut(pragma, "(")
		pragmaName := strings.TrimSpace(pragmaCall)
		if strings.EqualFold(pragmaName, "foreign_keys") {
			err = errors.New("quarrysql: dsn: _pragma=foreign_keys: Open sets it (the no_foreign_keys setting)")
			return openDSNs{}, err
		}
	}
	memory := inMemory(name, params)
	sharedCache := params.Get("cache") == "shared"
	if cfg.MaxOpenConns > 1 && memory && !sharedCache {
		err = fmt.Errorf("quarrysql: max_open_conns: %d: the DSN names an in-memory database without cache=shared, a database per connection; keep 1", cfg.MaxOpenConns)
		return openDSNs{}, err
	}
	if cfg.ReaderMaxOpenConns > 0 && memory {
		err = fmt.Errorf("quarrysql: reader_max_open_conns: %d: the DSN names an in-memory database, which no other pool shares as a file; keep 0", cfg.ReaderMaxOpenConns)
		return openDSNs{}, err
	}
	busyTimeout := strconv.FormatInt(cfg.BusyTimeout.Milliseconds(), 10)
	var dsns openDSNs
	if cfg.ReaderMaxOpenConns > 0 {
		readerParams := url.Values{}
		for key, values := range params {
			readerParams[key] = slices.Clone(values)
		}
		readerParams.Set("_txlock", "deferred")
		readerParams.Set("_busy_timeout", busyTimeout)
		readerParams.Add("_pragma", "query_only(1)")
		dsns.reader = name + "?" + readerParams.Encode()
	}
	params.Set("_txlock", "immediate")
	params.Set("_busy_timeout", busyTimeout)
	foreignKeys := "foreign_keys(1)"
	if cfg.NoForeignKeys {
		foreignKeys = "foreign_keys(0)"
	}
	params.Add("_pragma", foreignKeys)
	dsns.writer = name + "?" + params.Encode()
	return dsns, nil
}

// inMemory reports whether a SQLite DSN, split into its name and its
// parameters, names an in-memory database: :memory:, or a file: URI of it
// or with mode=memory (SQLite's in-memory databases). Without
// cache=shared, each connection opens a database of its own.
func inMemory(name string, params url.Values) bool {
	memory := name == ":memory:" || name == "file::memory:" ||
		(strings.HasPrefix(name, "file:") && params.Get("mode") == "memory")
	return memory
}
