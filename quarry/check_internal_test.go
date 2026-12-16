//go:build unit || concurrency

package quarry

import (
	"context"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/quarry/core"
	"github.com/ashtonian/pkg/quarry/filter"
	"github.com/ashtonian/pkg/quarry/internal/backend"
	"github.com/ashtonian/pkg/quarry/internal/sqlexec"
)

// checkedItem is a row of the items table checkingProvider's reads find.
type checkedItem struct {
	ID string `json:"id" db:"id"`
}

// itemsCatalog is the catalog of the items table.
func itemsCatalog() core.Catalog {
	read := heldCatalog("items")
	return read
}

// scriptedReader is a catalog reader whose read is the test's: read is
// given the read's number, from 1, and the tables it reads, which asked
// records, read by read. The read finds the constraints of unique of each
// table it finds, and none when unique is nil, as a provider that skips
// them (SkipCatalogCheck).
type scriptedReader struct {
	mu     sync.Mutex
	reads  int
	asked  [][]string
	read   func(ctx context.Context, n int, tables []string) (core.Catalog, error)
	unique map[string]backend.TableConstraints
	// unenforced reads a connection that enforces no foreign key.
	unenforced bool
}

func (s *scriptedReader) ReadCatalog(ctx context.Context, _ backend.Request, tables []string) (backend.CatalogRead, error) {
	s.mu.Lock()
	s.reads++
	n := s.reads
	s.asked = append(s.asked, tables)
	s.mu.Unlock()
	columns, err := s.read(ctx, n, tables)
	if err != nil {
		return backend.CatalogRead{}, err
	}
	read := backend.CatalogRead{Columns: columns, ForeignKeysUnenforced: s.unenforced}
	if s.unique != nil {
		read.Constraints = map[string]backend.TableConstraints{}
		for table := range columns {
			read.Constraints[table] = s.unique[table]
		}
	}
	return read, nil
}

// checkedItems is the items resource on a PostgreSQL provider whose
// catalog reader is reader.
func checkedItems(t *testing.T, reader sqlexec.Catalog) *Resource[checkedItem] {
	t.Helper()
	items := checkedItemsIn(t, sqlexec.Config{Name: "postgres", Dialect: filter.PostgresDialect{}, Catalog: reader})
	return items
}

// checkedItemsIn is the items resource on the provider cfg describes.
func checkedItemsIn(t *testing.T, cfg sqlexec.Config) *Resource[checkedItem] {
	t.Helper()
	p := newTestProvider(t, cfg)
	items, err := New[checkedItem](p, "items")
	require.NoError(t, err)
	return items
}

// heldCatalog is what a database holding the items, grants and roles
// tables answers a read of tables with: the columns of those it holds.
func heldCatalog(tables ...string) core.Catalog {
	held := core.Catalog{
		"items":  {"id": {Type: "text", Base: "text"}},
		"grants": {"person_id": {Type: "text", Base: "text"}},
		"roles":  {"person_id": {Type: "text", Base: "text"}},
	}
	read := core.Catalog{}
	for _, table := range tables {
		columns, ok := held[table]
		if ok {
			read[table] = columns
		}
	}
	return read
}

// lookingUp is a scope whose policy admits the ids each of tables
// projects: a lookup of each, a table no resource names.
func lookingUp(tables ...string) Scope {
	policy := &filter.PolicyConstraints{}
	for _, table := range tables {
		lookup := &filter.Lookup{Table: table, Project: "person_id"}
		policy.Constraints = append(policy.Constraints, &filter.PolicyConstraint{Field: "id", Member: lookup})
	}
	scope := Scope{Policy: policy}
	return scope
}

// traceKey holds a value of the context of the caller that starts a read.
type traceKey struct{}

// A read outlives the caller that started it: that caller's context ending
// returns its error to that caller alone, while the read, under the
// caller's values but not its cancellation, answers the callers still
// waiting on it, which start no read of their own, and caches the facts.
func TestCheck_AReadOutlivesTheCallerThatStartedIt(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		release := make(chan struct{})
		var trace any
		reader := &scriptedReader{read: func(ctx context.Context, _ int, _ []string) (core.Catalog, error) {
			trace = ctx.Value(traceKey{})
			select {
			case <-release:
			case <-ctx.Done():
				ended := ctx.Err()
				return nil, ended
			}
			columns := itemsCatalog()
			return columns, nil
		}}
		items := checkedItems(t, reader)
		starting, cancel := context.WithCancel(context.WithValue(t.Context(), traceKey{}, "trace-1"))
		var started error
		var starter sync.WaitGroup
		starter.Go(func() { started = items.core.checked(starting) })
		synctest.Wait()
		waited := make([]error, 2)
		var waiters sync.WaitGroup
		for i := range waited {
			waiters.Go(func() { waited[i] = items.core.checked(t.Context()) })
		}
		synctest.Wait()
		cancel()
		starter.Wait()
		require.ErrorIs(t, started, context.Canceled, "the starter returns as its context ends, before the read does")
		close(release)
		waiters.Wait()
		for _, err := range waited {
			require.NoError(t, err)
		}
		assert.Equal(t, 1, reader.reads, "one query answers every waiter")
		assert.Equal(t, "trace-1", trace, "the read keeps the starter's values")
		require.NoError(t, items.core.checked(t.Context()))
		assert.Equal(t, 1, reader.reads, "the verdict is cached")
		assert.Equal(t, itemsCatalog(), items.core.provider.typing(), "the facts type the statements")
	})
}

