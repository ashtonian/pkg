package quarry

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"runtime/debug"
	"slices"
	"strconv"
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
// a *DeclarationError, a unique constraint the resource declares (Unique)
// that no unique index of its table holds under its name and over its
// columns; a provider opened with SkipCatalogCheck (quarrysql, quarrypgx,
// quarrycrdb) reads no constraint and judges none. A refusal is cached:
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

// checkSubject is what a resource's check reads and judges: the tables its
// statements name, the columns of them they name, the
// unique constraints it declares of its own table, what deleting its
// rows does to its has-many relations' rows, and the rows its rows name.
type checkSubject struct {
	table string
	// tenant is the table's tenant column, "" for none.
	tenant  string
	tables  []checkedTable
	columns []checkedColumn
	unique  []backend.Unique
	// children are the resource's has-many relations, by field, whose
	// OnDelete the foreign keys of their tables hold.
	children map[string]*core.RelationSchema
	// parents are its belongs-to relations, whose foreign keys its table
	// holds, or holds none of when Unenforced.
	parents []backend.Reference
}

// checkedTable is a table a resource's statements name: its own, or a
// relation's (relation names the field).
type checkedTable struct {
	name     string
	relation string
}

// checkedColumn is a column a resource's statements name, which its check
// finds and judges: one of its table's, or of the table of the relation
// field relation, and the enum the resource declares of it, nil for none.
type checkedColumn struct {
	relation string
	table    string
	column   string
	enum     *core.Enum
}

// checkSubjectOf is what the resource desc describes checks: its table's
// columns but for the ones it computes (ReadExpr), which it reads through
// an expression, and the key columns of each relation's pair or target
// table, which its statements compare and order by.
func checkSubjectOf(desc *backend.Resource) checkSubject {
	s := checkSubject{table: desc.Table, tenant: desc.Tenant, unique: desc.Unique, parents: desc.References}
	computed := map[string]bool{}
	if desc.Schema != nil {
		for _, c := range desc.Schema.Computed {
			computed[c.Column] = true
		}
	}
	s.addTable(desc.Table, "")
	for _, c := range desc.TableColumns {
		if !computed[c.Name] {
			s.columns = append(s.columns, checkedColumn{table: desc.Table, column: c.Name, enum: c.Type.Enum})
		}
	}
	relations := maps.Collect(desc.Relations())
	for _, name := range slices.Sorted(maps.Keys(relations)) {
		rel := relations[name]
		s.addRelation(name, rel)
		if rel.Kind == core.HasMany {
			if s.children == nil {
				s.children = map[string]*core.RelationSchema{}
			}
			s.children[name] = rel
		}
	}
	return s
}

// addRelation adds the tables rel's statements name, and their key
// columns, to s.
func (s *checkSubject) addRelation(name string, rel *core.RelationSchema) {
	s.addTable(rel.JoinTable, name)
	for i, c := range rel.SourceColumns {
		s.columns = append(s.columns, checkedColumn{relation: name, table: rel.JoinTable, column: c, enum: rel.SourceTypes[i].Enum})
	}
	for i, c := range rel.TargetColumns {
		s.columns = append(s.columns, checkedColumn{relation: name, table: rel.JoinTable, column: c, enum: rel.TargetTypes[i].Enum})
	}
	if rel.TargetTable == "" {
		return
	}
	s.addTable(rel.TargetTable, name)
	for i, c := range rel.TargetKeys {
		s.columns = append(s.columns, checkedColumn{relation: name, table: rel.TargetTable, column: c, enum: rel.TargetTypes[i].Enum})
	}
}

// addTable adds table, named by relation's statements ("" for the
// resource's own), to s once.
func (s *checkSubject) addTable(table, relation string) {
	named := slices.ContainsFunc(s.tables, func(t checkedTable) bool {
		same := t.name == table
		return same
	})
	if !named {
		s.tables = append(s.tables, checkedTable{name: table, relation: relation})
	}
}

