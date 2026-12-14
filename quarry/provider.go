package quarry

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/ashtonian/pkg/quarry/filter"
	"github.com/ashtonian/pkg/quarry/internal/backend"
	"github.com/ashtonian/pkg/quarry/internal/sqlexec"
)

// Provider is the database an application's resources run on, opened by one
// of quarry's provider packages: SQLite by quarrysql.New, PostgreSQL by
// quarrypgx.New, CockroachDB by quarrycrdb.New, or whichever a setting
// names by quarryprovider.Open. An application opens one at startup and
// builds every resource on it (New); a resource composes its requests and
// hands them to the provider's executor, which runs them on its database
// for the resource's whole life. Providers are alternatives with one API:
// quarry never moves data, cursors or plans from one provider to another,
// and never layers one on another. An operation a provider does not
// support, such as stemmed search on SQLite, is refused before anything
// runs (ErrUnsupported). A Provider is safe for concurrent use.
type Provider struct {
	name    string
	dialect filter.Dialect
	// db runs every request: on its writer, its reader handle
	// (sqlexec.Database.Reader) or a transaction it joins.
	db *sqlexec.Database
	// requireTenancy refuses a resource that declares no tenancy at Bind
	// (sqlexec.Config.RequireTenancy).
	requireTenancy bool
	// catalog checks the resources against the database's catalog
	// (Check); nil for a database quarry reads no catalog of.
	catalog *catalog
}

// NewProvider is for quarry's provider packages, which open a provider for
// an application (quarrysql.New, quarrypgx.New, quarrycrdb.New) from the
// parts cfg names, internal to quarry. A provider without a dialect or a
// database is refused, as is one whose timeouts are not positive
// (sqlexec.Config.Validate): every statement compiles for the one and runs
// on the other.
func NewProvider(cfg sqlexec.Config) (*Provider, error) {
	if cfg.Dialect == nil {
		err := fmt.Errorf("quarry: provider %q: nil dialect", cfg.Name)
		return nil, err
	}
	if cfg.DB == nil {
		err := fmt.Errorf("quarry: provider %q: nil database", cfg.Name)
		return nil, err
	}
	err := cfg.Validate()
	if err != nil {
		err = fmt.Errorf("quarry: provider %q: %w", cfg.Name, err)
		return nil, err
	}
	db := sqlexec.Open(cfg)
	provider := &Provider{name: cfg.Name, dialect: cfg.Dialect, db: db, requireTenancy: cfg.RequireTenancy}
	reader := db.Catalog()
	if reader != nil {
		provider.catalog = newCatalog(cfg.Name, reader)
	}
	return provider, nil
}

// Name is the provider's name in configuration: sqlite, postgres or
// cockroachdb.
func (p *Provider) Name() string { return p.name }

// Begin begins a transaction on the provider's database for a handler that
// runs several operations as one, each on a resource scoped to it
// (Resource.In). The transaction is not bound to ctx's cancellation: it
// lasts until Commit or Rollback, and a Rollback deferred past a Commit
// does nothing. Commit and Rollback settle it as a write settles its own
// transaction, past the cancellation of the context each is given, so a
// deadline that ends as the handler settles neither discards what it
// decided to keep nor leaves the outcome unknown (DefaultSettleTimeout).
func (p *Provider) Begin(ctx context.Context) (*Tx, error) {
	begun, err := p.begin(ctx, 1)
	return begun, err
}

// begin begins the attempt-th run of a transaction (sqlexec.Database.Begin).
func (p *Provider) begin(ctx context.Context, attempt int) (*Tx, error) {
	tx, err := p.db.Begin(ctx, attempt)
	if err != nil {
		err = fmt.Errorf("quarry: %s: %w", p.name, err)
		return nil, err
	}
	begun := &Tx{provider: p.name, began: p, tx: tx}
	return begun, nil
}

// Transact runs fn in a transaction of its own and commits it: a
// read-modify-write reads with ForUpdate, decides and writes, each
// resource scoped to tx (Resource.In), and none of it is kept unless all
// of it is. An error fn returns rolls the transaction back and is
// Transact's, with the rollback's failure joined when it fails too; so is
// a failed commit. When the database aborts the transaction to keep
// transactions serializable (ErrSerialization), at any statement or at the
// commit, Transact runs fn again from its start, in a transaction of its
// own, as far as the provider's RetryPolicy allows (quarrycrdb.Retries,
// up to quarrycrdb.DefaultMaxAttempts runs by default; quarrypgx.Retries,
// one run unless the application allows more): fn must do nothing outside
// the transaction that another run would repeat. A commit whose outcome is
// unknown (ErrCommitUnknown) is never run again. Each run settles as
// Begin's transaction does: once fn returns, the commit runs whatever ctx
// does since. Each run's stages,
// those of the requests fn makes in tx included, report its number
// (Stage.Attempt). SQLite runs fn once: its writer holds every other
// writer off. A panic in fn rolls the transaction back and panics on.
func (p *Provider) Transact(ctx context.Context, fn func(ctx context.Context, tx *Tx) error) error {
	err := p.db.Attempts(ctx, func(attempt int) (bool, error) {
		err := p.transactOnce(ctx, attempt, fn)
		again := errors.Is(err, ErrSerialization) && !errors.Is(err, ErrCommitUnknown)
		return again, err
	})
	return err
}

