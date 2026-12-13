package quarry

import (
	"context"
	"fmt"
	"maps"
	"slices"

	"github.com/ashtonian/pkg/quarry/core"
	"github.com/ashtonian/pkg/quarry/filter"
	"github.com/ashtonian/pkg/quarry/internal/backend"
	"github.com/ashtonian/pkg/quarry/internal/sqlplan"
	"github.com/ashtonian/pkg/quarry/patch"
)

// deleteOption is an option only a delete takes.
type deleteOption func(*deleteConfig)

func (o deleteOption) applyDelete(c *deleteConfig) { o(c) }

// Hard deletes the target's rows on a resource with a deleted column,
// whose delete otherwise soft-deletes them. Under Scope.IncludeDeleted it
// also purges the soft-deleted rows the target names. It writes no column,
// so it takes no Stamp or StampSQL.
func Hard() DeleteOption {
	hard := deleteOption(func(c *deleteConfig) { c.hard = true })
	return hard
}

// RequireAll refuses a delete of keys one of which names no row the scope
// reaches: ErrNotFound, and nothing is deleted. A filter target names no
// key, so it is never refused.
func RequireAll() DeleteOption {
	requireAll := deleteOption(func(c *deleteConfig) { c.requireAll = true })
	return requireAll
}

// newDeleteConfig is opts applied in order.
func newDeleteConfig(opts []DeleteOption) deleteConfig {
	var cfg deleteConfig
	for _, opt := range opts {
		opt.applyDelete(&cfg)
	}
	return cfg
}

// DeleteResult is what Delete reports.
type DeleteResult[T any] struct {
	// Deleted are the rows the delete removed: a soft delete's as it left
	// them, the deleted column and UpdatedAt stamped and the version
	// counted; a hard delete's as they stood. Emit a per-row event for
	// these.
	Deleted []T
	// Missing are the keys of a key target, as given and each once, that
	// name no row the scope reaches: another tenant's, one the policy
	// refuses, one a soft delete finds deleted already, or none. A filter
	// target names no key, so none is missing.
	Missing []Key
	// RelationRows is how many pairs a hard delete removed.
	RelationRows int64
}

// DeletePlan is a delete compiled for its resource's provider
// (BuildDelete): a soft delete's update, or a hard delete's statements,
// which Delete runs in one transaction.
type DeletePlan struct {
	// Soft is the update a soft delete runs: the deleted column and
	// UpdatedAt stamped, the version counted. Nil for a hard delete.
	Soft *UpdatePlan
	// Lock, set for a hard delete of a filter target, or of several rows
	// or of rows with pairs on a dialect with row locks, locks the target's
	// rows, in key order on such a dialect, and returns their key columns
	// in key order, at most MaxRows+1 rows of a filter target's: a caller
	// that runs the plan refuses the delete when it reads more, before
	// anything is deleted. Pairs and Owner are rendered for the keys it
	// returned and reach no other row, as an update's statements reach
	// the rows its first statement locked (UpdatePlan).
	Lock *Statement
	// MaxRows is the most rows a ByFilter target may hold (Limits), zero
	// for a target of keys.
	MaxRows int

	compiled  *sqlplan.Delete
	table     string
	ownerKeys func([]Key) ([]core.Key, error)
}

// Pairs remove the pairs of the rows Owner deletes, a statement per
// Writable many-to-many relation, each counted into RelationRows; they run
// before Owner. locked are the keys (Key) of the rows Lock returned, when
// the plan has it; nil when it returned none, as the delete then removes
// nothing. A plan without Lock takes no keys and refuses them.
func (p *DeletePlan) Pairs(locked []Key) ([]Statement, error) {
	if p.compiled == nil {
		return nil, nil
	}
	var out []Statement
	for _, pairs := range p.compiled.Pairs {
		stmt, err := boundStatement(pairs, locked, p.ownerKeys)
		if err != nil || stmt == nil {
			return nil, err
		}
		out = append(out, *stmt)
	}
	return out, nil
}

// Owner deletes the target's rows, RETURNING the resource's Columns as
// they stood; a hard delete that removes pairs deletes only the rows that
// hold none once Pairs ran. locked are as Pairs takes them: nil when Lock
// returned no row. Nil for a soft delete, whose statements are Soft's.
func (p *DeletePlan) Owner(locked []Key) (*Statement, error) {
	if p.compiled == nil {
		return nil, nil
	}
	stmt, err := boundStatement(p.compiled.Owner, locked, p.ownerKeys)
	return stmt, err
}