// judge is the verdict read, the catalog, gives the check of resource's
// subject s; or, when the catalog lacks a table or a column s names, why
// it gives none: a migration may yet create it.
func (s checkSubject) judge(resource string, read backend.CatalogRead) (*checkVerdict, error) {
	var missing []error
	for _, t := range s.tables {
		_, ok := read.Columns[t.name]
		if ok {
			continue
		}
		missing = append(missing, tableNotFound(resource, t))
	}
	if len(missing) > 0 {
		notFound := errors.Join(missing...)
		return nil, notFound
	}
	var refusals []error
	for _, c := range s.columns {
		declared, ok := read.Column(c.table, c.column)
		if !ok {
			missing = append(missing, c.notFound(resource))
			continue
		}
		mismatch := c.mismatch(resource, declared)
		if mismatch != nil {
			refusals = append(refusals, mismatch)
		}
	}
	if len(missing) > 0 {
		notFound := errors.Join(missing...)
		return nil, notFound
	}
	constraints, judged := read.Constraints[s.table]
	if judged {
		for _, u := range s.unique {
			refusal := uniqueRefusal(resource, s.table, u, constraints.Unique, read.FoldName)
			if refusal != nil {
				refusals = append(refusals, refusal)
			}
		}
	}
	for _, field := range slices.Sorted(maps.Keys(s.children)) {
		refusal := onDeleteRefusal(resource, s.table, s.tenant, field, s.children[field], read)
		if refusal != nil {
			refusals = append(refusals, refusal)
		}
	}
	for _, ref := range s.parents {
		refusal := referenceRefusal(resource, s.table, s.tenant, ref, read)
		if refusal != nil {
			refusals = append(refusals, refusal)
		}
	}
	verdict := &checkVerdict{refusal: errors.Join(refusals...)}
	return verdict, nil
}

// onDeleteRefusal is the *DeclarationError of rel's OnDelete, the rule of
// resource's has-many field on table owner, declared or the default, that
// the foreign keys read found of rel's JoinTable do not carry out; nil
// when they do, or when read judged no constraint of the table. A foreign
// key references the owner when it references owner's rel.OwnerColumns
// from rel.SourceColumns, paired in any order, and, when both tables are
// tenant-scoped, may pair the related table's tenant column with the
// owner's (ownerTenant) beside them. Restrict, Cascade and SetNull need
// one, on a connection that enforces it, whose ON DELETE is the rule's:
// NO ACTION or RESTRICT, CASCADE, SET NULL. Orphan needs none the
// connection enforces from the relation's columns, whatever else it
// pairs, since any would act on the rows.
func onDeleteRefusal(resource, owner, ownerTenant, field string, rel *core.RelationSchema, read backend.CatalogRead) error {
	constraints, judged := read.Constraints[rel.JoinTable]
	if !judged {
		return nil
	}
	ownerColumns := rel.OwnerColumns()
	tenantColumns, tenantReferenced := withTenantPair(rel.SourceColumns, ownerColumns, rel.TenantColumn, ownerTenant)
	var references, covering []backend.ForeignKey
	for _, fk := range constraints.Foreign {
		if fk.Referenced != owner || !coversPairs(fk.Columns, fk.ReferencedColumns, rel.SourceColumns, ownerColumns) {
			continue
		}
		covering = append(covering, fk)
		declared := samePairs(fk.Columns, fk.ReferencedColumns, rel.SourceColumns, ownerColumns)
		tenanted := samePairs(fk.Columns, fk.ReferencedColumns, tenantColumns, tenantReferenced)
		if declared || tenanted {
			references = append(references, fk)
		}
	}
	declared := fmt.Sprintf("OnDelete(%s) of relation %q", deleteRuleName(rel.OnDelete), field)
	if !rel.OnDeleteDeclared {
		declared += " (the default)"
	}
	refusal := &DeclarationError{Resource: resource, Table: rel.JoinTable, Declared: declared}
	orphans := rel.OnDelete == core.DeleteOrphan
	switch {
	case orphans && (len(covering) == 0 || read.ForeignKeysUnenforced):
		return nil
	case orphans:
		refusal.Database = "its foreign key " + describeForeignKeys(covering)
		return refusal
	case len(references) == 0:
		refusal.Database = fmt.Sprintf("no foreign key of its references %s (%s) from (%s); OnDelete(Orphan) declares a relation the schema enforces none of",
			owner, strings.Join(ownerColumns, ", "), strings.Join(rel.SourceColumns, ", "))
		return refusal
	case read.ForeignKeysUnenforced:
		refusal.Database = "the connection enforces no foreign key (PRAGMA foreign_keys is off)"
		return refusal
	}
	for _, fk := range references {
		if carriesOut(rel.OnDelete, fk.OnDelete) {
			return nil
		}
	}
	refusal.Database = "its foreign key " + describeForeignKeys(references)
	return refusal
}