// transactOnce is the attempt-th run of Transact: Begin, fn, then Commit,
// or Rollback when fn fails or panics.
func (p *Provider) transactOnce(ctx context.Context, attempt int, fn func(ctx context.Context, tx *Tx) error) error {
	tx, err := p.begin(ctx, attempt)
	if err != nil {
		return err
	}
	settled := false
	defer func() {
		if !settled {
			// fn panicked: the transaction must not stay open while the
			// panic unwinds, and the panic is the error that matters.
			_ = tx.Rollback(ctx)
		}
	}()
	err = fn(ctx, tx)
	settled = true
	if err != nil {
		rollbackErr := tx.Rollback(ctx)
		if rollbackErr != nil {
			err = errors.Join(err, rollbackErr)
		}
		return err
	}
	err = tx.Commit(ctx)
	return err
}

// Tx is a transaction resources run in (Resource.In): one Provider.Begin
// began, or an application's own that a provider package wraps
// (quarrysql.Tx, quarrypgx.Tx, quarrycrdb.Tx), so that the application's
// SQL and quarry's statements commit together. A write in it runs under a
// savepoint, so a failed write leaves the transaction as it was and
// usable. A Tx is used by one goroutine at a time, as the transaction
// under it is.
type Tx struct {
	provider string
	// began is the provider that began the transaction; nil for one a
	// provider package wrapped, whose database the driver cannot name.
	began *Provider
	tx    sqlexec.Transaction
}

// NewTx is for quarry's provider packages, which wrap an application's
// transaction (quarrysql.Tx, quarrypgx.Tx, quarrycrdb.Tx): tx, the
// transport's, on a database of the provider named provider.
func NewTx(provider string, tx sqlexec.Tx) *Tx {
	wrapped := &Tx{provider: provider, tx: sqlexec.NewTransaction(tx)}
	return wrapped
}

// Commit commits the transaction. A failure is a *StatementError of the
// commit, which wraps ErrCommitUnknown when the outcome is unknown. The
// COMMIT of a transaction the provider began runs past ctx's cancellation
// (Provider.Begin); an application's transaction a provider package wrapped
// commits under ctx.
func (tx *Tx) Commit(ctx context.Context) error {
	err := tx.tx.Commit(ctx)
	if err != nil {
		err = fmt.Errorf("quarry: %s: %w", tx.provider, backend.StatementFailed("", StageCommit, "", err))
		return err
	}
	return nil
}

// Rollback rolls the transaction back. A transaction already committed or
// rolled back is left as it is, and Rollback returns nil, so it can be
// deferred as soon as the transaction begins. Its ROLLBACK runs as Commit's
// COMMIT does: past ctx's cancellation for a transaction the provider
// began, under ctx for an application's.
func (tx *Tx) Rollback(ctx context.Context) error {
	err := tx.tx.Rollback(ctx)
	if err != nil {
		err = fmt.Errorf("quarry: %s: %w", tx.provider, backend.StatementFailed("", StageRollback, "", err))
		return err
	}
	return nil
}

// DefaultSettleTimeout bounds each statement that settles an update's
// transaction when a SQL provider is opened without a settle timeout.
//
// A SQL provider settles an update's transaction — its COMMIT or ROLLBACK,
// or in a transaction the resource is scoped to (In) the release of its
// savepoint or the rollback to it — once every statement has run and every
// row has scanned. The request may be gone by then, and a settle the
// request's cancellation cut short would leave the update half reported, so
// each settling statement runs under the request's values without its
// cancellation, bounded by a timeout of its own: a stalled database holds
// the call for that long and no longer. The COMMIT and ROLLBACK of a
// transaction the provider began for the application (Provider.Begin,
// Provider.Transact) settle so too. On SQLite the COMMIT and ROLLBACK of a
// transaction the provider began, for a write or for the application, run
// past the cancellation without a deadline: SQLite runs them in process, an
// interrupted COMMIT could have taken effect, and the busy timeout bounds
// the wait for a lock. On PostgreSQL and CockroachDB the
// ROLLBACK of a one-snapshot list (OneSnapshot) that failed runs so too; its
// COMMIT rides its last batch, under the request's context. Each provider
// package takes the timeout as an option (quarrysql.SettleTimeout,
// quarrypgx.SettleTimeout, quarrycrdb.SettleTimeout).
const DefaultSettleTimeout = 10 * time.Second

// DefaultCatalogTimeout bounds each read of the database's catalog
// (Provider.Check) when the PostgreSQL or CockroachDB provider is opened
// without a catalog timeout (quarrypgx.CatalogTimeout,
// quarrycrdb.CatalogTimeout).
const DefaultCatalogTimeout = 5 * time.Second