// BuildDelete compiles a delete of target under scope s as Delete runs it:
// on a resource with a deleted column and without Hard, the update that
// soft-deletes the target's live rows (DeletePlan.Soft); otherwise the
// statements that remove the target's rows and their pairs, under the
// floor a list in s reads (the tenant, live rows unless
// s.IncludeDeleted, s.Policy). A provider that compiles no SQL refuses it
// (ErrUnsupported). Its refusals are Delete's.
func (a *resourceAPI) BuildDelete(target Target, s Scope, opts ...DeleteOption) (*DeletePlan, error) {
	r := a.core
	err := r.provider.supports(r.table, backend.SQLBuilders)
	if err != nil {
		return nil, err
	}
	cfg := newDeleteConfig(opts)
	composed, err := r.composeDelete(target, s, cfg)
	if err != nil {
		return nil, err
	}
	if composed.soft != nil {
		var compiled *sqlplan.Update
		compiled, err = sqlplan.CompileUpdate(r.dialect, *composed.soft)
		if err != nil {
			return nil, err
		}
		soft := r.updatePlan(compiled, *composed.soft)
		plan := &DeletePlan{Soft: soft, MaxRows: compiled.MaxRows, table: r.table}
		return plan, nil
	}
	compiled, err := sqlplan.CompileDelete(r.dialect, *composed.hard)
	if err != nil {
		return nil, err
	}
	plan := &DeletePlan{Lock: (*Statement)(compiled.Lock), MaxRows: compiled.MaxRows, compiled: compiled, table: r.table, ownerKeys: r.ownerKeys}
	return plan, nil
}

// Delete deletes target's rows under scope s, in one transaction, or
// under a savepoint of the one the resource is scoped to (In), its stages
// reported as OperationDelete.
//
// On a resource with a deleted column it soft-deletes them: the update
// that stamps the deleted column and UpdatedAt with the resource clock's
// instant and counts the version, with the call's stamps, under the floor
// a list in s reads (the tenant, live rows, s.Policy), so a row deleted
// already is missing. Hard, or a resource without a deleted column,
// deletes them: their pairs of each Writable many-to-many first, then the
// rows, which the database's foreign keys then hold (OnDelete; the memory
// provider carries each has-many's rule out itself); under
// s.IncludeDeleted it purges soft-deleted rows too.
//
// A ByFilter target that matches more rows than its MaxRows (Limits)
// fails the delete with ErrTooManyRows, and nothing is deleted; a target
// naming more keys than MaxRows is refused before anything runs. A key
// target's keys the scope reaches no row of are Missing, and the rest are
// deleted, unless RequireAll. The zero Target is ErrNoTarget, Governance
// ErrWriteScope, and IncludeDeleted on a soft delete ErrWriteScope.
func (r *Resource[T]) Delete(ctx context.Context, target Target, s Scope, opts ...DeleteOption) (DeleteResult[T], error) {
	deleted, err := r.core.delete(ctx, target, s, opts)
	if err != nil {
		return DeleteResult[T]{}, err
	}
	res := DeleteResult[T]{Deleted: typedRows[T](deleted.deleted), Missing: deleted.missing, RelationRows: deleted.relationRows}
	return res, nil
}

// rowsDelete is a DeleteResult as the core builds it, its rows untyped.
type rowsDelete struct {
	deleted      rowSlice
	missing      []Key
	relationRows int64
}