// referenceRefusal is the *DeclarationError of ref, a belongs-to of
// resource's table owner, whose tenant column is ownerTenant, that the
// foreign keys read found of owner do not hold; nil when they do, or when
// read judged no constraint of the table. An enforced reference needs a
// foreign key the connection enforces that references ref.Table's
// Referenced columns from its Columns, paired in any order, and pairs the
// tenant columns too when the reference holds the tenant (ref.Tenant),
// so the schema refuses a row naming another tenant's; without the
// inverse has-many, whose OnDelete judges its ON DELETE, it must restrict
// a delete. An Unenforced reference needs none the connection enforces
// from its columns, whatever else it pairs, since any would refuse a
// write.
func referenceRefusal(resource, owner, ownerTenant string, ref backend.Reference, read backend.CatalogRead) error {
	constraints, judged := read.Constraints[owner]
	if !judged {
		return nil
	}
	columns, referenced := withTenantPair(ref.Columns, ref.Referenced, ownerTenant, ref.Tenant)
	var references, covering, toTable []backend.ForeignKey
	for _, fk := range constraints.Foreign {
		if fk.Referenced != ref.Table {
			continue
		}
		toTable = append(toTable, fk)
		if !coversPairs(fk.Columns, fk.ReferencedColumns, ref.Columns, ref.Referenced) {
			continue
		}
		covering = append(covering, fk)
		if samePairs(fk.Columns, fk.ReferencedColumns, columns, referenced) {
			references = append(references, fk)
		}
	}
	declared := fmt.Sprintf("BelongsTo(%s, %s) of relation %q", ref.Table, quotedList(ref.Columns), ref.Relation)
	if !ref.Enforced {
		declared = fmt.Sprintf("BelongsTo(%s, %s, Unenforced()) of relation %q", ref.Table, quotedList(ref.Columns), ref.Relation)
	}
	refusal := &DeclarationError{Resource: resource, Table: owner, Declared: declared}
	switch {
	case !ref.Enforced && (len(covering) == 0 || read.ForeignKeysUnenforced):
		return nil
	case !ref.Enforced:
		refusal.Database = "its foreign key " + describeForeignKeys(covering) + "; Unenforced declares a relation the schema enforces no foreign key of"
		return refusal
	case len(references) == 0:
		refusal.Database = fmt.Sprintf("no foreign key of it references %s (%s) from (%s)", ref.Table, strings.Join(referenced, ", "), strings.Join(columns, ", "))
		if len(toTable) > 0 {
			refusal.Database += "; its foreign key " + describeForeignKeys(toTable)
		}
		return refusal
	case read.ForeignKeysUnenforced:
		refusal.Database = "the connection enforces no foreign key (PRAGMA foreign_keys is off)"
		return refusal
	case ref.Inverse:
		return nil
	}
	for _, fk := range references {
		if carriesOut(core.DeleteRestrict, fk.OnDelete) {
			return nil
		}
	}
	refusal.Database = "its foreign key " + describeForeignKeys(references) + "; a delete of a row it names is restricted unless a has-many over its columns declares the OnDelete the key carries out"
	return refusal
}

// withTenantPair is columns paired with referenced, and tenant with
// referencedTenant when both are set and not paired already: a foreign
// key that holds a reference within one tenant.
func withTenantPair(columns, referenced []string, tenant, referencedTenant string) ([]string, []string) {
	if tenant == "" || referencedTenant == "" {
		return columns, referenced
	}
	for i, c := range columns {
		if c == tenant && referenced[i] == referencedTenant {
			return columns, referenced
		}
	}
	withColumns := append(slices.Clone(columns), tenant)
	withReferenced := append(slices.Clone(referenced), referencedTenant)
	return withColumns, withReferenced
}