// observedReader reads the catalog as a SQL provider does: its catalog
// stage a stage of the read's request, reported to the provider's
// observer, finding the tables heldCatalog holds.
type observedReader struct{}

func (observedReader) ReadCatalog(ctx context.Context, op backend.Request, tables []string) (backend.CatalogRead, error) {
	var read backend.CatalogRead
	err := op.Run(ctx, core.StageCatalog, func(context.Context) error {
		read = backend.CatalogRead{Columns: heldCatalog(tables...)}
		return nil
	})
	return read, err
}

// panicsAtCheck is an observer whose StageStart of the at-th stage of
// operation check waits for release, then panics with value.
type panicsAtCheck struct {
	at      int32
	release chan struct{}
	value   error
	starts  atomic.Int32
}

func (o *panicsAtCheck) StageStart(ctx context.Context, s core.Stage) context.Context {
	if s.Operation != core.OperationCheck {
		return ctx
	}
	n := o.starts.Add(1)
	if n == o.at {
		<-o.release
		panic(o.value)
	}
	return ctx
}

func (*panicsAtCheck) StageEnd(context.Context, core.Stage, core.StageEnd) {}

// A read that panics once the caller that started it has stopped waiting,
// with no other caller waiting, as an observer that panics as the read's
// stage starts does, ends as the read's error rather than a panic of its
// own goroutine, which would end the process: the next caller to claim the
// read returns its *CatalogPanicError, holding the panic's value, as a
// waiter would have. Nothing is cached, so the caller after that reads
// again. A resource's check and a lookup table's read alike.
func TestCheck_APanicNoCallerTakesReachesTheNextCaller(t *testing.T) {
	tests := []struct {
		name     string
		provider string
		dialect  filter.Dialect
		// at is the check stage the observer panics at: the resource's own
		// check is the first.
		at      int32
		request func(ctx context.Context, items *Resource[checkedItem]) error
	}{
		{"the resource's check", "postgres", filter.PostgresDialect{}, 1, func(ctx context.Context, items *Resource[checkedItem]) error {
			err := items.core.checked(ctx)
			return err
		}},
		{"a lookup table's read", "cockroachdb", filter.CockroachDialect{}, 2, func(ctx context.Context, items *Resource[checkedItem]) error {
			err := items.core.ready(ctx, lookingUp("grants"))
			return err
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				errObserverPanicked := errors.New("an observer that panics")
				observer := &panicsAtCheck{at: tt.at, release: make(chan struct{}), value: errObserverPanicked}
				items := checkedItemsIn(t, sqlexec.Config{Name: tt.provider, Dialect: tt.dialect, Catalog: observedReader{}, Observer: observer})
				if tt.at > 1 {
					require.NoError(t, items.core.ready(t.Context(), Scope{}))
				}
				starting, cancel := context.WithCancel(t.Context())
				var started error
				var starter sync.WaitGroup
				starter.Go(func() { started = tt.request(starting, items) })
				synctest.Wait()
				cancel()
				starter.Wait()
				require.ErrorIs(t, started, context.Canceled, "the starter returns as its context ends, before the read does")
				close(observer.release)
				// In the bubble Wait returns once the read's goroutine has
				// ended; a panic it raised would end the test binary.
				synctest.Wait()

				err := tt.request(t.Context(), items)
				var panicked *CatalogPanicError
				require.ErrorAs(t, err, &panicked)
				require.ErrorIs(t, err, ErrStagePanicked)
				require.ErrorIs(t, err, errObserverPanicked)
				assert.Equal(t, errObserverPanicked, panicked.Value)
				assert.Contains(t, panicked.Error(), "quarry: "+tt.provider+": reading the catalog: panicked: an observer that panics")
				assert.Equal(t, tt.at, observer.starts.Load(), "the caller takes the read's panic, starting no read")

				require.NoError(t, tt.request(t.Context(), items))
				assert.Equal(t, tt.at+1, observer.starts.Load(), "nothing was cached: the next caller reads again")
			})
		})
	}
}

// observerThatPanics panics with value as an observer's StageEnd that
// panics does, in a frame the read's stack names.
func observerThatPanics(value error) {
	panic(value)
}

