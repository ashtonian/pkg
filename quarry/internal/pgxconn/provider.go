package pgxconn

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/ashtonian/pkg/quarry/core"
	"github.com/ashtonian/pkg/quarry/filter"
	"github.com/ashtonian/pkg/quarry/internal/sqlexec"
)

// ProviderConfig is the configuration quarrypgx's and quarrycrdb's Config
// share, embedded in each (koanf:",squash"), so its keys are keys of each
// provider's configuration. Its tags are github.com/ashtonian/pkg/config's:
// loaded through config, a zero setting takes its default.
type ProviderConfig struct {
	SettleTimeout    time.Duration `koanf:"settle_timeout" default:"10s" validate:"gt=0" desc:"Bound on each statement that settles a transaction past the caller's cancellation: a write's commit, rollback and savepoint release, the commit and rollback of a transaction the provider began (Provider.Begin, Provider.Transact), and a failed one-snapshot list's rollback"`
	CatalogTimeout   time.Duration `koanf:"catalog_timeout" default:"5s" validate:"gt=0" desc:"Bound on each read of the database's catalog that checks what the resources declare of their columns, unique constraints and has-many rules (Provider.Check, or a resource's first request), and its only bound: the read answers every request waiting on it"`
	SkipCatalogCheck bool          `koanf:"skip_catalog_check" default:"false" desc:"Read no constraint from the catalog, for a role that cannot inspect the schema's indexes: no declared unique constraint or has-many rule is checked, and a violation of the key is not told from one of another unique constraint (SkipCatalogCheck)"`
	RetryBackoff     time.Duration `koanf:"retry_backoff" default:"10ms" validate:"gt=0" desc:"Bound on the random wait before a retried write's or one-snapshot list's second attempt; each later bound doubles"`
	RetryBackoffMax  time.Duration `koanf:"retry_backoff_max" default:"1s" validate:"gt=0" desc:"Largest bound on the wait between a retried write's or one-snapshot list's attempts; at least retry_backoff"`
}

// CheckConfig refuses a setting of c out of its range, or the provider's
// max_attempts, maxAttempts, whose default is the provider's own, naming
// it by its key. Its refusals start with prefix. It is a function, not a
// method, so that the Config c is embedded in gains no method.
func CheckConfig(prefix string, c ProviderConfig, maxAttempts int) error {
	switch {
	case c.SettleTimeout <= 0:
		err := fmt.Errorf("%s: settle_timeout: %s: must be positive", prefix, c.SettleTimeout)
		return err
	case c.CatalogTimeout <= 0:
		err := fmt.Errorf("%s: catalog_timeout: %s: must be positive", prefix, c.CatalogTimeout)
		return err
	case maxAttempts < 1:
		err := fmt.Errorf("%s: max_attempts: %d: must be at least 1", prefix, maxAttempts)
		return err
	case c.RetryBackoff <= 0:
		err := fmt.Errorf("%s: retry_backoff: %s: must be positive", prefix, c.RetryBackoff)
		return err
	case c.RetryBackoffMax < c.RetryBackoff:
		err := fmt.Errorf("%s: retry_backoff_max: %s: must be at least retry_backoff (%s)", prefix, c.RetryBackoffMax, c.RetryBackoff)
		return err
	}
	return nil
}

// Configure sets s as c and the provider's max_attempts, maxAttempts,
// configure it: what Open passes New before the application's own options.
func (s *Settings) Configure(c ProviderConfig, maxAttempts int) {
	s.Settle = c.SettleTimeout
	s.CatalogTimeout = c.CatalogTimeout
	s.SkipConstraints = c.SkipCatalogCheck
	s.Retry = core.RetryPolicy{MaxAttempts: maxAttempts, Backoff: c.RetryBackoff, MaxBackoff: c.RetryBackoffMax}
}

// Settings are the options of quarrypgx's and quarrycrdb's New that the
// two share, which each package's Option functions set.
type Settings struct {
	// Settle bounds each statement that settles a transaction, and
	// CatalogTimeout each read of the catalog (sqlexec.Config).
	Settle         time.Duration
	CatalogTimeout time.Duration
	// SkipConstraints reads no constraint from the catalog
	// (SkipCatalogCheck). The check still reads and judges the columns and
	// enums, which type the parameters CockroachDB cannot type itself, where
	// quarrysql's SkipCatalogCheck reads no catalog at all.
	SkipConstraints bool
	// RequireTenancy refuses a resource that declares no tenancy
	// (sqlexec.Config.RequireTenancy).
	RequireTenancy bool
	// Retry runs a transaction of the provider's own again (Retrying).
	Retry core.RetryPolicy
	// Observer is told of every stage; nil for none.
	Observer core.Observer
	// Reader is the reader handle's pool, and ReaderSet whether one was
	// given, so a nil one given is refused (ReaderPool).
	Reader    *pgxpool.Pool
	ReaderSet bool
}

