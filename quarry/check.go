package quarry

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"runtime/debug"
	"slices"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/ashtonian/pkg/quarry/core"
	"github.com/ashtonian/pkg/quarry/internal/backend"
	"github.com/ashtonian/pkg/quarry/internal/sqlexec"
)

// A resource declares its columns' types in its struct tags and its unique
// constraints in its options, and a SQL database declares both in the
// schema the application's migrations created. Where the two disagree a
// statement can run and answer wrongly: a database enum orders its values
// by its labels, so a resource that does not declare the enum, or declares
// other labels, orders, seeks and compares cursors by an order the
// database does not keep; and a write's violation of a unique constraint
// is named by the declared constraint, which the database must hold. The
// provider checks each resource against the catalog once (Provider.Check,
// or the resource's first request) and caches the verdict for the
// resource's life.

// Check checks what the resources built on the provider declare of their
// columns against the database's catalog, as database/sql's Ping checks a
// connection: call it in main once every resource is bound, and before
// serving, so a declaration the schema contradicts fails
// startup rather than a request. It reads the catalog for every resource
// no read has answered yet — one built since the last Check — in one
// statement, bounded by the
// provider's catalog timeout, and returns nil when every resource built
// on the provider agrees with it. It refuses, with an
// *EnumMismatchError, a column of a resource's table or of a relation's
// whose values the database declares an enum, directly or through a
// domain, and the resource declares no enum (storage:"enum"); one the
// resource declares an enum the database's column is not; and one whose
// labels differ from the database's in members or order. It refuses, with
// a *DeclarationError, a key (PrimaryKey) that does not hold every column
// of its table's primary key, or of a unique index over every row whose
// columns are all NOT NULL, unless the resource declares UnverifiedKey, and
// a unique constraint the resource declares (Unique)
// that no unique index of its table holds under its name and over its
// columns; a provider opened with SkipCatalogCheck (quarrysql, quarrypgx,
// quarrycrdb) reads no constraint and judges none. It refuses, with a
// *DeclarationError too, a column a create leaves to the database (a
// DatabaseDefault column, a key column under DatabaseKeys but the tenant's)
// that the database does not fill, by a default of its own or of its
// domain, as an identity or a generated column, or as SQLite's rowid; this
// is a fact of the columns, so PostgreSQL and CockroachDB judge it under
// SkipCatalogCheck too. A refusal is cached:
// the resource is refused for its life, by every Check and every request
// of it, and the catalog is not read again for it.
//
// What is not a verdict is not cached, and the next Check or request
// reads again: a table the catalog lacks (ErrTableNotFound), a column a
// table lacks that the resource's statements name (ErrColumnNotFound),
// which would fail each statement naming it, and a read
// that fails, a timeout, a lost connection or a catalog the database's
// role may not read, which is a *StatementError of the catalog stage
// (StageCatalog), reported to the provider's observer as a stage of
// operation check (OperationCheck) as every other statement is; and a read
// that panics, as an observer's panic in it does, which reaches every
// caller waiting on it as a *CatalogPanicError, or the next caller to
// claim it when none is.
//
// A resource Check has not answered checks itself on its first request,
// before anything else runs, so an application that never calls Check is
// held to the same verdict: one read, shared by every request that
// arrives while it runs, each of which returns its failure. The read is
// bounded by the catalog timeout alone, not by the ctx of the caller that
// started it, so it answers every caller waiting on it: each waits as long
// as its own ctx allows and returns that ctx's error once it ends, while
// the read goes on for the others. The read keeps the starting ctx's
// values, so the observer sees its ids and trace. The verdict is
// the catalog's when it was read, so a schema change the resources must
// see takes a restart, as a change of provider does. SQLite declares no
// column type a resource could contradict, so its check finds the tables
// and their columns, comparing names as SQLite does, ignoring ASCII case,
// and judges the unique constraints and foreign keys alone. A SQLite
// provider opened with quarrysql.SkipCatalogCheck checks nothing, and
// Check returns nil.
//
// tables are tables no resource names whose columns statements compare,
// a policy's membership lookup tables (filter.PolicyConstraints.LookupTables):
// Check reads their catalog too, so a SQL builder (BuildList, BuildUpdate,
// …) types a lookup over them as a request does, and returns
// ErrTableNotFound for one the catalog lacks. A request reads the catalog
// of its scope's lookup tables itself, once each, so only an application
// that builds statements itself need name them.
func (p *Provider) Check(ctx context.Context, tables ...string) error {
	if p.catalog == nil {
		return nil
	}
	err := p.catalog.await(ctx, nil)
	if len(tables) == 0 {
		return err
	}
	read := p.catalog.awaitTables(ctx, p.catalog.provider, tables)
	checked := errors.Join(err, read)
	return checked
}

