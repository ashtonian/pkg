//go:build unit || integration || concurrency

// Package providertest is what every provider's tests share without a
// database: a provider that compiles statements for a dialect and runs none
// (Compile), which every test lane builds, one whose database refuses every
// statement with the verdict a test names (Refusing), and a provider Config
// as its default tags describe it (Defaults).
package providertest

import (
	"errors"

	"github.com/ashtonian/pkg/quarry"
	"github.com/ashtonian/pkg/quarry/filter"
	"github.com/ashtonian/pkg/quarry/internal/sqlexec"
	"github.com/ashtonian/pkg/quarry/internal/sqlexec/sqlexectest"
)

// ErrNoDatabase is a statement sent to a Compile provider.
var ErrNoDatabase = errors.New("providertest: a compile-only provider has no database")

// Compile is a provider for d with no database, for a test of the
// statements a resource builds for a database it does not open: builds
// compile for d, and running one compiles it as the SQL executor does and
// fails with ErrNoDatabase where a statement would be sent. Its name is
// d's, as the provider package for d names its providers, and a
// transaction of it (Tx) runs as its database does. A nil d panics:
// Compile builds package-level fixtures, which have no test to fail.
func Compile(d filter.Dialect) *quarry.Provider {
	provider := Refusing(d, ErrNoDatabase)
	return provider
}

// Refusing is a Compile provider for d whose database answers every
// statement with verdict, for a test of what a caller makes of a database's
// refusal, such as a *core.ConstraintError, that only a database with rows
// would otherwise give. A nil d panics, as Compile's does.
func Refusing(d filter.Dialect, verdict error) *quarry.Provider {
	if d == nil {
		panic("providertest: nil dialect")
	}
	cfg := sqlexec.Config{Name: d.Name(), Dialect: d, DB: sqlexectest.NoDatabase{Verdict: verdict}, Settle: quarry.DefaultSettleTimeout, CatalogTimeout: quarry.DefaultCatalogTimeout}
	provider, err := quarry.NewProvider(cfg)
	if err != nil {
		panic(err)
	}
	return provider
}

// Tx is a transaction of a Compile provider for d, wrapped as the provider
// package for d wraps an application's, with no database under it: a
// request in it compiles and fails with ErrNoDatabase where a statement
// would be sent, as on the provider's database.
func Tx(d filter.Dialect) *quarry.Tx {
	tx := quarry.NewTx(d.Name(), sqlexectest.NoDatabase{Verdict: ErrNoDatabase})
	return tx
}