// delete is Delete's result.
func (r *resourceCore) delete(ctx context.Context, target Target, s Scope, opts []DeleteOption) (rowsDelete, error) {
	err := r.ready(ctx, s)
	if err != nil {
		return rowsDelete{}, err
	}
	cfg := newDeleteConfig(opts)
	composed, err := r.composeDelete(target, s, cfg)
	if err != nil {
		return rowsDelete{}, err
	}
	var judge func(rowSlice) error
	if cfg.requireAll && len(composed.keys.ids) > 0 {
		judge = func(rows rowSlice) error {
			judged := r.requireAll(composed.keys, rows)
			return judged
		}
	}
	// A soft delete judges the targets as they stand, before it writes; a
	// hard delete judges the rows it deleted, before it commits.
	var res rowsDelete
	if composed.soft != nil {
		sink := &updateSink{r: r, keys: len(composed.keys.ids)}
		if judge != nil {
			composed.soft.Judged = true
			sink.judge = judge
		}
		err = r.exec.Update(ctx, *composed.soft, sink)
		if err != nil {
			return rowsDelete{}, err
		}
		res.deleted = sink.result().changed
	} else {
		sink := &deleteSink{r: r, judge: judge}
		err = r.exec.Delete(ctx, *composed.hard, sink)
		if err != nil {
			return rowsDelete{}, err
		}
		res.deleted, res.relationRows = sink.rows, sink.relations
	}
	res.missing, err = r.missingKeys(target.keys, composed.keys, res.deleted)
	if err != nil {
		return rowsDelete{}, err
	}
	return res, nil
}

// BuildRestore compiles a restore of target under scope s as Restore runs
// it: the update that clears the deleted column of the target's rows,
// deleted or not, stamps UpdatedAt and counts the version, guarded by its
// change predicate, so a live row is read (UpdatePlan.Current) and left
// unchanged. A provider that compiles no SQL refuses it (ErrUnsupported).
// Its refusals are Restore's.
func (a *resourceAPI) BuildRestore(target Target, s Scope, opts ...UpdateOption) (*UpdatePlan, error) {
	r := a.core
	err := r.provider.supports(r.table, backend.SQLBuilders)
	if err != nil {
		return nil, err
	}
	req, _, err := r.composeRestore(target, s, opts)
	if err != nil {
		return nil, err
	}
	compiled, err := sqlplan.CompileUpdate(r.dialect, req)
	if err != nil {
		return nil, err
	}
	plan := r.updatePlan(compiled, req)
	return plan, nil
}

// Restore brings target's soft-deleted rows back under scope s: the update
// that clears the deleted column, stamps UpdatedAt and counts the version,
// with the call's options, in one transaction, or under a savepoint of the
// one the resource is scoped to (In), its stages reported as
// OperationRestore. It reaches the target's rows deleted or not, as
// IncludeDeleted would, and nothing else of the scope's: the tenant,
// s.Policy, which judges each row as it stands, and the relations' rows,
// which stay live. A live target row is Unchanged and keeps its stamps
// and version, as SkipUnchanged leaves a row. A ByFilter target that
// matches more rows than its MaxRows fails it with ErrTooManyRows. A
// resource without a deleted column refuses it (ErrUnsupported); the zero
// Target is ErrNoTarget, and Governance ErrWriteScope. Neither split
// holding a row means the target is not found.
func (r *Resource[T]) Restore(ctx context.Context, target Target, s Scope, opts ...UpdateOption) (UpdateResult[T], error) {
	restored, err := r.core.restore(ctx, target, s, opts)
	if err != nil {
		return UpdateResult[T]{}, err
	}
	res := typedUpdate[T](restored)
	return res, nil
}

// restore is Restore's result.
func (r *resourceCore) restore(ctx context.Context, target Target, s Scope, opts []UpdateOption) (rowsUpdate, error) {
	err := r.ready(ctx, s)
	if err != nil {
		return rowsUpdate{}, err
	}
	req, keys, err := r.composeRestore(target, s, opts)
	if err != nil {
		return rowsUpdate{}, err
	}
	sink := &updateSink{r: r, keys: len(keys.ids)}
	err = r.exec.Update(ctx, req, sink)
	if err != nil {
		return rowsUpdate{}, err
	}
	restored := sink.result()
	return restored, nil
}

// composedDelete is a delete as its provider's executor runs it: soft, an
// update, or hard; and the target's keys, each once.
type composedDelete struct {
	soft *backend.UpdateRequest
	hard *backend.DeleteRequest
	keys keyTarget
}