// checked is the resource's verdict (Provider.Check) for a request on its
// executor (checkedOn).
func (r *resourceCore) checked(ctx context.Context) error {
	err := r.checkedOn(ctx, r.exec)
	return err
}

// checkedOn is the resource's verdict for a request on exec: nil once the
// catalog agrees with it, which is one atomic load on every request after
// the first; on a request before it, the resource's check, read in the
// transaction exec runs in when the provider reads it there
// (sqlexec.Executor.TxCatalog, awaitIn), or read on the database and awaited
// otherwise (await).
func (r *resourceCore) checkedOn(ctx context.Context, exec sqlexec.Executor) error {
	if r.check == nil {
		return nil
	}
	v := r.check.verdict.Load()
	if v != nil {
		return v.refusal
	}
	reader := exec.TxCatalog()
	if reader != nil {
		err := r.check.catalog.awaitIn(ctx, r.check, reader)
		return err
	}
	err := r.check.catalog.await(ctx, r.check)
	return err
}

// ready is the resource's verdict (checked), then, where the dialect types
// statements by the catalog (filter.Dialect.Typed), the catalog of the
// tables s's policies read through their lookups (Scope.lookupTables) that
// no read has found, read on demand and shared (catalog.awaitTables), so a
// request's statements are typed over its lookups as over the resource's
// own tables. A dialect typed over them already, as PostgreSQL's always
// is, reads nothing.
func (r *resourceCore) ready(ctx context.Context, s Scope) error {
	err := r.checked(ctx)
	if err != nil {
		return err
	}
	if r.check == nil {
		return nil
	}
	tables := s.lookupTables()
	if len(tables) == 0 {
		return nil
	}
	typed := r.dialect.WithCatalog(r.provider.typing()).Typed(slices.Values(tables))
	if typed == nil {
		return nil
	}
	err = r.check.catalog.awaitTables(ctx, r.table, tables)
	return err
}

// catalog is a provider's check of its resources against its database's
// catalog (Provider.Check).
type catalog struct {
	provider string
	reader   backend.CatalogReader
	mu       sync.Mutex
	// unchecked are the checks no read has answered, and refused the ones
	// a read answered with a refusal: Check reads for the first and
	// reports the second. A check answered with no refusal is in neither,
	// so neither grows past the resources still in question.
	unchecked map[*resourceCheck]struct{}
	refused   map[*resourceCheck]struct{}
	// columns are the tables every read so far found, each as the latest
	// read of it found it, which the resources' statements are typed by
	// (backend.ListRequest.Catalog): never nil, and replaced, never
	// changed, so a request holds one for its life. It holds the tables
	// the provider's resources name and the lookup tables requests and
	// Check named that the database has (awaitTables), so it grows to the
	// database's tables at most.
	columns atomic.Pointer[core.Catalog]
	// keys are the names of the tables' key constraints, by table, as the
	// latest read of each that found a named one found it, which name a
	// write's violation of its key (backend.UpdateRequest.KeyConstraint):
	// never nil, replaced as columns is, and bounded as it is. A table
	// whose constraints no read found, as under a provider's
	// SkipCatalogCheck, has none.
	keys atomic.Pointer[map[string]string]
	// tableFlights are the reads of tables no resource names under way
	// (awaitTables), by table, each removed as its read ends: no more than
	// the tables being read.
	tableFlights map[string]*catalogFlight
}

