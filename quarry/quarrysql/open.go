package quarrysql

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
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
// has-many's OnDelete, so the DSN sets none of them.
type Config struct {
	DSN              string        `koanf:"dsn" default:":memory:" validate:"required" sensitive:"true" desc:"SQLite database: a file path (absolute, ./ or ../, ending .db, .sqlite or .sqlite3), a file: URI or :memory:"`
	MaxOpenConns     int           `koanf:"max_open_conns" default:"1" validate:"min=1" desc:"Connections the database holds open, all kept idle and never recycled; an in-memory database without cache=shared is one database per connection and needs 1"`
	BusyTimeout      time.Duration `koanf:"busy_timeout" default:"5s" validate:"gte=0" desc:"How long a statement waits for another connection's write lock before failing with SQLITE_BUSY"`
	SettleTimeout    time.Duration `koanf:"settle_timeout" default:"10s" validate:"gt=0" desc:"Bound on each statement that settles an update in a transaction the application holds (savepoint release and rollback)"`
	CatalogTimeout   time.Duration `koanf:"catalog_timeout" default:"5s" validate:"gt=0" desc:"Bound on each read of the database's catalog that checks the tables, unique constraints and has-many rules the resources declare (Provider.Check, or a resource's first request), and its only bound: the read answers every request waiting on it"`
	SkipCatalogCheck bool          `koanf:"skip_catalog_check" default:"false" desc:"Read no catalog, for a database whose schema the connection cannot inspect: no table, declared unique constraint or has-many rule is checked (SkipCatalogCheck)"`
	NoForeignKeys    bool          `koanf:"no_foreign_keys" default:"false" desc:"Open connections that enforce no foreign key (PRAGMA foreign_keys off); the catalog check then refuses every has-many whose OnDelete is not Orphan"`
}

// Database is the provider Open opened and the SQLite database under it.
type Database struct {
	provider *quarry.Provider
	db       *sql.DB
}

// Provider is the provider to build resources on (quarry.New).
func (d *Database) Provider() *quarry.Provider { return d.provider }

// DB is the database, for the application's own SQL on it: its schema, its
// own statements, a transaction it shares with quarry (Tx).
func (d *Database) DB() *sql.DB { return d.db }

// Ping checks that the database answers, for a readiness probe.
func (d *Database) Ping(ctx context.Context) error {
	err := d.db.PingContext(ctx)
	if err != nil {
		err = fmt.Errorf("quarrysql: pinging the database: %w", err)
		return err
	}
	return nil
}

// Close closes the database once the work on it is done.
func (d *Database) Close() error {
	err := d.db.Close()
	if err != nil {
		err = fmt.Errorf("quarrysql: closing the database: %w", err)
		return err
	}
	return nil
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

// Open opens the SQLite database cfg.DSN names through modernc.org/sqlite,
// with quarry's SQL functions registered (Register) and the connection
// limits cfg sets, and the provider on it (New) under ctx, configured by
// cfg and then by opts, such as Observer. It refuses, naming the
// setting, a DSN of another database or of a form the driver does not
// open, a DSN that sets what a setting owns, and a setting out of its
// range. Errors never quote the DSN.
func Open(ctx context.Context, cfg Config, opts ...Option) (*Database, error) {
	dsn, err := cfg.dsn()
	if err != nil {
		return nil, err
	}
	err = Register()
	if err != nil {
		return nil, err
	}
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		err = fmt.Errorf("quarrysql: opening the database: %w", err)
		return nil, err
	}
	// SQLite's connections are in-process handles on a file, with no server
	// session or network path to refresh, and an in-memory database lives
	// only while a connection to it is open: every connection stays.
	db.SetMaxOpenConns(cfg.MaxOpenConns)
	db.SetMaxIdleConns(cfg.MaxOpenConns)
	db.SetConnMaxLifetime(0)
	db.SetConnMaxIdleTime(0)
	configured := []Option{SettleTimeout(cfg.SettleTimeout), CatalogTimeout(cfg.CatalogTimeout)}
	if cfg.SkipCatalogCheck {
		configured = append(configured, SkipCatalogCheck())
	}
	p, err := New(ctx, db, append(configured, opts...)...)
	if err != nil {
		err = errors.Join(err, db.Close())
		return nil, err
	}
	opened := &Database{provider: p, db: db}
	return opened, nil
}

