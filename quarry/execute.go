package quarry

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/ashtonian/pkg/quarry/core"
	"github.com/ashtonian/pkg/quarry/filter"
	"github.com/ashtonian/pkg/quarry/internal/backend"
	"github.com/ashtonian/pkg/quarry/internal/sqlexec"
	"github.com/ashtonian/pkg/quarry/patch"
)

// A resource awaits its check against the database's catalog the first
// time it runs a request (checked), composes the request (composeList,
// composeUpdate, composeBatch) with the catalog that check read, which
// types its statements, hands it to its provider's executor with a sink
// (sink.go), and builds the result from the rows the sink scanned into T.
// Which statements run, in which order and round trips, is the
// executor's: the SQL providers' is internal/sqlexec.

// Provider is the provider the resource was built on (New).
func (a *resourceAPI) Provider() *Provider { return a.core.provider }

// In is r scoped to tx: its reads (Get, GetPartial, GetMany, List,
// ListPartial, Facets, Count, Exists, QueryStatement) and writes (Create,
// Update, UpdateBatch, Replace, Delete, Restore) run in tx, so several
// operations, on several resources, commit or roll back together, with the
// application's own SQL in the same transaction (quarrysql.Tx,
// quarrypgx.Tx; docs/sqlc.md). A write in tx runs under a savepoint: one
// that fails leaves tx as it was and usable, but for an ErrSerialization on
// CockroachDB once tx has read or written, when the database has aborted
// tx whole and refused the rollback to the savepoint, which the error
// joins: roll tx back (quarrycrdb). The scoped resource is a view
// (as WithPaths is), a value for the transaction's life: it parses and
// builds as r does, declares no relation and is no relation's target. A
// transaction another provider began (Provider.Begin), or a wrapped one of
// another kind of provider, is ErrProviderMismatch; a wrapped transaction
// of the right kind must be on r's database, which its driver cannot tell.
func (r *Resource[T]) In(tx *Tx) (*Resource[T], error) {
	scoped, err := r.core.in(tx)
	if err != nil {
		return nil, err
	}
	resource := &Resource[T]{resourceAPI: resourceAPI{core: scoped}, applier: r.applier}
	return resource, nil
}

// in is the view of r scoped to tx (In).
func (r *resourceCore) in(tx *Tx) (*resourceCore, error) {
	err := r.joins(tx)
	if err != nil {
		return nil, err
	}
	exec := r.provider.db.Join(tx.tx)
	scoped := new(resourceCore)
	*scoped = *r
	scoped.exec, scoped.reads, scoped.view, scoped.inTx = exec, exec, true, true
	return scoped, nil
}

// joins refuses a transaction the resource cannot run in (In).
func (r *resourceCore) joins(tx *Tx) error {
	if tx == nil {
		err := fmt.Errorf("quarry: %s: nil transaction", r.table)
		return err
	}
	if tx.provider != r.provider.name {
		err := fmt.Errorf("quarry: %s: %s transaction for a resource on %s: %w", r.table, tx.provider, r.provider.name, ErrProviderMismatch)
		return err
	}
	if tx.began != nil && tx.began != r.provider {
		err := fmt.Errorf("quarry: %s: transaction another %s provider began: %w", r.table, tx.provider, ErrProviderMismatch)
		return err
	}
	return nil
}

// An option names the reads it applies to by the interfaces it
// implements, as a write's does (WriteOption).
type (
	// ListOption configures a list: List and ListPartial.
	ListOption interface{ applyList(*listConfig) }
	// GetOption configures a get: Get, GetPartial and GetMany.
	GetOption interface{ applyGet(*getConfig) }
	// CountOption configures a count: Count and BuildCount.
	CountOption interface{ applyCount(*countConfig) }
	// ExistsOption configures an existence check: Exists.
	ExistsOption interface{ applyExists(*listConfig) }
	// TotalOption configures a total: a list's and a count's.
	TotalOption interface {
		ListOption
		CountOption
	}
	// ReadOption configures every read: a list, a get, a count and an
	// existence check.
	ReadOption interface {
		ListOption
		GetOption
		CountOption
		ExistsOption
	}
)