// newCatalog is the check of the resources of provider, whose database's
// catalog reader reads.
func newCatalog(provider string, reader backend.CatalogReader) *catalog {
	c := &catalog{
		provider: provider, reader: reader,
		unchecked: map[*resourceCheck]struct{}{}, refused: map[*resourceCheck]struct{}{},
		tableFlights: map[string]*catalogFlight{},
	}
	c.columns.Store(&core.Catalog{})
	c.keys.Store(&map[string]string{})
	return c
}

// awaitTables reads the catalog of each of tables the columns lack, tables
// no resource names (a policy's lookup tables, Check's tables), whose
// columns type the statements over them: one read of those no read is
// reading, which every caller needing one of them shares while it runs,
// as await's read is shared, run under context.WithoutCancel(ctx) and
// bounded by the catalog timeout alone. A table the read finds joins the
// columns for the provider's life. A table it does not find
// (ErrTableNotFound) and a read that fails are not kept, so the next caller
// reads again. subject, a resource's table or the provider, names the
// caller in its errors. Every table present costs one atomic load.
func (c *catalog) awaitTables(ctx context.Context, subject string, tables []string) error {
	columns := *c.columns.Load()
	held := !slices.ContainsFunc(tables, func(table string) bool {
		_, ok := columns[table]
		missing := !ok
		return missing
	})
	if held {
		return nil
	}
	claim, flights := c.claimTables(tables)
	if claim.started != nil {
		readCtx := context.WithoutCancel(ctx)
		go c.read(readCtx, claim.started, c.reader)
	}
	err := c.wait(ctx, claim)
	if err != nil {
		missing := slices.Sorted(maps.Keys(flights))
		failed := fmt.Errorf("quarry: %s: awaiting the catalog of tables %s: %w", subject, strings.Join(missing, ", "), err)
		return failed
	}
	err = c.answerTables(subject, flights)
	return err
}

// claimTables claims, for one caller of awaitTables, one read of each of
// tables the columns lack that no read is reading, and names the reads
// reading the others: by table, the read each missing table waits for.
func (c *catalog) claimTables(tables []string) (catalogClaim, map[string]*catalogFlight) {
	c.mu.Lock()
	defer c.mu.Unlock()
	columns := *c.columns.Load()
	var claim catalogClaim
	flights := map[string]*catalogFlight{}
	waiting := map[*catalogFlight]bool{}
	for _, table := range tables {
		_, held := columns[table]
		_, claimed := flights[table]
		if held || claimed {
			continue
		}
		f := c.tableFlights[table]
		switch {
		case f == nil:
			if claim.started == nil {
				claim.started = &catalogFlight{covers: map[*resourceCheck]uint64{}, done: make(chan struct{}), pending: map[*resourceCheck]error{}}
			}
			f = claim.started
			f.tables = append(f.tables, table)
			c.tableFlights[table] = f
		case !waiting[f]:
			waiting[f] = true
			claim.waiting = append(claim.waiting, f)
		}
		flights[table] = f
	}
	if claim.started != nil {
		slices.Sort(claim.started.tables)
		if len(claim.started.tables) == 1 {
			claim.started.table = claim.started.tables[0]
		}
	}
	return claim, flights
}