// coversPairs reports whether columns paired with referenced, a foreign
// key's, hold every pair of from and to, in any order, and perhaps others.
func coversPairs(columns, referenced, from, to []string) bool {
	if len(columns) != len(referenced) {
		return false
	}
	pairs := make(map[[2]string]bool, len(columns))
	for i, c := range columns {
		pairs[[2]string{c, referenced[i]}] = true
	}
	for i, c := range from {
		if !pairs[[2]string{c, to[i]}] {
			return false
		}
	}
	return true
}

// describeForeignKeys are fks as a DeclarationError names them, joined.
func describeForeignKeys(fks []backend.ForeignKey) string {
	described := make([]string, len(fks))
	for i, fk := range fks {
		described[i] = describeForeignKey(fk)
	}
	joined := strings.Join(described, ", its foreign key ")
	return joined
}

// deleteRuleName is rule as OnDelete's argument is written.
func deleteRuleName(rule core.DeleteRule) string {
	switch rule {
	case core.DeleteRestrict:
		return "Restrict"
	case core.DeleteCascade:
		return "Cascade"
	case core.DeleteSetNull:
		return "SetNull"
	case core.DeleteOrphan:
		return "Orphan"
	}
	name := rule.String()
	return name
}

// carriesOut reports whether a foreign key ON DELETE action, its SQL
// words, does what rule declares. No action leaves the rows as Orphan
// does.
func carriesOut(rule core.DeleteRule, action string) bool {
	switch rule {
	case core.DeleteRestrict:
		restricts := action == "NO ACTION" || action == "RESTRICT"
		return restricts
	case core.DeleteCascade:
		cascades := action == "CASCADE"
		return cascades
	case core.DeleteSetNull:
		setsNull := action == "SET NULL"
		return setsNull
	}
	return false
}

// samePairs reports whether columns paired with referenced, a foreign
// key's, are the pairs of from and to, in any order.
func samePairs(columns, referenced, from, to []string) bool {
	if len(columns) != len(from) || len(referenced) != len(to) || len(columns) != len(referenced) {
		return false
	}
	pairs := make(map[[2]string]bool, len(columns))
	for i, c := range columns {
		pairs[[2]string{c, referenced[i]}] = true
	}
	for i, c := range from {
		if !pairs[[2]string{c, to[i]}] {
			return false
		}
	}
	same := len(pairs) == len(from)
	return same
}

// describeForeignKey is a foreign key as a DeclarationError names it: its
// name, when it has one, its columns, what it references and its ON
// DELETE action.
func describeForeignKey(fk backend.ForeignKey) string {
	described := "(" + strings.Join(fk.Columns, ", ") + ") REFERENCES " + fk.Referenced + " (" + strings.Join(fk.ReferencedColumns, ", ") + ") ON DELETE " + fk.OnDelete
	if fk.Name != "" {
		described = fk.Name + " " + described
	}
	return described
}