type listConfig struct {
	snapshot bool
	primary  bool
	// exactBelow is ExactBelow's threshold, nil for the resource's.
	exactBelow *int64
}

// totalOption is an option of a total, a list's or a count's.
type totalOption func(*listConfig)

func (o totalOption) applyList(c *listConfig)   { o(c) }
func (o totalOption) applyCount(c *countConfig) { o(&c.listConfig) }

// ExactBelow counts this list's or count's estimated total exactly below
// an estimate of n, in place of the resource's EstimateThreshold: a
// server's own choice for one read, such as a larger threshold for a
// report that must be near the truth. It never comes from a request. An n
// of 0 or less answers every estimated total with the estimate.
func ExactBelow(n int64) TotalOption {
	exactBelow := totalOption(func(c *listConfig) { c.exactBelow = &n })
	return exactBelow
}

// getConfig is what a get's options set: a get reads as a list does,
// and may lock the rows it reads (ForUpdate).
type getConfig struct {
	listConfig
	lock bool
	// keys are the relations IncludeKeys names, each with its per-row cap.
	keys map[string]int
}

// getOption is an option of a get alone.
type getOption func(*getConfig)

func (o getOption) applyGet(c *getConfig) { o(c) }

// ForUpdate locks the rows a get reads until the transaction the resource
// runs in ends (In), so no other transaction writes them before this one
// does: a read-modify-write reads the row with ForUpdate, decides, and
// writes in the same transaction (Provider.Transact). PostgreSQL and
// CockroachDB take the lock with SELECT … FOR UPDATE on the resource's rows
// alone, not its includes' or expansions'; SQLite's writer transaction
// already holds every other writer off. A get outside
// a transaction, whose lock would end with its statement, is
// ErrNoTransaction before anything runs.
func ForUpdate() GetOption {
	forUpdate := getOption(func(c *getConfig) { c.lock = true })
	return forUpdate
}

// IncludeKeys reads, beside what the request includes, the related keys
// of each named relation the scope may relate, at most limit a row, as an
// include reads them: Row.Relations holds them and Row.Truncated names a
// relation cut at limit. A relation the request includes too is read once,
// at the larger cap; one it expands is read as the expansion reads it, at
// its ExpandLimit. It is for the server's own reads of a row's state, such
// as an ETag a tagger names from its memberships (quarry/exchange/rowtag),
// and reads past the request's include caps, so limit bounds what one row
// costs. It reads a relation clients may not include (Includable) as well.
// A limit below 1, or a relation CheckIncludeKeys refuses, is an error
// before anything is read.
func IncludeKeys(limit int, relations ...string) GetOption {
	includeKeys := getOption(func(c *getConfig) {
		if c.keys == nil {
			c.keys = make(map[string]int, len(relations))
		}
		for _, name := range relations {
			c.keys[name] = limit
		}
	})
	return includeKeys
}

// readOption is an option of every read.
type readOption func(*listConfig)

func (o readOption) applyList(c *listConfig)   { o(c) }
func (o readOption) applyGet(c *getConfig)     { o(&c.listConfig) }
func (o readOption) applyCount(c *countConfig) { o(&c.listConfig) }
func (o readOption) applyExists(c *listConfig) { o(c) }

// OneSnapshot reads the page, its total, its facets and its includes from
// one snapshot of the database, so they describe the same rows whatever
// commits while the list reads; a get, its rows, their includes and their
// expansions; a count, its estimate and the count that may follow it.
// Outside a transaction a provider reads on one connection in a read-only
// transaction of its own: on PostgreSQL REPEATABLE READ READ
// ONLY, its BEGIN and COMMIT sent in the round trips the list takes anyway
// (an empty page that asks for includes takes one more, for the COMMIT); on
// SQLite a deferred read transaction, which takes no write lock. In a
// transaction the resource runs in (In) the read is there when the
// transaction holds one snapshot for its life — any SQLite transaction, a
// PostgreSQL one at REPEATABLE READ or SERIALIZABLE — and is refused with
// ErrSnapshotIsolation otherwise.
func OneSnapshot() ReadOption {
	oneSnapshot := readOption(func(c *listConfig) { c.snapshot = true })
	return oneSnapshot
}