// A read that panics, as an observer's panic in it does, panics the caller
// that started it and fails every other caller waiting on it as soon as it
// ends, all with one *CatalogPanicError holding the panic's value and the
// read's stack. It answers no check and types no statement, so the next
// caller reads again.
func TestCheck_APanickingReadReachesEveryWaiter(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		errObserverPanicked := errors.New("an observer that panics")
		release := make(chan struct{})
		reader := &scriptedReader{read: func(_ context.Context, n int, _ []string) (core.Catalog, error) {
			if n == 1 {
				<-release
				observerThatPanics(errObserverPanicked)
			}
			columns := itemsCatalog()
			return columns, nil
		}}
		items := checkedItems(t, reader)
		var raised any
		var starter sync.WaitGroup
		starter.Go(func() {
			defer func() { raised = recover() }()
			_ = items.core.checked(t.Context())
		})
		synctest.Wait()
		waited := make([]error, 2)
		var waiters sync.WaitGroup
		for i := range waited {
			waiters.Go(func() { waited[i] = items.core.checked(t.Context()) })
		}
		synctest.Wait()
		close(release)
		// In the bubble a caller left waiting on a read that never ends is
		// a deadlock synctest reports, so both Waits returning is every
		// caller returning.
		starter.Wait()
		waiters.Wait()

		panicked, ok := raised.(*CatalogPanicError)
		require.True(t, ok, "the starter panics with the read's *CatalogPanicError, got %#v", raised)
		assert.Equal(t, errObserverPanicked, panicked.Value)
		assert.Contains(t, string(panicked.Stack), "observerThatPanics", "the stack is the read's, where it panicked")
		assert.Contains(t, panicked.Error(), "quarry: postgres: reading the catalog: panicked: an observer that panics")
		for _, err := range waited {
			var got *CatalogPanicError
			require.ErrorAs(t, err, &got)
			assert.Same(t, panicked, got, "every waiter returns the read's one error")
			require.ErrorIs(t, err, ErrStagePanicked)
			require.ErrorIs(t, err, errObserverPanicked)
		}
		assert.Equal(t, 1, reader.reads, "the waiters start no read of their own")
		assert.Nil(t, items.core.check.verdict.Load(), "the panicked read answers no check")
		assert.Empty(t, items.core.provider.typing(), "the panicked read types no statement")

		require.NoError(t, items.core.checked(t.Context()))
		assert.Equal(t, 2, reader.reads, "nothing was cached: the next caller reads again")
		assert.Equal(t, itemsCatalog(), items.core.provider.typing())
	})
}

// A table declared again while a read covers it, as another binding over
// it declares it, is not answered by that read, which read its tables as
// they were: the caller reads again.
func TestCheck_ADeclarationDuringAReadIsReadAgain(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		release := make(chan struct{})
		reader := &scriptedReader{read: func(_ context.Context, n int, _ []string) (core.Catalog, error) {
			if n == 1 {
				<-release
			}
			columns := itemsCatalog()
			return columns, nil
		}}
		items := checkedItems(t, reader)
		var err error
		var wg sync.WaitGroup
		wg.Go(func() { err = items.core.checked(t.Context()) })
		synctest.Wait()
		items.core.declare(items.core.desc)
		close(release)
		wg.Wait()
		require.NoError(t, err)
		assert.Equal(t, 2, reader.reads)
	})
}

// A read that fails reaches every caller waiting on it, once each, and
// caches nothing.
func TestCheck_AFailedReadReachesEveryWaiter(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		lost := errors.New("connection lost")
		release := make(chan struct{})
		reader := &scriptedReader{read: func(_ context.Context, n int, _ []string) (core.Catalog, error) {
			if n == 1 {
				<-release
				return nil, lost
			}
			columns := itemsCatalog()
			return columns, nil
		}}
		items := checkedItems(t, reader)
		errs := make([]error, 3)
		var wg sync.WaitGroup
		for i := range errs {
			wg.Go(func() { errs[i] = items.core.checked(t.Context()) })
			synctest.Wait()
		}
		close(release)
		wg.Wait()
		for _, err := range errs {
			require.ErrorIs(t, err, lost)
		}
		assert.Equal(t, 1, reader.reads, "one read for every waiter")
		require.NoError(t, items.core.checked(t.Context()))
		assert.Equal(t, 2, reader.reads)
	})
}