// composeDelete composes a delete of target under scope s (BuildDelete).
func (r *resourceCore) composeDelete(target Target, s Scope, cfg deleteConfig) (composedDelete, error) {
	limits, err := r.writeTarget(target, cfg.limits)
	if err != nil {
		return composedDelete{}, err
	}
	keys, err := r.keyTarget(target.keys, "target key")
	if err != nil {
		return composedDelete{}, err
	}
	targetFilter, maxRows := target.bound(limits)
	if r.deleted != "" && !cfg.hard {
		var soft backend.UpdateRequest
		soft, err = r.composeSoftDelete(keys.keys, targetFilter, maxRows, s, cfg.writeConfig)
		if err != nil {
			return composedDelete{}, err
		}
		composed := composedDelete{soft: &soft, keys: keys}
		return composed, nil
	}
	if len(cfg.stamps) > 0 {
		err = fmt.Errorf("quarry: %s: a hard delete writes no column, so it stamps none", r.table)
		return composedDelete{}, err
	}
	now := r.cfg.Now()
	scope, err := r.bindWriteScope(s, now)
	if err != nil {
		return composedDelete{}, err
	}
	scope.includeDeleted = s.IncludeDeleted
	where, err := r.updateFilter(keys.keys, targetFilter, scope)
	if err != nil {
		return composedDelete{}, err
	}
	hard := backend.DeleteRequest{
		Resource: r.desc, Where: where, Keys: keys.keys, Relations: scope.relations(), MaxRows: maxRows,
		Catalog: r.provider.typing(), Tables: map[string]backend.TableDelete{},
	}
	r.deletes(hard.Tables)
	composed := composedDelete{hard: &hard, keys: keys}
	return composed, nil
}

// composeSoftDelete is the update that soft-deletes the live rows of keys,
// or of targetFilter bounded at maxRows, under scope s with the call's
// stamps: the deleted column and the declared UpdatedAt at one instant,
// the version counted.
func (r *resourceCore) composeSoftDelete(keys []Key, targetFilter *filter.FilterAST, maxRows int, s Scope, call writeConfig) (backend.UpdateRequest, error) {
	now := r.cfg.Now()
	scope, err := r.bindUpdateScope(s, now)
	if err != nil {
		return backend.UpdateRequest{}, err
	}
	options, err := r.updateOptions(updateConfig{writeConfig: call}, scope.now)
	if err != nil {
		return backend.UpdateRequest{}, err
	}
	options.Sets = []backend.Set{{Column: r.deleted, At: scope.now}}
	none, err := r.noPatch()
	if err != nil {
		return backend.UpdateRequest{}, err
	}
	req, err := r.composeUpdateOf(none, keys, targetFilter, maxRows, scope, options)
	if err != nil {
		return backend.UpdateRequest{}, err
	}
	req.Operation = OperationDelete
	return req, nil
}

// composeRestore is the update that restores target under scope s
// (Restore, BuildRestore), and the target's keys, each once.
func (r *resourceCore) composeRestore(target Target, s Scope, opts []UpdateOption) (backend.UpdateRequest, keyTarget, error) {
	if r.deleted == "" {
		err := fmt.Errorf("quarry: %s: restore: the resource declares no deleted column (DeletedColumn): %w", r.table, ErrUnsupported)
		return backend.UpdateRequest{}, keyTarget{}, err
	}
	cfg := newUpdateConfig(opts)
	cfg.skipUnchanged = true
	limits, err := r.writeTarget(target, cfg.limits)
	if err != nil {
		return backend.UpdateRequest{}, keyTarget{}, err
	}
	keys, err := r.keyTarget(target.keys, "target key")
	if err != nil {
		return backend.UpdateRequest{}, keyTarget{}, err
	}
	now := r.cfg.Now()
	scope, err := r.bindWriteScope(s, now)
	if err != nil {
		return backend.UpdateRequest{}, keyTarget{}, err
	}
	scope.includeDeleted = true
	options, err := r.updateOptions(cfg, scope.now)
	if err != nil {
		return backend.UpdateRequest{}, keyTarget{}, err
	}
	options.Sets = []backend.Set{{Column: r.deleted, Null: true}}
	none, err := r.noPatch()
	if err != nil {
		return backend.UpdateRequest{}, keyTarget{}, err
	}
	targetFilter, maxRows := target.bound(limits)
	req, err := r.composeUpdateOf(none, keys.keys, targetFilter, maxRows, scope, options)
	if err != nil {
		return backend.UpdateRequest{}, keyTarget{}, err
	}
	req.Operation = OperationRestore
	return req, keys, nil
}