// uniqueRefusal is the *DeclarationError of u, a unique constraint
// resource declares of table, when no index of indexes, table's unique
// indexes, holds it: one over its columns, in any order, named as it is or
// unnamed (UniqueIndex.Name), over every row for a constraint over every
// row, and partial on its deleted column being NULL for one among the live
// rows (Unique.LiveOn), that column's name folded by fold, where the
// database folds names (backend.CatalogRead.FoldName); nil when one does.
func uniqueRefusal(resource, table string, u backend.Unique, indexes []backend.UniqueIndex, fold func(string) string) error {
	if fold == nil {
		fold = func(name string) string { return name }
	}
	sameRows := func(index backend.UniqueIndex) bool {
		same := fold(index.LiveOn) == fold(u.LiveOn)
		return same
	}
	for _, index := range indexes {
		named := index.Name == "" || index.Name == u.Name
		if named && backend.SameColumns(index.Columns, u.Columns) && sameRows(index) {
			return nil
		}
	}
	option := "Unique"
	if u.LiveOn != "" {
		option = "LiveUnique"
	}
	declared := fmt.Sprintf("%s(%q, %s)", option, u.Name, quotedList(u.Columns))
	held := make([]string, len(indexes))
	var database string
	for i, index := range indexes {
		held[i] = describeIndex(index)
		over := index.Name == u.Name || index.Name == "" && backend.SameColumns(index.Columns, u.Columns)
		if index.Name != "" && index.Name == u.Name && !backend.SameColumns(index.Columns, u.Columns) {
			database = "its unique index " + u.Name + " is over (" + strings.Join(index.Columns, ", ") + ")"
			continue
		}
		if !over || database != "" {
			continue
		}
		switch {
		case u.LiveOn == "" && index.LiveOn != "":
			database = "its unique index " + held[i] + " holds among the rows " + index.LiveOn + " is NULL in alone: declare it with LiveUnique"
		case u.LiveOn != "" && index.LiveOn == "":
			database = "its unique index " + held[i] + " holds over every row: a constraint among the live rows alone is a unique index partial on " + u.LiveOn + " IS NULL"
		case u.LiveOn != "":
			database = "its unique index " + held[i] + " is partial on another column than the deleted column " + u.LiveOn
		}
	}
	if database == "" && len(held) == 0 {
		database = "it holds no unique index"
	}
	if database == "" {
		database = "no unique index of its holds it; it holds " + strings.Join(held, ", ")
	}
	err := &DeclarationError{Resource: resource, Table: table, Declared: declared, Database: database}
	return err
}

// describeIndex is a unique index as a DeclarationError names it: its
// name, when it has one, and its columns, the key's marked.
func describeIndex(index backend.UniqueIndex) string {
	columns := "(" + strings.Join(index.Columns, ", ") + ")"
	described := columns
	if index.Name != "" {
		described = index.Name + " " + columns
	}
	if index.Primary {
		described += ", the key"
	}
	if index.LiveOn != "" {
		described += " where " + index.LiveOn + " IS NULL"
	}
	return described
}

// quotedList is names as Go writes them in a call's arguments.
func quotedList(names []string) string {
	quoted := make([]string, len(names))
	for i, name := range names {
		quoted[i] = strconv.Quote(name)
	}
	joined := strings.Join(quoted, ", ")
	return joined
}

// tableNotFound is ErrTableNotFound for t, a table resource's statements
// name.
func tableNotFound(resource string, t checkedTable) error {
	if t.relation == "" {
		err := fmt.Errorf("quarry: %s: table %s: %w", resource, t.name, ErrTableNotFound)
		return err
	}
	err := fmt.Errorf("quarry: %s: relation %s: table %s: %w", resource, t.relation, t.name, ErrTableNotFound)
	return err
}

// notFound is ErrColumnNotFound for c, a column resource's statements
// name.
func (c checkedColumn) notFound(resource string) error {
	if c.relation == "" {
		err := fmt.Errorf("quarry: %s: table %s: column %s: %w", resource, c.table, c.column, ErrColumnNotFound)
		return err
	}
	err := fmt.Errorf("quarry: %s: relation %s: table %s: column %s: %w", resource, c.relation, c.table, c.column, ErrColumnNotFound)
	return err
}

// mismatch is the *EnumMismatchError of c, a column of resource's, when
// what the resource declares of it disagrees with declared, the catalog's
// type of it; nil when they agree, or when the catalog declares no type
// a resource could contradict (SQLite's).
func (c checkedColumn) mismatch(resource string, declared core.CatalogColumn) error {
	if declared.Type == "" {
		return nil
	}
	if c.enum == nil && !declared.Enum {
		return nil
	}
	agreed := c.enum != nil && declared.Enum && slices.Equal(c.enum.Labels(), declared.Labels)
	if agreed {
		return nil
	}
	mismatch := &EnumMismatchError{
		Resource: resource, Relation: c.relation, Table: c.table, Column: c.column,
		Type: declared.Base, Enum: declared.Enum, Labels: declared.Labels,
	}
	if c.enum != nil {
		mismatch.Declared = c.enum.Labels()
	}
	return mismatch
}