// On CockroachDB, whose dialect types a lookup's comparisons by its table's
// catalog, a request reads the catalog of its policy's lookup tables no
// read has found before it compiles: one read of the tables no read is
// reading, under the starting caller's values but not its cancellation,
// which every caller needing one of them shares. A caller needing another
// table besides reads that one alone. The tables found are kept, so the
// next request reads nothing.
func TestCheck_ALookupTableIsReadOnDemandOnceAndKept(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		release := make(chan struct{})
		var trace any
		reader := &scriptedReader{read: func(ctx context.Context, n int, tables []string) (core.Catalog, error) {
			if n == 2 {
				trace = ctx.Value(traceKey{})
				select {
				case <-release:
				case <-ctx.Done():
					ended := ctx.Err()
					return nil, ended
				}
			}
			columns := heldCatalog(tables...)
			return columns, nil
		}}
		items := checkedItemsIn(t, sqlexec.Config{Name: "cockroachdb", Dialect: filter.CockroachDialect{}, Catalog: reader})
		require.NoError(t, items.core.ready(t.Context(), Scope{}))
		starting, cancel := context.WithCancel(context.WithValue(t.Context(), traceKey{}, "trace-1"))
		var started error
		var starter sync.WaitGroup
		starter.Go(func() { started = items.core.ready(starting, lookingUp("grants")) })
		synctest.Wait()
		waited := make([]error, 2)
		var waiters sync.WaitGroup
		for i := range waited {
			waiters.Go(func() { waited[i] = items.core.ready(t.Context(), lookingUp("roles", "grants")) })
		}
		synctest.Wait()
		cancel()
		starter.Wait()
		require.ErrorIs(t, started, context.Canceled, "the starter returns as its context ends, before the read does")
		require.EqualError(t, started, "quarry: items: awaiting the catalog of tables grants: context canceled")
		close(release)
		waiters.Wait()
		for _, err := range waited {
			require.NoError(t, err)
		}
		assert.Equal(t, [][]string{{"items"}, {"grants"}, {"roles"}}, reader.asked, "one read of each table no read had found")
		assert.Equal(t, "trace-1", trace, "the read keeps the starter's values")
		assert.Equal(t, heldCatalog("items", "grants", "roles"), items.core.provider.typing(), "the tables found type the statements")

		require.NoError(t, items.core.ready(t.Context(), lookingUp("grants", "roles")))
		assert.Equal(t, 3, reader.reads, "the tables found are kept")
		items.core.check.catalog.mu.Lock()
		flights := len(items.core.check.catalog.tableFlights)
		items.core.check.catalog.mu.Unlock()
		assert.Zero(t, flights, "no read is under way")
	})
}

// A lookup table the database lacks, and a read that fails, are not kept:
// the request fails with ErrTableNotFound or the read's failure, and the
// next one reads again. Check reads the tables it is given as a request
// reads a scope's, so a SQL builder, which does no I/O, can build over
// them.
func TestCheck_ALookupTableNotFoundIsReadAgain(t *testing.T) {
	lost := errors.New("connection lost")
	reader := &scriptedReader{read: func(_ context.Context, n int, tables []string) (core.Catalog, error) {
		if n == 2 {
			return nil, lost
		}
		columns := heldCatalog(tables...)
		return columns, nil
	}}
	items := checkedItemsIn(t, sqlexec.Config{Name: "cockroachdb", Dialect: filter.CockroachDialect{}, Catalog: reader})
	require.NoError(t, items.core.ready(t.Context(), Scope{}))

	err := items.core.ready(t.Context(), lookingUp("grants"))
	require.ErrorIs(t, err, lost)
	err = items.core.ready(t.Context(), lookingUp("grants"))
	require.NoError(t, err, "the failed read is read again")
	err = items.core.ready(t.Context(), lookingUp("absent", "grants"))
	require.ErrorIs(t, err, ErrTableNotFound)
	require.EqualError(t, err, "quarry: items: table absent: the database has no such table")
	err = items.core.ready(t.Context(), lookingUp("absent"))
	require.ErrorIs(t, err, ErrTableNotFound, "the table not found is read again")
	assert.Equal(t, [][]string{{"items"}, {"grants"}, {"grants"}, {"absent"}, {"absent"}}, reader.asked)

	err = items.core.provider.Check(t.Context(), "absent", "roles")
	require.ErrorIs(t, err, ErrTableNotFound)
	require.EqualError(t, err, "quarry: cockroachdb: table absent: the database has no such table")
	assert.Equal(t, heldCatalog("items", "grants", "roles"), items.core.provider.typing())
	require.NoError(t, items.core.provider.Check(t.Context(), "grants", "roles"))
	assert.Equal(t, 6, reader.reads, "Check reads only the tables no read has found")
}

// PostgreSQL's dialect types no comparison by the catalog, so a request
// reads no lookup table's.
func TestCheck_ALookupTableOnPostgreSQLIsNotRead(t *testing.T) {
	reader := &scriptedReader{read: func(_ context.Context, _ int, tables []string) (core.Catalog, error) {
		columns := heldCatalog(tables...)
		return columns, nil
	}}
	items := checkedItems(t, reader)
	require.NoError(t, items.core.ready(t.Context(), lookingUp("grants", "absent")))
	assert.Equal(t, [][]string{{"items"}}, reader.asked)
}

// ruleOwner is a row of the owners table, keyed by region and id; ruleKid
// a row of kids, each holding its owner's key, which it may leave NULL.
type ruleOwner struct {
	Region string `json:"region" db:"region"`
	ID     string `json:"id"     db:"id"`
}

type ruleKid struct {
	ID          string  `json:"id"           db:"id"`
	OwnerRegion *string `json:"owner_region" db:"owner_region"`
	OwnerID     *string `json:"owner_id"     db:"owner_id"`
}

