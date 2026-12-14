//go:build unit || integration || concurrency

// Package providertest is what every provider's tests share without a
// database: a provider that compiles statements for a dialect and runs none
// (Compile), which every test lane builds, one whose database refuses every
// statement with the verdict a test names (Refusing), and a provider Config
// as its default tags describe it (Defaults).
package providertest

import (
	"context"
	"errors"
	"time"

	"github.com/ashtonian/pkg/quarry"
	"github.com/ashtonian/pkg/quarry/filter"
	"github.com/ashtonian/pkg/quarry/internal/backend"
	"github.com/ashtonian/pkg/quarry/internal/sqlexec"
)

// ErrNoDatabase is a statement sent to a Compile provider.
var ErrNoDatabase = errors.New("providertest: a compile-only provider has no database")

// Compile is a provider for d with no database, for a test of the
// statements a resource builds for a database it does not open: builds
// compile for d, and running one compiles it as the SQL executor does and
// fails with ErrNoDatabase where a statement would be sent. Its name is
// d's, as the provider package for d names its providers, and a wrapped
// transaction of that name, with none under it, runs as its database
// does. A nil d panics: Compile builds package-level fixtures, which have
// no test to fail.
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
	p := sqlexec.Provider(sqlexec.Config{Name: d.Name(), Dialect: d, DB: noDatabase{verdict: verdict}, Settle: quarry.DefaultSettleTimeout})
	p.DB = compiling{DB: p.DB}
	provider, err := quarry.NewProvider(p)
	if err != nil {
		panic(err)
	}
	return provider
}

// compiling is a Compile provider's database, which joins any transaction
// as itself: there is none to run in.
type compiling struct {
	backend.DB
}

func (c compiling) Join(backend.Tx) (backend.Executor, error) { return c.DB, nil }

// noDatabase answers every statement with verdict.
type noDatabase struct {
	verdict error
}

func (n noDatabase) Send(context.Context, backend.Request, ...sqlexec.Step) error {
	return n.verdict
}

func (n noDatabase) Transact(context.Context, backend.Request, time.Duration, func(sqlexec.Conn, backend.Request) error) error {
	return n.verdict
}

func (n noDatabase) Snapshot(context.Context, backend.Request, time.Duration, func(sqlexec.Sender, backend.Request) ([]sqlexec.Step, error)) error {
	return n.verdict
}

func (n noDatabase) Begin(context.Context, backend.Request, time.Duration) (sqlexec.Tx, error) {
	return nil, n.verdict
}

func (n noDatabase) Attempts(context.Context, backend.Request, func(backend.Request) (bool, error)) error {
	return n.verdict
}