// answerTables is what the reads of flights, each missing table's, came
// to once they ended: each failed read's failure, once, and
// ErrTableNotFound for each table a read that succeeded did not find,
// joined; nil when the columns hold every table. A held panic it returns
// is forgotten, as answer forgets one.
func (c *catalog) answerTables(subject string, flights map[string]*catalogFlight) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	columns := *c.columns.Load()
	var errs []error
	failed := map[*catalogFlight]bool{}
	for _, table := range slices.Sorted(maps.Keys(flights)) {
		f := flights[table]
		if f.err != nil {
			if !failed[f] {
				failed[f] = true
				errs = append(errs, f.err)
			}
			if f.held {
				c.forget(f)
			}
			continue
		}
		_, held := columns[table]
		if !held {
			errs = append(errs, fmt.Errorf("quarry: %s: table %s: %w", subject, table, ErrTableNotFound))
		}
	}
	err := errors.Join(errs...)
	return err
}

// typing is the catalog the provider's statements are typed by
// (catalog.columns): what the reads so far found, nil for a provider that
// reads no catalog.
func (p *Provider) typing() core.Catalog {
	if p.catalog == nil {
		return nil
	}
	columns := *p.catalog.columns.Load()
	return columns
}

// catalogColumns are the columns of the resource's table as the catalog
// reads so far found them (Provider.typing), by name.
func (r *resourceCore) catalogColumns() map[string]core.CatalogColumn {
	columns := r.provider.typing()[r.table]
	return columns
}

// keyConstraint is the name of table's key constraint as the provider's
// catalog reads found it (catalog.keys): "" for a provider that reads no
// catalog, and for a table no read found a named one of.
func (p *Provider) keyConstraint(table string) string {
	if p.catalog == nil {
		return ""
	}
	keys := *p.catalog.keys.Load()
	key := keys[table]
	return key
}

// keyConstraints are held, the key constraints earlier reads found, with
// the named key constraint of each table of constraints, one read's: a new
// map, so a request holding held keeps it as it was.
func keyConstraints(held map[string]string, constraints map[string]backend.TableConstraints) map[string]string {
	keys := maps.Clone(held)
	for table, c := range constraints {
		for _, index := range c.Unique {
			if index.Primary && index.Name != "" {
				keys[table] = index.Name
			}
		}
	}
	return keys
}

// resourceCheck is one resource's check, shared by every view of it (In,
// WithPaths): pending until a read of the catalog answers it, then its
// verdict.
type resourceCheck struct {
	catalog *catalog
	// table is the resource's.
	table string
	// verdict is nil until a read answers the check.
	verdict atomic.Pointer[checkVerdict]

	// The rest is guarded by catalog.mu.
	subject checkSubject
	// declared counts the resource's declarations (declare): a read
	// claimed before the last one answers none of it.
	declared uint64
	// flight is the read answering the check; nil when none is.
	flight *catalogFlight
}

// checkVerdict is a read's answer to a check: refusal is nil when the
// resource agrees with the catalog.
type checkVerdict struct {
	refusal error
}

// declare makes subject, from the resource's latest declaration, what rc
// checks: the resource's table and columns as it was built, or as a
// relation it gained adds to them. The check is pending again until a read
// answers it.
func (c *catalog) declare(rc *resourceCheck, subject checkSubject) {
	c.mu.Lock()
	defer c.mu.Unlock()
	rc.subject = subject
	rc.declared++
	rc.verdict.Store(nil)
	delete(c.refused, rc)
	c.unchecked[rc] = struct{}{}
}

// catalogFlight is one read of the catalog, which every caller awaiting a
// check it covers waits for.
type catalogFlight struct {
	// covers are the checks the read answers, each with its declaration
	// count when the read was claimed; tables are the tables they name,
	// sorted, and table the one check's resource's table, which the read's
	// stage names, "" for several.
	covers map[*resourceCheck]uint64
	tables []string
	table  string
	done   chan struct{}

	// The rest is guarded by catalog.mu, and set before done is closed.
	// err is the read's failure; nil when the catalog answered.
	err error
	// pending holds why a check the read covered is left unanswered: a
	// table the catalog lacks.
	pending map[*resourceCheck]error
	// panicked is the read's panic, nil for none, which err holds for every
	// caller but the one that started the read: that one panics with it
	// while it waits (wait). left reports that it stopped waiting first,
	// its ctx ended, and held that the read panicked after it left: the
	// read then stays the one answering what it covers until a caller
	// receives its panic as its error (answer, answerTables), so the panic
	// is returned to a caller rather than lost or raised where none can
	// recover it.
	panicked *CatalogPanicError
	left     bool
	held     bool
}