// A has-many's OnDelete, declared or the default, holds to a foreign key
// of the related table that references the owner's columns from the
// relation's, paired in any order, whose ON DELETE carries it out:
// RESTRICT or NO ACTION for Restrict. Without one, or on a connection
// that enforces none, it is refused. Orphan holds where the connection
// enforces no such key. A reader that reads no constraints judges none.
func TestCheck_JudgesDeleteRules(t *testing.T) {
	owner := backend.ForeignKey{Name: "kids_owner", Columns: []string{"owner_id", "owner_region"}, Referenced: "owners", ReferencedColumns: []string{"id", "region"}}
	with := func(fk backend.ForeignKey, onDelete string) backend.ForeignKey {
		fk.OnDelete = onDelete
		return fk
	}
	otherColumns := backend.ForeignKey{Name: "kids_other", Columns: []string{"owner_id", "owner_region"}, Referenced: "owners", ReferencedColumns: []string{"region", "id"}, OnDelete: "CASCADE"}
	otherTable := with(owner, "CASCADE")
	otherTable.Referenced = "regions"
	refusal := func(declared, database string) string {
		msg := "quarry: owners: declares " + declared + ", which table kids does not hold: " + database
		return msg
	}
	for _, tt := range []struct {
		name       string
		rule       []RelationOption
		foreign    []backend.ForeignKey
		unenforced bool
		unread     bool
		want       string
	}{
		{name: "the default, RESTRICT", foreign: []backend.ForeignKey{with(owner, "RESTRICT")}},
		{name: "Restrict, NO ACTION", rule: []RelationOption{OnDelete(Restrict)}, foreign: []backend.ForeignKey{with(owner, "NO ACTION")}},
		{name: "Cascade, one of two that reference the owner", rule: []RelationOption{OnDelete(Cascade)}, foreign: []backend.ForeignKey{with(owner, "NO ACTION"), with(owner, "CASCADE")}},
		{name: "SetNull, SET NULL", rule: []RelationOption{OnDelete(SetNull)}, foreign: []backend.ForeignKey{with(owner, "SET NULL")}},
		{
			name: "SetNull, SET DEFAULT", rule: []RelationOption{OnDelete(SetNull)}, foreign: []backend.ForeignKey{with(owner, "SET DEFAULT")},
			want: refusal(`OnDelete(SetNull) of relation "kids"`, "its foreign key kids_owner (owner_id, owner_region) REFERENCES owners (id, region) ON DELETE SET DEFAULT"),
		},
		{
			name: "the default, CASCADE", foreign: []backend.ForeignKey{with(owner, "CASCADE")},
			want: refusal(`OnDelete(Restrict) of relation "kids" (the default)`, "its foreign key kids_owner (owner_id, owner_region) REFERENCES owners (id, region) ON DELETE CASCADE"),
		},
		{
			name: "a foreign key over other pairs, and one of another table", rule: []RelationOption{OnDelete(Cascade)}, foreign: []backend.ForeignKey{otherColumns, otherTable},
			want: refusal(`OnDelete(Cascade) of relation "kids"`, "no foreign key of its references owners (region, id) from (owner_region, owner_id); OnDelete(Orphan) declares a relation the schema enforces none of"),
		},
		{
			name: "the default, no foreign key",
			want: refusal(`OnDelete(Restrict) of relation "kids" (the default)`, "no foreign key of its references owners (region, id) from (owner_region, owner_id); OnDelete(Orphan) declares a relation the schema enforces none of"),
		},
		{
			name: "a declared rule on a connection that enforces no foreign key", rule: []RelationOption{OnDelete(Cascade)}, foreign: []backend.ForeignKey{with(owner, "CASCADE")}, unenforced: true,
			want: refusal(`OnDelete(Cascade) of relation "kids"`, "the connection enforces no foreign key (PRAGMA foreign_keys is off)"),
		},
		{
			name: "the default on a connection that enforces no foreign key", foreign: []backend.ForeignKey{with(owner, "RESTRICT")}, unenforced: true,
			want: refusal(`OnDelete(Restrict) of relation "kids" (the default)`, "the connection enforces no foreign key (PRAGMA foreign_keys is off)"),
		},
		{name: "Orphan, no foreign key", rule: []RelationOption{OnDelete(Orphan)}},
		{name: "Orphan, a foreign key of other pairs", rule: []RelationOption{OnDelete(Orphan)}, foreign: []backend.ForeignKey{otherColumns}},
		{name: "Orphan, a foreign key the connection does not enforce", rule: []RelationOption{OnDelete(Orphan)}, foreign: []backend.ForeignKey{with(owner, "NO ACTION")}, unenforced: true},
		{
			name: "Orphan, a foreign key that sets NULL", rule: []RelationOption{OnDelete(Orphan)}, foreign: []backend.ForeignKey{with(owner, "SET NULL")},
			want: refusal(`OnDelete(Orphan) of relation "kids"`, "its foreign key kids_owner (owner_id, owner_region) REFERENCES owners (id, region) ON DELETE SET NULL"),
		},
		{name: "a reader that reads no constraints", rule: []RelationOption{OnDelete(Cascade)}, unread: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			reader := &scriptedReader{unenforced: tt.unenforced, read: func(context.Context, int, []string) (core.Catalog, error) {
				held := core.Catalog{
					"owners": {"region": {Type: "text", Base: "text"}, "id": {Type: "text", Base: "text"}},
					"kids":   {"id": {Type: "text", Base: "text"}, "owner_region": {Type: "text", Base: "text"}, "owner_id": {Type: "text", Base: "text"}},
				}
				return held, nil
			}}
			if !tt.unread {
				reader.unique = map[string]backend.TableConstraints{
					"owners": {Unique: []backend.UniqueIndex{{Primary: true, Columns: []string{"region", "id"}}}},
					"kids":   {Unique: []backend.UniqueIndex{{Primary: true, Columns: []string{"id"}}}, Foreign: tt.foreign},
				}
			}
			p := newTestProvider(t, sqlexec.Config{Name: "postgres", Dialect: filter.PostgresDialect{}, Catalog: reader})
			owners, err := Define[ruleOwner]("owners", PrimaryKey("region", "id"))
			require.NoError(t, err)
			kids, err := Define[ruleKid]("kids")
			require.NoError(t, err)
			model, err := NewModel(Related(owners, "kids", HasMany(kids, []string{"owner_region", "owner_id"}, tt.rule...)))
			require.NoError(t, err)
			_, err = model.Bind(p)
			require.NoError(t, err)

			err = p.Check(t.Context())
			if tt.want == "" {
				require.NoError(t, err)
				return
			}
			require.EqualError(t, err, tt.want)
			declaration, ok := errors.AsType[*DeclarationError](err)
			require.True(t, ok, "%v", err)
			assert.Equal(t, "kids", declaration.Table)
		})
	}
}