// Spec is what a pgx provider is beside its settings: what quarrypgx and
// quarrycrdb differ in when they assemble a provider (Assemble).
type Spec struct {
	// Transport is the configuration every handle of the provider's shares:
	// its name, its savepoint and the SQLSTATEs that leave a COMMIT's
	// outcome unknown. Assemble sets its Retry and SkipConstraints.
	Transport Config
	// Label is the package that prefixes the provider's refusals
	// (quarrypgx).
	Label string
	// Product is the server product the provider runs on (CheckServer).
	Product string
	// Dialect is the dialect the provider's statements compile for.
	Dialect filter.Dialect
	// CheckOptions refuses an option of the provider's own before any
	// statement is sent, after the timeouts are checked and before the
	// retry policy is; nil for none.
	CheckOptions func() error
	// CheckServer refuses a server CheckServer admits that the provider
	// cannot run on: product is the one CheckServer found, and label
	// prefixes the refusal. It runs for the pool and the reader handle's;
	// nil admits every server CheckServer does.
	CheckServer func(ctx context.Context, label string, pool *pgxpool.Pool, product string) error
}

// Assemble is the configuration a pgx provider is opened from
// (sqlexec.Config, quarry.NewProvider): pool as spec runs it, under
// settings. It refuses, before it sends a statement, a nil pool, a timeout
// that is not positive, an option spec refuses, a retry policy out of
// range and a reader handle that is nil or pool itself; then a server of
// another product, on pool and on the reader handle's, each refusal
// prefixed by spec.Label.
func Assemble(ctx context.Context, pool *pgxpool.Pool, spec Spec, settings Settings) (sqlexec.Config, error) {
	if pool == nil {
		err := errors.New(spec.Label + ": nil pool")
		return sqlexec.Config{}, err
	}
	cfg := sqlexec.Config{
		Name:           spec.Transport.Provider,
		Dialect:        spec.Dialect,
		Settle:         settings.Settle,
		CatalogTimeout: settings.CatalogTimeout,
		Observer:       settings.Observer,
		RequireTenancy: settings.RequireTenancy,
	}
	err := cfg.Validate()
	if err != nil {
		err = fmt.Errorf("%s: %w", spec.Label, err)
		return sqlexec.Config{}, err
	}
	if spec.CheckOptions != nil {
		err = spec.CheckOptions()
		if err != nil {
			return sqlexec.Config{}, err
		}
	}
	err = settings.Retry.Check()
	if err != nil {
		err = fmt.Errorf("%s: %w", spec.Label, err)
		return sqlexec.Config{}, err
	}
	if settings.ReaderSet {
		err = ReaderPool(spec.Label, pool, settings.Reader)
		if err != nil {
			return sqlexec.Config{}, err
		}
	}
	err = spec.checkServer(ctx, spec.Label, pool)
	if err != nil {
		return sqlexec.Config{}, err
	}
	transport := spec.Transport
	transport.Retry = Retrying(spec.Label, settings.Retry)
	writer := transport
	writer.SkipConstraints = settings.SkipConstraints
	db := NewDB(pool, writer)
	cfg.DB = db
	cfg.Catalog = db
	if settings.ReaderSet {
		err = spec.checkServer(ctx, spec.Label+": reader", settings.Reader)
		if err != nil {
			return sqlexec.Config{}, err
		}
		cfg.Reader = NewDB(settings.Reader, transport)
	}
	return cfg, nil
}

// checkServer refuses pool's server as the provider does (CheckServer,
// Spec.CheckServer), each refusal prefixed by label.
func (s Spec) checkServer(ctx context.Context, label string, pool *pgxpool.Pool) error {
	product, err := CheckServer(ctx, pool, label, s.Product)
	if err != nil {
		return err
	}
	if s.CheckServer == nil {
		return nil
	}
	err = s.CheckServer(ctx, label, pool, product)
	return err
}