// catalogClaim is what one caller of await waits for: the checks it
// awaits, the read answering each that was pending, the read it runs
// itself, if any, and the others' reads.
type catalogClaim struct {
	checks  []*resourceCheck
	flights map[*resourceCheck]*catalogFlight
	started *catalogFlight
	waiting []*catalogFlight
}

// await answers rc's check, or every check the provider holds when rc is
// nil (Provider.Check): it starts a read of the catalog for the pending
// checks no read is answering, one statement, waits as long as ctx allows
// for it and the reads answering the others, and returns the verdicts'
// refusals and the reads' failures, joined. The read it starts answers
// every caller that waits on it, so it runs to its own deadline, the
// catalog timeout the reader sets, whatever ctx's: under
// context.WithoutCancel(ctx), which keeps ctx's values, its ids and trace.
func (c *catalog) await(ctx context.Context, rc *resourceCheck) error {
	for {
		claim := c.claim(rc)
		if claim.started != nil {
			readCtx := context.WithoutCancel(ctx)
			go c.read(readCtx, claim.started, c.reader)
		}
		err := c.wait(ctx, claim)
		if err != nil {
			failed := c.awaitFailed(rc, err)
			return failed
		}
		again, err := c.answer(claim)
		if !again {
			return err
		}
		ended := ctx.Err()
		if ended != nil {
			failed := c.awaitFailed(rc, ended)
			return failed
		}
	}
}

// awaitIn answers rc's check for a request in a transaction whose provider
// reads the catalog there (sqlexec.Executor.TxCatalog): reader reads it in the
// transaction, under ctx, for this caller alone. The read neither waits
// for a read on the database nor is waited for by another caller, so a
// transaction holding the connection a read on the database waits for
// (SQLite's one) never waits for that read; and the transaction is the
// caller's, so the read ends with its ctx. Its verdict is cached as any
// read's is.
func (c *catalog) awaitIn(ctx context.Context, rc *resourceCheck, reader backend.CatalogReader) error {
	for {
		f := c.claimOwn(rc)
		if f == nil {
			v := rc.verdict.Load()
			return v.refusal
		}
		c.read(ctx, f, reader)
		if f.panicked != nil {
			panic(f.panicked)
		}
		claim := catalogClaim{checks: []*resourceCheck{rc}, flights: map[*resourceCheck]*catalogFlight{rc: f}}
		again, err := c.answer(claim)
		if !again {
			return err
		}
		ended := ctx.Err()
		if ended != nil {
			failed := c.awaitFailed(rc, ended)
			return failed
		}
	}
}

// claimOwn is a read answering rc's check that no other caller waits for
// (awaitIn); nil once a verdict answers it.
func (c *catalog) claimOwn(rc *resourceCheck) *catalogFlight {
	c.mu.Lock()
	defer c.mu.Unlock()
	verdict := rc.verdict.Load()
	if verdict != nil {
		return nil
	}
	f := &catalogFlight{covers: map[*resourceCheck]uint64{rc: rc.declared}, done: make(chan struct{}), pending: map[*resourceCheck]error{}}
	f.name()
	return f
}