// refOwner is a row of the owners table of a tenant; refKid a row of kids
// of a tenant, naming its owner, which it may leave NULL.
type refOwner struct {
	ID       string `json:"id"        db:"id"`
	TenantID string `json:"tenant_id" db:"tenant_id"`
}

type refKid struct {
	ID       string  `json:"id"        db:"id"`
	TenantID string  `json:"tenant_id" db:"tenant_id"`
	OwnerID  *string `json:"owner_id"  db:"owner_id"`
}

// A belongs-to is held by its table's foreign keys. An enforced one needs a
// key the connection enforces from its columns to the target's, which pairs
// the tenant columns too when both tables are tenant-scoped and the
// relation is not policy-scoped, so the schema refuses a row naming another
// tenant's row; without a has-many over its columns, whose OnDelete then
// judges it, the key restricts a delete. An Unenforced one needs none the
// connection enforces from its columns. A has-many accepts a key that pairs
// the tenant columns beside its own. A reader that reads no constraints
// judges none.
func TestCheck_JudgesReferences(t *testing.T) {
	tenanted := backend.ForeignKey{Name: "kids_owner", Columns: []string{"tenant_id", "owner_id"}, Referenced: "owners", ReferencedColumns: []string{"tenant_id", "id"}, OnDelete: "NO ACTION"}
	reversed := backend.ForeignKey{Name: "kids_owner", Columns: []string{"owner_id", "tenant_id"}, Referenced: "owners", ReferencedColumns: []string{"id", "tenant_id"}, OnDelete: "RESTRICT"}
	bare := backend.ForeignKey{Name: "kids_owner_id", Columns: []string{"owner_id"}, Referenced: "owners", ReferencedColumns: []string{"id"}, OnDelete: "NO ACTION"}
	cascading := tenanted
	cascading.OnDelete = "CASCADE"
	refusal := func(declared, database string) string {
		msg := "quarry: kids: declares " + declared + ", which table kids does not hold: " + database
		return msg
	}
	enforced := `BelongsTo(owners, "owner_id") of relation "owner"`
	unenforced := `BelongsTo(owners, "owner_id", Unenforced()) of relation "owner"`
	for _, tt := range []struct {
		name       string
		rel        []RelationOption
		inverse    []RelationOption
		foreign    []backend.ForeignKey
		unenforced bool
		unread     bool
		want       string
	}{
		{name: "enforced, the key of the tenant's rows", foreign: []backend.ForeignKey{tenanted}},
		{name: "enforced, the key with its pairs in another order", foreign: []backend.ForeignKey{reversed}},
		{
			name: "enforced, a key that does not pair the tenants", foreign: []backend.ForeignKey{bare},
			want: refusal(enforced, "no foreign key of it references owners (id, tenant_id) from (owner_id, tenant_id); its foreign key kids_owner_id (owner_id) REFERENCES owners (id) ON DELETE NO ACTION"),
		},
		{name: "enforced, no key", want: refusal(enforced, "no foreign key of it references owners (id, tenant_id) from (owner_id, tenant_id)")},
		{
			name: "enforced, a key that cascades with no has-many", foreign: []backend.ForeignKey{cascading},
			want: refusal(enforced, "its foreign key kids_owner (tenant_id, owner_id) REFERENCES owners (tenant_id, id) ON DELETE CASCADE; a delete of a row it names is restricted unless a has-many over its columns declares the OnDelete the key carries out"),
		},
		{name: "enforced, a key that cascades with a has-many that cascades", inverse: []RelationOption{OnDelete(Cascade)}, foreign: []backend.ForeignKey{cascading}},
		{name: "enforced, policy-scoped, a key of the column alone", rel: []RelationOption{PolicyScoped()}, foreign: []backend.ForeignKey{bare}},
		{
			name: "enforced, a connection that enforces no key", foreign: []backend.ForeignKey{tenanted}, unenforced: true,
			want: refusal(enforced, "the connection enforces no foreign key (PRAGMA foreign_keys is off)"),
		},
		{name: "Unenforced, no key", rel: []RelationOption{Unenforced()}},
		{name: "Unenforced, a key of another table", rel: []RelationOption{Unenforced()}, foreign: []backend.ForeignKey{{Name: "kids_region", Columns: []string{"owner_id"}, Referenced: "regions", ReferencedColumns: []string{"id"}}}},
		{
			name: "Unenforced, the key of the tenant's rows", rel: []RelationOption{Unenforced()}, foreign: []backend.ForeignKey{tenanted},
			want: refusal(unenforced, "its foreign key kids_owner (tenant_id, owner_id) REFERENCES owners (tenant_id, id) ON DELETE NO ACTION; Unenforced declares a relation the schema enforces no foreign key of"),
		},
		{
			name: "Unenforced, a key of the column alone", rel: []RelationOption{Unenforced()}, foreign: []backend.ForeignKey{bare},
			want: refusal(unenforced, "its foreign key kids_owner_id (owner_id) REFERENCES owners (id) ON DELETE NO ACTION; Unenforced declares a relation the schema enforces no foreign key of"),
		},
		{name: "Unenforced, a key the connection does not enforce", rel: []RelationOption{Unenforced()}, foreign: []backend.ForeignKey{tenanted}, unenforced: true},
		{name: "a reader that reads no constraints", unread: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			reader := &scriptedReader{unenforced: tt.unenforced, read: func(context.Context, int, []string) (core.Catalog, error) {
				held := core.Catalog{
					"owners": {"id": {Type: "text", Base: "text"}, "tenant_id": {Type: "text", Base: "text"}},
					"kids":   {"id": {Type: "text", Base: "text"}, "tenant_id": {Type: "text", Base: "text"}, "owner_id": {Type: "text", Base: "text"}},
				}
				return held, nil
			}}
			if !tt.unread {
				reader.unique = map[string]backend.TableConstraints{
					"owners": {Unique: []backend.UniqueIndex{{Primary: true, Columns: []string{"id"}}}},
					"kids":   {Unique: []backend.UniqueIndex{{Primary: true, Columns: []string{"id"}}}, Foreign: tt.foreign},
				}
			}
			p := newTestProvider(t, sqlexec.Config{Name: "postgres", Dialect: filter.PostgresDialect{}, Catalog: reader})
			owners, err := Define[refOwner]("owners", TenantColumn("tenant_id"))
			require.NoError(t, err)
			kids, err := Define[refKid]("kids", TenantColumn("tenant_id"))
			require.NoError(t, err)
			rels := []ModelRelation{Related(kids, "owner", BelongsTo(owners, "owner_id", tt.rel...))}
			if tt.inverse != nil {
				rels = append(rels, Related(owners, "kids", HasMany(kids, "owner_id", tt.inverse...)))
			}
			model, err := NewModel(rels...)
			require.NoError(t, err)
			_, err = model.Bind(p)
			require.NoError(t, err)

			err = p.Check(t.Context())
			if tt.want == "" {
				require.NoError(t, err)
				return
			}
			require.EqualError(t, err, tt.want)
			declaration, ok := errors.AsType[*DeclarationError](err)
			require.True(t, ok, "%v", err)
			assert.Equal(t, "kids", declaration.Table)
		})
	}
}