// Primary reads a list, its facets, a get, a count or an existence check
// on the provider's writer, not the reader handle it was opened with
// (quarrysql.Reader, quarrypgx.Reader, quarrycrdb.Reader): a read that
// must see the caller's own last write, which a replica may not have
// applied yet. A read in a transaction (In), or on a provider without a
// reader, is the writer's already.
func Primary() ReadOption {
	primary := readOption(func(c *listConfig) { c.primary = true })
	return primary
}

// listOptions applies opts to the composed list and returns the executor
// it reads on.
func (r *resourceCore) listOptions(list *backend.ListRequest, opts []ListOption) sqlexec.Executor {
	var cfg listConfig
	for _, opt := range opts {
		opt.applyList(&cfg)
	}
	reads := r.listReads(list, cfg)
	return reads
}

// listReads applies cfg, a list's or a count's options, to the composed
// list and returns the executor it reads on.
func (r *resourceCore) listReads(list *backend.ListRequest, cfg listConfig) sqlexec.Executor {
	list.Snapshot = cfg.snapshot
	if cfg.exactBelow != nil {
		list.EstimateThreshold = *cfg.exactBelow
	}
	reads := r.readsOn(cfg)
	return reads
}

// getOptions applies opts to the list a get composed (applyGetConfig),
// refusing a lock (ForUpdate) outside a transaction, and returns the
// executor it reads on.
func (r *resourceCore) getOptions(list *backend.ListRequest, opts []GetOption) (sqlexec.Executor, error) {
	cfg := getConfigOf(opts)
	if cfg.lock && !r.inTx {
		err := fmt.Errorf("quarry: %s: ForUpdate: %w", r.table, ErrNoTransaction)
		return sqlexec.Executor{}, err
	}
	err := r.applyGetConfig(list, cfg)
	if err != nil {
		return sqlexec.Executor{}, err
	}
	reads := r.readsOn(cfg.listConfig)
	return reads, nil
}

// getConfigOf is what opts, a get's options, set.
func getConfigOf(opts []GetOption) getConfig {
	var cfg getConfig
	for _, opt := range opts {
		opt.applyGet(&cfg)
	}
	return cfg
}

// applyGetConfig applies cfg to the list a get composed: its snapshot, its
// lock (ForUpdate) and the relations IncludeKeys reads.
func (r *resourceCore) applyGetConfig(list *backend.ListRequest, cfg getConfig) error {
	list.Snapshot, list.Lock = cfg.snapshot, cfg.lock
	err := r.includeKeys(list, cfg.keys)
	return err
}

// CheckIncludeKeys reports whether IncludeKeys reads the related keys of
// each of relations: a has-many or many-to-many of the resource whose
// rows it correlates on its key, the key an include groups related keys
// by. A belongs-to has no include: its related key is the row's own
// foreign key.
func (a *resourceAPI) CheckIncludeKeys(relations ...string) error {
	err := a.core.checkIncludeKeys(relations)
	return err
}

// checkIncludeKeys is CheckIncludeKeys.
func (r *resourceCore) checkIncludeKeys(relations []string) error {
	for _, name := range relations {
		field, ok := r.filterSchema.Fields[name]
		if !ok || field.Relation == nil {
			err := fmt.Errorf("quarry: %s: IncludeKeys: %q is no relation of the resource", r.table, name)
			return err
		}
		if field.Relation.Kind == core.BelongsTo {
			err := fmt.Errorf("quarry: %s: IncludeKeys: %q is a belongs-to, whose related key is the row's own foreign key", r.table, name)
			return err
		}
		owner := field.Relation.OwnerColumns()
		if !slices.Equal(owner, r.pk) {
			err := fmt.Errorf("quarry: %s: IncludeKeys: %q correlates on %s, and an include groups related keys by the owner's key (%s)",
				r.table, name, strings.Join(owner, ", "), strings.Join(r.pk, ", "))
			return err
		}
	}
	return nil
}