// wait waits for the reads claim is answered by, the one it started
// included, until ctx ends, whose error it returns. A panic in the read
// claim started is raised again here, in its caller's goroutine, as a
// statement's is in its request's, as the read's *CatalogPanicError; a
// caller whose ctx ends first leaves it to the next caller that claims the
// read (catalogFlight.held). A read another caller started that panicked
// is its *CatalogPanicError here (answer).
func (c *catalog) wait(ctx context.Context, claim catalogClaim) error {
	flights := claim.waiting
	if claim.started != nil {
		flights = append([]*catalogFlight{claim.started}, flights...)
	}
	for _, f := range flights {
		select {
		case <-f.done:
		case <-ctx.Done():
			c.leave(claim.started)
			ended := ctx.Err()
			return ended
		}
		if f == claim.started && f.panicked != nil {
			panic(f.panicked)
		}
	}
	return nil
}

// leave records that the caller that started f stops waiting for it, so a
// panic in it is held for the next caller that claims it; or, when the
// read has already panicked, raises that panic here. A nil f is no read
// started.
func (c *catalog) leave(f *catalogFlight) {
	if f == nil {
		return
	}
	c.mu.Lock()
	panicked := f.panicked
	if panicked == nil {
		f.left = true
	}
	c.mu.Unlock()
	if panicked != nil {
		panic(panicked)
	}
}

// awaitFailed is err, the end of await's caller's ctx, as the failure of
// rc's check, or of the provider's (rc nil).
func (c *catalog) awaitFailed(rc *resourceCheck, err error) error {
	name := c.provider
	if rc != nil {
		name = rc.table
	}
	failed := fmt.Errorf("quarry: %s: awaiting the catalog check: %w", name, err)
	return failed
}

// claim claims, for one caller of await, the read of every check it awaits
// that is pending and that no read is answering, and names the reads
// answering the rest: rc's check, or every unchecked or refused check when
// rc is nil, in their tables' order.
func (c *catalog) claim(rc *resourceCheck) catalogClaim {
	c.mu.Lock()
	defer c.mu.Unlock()
	checks := []*resourceCheck{rc}
	if rc == nil {
		checks = slices.Concat(slices.Collect(maps.Keys(c.unchecked)), slices.Collect(maps.Keys(c.refused)))
		slices.SortFunc(checks, func(a, b *resourceCheck) int {
			order := cmp.Compare(a.table, b.table)
			return order
		})
	}
	claim := catalogClaim{checks: checks, flights: map[*resourceCheck]*catalogFlight{}}
	waiting := map[*catalogFlight]bool{}
	for _, check := range checks {
		verdict := check.verdict.Load()
		if verdict != nil {
			continue
		}
		if check.flight == nil {
			if claim.started == nil {
				claim.started = &catalogFlight{covers: map[*resourceCheck]uint64{}, done: make(chan struct{}), pending: map[*resourceCheck]error{}}
			}
			claim.started.covers[check] = check.declared
			check.flight = claim.started
		}
		claim.flights[check] = check.flight
		if check.flight != claim.started && !waiting[check.flight] {
			waiting[check.flight] = true
			claim.waiting = append(claim.waiting, check.flight)
		}
	}
	if claim.started != nil {
		claim.started.name()
	}
	return claim
}

// name names the tables f reads, from the subjects of the checks it
// covers as they were claimed, and the table its stage names.
func (f *catalogFlight) name() {
	for check := range f.covers {
		f.table = check.table
		for _, t := range check.subject.tables {
			f.tables = append(f.tables, t.name)
		}
	}
	if len(f.covers) > 1 {
		f.table = ""
	}
	slices.Sort(f.tables)
	f.tables = slices.Compact(f.tables)
}