// uniqueChecked is a row of the items table whose resource declares unique
// constraints.
type uniqueChecked struct {
	ID   string `json:"id" db:"id"`
	SKU  string `json:"sku" db:"sku"`
	Name string `json:"name" db:"name"`
}

// A declared unique constraint is held by a unique index of the table over
// its columns, in any order, named as it is or unnamed, as SQLite names no
// clause's index; any other is refused, naming what the table holds. A
// reader that reads no constraints judges none.
func TestCheck_JudgesDeclaredUniques(t *testing.T) {
	sku := Unique("items_sku", "sku")
	skuName := Unique("items_sku_name", "sku", "name")
	refusal := func(declared, database string) string {
		msg := "quarry: items: declares " + declared + ", which table items does not hold: " + database
		return msg
	}
	for _, tt := range []struct {
		name     string
		declared []Option
		// indexes are the table's unique indexes; unread is a reader that
		// reads no constraints.
		indexes []backend.UniqueIndex
		unread  bool
		want    []string
	}{
		{
			name:     "a named index over its columns",
			declared: []Option{sku},
			indexes:  []backend.UniqueIndex{{Name: "items_sku", Columns: []string{"sku"}}},
		},
		{
			name:     "an unnamed index over its columns in another order",
			declared: []Option{skuName},
			indexes:  []backend.UniqueIndex{{Columns: []string{"name", "sku"}}},
		},
		{
			name:     "an index of another name",
			declared: []Option{sku},
			indexes:  []backend.UniqueIndex{{Name: "other", Columns: []string{"sku"}}, {Name: "items_pkey", Columns: []string{"id"}, Primary: true}},
			want:     []string{refusal(`Unique("items_sku", "sku")`, "no unique index of its holds it; it holds other (sku), items_pkey (id), the key")},
		},
		{
			name:     "its name over other columns",
			declared: []Option{sku},
			indexes:  []backend.UniqueIndex{{Name: "items_sku", Columns: []string{"sku", "name"}}},
			want:     []string{refusal(`Unique("items_sku", "sku")`, "its unique index items_sku is over (sku, name)")},
		},
		{
			name:     "a subset of its columns",
			declared: []Option{skuName},
			indexes:  []backend.UniqueIndex{{Columns: []string{"sku"}}},
			want:     []string{refusal(`Unique("items_sku_name", "sku", "name")`, "no unique index of its holds it; it holds (sku)")},
		},
		{
			name:     "no unique index",
			declared: []Option{sku},
			want:     []string{refusal(`Unique("items_sku", "sku")`, "it holds no unique index")},
		},
		{
			name:     "each refused",
			declared: []Option{sku, skuName},
			indexes:  []backend.UniqueIndex{{Name: "items_pkey", Columns: []string{"id"}, Primary: true}},
			want: []string{
				refusal(`Unique("items_sku", "sku")`, "no unique index of its holds it; it holds items_pkey (id), the key"),
				refusal(`Unique("items_sku_name", "sku", "name")`, "no unique index of its holds it; it holds items_pkey (id), the key"),
			},
		},
		{
			name:     "a reader that reads no constraints",
			declared: []Option{sku},
			unread:   true,
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			reader := &scriptedReader{read: func(context.Context, int, []string) (core.Catalog, error) {
				held := core.Catalog{"items": {
					"id":   {Type: "text", Base: "text"},
					"sku":  {Type: "text", Base: "text"},
					"name": {Type: "text", Base: "text"},
				}}
				return held, nil
			}}
			if !tt.unread {
				reader.unique = map[string]backend.TableConstraints{"items": {Unique: tt.indexes}}
			}
			p := newTestProvider(t, sqlexec.Config{Name: "postgres", Dialect: filter.PostgresDialect{}, Catalog: reader})
			// The cases list the indexes a declared constraint is judged by
			// alone, so most hold no key.
			_, err := New[uniqueChecked](p, "items", append(tt.declared, UnverifiedKey())...)
			require.NoError(t, err)

			err = p.Check(t.Context())
			if tt.want == nil {
				require.NoError(t, err)
				return
			}
			require.Error(t, err)
			assert.Equal(t, tt.want, strings.Split(err.Error(), "\n"))
			declaration, ok := errors.AsType[*DeclarationError](err)
			require.True(t, ok, "%v", err)
			assert.Equal(t, "items", declaration.Table)
		})
	}
}