// dsn checks cfg and returns the DSN the driver opens: cfg.DSN with the
// transaction mode, busy timeout and foreign key enforcement Open sets.
func (cfg Config) dsn() (string, error) {
	switch {
	case cfg.DSN == "":
		err := errors.New("quarrysql: dsn: empty")
		return "", err
	case cfg.MaxOpenConns < 1:
		err := fmt.Errorf("quarrysql: max_open_conns: %d: must be at least 1", cfg.MaxOpenConns)
		return "", err
	case cfg.BusyTimeout < 0:
		err := fmt.Errorf("quarrysql: busy_timeout: %s: must not be negative", cfg.BusyTimeout)
		return "", err
	case cfg.SettleTimeout <= 0:
		err := fmt.Errorf("quarrysql: settle_timeout: %s: must be positive", cfg.SettleTimeout)
		return "", err
	case cfg.CatalogTimeout <= 0:
		err := fmt.Errorf("quarrysql: catalog_timeout: %s: must be positive", cfg.CatalogTimeout)
		return "", err
	}
	kind, err := dialect.KindOfDSN(cfg.DSN)
	if err != nil {
		err = fmt.Errorf("quarrysql: dsn: %w", err)
		return "", err
	}
	if kind != dialect.KindSQLite {
		err = fmt.Errorf("quarrysql: dsn: a %s connection string", kind)
		return "", err
	}
	// The driver splits the name from its parameters at the first ?, and
	// opens anything but a file: URI as a file name.
	if strings.HasPrefix(cfg.DSN, `\\?\`) {
		err = errors.New(`quarrysql: dsn: an extended-length path (\\?\), which the SQLite driver splits at its ?; write the path without the prefix`)
		return "", err
	}
	name, query, _ := strings.Cut(cfg.DSN, "?")
	scheme, _, isURL := strings.Cut(name, "://")
	if isURL && (strings.EqualFold(scheme, "sqlite") || strings.EqualFold(scheme, "sqlite3")) {
		err = fmt.Errorf("quarrysql: dsn: a %s:// URL, which the SQLite driver opens as a file name; write the path or a file: URI", scheme)
		return "", err
	}
	params, err := url.ParseQuery(query)
	if err != nil {
		err = errors.New("quarrysql: dsn: its parameters are no URL query")
		return "", err
	}
	for _, owned := range ownedParams() {
		if params.Has(owned.name) {
			err = fmt.Errorf("quarrysql: dsn: %s: Open sets it (%s)", owned.name, owned.setBy)
			return "", err
		}
	}
	for _, pragma := range params["_pragma"] {
		pragmaCall, _, _ := strings.Cut(pragma, "(")
		pragmaName := strings.TrimSpace(pragmaCall)
		if strings.EqualFold(pragmaName, "foreign_keys") {
			err = errors.New("quarrysql: dsn: _pragma=foreign_keys: Open sets it (the no_foreign_keys setting)")
			return "", err
		}
	}
	if cfg.MaxOpenConns > 1 && privateMemory(name, params) {
		err = fmt.Errorf("quarrysql: max_open_conns: %d: the DSN names an in-memory database without cache=shared, a database per connection; keep 1", cfg.MaxOpenConns)
		return "", err
	}
	params.Set("_txlock", "immediate")
	params.Set("_busy_timeout", strconv.FormatInt(cfg.BusyTimeout.Milliseconds(), 10))
	foreignKeys := "foreign_keys(1)"
	if cfg.NoForeignKeys {
		foreignKeys = "foreign_keys(0)"
	}
	params.Add("_pragma", foreignKeys)
	dsn := name + "?" + params.Encode()
	return dsn, nil
}

// privateMemory reports whether a SQLite DSN, split into its name and its
// parameters, names an in-memory database each connection opens a database
// of its own for: :memory: or a file: URI with mode=memory, without
// cache=shared (SQLite's in-memory databases).
func privateMemory(name string, params url.Values) bool {
	memory := name == ":memory:" || name == "file::memory:" ||
		(strings.HasPrefix(name, "file:") && params.Get("mode") == "memory")
	ok := memory && params.Get("cache") != "shared"
	return ok
}