// read reads the catalog of the tables f names through reader, in one
// round trip under ctx, and answers each check f covers from it (settle).
// A panic in the read, an observer's, settles f as it unwinds with a
// *CatalogPanicError holding the panic's value and this goroutine's stack,
// so every caller waiting on f returns it at once, and the caller that
// started f panics with it while it waits (wait). Once that caller has
// left, the read ends as its error, held for the next caller that claims
// it: a panic in a goroutine no request runs would end the process.
func (c *catalog) read(ctx context.Context, f *catalogFlight, reader backend.CatalogReader) {
	settled := false
	defer func() {
		if settled {
			return
		}
		value := recover()
		if value == nil {
			// runtime.Goexit, which no recover stops: nothing to raise, but
			// no caller may wait on f for an answer it will never get.
			ended := fmt.Errorf("quarry: %s: reading the catalog: %w", c.provider, ErrStagePanicked)
			c.settle(f, backend.CatalogRead{}, ended, nil)
			return
		}
		panicked := &CatalogPanicError{Provider: c.provider, Value: value, Stack: debug.Stack()}
		c.settle(f, backend.CatalogRead{}, panicked, panicked)
	}()
	read, err := reader.ReadCatalog(ctx, f.table, f.tables)
	if err != nil && f.table == "" {
		// The stage's failure names no table: name the provider.
		err = fmt.Errorf("quarry: %s: %w", c.provider, err)
	}
	c.settle(f, read, err, nil)
	settled = true
}

// settle answers each check f covers from read, the catalog f read, or
// leaves it pending when the read failed with err, when the resource was
// declared again since f was claimed, or when the catalog lacks a table it
// names; then it ends f, a read of tables no resource names among them
// (awaitTables). The tables read found join the catalog the resources'
// statements are typed by (columns) before any verdict is published, so a
// request that sees its resource's verdict sees them. panicked is the
// read's panic, nil for none, and err then; a panic the caller that
// started f left is held (catalogFlight.held), f still the read of its
// checks and tables.
func (c *catalog) settle(f *catalogFlight, read backend.CatalogRead, err error, panicked *CatalogPanicError) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if err == nil {
		merged := c.columns.Load().Merged(read.Columns)
		c.columns.Store(&merged)
		keys := keyConstraints(*c.keys.Load(), read.Constraints)
		c.keys.Store(&keys)
	}
	f.held = panicked != nil && f.left
	if !f.held {
		c.forget(f)
	}
	for check, declared := range f.covers {
		if err != nil || check.declared != declared {
			continue
		}
		verdict, pending := check.subject.judge(check.table, read)
		if pending != nil {
			f.pending[check] = pending
			continue
		}
		check.verdict.Store(verdict)
		delete(c.unchecked, check)
		if verdict.refusal != nil {
			c.refused[check] = struct{}{}
		}
	}
	f.err, f.panicked = err, panicked
	close(f.done)
}

// forget ends f as the read of the checks and tables it covers, so the
// next caller needing one claims a read of its own. c.mu is held.
func (c *catalog) forget(f *catalogFlight) {
	for _, table := range f.tables {
		if c.tableFlights[table] == f {
			delete(c.tableFlights, table)
		}
	}
	for check := range f.covers {
		if check.flight == f {
			check.flight = nil
		}
	}
}

// answer is what claim's checks come to once the reads it waited for have
// ended: their refusals and the reads' failures, joined; or again, when a
// check is still pending with nothing to say why, as when it was declared
// again since the read that covered it was claimed, and await must claim
// again. A held panic it returns is forgotten, so the next caller reads
// again.
func (c *catalog) answer(claim catalogClaim) (again bool, err error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	var errs []error
	failed := map[*catalogFlight]bool{}
	for _, check := range claim.checks {
		v := check.verdict.Load()
		if v != nil {
			errs = append(errs, v.refusal)
			continue
		}
		f := claim.flights[check]
		switch {
		case f == nil:
			again = true
		case f.err != nil:
			if !failed[f] {
				failed[f] = true
				errs = append(errs, f.err)
			}
			if f.held {
				c.forget(f)
			}
		case f.pending[check] != nil:
			errs = append(errs, f.pending[check])
		default:
			again = true
		}
	}
	err = errors.Join(errs...)
	return again, err
}