// includeKeys adds the relations IncludeKeys named to list's includes,
// each at its cap or the include's own, whichever is larger; a relation
// list expands keeps the expansion's keys.
func (r *resourceCore) includeKeys(list *backend.ListRequest, keys map[string]int) error {
	for _, name := range slices.Sorted(maps.Keys(keys)) {
		limit := keys[name]
		err := r.checkIncludeKeys([]string{name})
		if err != nil {
			return err
		}
		if limit < 1 {
			err = fmt.Errorf("quarry: %s: IncludeKeys: %q: limit %d: must be at least 1", r.table, name, limit)
			return err
		}
		expanded := slices.ContainsFunc(list.Expand, func(e backend.Expansion) bool {
			ok := e.Relation.ExternalName == name
			return ok
		})
		if expanded {
			continue
		}
		// A relation the request includes too is read once, at the larger
		// of the two caps; any other at IncludeKeys' own.
		capped := limit
		if slices.Contains(list.Include, name) {
			capped = max(limit, list.IncludeLimit(name))
		} else {
			list.Include = append(list.Include, name)
		}
		if capped == filter.DefaultMaxIncludePerRelation {
			continue
		}
		if list.IncludeLimits == nil {
			list.IncludeLimits = make(map[string]int)
		}
		list.IncludeLimits[name] = capped
	}
	return nil
}

// readsOn is the executor a read cfg configures runs on: the writer's
// when it asks for it (Primary), the resource's reads otherwise.
func (r *resourceCore) readsOn(cfg listConfig) sqlexec.Executor {
	if cfg.primary {
		return r.exec
	}
	return r.reads
}

// List composes req under scope s, as BuildList does, and reads the page on
// the provider's database: its rows, its total when the request asks for
// it, its facet counts, and the related keys of its rows for each relation
// it includes. An estimated total is the planner's estimate, flagged
// PageInfo.TotalCountEstimated, on PostgreSQL at or above the resource's
// EstimateThreshold (ExactBelow), and a count otherwise. On a SQL
// provider the page, count and facet statements are
// sent together, and the includes, which need the page's keys, after them.
// Each statement runs in its own snapshot unless the list asks for one
// (OneSnapshot) or the resource runs in a transaction that holds one (In,
// on PostgreSQL at REPEATABLE READ or stricter): ask for one when the total,
// facets and includes must describe exactly the page's rows under
// concurrent writes. Outside a transaction it reads on the provider's
// reader when it was opened with one, unless the list asks for the writer
// (Primary).
func (r *Resource[T]) List(ctx context.Context, req *ListRequest, s Scope, opts ...ListOption) (*filter.Page[T], error) {
	read, _, err := r.core.listRows(ctx, req, s, opts, false)
	if err != nil {
		return nil, err
	}
	page := typedPage[T](read)
	return page, nil
}

// ListPartial reads the page as List does under the request's field mask
// (ListRequest.Fields), and selects only the columns its items need: the
// columns of the fields the mask names, and the ones the page reads its
// cursors and includes from, its key and its sort's columns. Each item
// says which fields it carries (Partial) and encodes as those alone: its
// item's JSON narrowed to the mask's members (ListRequest.FieldMembers).
// Without a mask it reads every
// column, and each item carries every field.
func (r *Resource[T]) ListPartial(ctx context.Context, req *ListRequest, s Scope, opts ...ListOption) (*filter.Page[Partial[T]], error) {
	read, mask, err := r.core.listRows(ctx, req, s, opts, true)
	if err != nil {
		return nil, err
	}
	page := typedPage[T](read)
	partial := partialPage(page, mask)
	return partial, nil
}

// listRows reads the page of req under s as List does, or, when partial,
// as ListPartial does under the request's field mask, which it returns.
func (r *resourceCore) listRows(ctx context.Context, req *ListRequest, s Scope, opts []ListOption, partial bool) (rowsPage, *fieldMask, error) {
	err := r.ready(ctx, s)
	if err != nil {
		return rowsPage{}, nil, err
	}
	list, err := r.composeList(req, s)
	if err != nil {
		return rowsPage{}, nil, err
	}
	reads := r.listOptions(&list, opts)
	var mask *fieldMask
	if partial && req != nil && len(req.fields) > 0 {
		mask = newFieldMask(req.fields, req.members)
		list.Columns = r.maskColumns(req.fields, list.List.Plan())
	}
	page, err := r.list(ctx, reads, list, req.expansions())
	if err != nil {
		return rowsPage{}, nil, err
	}
	return page, mask, nil
}