// noPatch is the patch of no operation a soft delete and a restore run
// under the options that write them (backend.UpdateOptions.Sets).
func (r *resourceCore) noPatch() (*patch.ParsedPatch, error) {
	none, err := patch.NewParser(r.serverPatchSchema, r.cfg).ParseOps(nil)
	return none, err
}

// deletePairs are the many-to-many relations whose pairs a hard delete of
// r's rows removes: those its patches write (Writable), in field order.
func (r *resourceCore) deletePairs() []*core.RelationSchema {
	var pairs []*core.RelationSchema
	for _, ps := range r.serverPatchSchema.Paths() {
		if ps.Relation != nil && ps.Relation.Kind == core.ManyToMany {
			pairs = append(pairs, ps.Relation)
		}
	}
	return pairs
}

// deletes adds to tables what a hard delete of r's rows removes with them
// and does to the rows that reference them (backend.TableDelete), then
// the same of each table a has-many's Cascade carries the delete into,
// each table once. An Orphan relation asks nothing of a delete.
func (r *resourceCore) deletes(tables map[string]backend.TableDelete) {
	_, seen := tables[r.table]
	if seen {
		return
	}
	table := backend.TableDelete{Tenant: r.tenant, Pairs: r.deletePairs()}
	var cascades []string
	for _, name := range slices.Sorted(maps.Keys(r.children)) {
		rel := r.filterSchema.Fields[name].Relation
		if rel.OnDelete == core.DeleteOrphan {
			continue
		}
		table.Children = append(table.Children, rel)
		if rel.OnDelete == core.DeleteCascade {
			cascades = append(cascades, name)
		}
	}
	tables[r.table] = table
	for _, name := range cascades {
		r.children[name].deletes(tables)
	}
}

// requireAll refuses a delete of keys whose rows, found under its lock,
// lack one of them: ErrNotFound, naming the caller's index of the first.
func (r *resourceCore) requireAll(keys keyTarget, rows rowSlice) error {
	found, err := r.rowIDs(rows)
	if err != nil {
		return err
	}
	for i, id := range keys.ids {
		if !found[id] {
			err = fmt.Errorf("quarry: %s: delete: target key %d names no row the scope reaches: %w", r.table, keys.named[i], ErrNotFound)
			return err
		}
	}
	return nil
}

// missingKeys are the keys of given, a target's as the caller named them,
// whose rows deleted lacks, each once (keys).
func (r *resourceCore) missingKeys(given []Key, keys keyTarget, deleted rowSlice) ([]Key, error) {
	if len(keys.ids) == 0 {
		return nil, nil
	}
	found, err := r.rowIDs(deleted)
	if err != nil {
		return nil, err
	}
	var missing []Key
	for i, id := range keys.ids {
		if !found[id] {
			missing = append(missing, given[keys.named[i]])
		}
	}
	return missing, nil
}

// rowIDs are the key identities of rows (rowKey).
func (r *resourceCore) rowIDs(rows rowSlice) (map[string]bool, error) {
	ids := make(map[string]bool, rows.len())
	for i := range rows.len() {
		id, err := r.rowKey(rows.at(i))
		if err != nil {
			return nil, err
		}
		ids[id] = true
	}
	return ids, nil
}

// deleteSink keeps a hard delete's rows (backend.DeleteSink).
type deleteSink struct {
	r *resourceCore
	// locked are the keys of the rows Lock locked, which the delete's
	// pair removals and DELETE reach and no other.
	locked    []core.Key
	rows      rowSlice
	relations int64
	// judge refuses the deleted rows (Judge); nil judges nothing.
	judge func(rows rowSlice) error
}

func (s *deleteSink) Locked(rows backend.Rows) error {
	locked, err := s.r.lockedKeys(rows)
	s.locked = locked
	return err
}

func (s *deleteSink) LockedKeys() ([]core.Key, error) { return s.locked, nil }

func (s *deleteSink) Deleted(rows backend.Rows) error {
	items, err := s.r.scanRows(rows)
	s.rows = items
	return err
}

func (s *deleteSink) Judge() error {
	if s.judge == nil {
		return nil
	}
	err := s.judge(s.rows)
	return err
}

func (s *deleteSink) RelationRows(n int64) { s.relations += n }

func (s *deleteSink) Reset() { s.locked, s.rows, s.relations = nil, rowSlice{}, 0 }