// A refusal is the resource's verdict for its life: Check returns it, and
// so do every later Check and every request of the resource, none of which
// reads the catalog again. What a refusal says is the judging's
// (verdict_internal_test.go).
func TestCheck_ARefusalIsKeptForTheResourcesLife(t *testing.T) {
	text := core.CatalogColumn{Type: "text", Base: "text"}
	reader := &scriptedReader{
		read: func(context.Context, int, []string) (core.Catalog, error) {
			held := core.Catalog{"items": {"id": text, "sku": text, "name": text}}
			return held, nil
		},
		unique: map[string]backend.TableConstraints{"items": {}},
	}
	p := newTestProvider(t, sqlexec.Config{Name: "postgres", Dialect: filter.PostgresDialect{}, Catalog: reader})
	items, err := New[uniqueChecked](p, "items", UnverifiedKey(), Unique("items_sku", "sku"))
	require.NoError(t, err)
	want := `quarry: items: declares Unique("items_sku", "sku"), which table items does not hold: it holds no unique index`

	err = p.Check(t.Context())
	require.EqualError(t, err, want)
	_, ok := errors.AsType[*DeclarationError](err)
	assert.True(t, ok, "%v", err)
	err = p.Check(t.Context())
	require.EqualError(t, err, want)
	err = items.core.checked(t.Context())
	require.EqualError(t, err, want)
	assert.Equal(t, 1, reader.reads, "the refusal's read is the only one")
}