// list runs the composed list, which expands expand, on reads and builds
// its page, once each resource it expands is checked (checked), as the
// resource itself is before it composes the list: an expansion reads and
// orders the target's rows.
func (r *resourceCore) list(ctx context.Context, reads sqlexec.Executor, list backend.ListRequest, expand []listExpansion) (rowsPage, error) {
	for _, e := range expand {
		err := e.exp.target.checkedOn(ctx, r.exec)
		if err != nil {
			return rowsPage{}, err
		}
	}
	sink := &listSink{r: r, list: list, expand: expand}
	err := reads.List(ctx, list, sink)
	if err != nil {
		return rowsPage{}, err
	}
	page, err := sink.result()
	return page, err
}

// Facets composes a facets request (ParseFacets) under scope s, as
// BuildFacets does, and counts the rows it matches by each facet it names;
// nil when it names none. It takes a list's options and reads where a list
// would: outside a transaction on the provider's reader when it was opened
// with one, unless it asks for the writer (Primary), so a count that must
// see the caller's own last write sees it. Its counts are one statement,
// which reads one snapshot whatever OneSnapshot asks, and carry no total
// for ExactBelow to count.
func (a *resourceAPI) Facets(ctx context.Context, req *ListRequest, s Scope, opts ...ListOption) (map[string][]filter.FacetBucket, error) {
	r := a.core
	err := r.ready(ctx, s)
	if err != nil {
		return nil, err
	}
	list, err := r.composeList(req, s)
	if err != nil {
		return nil, err
	}
	reads := r.listOptions(&list, opts)
	results, err := reads.Facets(ctx, list)
	if err != nil {
		return nil, err
	}
	facets := filter.FacetMap(results)
	return facets, nil
}

// QueryStatement runs st, a statement of the application's own over the
// resource's table that selects Columns, in the provider's dialect, and
// returns its rows scanned through the row contract (RowScanner). A row
// that fails to scan yields no rows at all.
func (r *Resource[T]) QueryStatement(ctx context.Context, st Statement) ([]T, error) {
	rows, err := r.core.queryStatement(ctx, st)
	if err != nil {
		return nil, err
	}
	items := typedRows[T](rows)
	return items, nil
}

// queryStatement is QueryStatement's rows.
func (r *resourceCore) queryStatement(ctx context.Context, st Statement) (rowSlice, error) {
	err := r.checked(ctx)
	if err != nil {
		return rowSlice{}, err
	}
	sink := &querySink{r: r}
	err = r.exec.Query(ctx, backend.QueryRequest{Resource: r.desc, SQL: st.SQL, Args: st.Args}, sink)
	if err != nil {
		return rowSlice{}, err
	}
	return sink.rows, nil
}

// Update composes p for target under scope s, as BuildUpdate does, applies
// it, and reports the target rows as the update left them: split into the
// rows whose columns it wrote and the rows it left, with how many junction
// rows its membership changes touched. Neither split holding a row means
// the target is not found.
//
// The update runs in one transaction, or under a savepoint of the one the
// resource is scoped to (In), settled only once every row has scanned: an
// error means nothing it wrote is kept, unless errors.Is(err,
// ErrCommitUnknown). On a SQL provider its statements run in order.
// Current goes first when the plan has it (SkipUnchanged, Judge, or a patch
// of document members), locking every target; then Conflict, whose row fails
// the update before anything is written (E2077); then Lock, which takes a
// multi-row target's rows in key order; then, with Judge, the application's
// function over the target rows; then Owner. A ByFilter target
// that matches more rows than its MaxRows (Limits) fails the update with
// ErrTooManyRows, and nothing is written; a target naming more keys than
// MaxRows is refused before anything runs. A patch that changes relation
// memberships changes them for the keys of the rows Owner returned
// (changed, then unchanged), never the requested keys, then, for a resource
// with computed columns (ReadExpr), reads those rows again, so a column
// over a relation's pairs reads them as the update left them.
func (r *Resource[T]) Update(ctx context.Context, p patch.Input, target Target, s Scope, opts ...UpdateOption) (UpdateResult[T], error) {
	updated, err := r.core.update(ctx, p, target, s, opts)
	if err != nil {
		return UpdateResult[T]{}, err
	}
	res := typedUpdate[T](updated)
	return res, nil
}

// update is Update's result.
func (r *resourceCore) update(ctx context.Context, p patch.Input, target Target, s Scope, opts []UpdateOption) (rowsUpdate, error) {
	err := r.ready(ctx, s)
	if err != nil {
		return rowsUpdate{}, err
	}
	cfg := newUpdateConfig(opts)
	now := r.cfg.Now()
	req, err := r.composeUpdate(p, target, s, cfg, now)
	if err != nil {
		return rowsUpdate{}, err
	}
	sink := &updateSink{r: r, keys: len(req.Keys), judge: r.judging(ctx, cfg, req.Options, onePatch(req.Patch))}
	err = r.exec.Update(ctx, req, sink)
	if err != nil {
		err = refusedBy(err)
		return rowsUpdate{}, err
	}
	updated := sink.result()
	return updated, nil
}

// UpdateBatch composes rows under scope s within the call's limits
// (WithLimits, over the resource's WriteLimits), as BuildUpdateBatch does,
// and applies them in one transaction, held as Update holds its own. On a SQL provider every chunk's Current goes first,
// locking its targets in key order, and each chunk's rows must be exactly
// its keys (ErrUpdateBatchTargets otherwise, and nothing is written); then, with
// Judge, the application's function over every chunk's rows; every Owner
// then goes. The result holds as Changed the rows the owners wrote,
// chunk by chunk, and as Unchanged the locked rows a SkipUnchanged owner
// left as they were.
func (r *Resource[T]) UpdateBatch(ctx context.Context, rows []RowUpdate, s Scope, opts ...UpdateOption) (UpdateResult[T], error) {
	updated, err := r.core.updateBatch(ctx, rows, s, opts)
	if err != nil {
		return UpdateResult[T]{}, err
	}
	res := typedUpdate[T](updated)
	return res, nil
}

// updateBatch is UpdateBatch's result.
func (r *resourceCore) updateBatch(ctx context.Context, rows []RowUpdate, s Scope, opts []UpdateOption) (rowsUpdate, error) {
	err := r.ready(ctx, s)
	if err != nil {
		return rowsUpdate{}, err
	}
	cfg := newUpdateConfig(opts)
	req, err := r.composeBatch(rows, s, cfg)
	if err != nil {
		return rowsUpdate{}, err
	}
	judge, err := r.batchJudging(ctx, cfg, req)
	if err != nil {
		return rowsUpdate{}, err
	}
	sink := &batchSink{r: r, judge: judge}
	err = r.exec.UpdateBatch(ctx, req, sink)
	if err != nil {
		err = refusedBy(err)
		return rowsUpdate{}, err
	}
	return sink.res, nil
}

// scanRows scans rows, a result's over Columns, through the row contract.
func (r *resourceCore) scanRows(rows backend.Rows) (rowSlice, error) {
	scanned, err := r.scanRowsOver(rows, nil, 0)
	return scanned, err
}

// scanRowsOver scans rows, a result's over columns, a subsequence of the
// columns the resource reads, or over every one when columns is nil. A
// provider that reports which of the result's columns are documents
// (backend.Rows.Documents) does so once the first row is read; they decode
// as stored documents, so their rules, and the scan every row reuses, are
// built then. Each row is scanned in place, into the result's next element.
//
// capacity is the rows the result is allocated for when its first row
// arrives: no more than the caller knows the result can hold, so a result
// that holds them never grows, and one that holds more grows as append
// grows it. An empty result allocates nothing. The result is allocated at
// its full length, every row zero, and cut to the rows scanned once they
// are read, so a row costs one reflect.Value.Index rather than the
// appends of a slice held in reflect.
func (r *resourceCore) scanRowsOver(rows backend.Rows, columns []string, capacity int) (rowSlice, error) {
	var (
		out     rowSlice
		scan    *rowScan
		scanned int
	)
	for rows.Next() {
		if scan == nil {
			rules, err := r.rulesFor(columns, rows.Documents(r.textDocuments))
			if err != nil {
				return rowSlice{}, err
			}
			scan = newRowScan(rules)
			out = newRowSlice(r.rowsType, capacity, capacity)
			out.rules = rules
		}
		allocated := out.len()
		if scanned == allocated {
			out.extend()
		}
		item := out.at(scanned)
		err := scan.row(item, rows.Scan)
		if err != nil {
			return rowSlice{}, err
		}
		scanned++
	}
	err := rows.Err()
	if err != nil {
		return rowSlice{}, err
	}
	out.truncate(scanned)
	return out, nil
}

// rulesFor are the scan rules for a result over columns (every column the
// resource reads when nil) whose documents columns the database reports as
// JSON documents: the resource's own for every column and no such report,
// where the catalog declares none of its scannedLists a native array.
// Its errors, as a scan's, are a statement's, which name the table.
func (r *resourceCore) rulesFor(columns, documents []string) (*rowRules, error) {
	arrays := slices.ContainsFunc(r.scannedLists, r.nativeArray)
	if columns == nil && len(documents) == 0 && !arrays {
		rulesFor := &r.scanRules
		return rulesFor, nil
	}
	if columns == nil {
		columns = r.read
	}
	rules, err := r.rowRulesOver(columns, ScanJSON(documents...))
	if err != nil {
		return nil, err
	}
	rulesFor := &rules
	return rulesFor, nil
}

// lockedKeys scans rows, a write's Lock's, which hold the key columns
// alone in key order, as the keys of the rows it locked, normalized as the
// statements bound to them bind them (normalizedKeys).
func (r *resourceCore) lockedKeys(rows backend.Rows) ([]core.Key, error) {
	items, err := r.scanRowsOver(rows, r.pk, 0)
	if err != nil {
		return nil, err
	}
	keys, err := r.normalizedKeys(items)
	return keys, err
}

// normalizedKeys are the rows' keys, in the rows' order, normalized
// (ownerKeys) as statements over the rows bind them; a row without a key
// is refused (storedKey).
func (r *resourceCore) normalizedKeys(items rowSlice) ([]core.Key, error) {
	keys := make([]Key, items.len())
	for i := range items.len() {
		k, err := r.storedKey(items.at(i))
		if err != nil {
			return nil, err
		}
		keys[i] = k
	}
	normalized, err := r.ownerKeys(keys)
	return normalized, err
}

// keys are the rows' keys (Key), in the rows' order.
func (r *resourceCore) keys(items rowSlice) ([]Key, error) {
	keys := make([]Key, items.len())
	for i := range items.len() {
		k, err := r.keyOf(items.at(i))
		if err != nil {
			return nil, err
		}
		keys[i] = k
	}
	return keys, nil
}

// ownsPlan refuses a list plan r did not build (ownsRead).
func (r *resourceCore) ownsPlan(plan *ListPlan) error {
	_, err := r.ownsRead(plan)
	return err
}

// ownsRead refuses a read plan r did not build: its keyset and includes
// name another table's columns. It returns the composed read the plan
// compiled, its includes the plan's Include.
func (r *resourceCore) ownsRead(plan ReadPlan) (backend.ListRequest, error) {
	if plan == nil {
		err := fmt.Errorf("quarry: %s: nil plan", r.table)
		return backend.ListRequest{}, err
	}
	read := plan.read()
	if !read.built {
		err := fmt.Errorf("quarry: %s: nil %s plan", r.table, read.kind)
		return backend.ListRequest{}, err
	}
	if read.table != r.table {
		err := fmt.Errorf("quarry: %s: %s plan built for %q", r.table, read.kind, read.table)
		return backend.ListRequest{}, err
	}
	return read.request, nil
}
