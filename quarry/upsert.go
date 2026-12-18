package quarry

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"

	"github.com/ashtonian/pkg/quarry/core"
	"github.com/ashtonian/pkg/quarry/filter"
	"github.com/ashtonian/pkg/quarry/internal/backend"
	"github.com/ashtonian/pkg/quarry/internal/sqlexec"
	"github.com/ashtonian/pkg/quarry/patch"
)

const (
	// ECodeConflictTargetUnscoped is an OnConflict target of a
	// tenant-scoped resource that does not hold the tenant column: the
	// constraint spans tenants, so another tenant's row could hold a row's
	// values of it.
	ECodeConflictTargetUnscoped = core.CodeConflictTargetUnscoped
	// ECodeConflictTargetFilled is an OnConflict target holding a column
	// the server or the database fills: the key under GeneratedKeys or
	// DatabaseKeys, part of a generated key under ClientOrGeneratedKeys,
	// or a DatabaseDefault column.
	ECodeConflictTargetFilled = core.CodeConflictTargetFilled
)

// KeyConflict is the OnConflict target of the resource's key: a row whose
// key the table holds conflicts. Under ClientOrGeneratedKeys a row whose
// key the KeyGenerator made conflicts with no row on it, nor on any target
// that holds the key's columns; a stored row holding that key fails the
// create, as a plain create's conflict does.
const KeyConflict = "$key"

// ConflictResolution is what a create does with a row that conflicts on
// its OnConflict target (SkipExisting, MergeExisting). The zero value
// skips.
type ConflictResolution struct {
	merge bool
	// members limits the merge to these members, when limited
	// (MergeMembers).
	members []string
	limited bool
	revive  bool
}

// SkipExisting leaves the existing row of a row that conflicts as it
// stands: the create writes nothing for it and reports the row in
// CreateResult.Existing.
func SkipExisting() ConflictResolution {
	skip := ConflictResolution{}
	return skip
}

// MergeExisting writes the members of a row that conflicts into the
// existing row, each written whole as a replace writes it: a typed
// document as its type writes it, an untyped one as sent, a relation's
// memberships as exactly the keys given. Members the row does not name keep
// their stored values. The write runs under the update's rules, its stamps
// and its policy (UpdateBatch with SkipUnchanged). The row is reported in
// CreateResult.Updated when the write changes it, and in
// CreateResult.Existing when it does not. To merge into a stored document,
// update the row with a merge patch (ParseMergePatch).
func MergeExisting(opts ...MergeOption) ConflictResolution {
	merge := ConflictResolution{merge: true}
	for _, opt := range opts {
		opt(&merge)
	}
	return merge
}

// MergeOption configures MergeExisting.
type MergeOption func(*ConflictResolution)

// MergeMembers limits a merge to members, by their JSON names: a member a
// row names that members leave out is the create's alone, neither written
// into the existing row nor compared with it. Each call adds members; a
// call of none limits the merge to the members others named, or to none.
func MergeMembers(members ...string) MergeOption {
	mergeMembers := MergeOption(func(c *ConflictResolution) {
		c.members = append(c.members, members...)
		c.limited = true
	})
	return mergeMembers
}

// Revive lets a merge bring back a soft-deleted existing row: the floor
// the create reads conflicting rows under reaches deleted rows too, and a
// deleted row is restored (Restore) before the merge writes it, which
// reports it in CreateResult.Updated. Without it, a soft-deleted row
// conflicts as a row the scope does not reach does. A resource without a
// deleted column (DeletedColumn) refuses it.
func Revive() MergeOption {
	revive := MergeOption(func(c *ConflictResolution) { c.revive = true })
	return revive
}

// OnConflict makes a create resolve a row that conflicts on target, the
// name of a unique constraint the resource declares (Unique) or
// KeyConflict, as resolution says, rather than fail. A row conflicts when
// a row of the table holds its values of the target's columns; a row
// holding NULL in one of them conflicts with none, as NULLs are distinct.
// A conflict on any other constraint fails the create as ever. Create
// describes the statements.
func OnConflict(target string, resolution ConflictResolution) CreateOption {
	onConflict := createOption(func(c *createConfig) {
		c.conflict = &conflictOption{target: target, resolution: resolution}
	})
	return onConflict
}

// conflictOption is what OnConflict set.
type conflictOption struct {
	target     string
	resolution ConflictResolution
}

// conflictTarget is an OnConflict target resolved against its resource:
// its name, its columns, and the unique constraint it is, nil for the key.
type conflictTarget struct {
	name    string
	columns []string
	unique  *uniqueConstraint
}

// conflictTarget resolves name, an OnConflict target: KeyConflict, or a
// declared unique constraint's name (ErrConflictTarget otherwise).
func (r *resourceCore) conflictTarget(name string) (conflictTarget, error) {
	if name == KeyConflict {
		key := conflictTarget{name: name, columns: r.pk}
		return key, nil
	}
	at := slices.IndexFunc(r.writes.uniques, func(u uniqueConstraint) bool {
		named := u.name == name
		return named
	})
	if at < 0 {
		err := fmt.Errorf("quarry: %s: OnConflict %q: %w", r.table, name, ErrConflictTarget)
		return conflictTarget{}, err
	}
	u := r.writes.uniques[at]
	target := conflictTarget{name: name, columns: u.columns, unique: &u}
	return target, nil
}

// checkConflictTarget refuses server-filled target columns (E2104) and
// targets that reach past the tenant (E2103).
func (r *resourceCore) checkConflictTarget(t conflictTarget, rows []*CreateRequest) error {
	scoped := r.tenant == "" || slices.Contains(t.columns, r.tenant)
	serverKeys := !r.writes.keys.bodyNames()
	if scoped && len(r.optionalKey) > 1 && !r.targetHoldsKey(t) {
		// Only a whole key can distinguish a generated key collision
		// from a conflict with a different row. Each body names all
		// key members or none, so the first member tells us which.
		serverKeys = slices.ContainsFunc(rows, func(row *CreateRequest) bool {
			_, named := row.members[r.optionalKey[0]]
			generated := !named
			return generated
		})
	}
	for _, column := range t.columns {
		keyFilled := serverKeys && column != r.tenant && slices.Contains(r.pk, column)
		def, defaulted := r.writes.defaults[column]
		databaseFilled := defaulted && def.kind == defaultDatabase
		if !keyFilled && !databaseFilled {
			continue
		}
		err := core.NewError(ECodeConflictTargetFilled,
			fmt.Sprintf("conflict target %s holds column %s, which the server or the database fills for at least one row", t.name, column),
			conflictTargetDetail(t)...)
		return err
	}
	if scoped {
		return nil
	}
	err := core.NewError(ECodeConflictTargetUnscoped,
		fmt.Sprintf("conflict target %s does not hold the tenant column %s, so another tenant's row could conflict", t.name, r.tenant),
		conflictTargetDetail(t)...)
	return err
}

// conflictTargetDetail names t's unique constraint in an error's details;
// the key has no name.
func conflictTargetDetail(t conflictTarget) []core.ErrorOption {
	if t.unique == nil {
		return nil
	}
	detail := []core.ErrorOption{core.WithDetail(core.DetailConstraint, t.unique.name)}
	return detail
}

// composedUpsert is the conflict handling of a create with OnConflict, as
// composeCreate composed it before any statement.
type composedUpsert struct {
	target     conflictTarget
	resolution ConflictResolution
	// identities are each row's identity on the target (targetIdentity),
	// "" for a row holding NULL in one of its columns, or one whose key the
	// KeyGenerator made on a target holding the key (generatedKeys), which
	// conflicts with none; values are each row's values of its columns as
	// the database holds them, nil for such a row.
	identities []string
	values     []Key
	// generatedKeys marks the rows whose key the KeyGenerator made when the
	// target holds the key's columns: a stored row such a row conflicts
	// with holds the key the generator made, not one the client asked for,
	// so it fails the create as the key's conflict.
	generatedKeys []bool
	// merges are each row's merge, for MergeExisting.
	merges []rowMerge
	// update is the configuration of the merge's update batch and the
	// revival's restore: the create's stamps and limits, SkipUnchanged.
	update updateConfig
}

// rowMerge is what a merge writes of one row: patch, the members it writes,
// each whole, nil for none, and held, the members it does not
// write, each of which must hold the stored value (E2092). alone marks a
// patch no update batch writes (backend.Resource.CheckBatchRow): one that
// changes a relation's pairs, or a member of a JSON document the stored
// row decides, which an update of its own writes as Update does.
type rowMerge struct {
	patch *patch.ParsedPatch
	held  []heldMember
	alone bool
}

// checkConflict resolves option, a create's OnConflict, refusing it
// before any row is composed: an undeclared target, one no row's values
// decide a conflict on or that reaches past the tenant
// (checkConflictTarget), Revive without a deleted column or on a target
// among the live rows alone (LiveUnique), which no deleted row conflicts
// on, and a member MergeMembers names that the resource lacks.
func (r *resourceCore) checkConflict(option conflictOption, rows []*CreateRequest) (conflictTarget, error) {
	target, err := r.conflictTarget(option.target)
	if err != nil {
		return conflictTarget{}, err
	}
	err = r.checkConflictTarget(target, rows)
	if err != nil {
		return conflictTarget{}, err
	}
	resolution := option.resolution
	if resolution.revive && r.deleted == "" {
		err = fmt.Errorf("quarry: %s: Revive: the resource declares no deleted column (DeletedColumn): %w", r.table, ErrUnsupported)
		return conflictTarget{}, err
	}
	liveTarget := target.unique != nil && target.unique.live
	if resolution.revive && liveTarget {
		err = fmt.Errorf("quarry: %s: Revive: conflict target %s holds among the live rows alone (LiveUnique), so no deleted row conflicts on it: %w", r.table, target.name, ErrUnsupported)
		return conflictTarget{}, err
	}
	err = r.checkMergeMembers(resolution)
	if err != nil {
		return conflictTarget{}, err
	}
	return target, nil
}

// composeUpsert composes the conflict handling of a create of rows on
// target (checkConflict), written being each row's composed columns, ids
// their key identities and generated the rows whose key the KeyGenerator
// made (composeCreate): its rows' values of the target, and, for a merge,
// each row's merge, so a member no merge writes refuses the create before
// any statement whether or not its row conflicts.
func (r *resourceCore) composeUpsert(target conflictTarget, rows []*CreateRequest, written []map[string]any, ids []string, generated []bool, cfg createConfig) (*composedUpsert, error) {
	resolution := cfg.conflict.resolution
	var err error
	u := &composedUpsert{
		target: target, resolution: resolution,
		identities: make([]string, len(rows)), values: make([]Key, len(rows)), generatedKeys: make([]bool, len(rows)),
		update: updateConfig{writeConfig: cfg.writeConfig, skipUnchanged: true},
	}
	holdsKey := r.targetHoldsKey(target)
	for i, row := range written {
		if holdsKey && generated[i] {
			u.generatedKeys[i] = true
			continue
		}
		u.identities[i], u.values[i], err = r.targetValues(target, row, ids, i)
		if err != nil {
			err = fmt.Errorf("quarry: %s: create row %d: %w", r.table, i, err)
			return nil, err
		}
	}
	if !resolution.merge {
		return u, nil
	}
	u.merges = make([]rowMerge, len(rows))
	for i, row := range rows {
		u.merges[i], err = r.composeMerge(row, resolution)
		if err != nil {
			err = batchRowError(err, i)
			return nil, err
		}
	}
	return u, nil
}

// targetHoldsKey reports whether t holds every key column, so that a row
// conflicting on it holds the key of the row it conflicts with.
func (r *resourceCore) targetHoldsKey(t conflictTarget) bool {
	for _, column := range r.pk {
		if !slices.Contains(t.columns, column) {
			return false
		}
	}
	return true
}

// targetValues are row i's identity on target and its values of target's
// columns, row being its composed columns and ids the rows' key
// identities: the key's identity for KeyConflict, which every row holds;
// otherwise the unique constraint's (uniqueIdentity), "" and nil when the
// row holds NULL in one of its columns.
func (r *resourceCore) targetValues(target conflictTarget, row map[string]any, ids []string, i int) (string, Key, error) {
	values := make(Key, len(target.columns))
	for j, column := range target.columns {
		values[j] = row[column]
	}
	if target.unique == nil {
		keyID := ids[i]
		return keyID, values, nil
	}
	id, held, err := r.uniqueIdentity(*target.unique, row)
	if err != nil || !held {
		return "", nil, err
	}
	return id, values, nil
}

// checkMergeMembers refuses a member MergeMembers named that no write
// takes and no response carries: a name no field has.
func (r *resourceCore) checkMergeMembers(resolution ConflictResolution) error {
	carried := r.responseColumns()
	for _, name := range resolution.members {
		pointer := core.FormatPointer(name)
		_, created := r.createSchema.Path(pointer)
		_, served := r.serverPatchSchema.Path(pointer)
		_, responds := carried[name]
		if created || served || responds {
			continue
		}
		err := fmt.Errorf("quarry: %s: MergeMembers: %q is no member of the resource", r.table, name)
		return err
	}
	return nil
}

// composeMerge composes what a merge writes of row (rowMerge): each member
// it names, unless MergeMembers leaves it out, as a replace sorts a body's
// members (clientReplace). A member the patch schema writes whole is
// written whole, as a replace writes it (patch.Parser.ParseMembers),
// validated by the patch schema, or by the server patch schema for a
// request the server made, and held to the request's own parse options; a
// null of a nullable field whose operations allow no remove, and a member
// the patch does not write that a response carries, the key and a
// `quarry:"create"` field among them, are held to the stored values; any
// other member is E2091.
func (r *resourceCore) composeMerge(row *CreateRequest, resolution ConflictResolution) (rowMerge, error) {
	schema := r.patchSchema
	if row.serverMade {
		schema = r.serverPatchSchema
	}
	carried := r.responseColumns()
	var writes []patch.RawPatchOp
	var held []heldMember
	for _, name := range slices.Sorted(maps.Keys(row.members)) {
		if resolution.limited && !slices.Contains(resolution.members, name) {
			continue
		}
		value := row.members[name]
		pointer := core.FormatPointer(name)
		ps, inSchema := schema.Path(pointer)
		writable := inSchema && writesWhole(ps)
		column, responds := carried[name]
		switch {
		case writable && responds && column != "" && ps.RefusesClear(value):
			held = append(held, heldMember{name: name, column: column, clears: true})
		case writable:
			writes = append(writes, patch.RawPatchOp{Op: replaceOp, Path: pointer, Value: value, HasValue: true})
		case responds && column != "":
			held = append(held, heldMember{name: name, column: column, value: value})
		default:
			err := core.NewError(ECodeMemberNotWritable, fmt.Sprintf("member %q is not written by a merge into the existing row, nor held to it", name),
				core.WithPath(pointer), core.WithField(name))
			return rowMerge{}, err
		}
	}
	merge := rowMerge{held: held}
	if len(writes) == 0 {
		return merge, nil
	}
	parsed, err := patch.NewParser(schema, r.cfg).ParseMembers(writes)
	if err != nil {
		return rowMerge{}, err
	}
	merge.patch, err = applyPatchOptions(parsed, row.opts)
	if err != nil {
		return rowMerge{}, err
	}
	composed, err := patch.ComposePatch(merge.patch, patch.WithCatalogColumns(r.catalogColumns()))
	if err != nil {
		return rowMerge{}, err
	}
	merge.alone = len(composed.RelationOps()) > 0 || len(composed.Preconditions()) > 0
	return merge, nil
}

// CreateIndexes are the positions among a create's requests of the rows
// of its result (CreateResult), each in ascending order.
type CreateIndexes struct {
	Created, Updated, Existing []int
}

// upsertOutcome is what a create with OnConflict did with one row.
type upsertOutcome int8

const (
	outcomePending upsertOutcome = iota
	outcomeCreated
	outcomeUpdated
	outcomeExisting
	// outcomeAsIs keeps a row's outcome as it is (upsertRun.keep).
	outcomeAsIs
)

// upsertRun is one run of a create with OnConflict inside its transaction
// (Resource.upsert): each row's outcome and the row it reports, built
// afresh for each attempt of the transaction.
type upsertRun struct {
	r        *resourceCore
	composed composedCreate
	scope    Scope
	outcomes []upsertOutcome
	rows     rowSlice
	// found are the existing rows of the rows that conflicted, by position.
	found     map[int]reflect.Value
	relations int64
}

func newUpsertRun(r *resourceCore, composed composedCreate, s Scope) *upsertRun {
	n := len(composed.req.Rows)
	run := &upsertRun{r: r, composed: composed, scope: s, outcomes: make([]upsertOutcome, n), rows: newRowSlice(r.rowsType, n, n), found: map[int]reflect.Value{}}
	return run
}

// upsert runs a create with OnConflict (Create) in one transaction
// (sqlexec.Executor.Atomic), afresh on each attempt.
func (r *resourceCore) upsert(ctx context.Context, composed composedCreate, s Scope) (rowsCreate, error) {
	if len(composed.req.Rows) == 0 {
		empty := rowsCreate{indexes: &CreateIndexes{}}
		return empty, nil
	}
	var result rowsCreate
	err := r.exec.Atomic(ctx, r.table, func(ctx context.Context, exec sqlexec.Executor) error {
		run := newUpsertRun(r, composed, s)
		runErr := run.execute(ctx, exec)
		if runErr != nil {
			return runErr
		}
		result = run.result()
		return nil
	})
	if err != nil {
		return rowsCreate{}, err
	}
	return result, nil
}

// execute inserts every row, skipping those that conflict on the target,
// reads the existing rows of those that did under the scope, locked in key
// order, and resolves them. A row that conflicted but whose existing row
// the read does not find, deleted meanwhile or hidden by the scope, is
// inserted once more; one that conflicts again and is still not found is
// a *ConstraintError matching ErrConflict, as a plain create's conflict
// is.
func (u *upsertRun) execute(ctx context.Context, exec sqlexec.Executor) error {
	pending := u.insertOrder()
	for range 2 {
		if len(pending) == 0 {
			break
		}
		conflicted, err := u.insert(ctx, exec, pending)
		if err != nil {
			return err
		}
		pending, err = u.lockExisting(ctx, exec, conflicted)
		if err != nil {
			return err
		}
	}
	if len(pending) > 0 {
		err := u.conflict(pending[0])
		return err
	}
	if len(u.found) == 0 {
		return nil
	}
	if !u.composed.upsert.resolution.merge {
		for at, row := range u.found {
			u.rows.at(at).Set(row)
			u.outcomes[at] = outcomeExisting
		}
		return nil
	}
	err := u.merge(ctx, exec)
	return err
}

// insertOrder is the rows' positions in the order of their identities on
// the target. Inserting a row whose target values another uncommitted
// transaction inserted waits for that transaction, so two creates that
// insert rows of the same values in opposite orders would each wait on
// the other; inserting in one order, as every create on the target does,
// makes one wait for the other instead.
func (u *upsertRun) insertOrder() []int {
	identities := u.composed.upsert.identities
	order := make([]int, len(identities))
	for i := range order {
		order[i] = i
	}
	slices.SortStableFunc(order, func(a, b int) int {
		compared := strings.Compare(identities[a], identities[b])
		return compared
	})
	return order
}

// insert inserts the rows at positions, skipping those that conflict on
// the target, and returns the positions of the rows it skipped.
func (u *upsertRun) insert(ctx context.Context, exec sqlexec.Executor, positions []int) ([]int, error) {
	part := u.composed.subset(positions)
	sink := newCreateSink(u.r, part)
	err := exec.Insert(ctx, part.req, sink)
	if err != nil {
		reindex(err, positions)
		return nil, err
	}
	u.relations += sink.relations
	var conflicted []int
	for j, at := range positions {
		if !sink.filled[j] {
			conflicted = append(conflicted, at)
			continue
		}
		u.rows.at(at).Set(sink.created.at(j))
		u.outcomes[at] = outcomeCreated
	}
	return conflicted, nil
}

// reindex sets the batch row an insert of the rows at positions names in
// err, a *core.ConstraintError's or a *core.Error's, to the position of
// that row among the create's requests.
func reindex(err error, positions []int) {
	ce, constraint := errors.AsType[*core.ConstraintError](err)
	if constraint && ce.Index >= 0 && ce.Index < len(positions) {
		ce.Index = positions[ce.Index]
	}
	pe, coded := errors.AsType[*core.Error](err)
	if coded && pe.Index != nil && *pe.Index >= 0 && *pe.Index < len(positions) {
		at := positions[*pe.Index]
		pe.Index = &at
	}
}

// lockExisting reads, locking them, the existing rows of the rows at
// positions, which conflicted, by their values of the target, under the
// create's scope (composeConflictRead), and keeps each in found. It
// returns the positions of the rows whose existing row it did not read.
func (u *upsertRun) lockExisting(ctx context.Context, exec sqlexec.Executor, positions []int) ([]int, error) {
	if len(positions) == 0 {
		return nil, nil
	}
	upsert := u.composed.upsert
	byIdentity := make(map[string]int, len(positions))
	values := make([]Key, 0, len(positions))
	for _, at := range positions {
		id := upsert.identities[at]
		if id == "" {
			continue
		}
		byIdentity[id] = at
		values = append(values, upsert.values[at])
	}
	if len(values) > 0 {
		read, err := u.r.composeConflictRead(u.scope, upsert, values)
		if err != nil {
			return nil, err
		}
		page, err := u.r.list(ctx, exec, read, nil)
		if err != nil {
			return nil, err
		}
		for i := range page.rows.len() {
			item := page.rows.at(i)
			var id string
			id, err = u.r.targetIdentity(upsert.target, item)
			if err != nil {
				return nil, err
			}
			at, matched := byIdentity[id]
			if !matched {
				err = fmt.Errorf("quarry: %s: the read of the conflicting rows returned a row no create row conflicts with", u.r.table)
				return nil, err
			}
			u.found[at] = item
		}
	}
	missing := slices.DeleteFunc(slices.Clone(positions), func(at int) bool {
		_, found := u.found[at]
		return found
	})
	return missing, nil
}

// conflict is the error of create row at, which conflicted on the target
// but whose existing row the scope does not reach, or whose key the
// KeyGenerator made (generatedKeys): the *ConstraintError a plain create's
// conflict on the target, or on the key, is, matching ErrConflict.
func (u *upsertRun) conflict(at int) error {
	upsert := u.composed.upsert
	target := upsert.target
	v := backend.Violation{Kind: core.ConstraintUnique, Columns: slices.Clone(target.columns)}
	if target.unique != nil {
		v.Constraint = target.unique.name
	}
	if upsert.generatedKeys[at] {
		v = backend.Violation{Kind: core.ConstraintUnique, Columns: slices.Clone(u.r.pk)}
	}
	err := u.r.desc.ConstraintError(v, "", at)
	return err
}

// merge resolves the conflicting rows by MergeExisting: it holds each
// row's held members to its existing row (E2092), restores the
// soft-deleted ones under Revive, then writes each row's members into its
// existing row in one update batch with SkipUnchanged, reporting a row
// the batch changed, or the restore brought back, in Updated, and every
// other in Existing.
func (u *upsertRun) merge(ctx context.Context, exec sqlexec.Executor) error {
	upsert := u.composed.upsert
	positions := slices.Sorted(maps.Keys(u.found))
	for _, at := range positions {
		err := u.r.judgeRow(upsert.merges[at].held, u.found[at])
		if err != nil {
			err = batchRowError(err, at)
			return err
		}
		u.rows.at(at).Set(u.found[at])
		u.outcomes[at] = outcomeExisting
	}
	byKey := make(map[string]int, len(positions))
	keys := make([]Key, len(positions))
	for i, at := range positions {
		id, err := u.r.rowKey(u.found[at])
		if err != nil {
			return err
		}
		byKey[id] = at
		keys[i], err = u.r.keyOf(u.found[at])
		if err != nil {
			return err
		}
	}
	if upsert.resolution.revive {
		err := u.revive(ctx, exec, positions, keys, byKey)
		if err != nil {
			return err
		}
	}
	var batch []RowUpdate
	var alone []int
	for i, at := range positions {
		m := upsert.merges[at]
		switch {
		case m.patch == nil:
		case m.alone:
			alone = append(alone, i)
		default:
			batch = append(batch, RowUpdate{Key: keys[i], Patch: m.patch})
		}
	}
	err := u.mergeBatch(ctx, exec, batch, byKey)
	if err != nil {
		return err
	}
	for _, i := range alone {
		err = u.mergeAlone(ctx, exec, positions[i], keys[i], byKey)
		if err != nil {
			return err
		}
	}
	return nil
}

// mergeBatch writes batch, the merges an update batch writes, in one
// update batch (UpdateBatch with SkipUnchanged).
func (u *upsertRun) mergeBatch(ctx context.Context, exec sqlexec.Executor, batch []RowUpdate, byKey map[string]int) error {
	if len(batch) == 0 {
		return nil
	}
	req, err := u.r.composeBatch(batch, u.scope, u.composed.upsert.update)
	if err != nil {
		return err
	}
	sink := &batchSink{r: u.r}
	err = exec.UpdateBatch(ctx, req, sink)
	if err != nil {
		return err
	}
	u.relations += sink.res.relationRows
	err = u.keep(sink.res.changed, byKey, outcomeUpdated)
	if err != nil {
		return err
	}
	err = u.keep(sink.res.unchanged, byKey, outcomeAsIs)
	return err
}

// mergeAlone writes the merge of create row at, one no update batch
// writes (rowMerge.alone), into its existing row, of key, by an update of
// its own, which reports it in Updated when it wrote the row: a column or
// a membership.
func (u *upsertRun) mergeAlone(ctx context.Context, exec sqlexec.Executor, at int, key Key, byKey map[string]int) error {
	upsert := u.composed.upsert
	now := u.r.cfg.Now()
	req, err := u.r.composeUpdate(upsert.merges[at].patch, ByKeys(key), u.scope, upsert.update, now)
	if err != nil {
		err = batchRowError(err, at)
		return err
	}
	sink := &updateSink{r: u.r, keys: len(req.Keys)}
	err = exec.Update(ctx, req, sink)
	if err != nil {
		err = batchRowError(err, at)
		return err
	}
	res := sink.result()
	u.relations += res.relationRows
	err = u.keep(res.changed, byKey, outcomeUpdated)
	if err != nil {
		return err
	}
	err = u.keep(res.unchanged, byKey, outcomeAsIs)
	return err
}

// revive restores the existing rows of keys, at positions, that are
// soft-deleted (Restore, which leaves a live row unchanged), reporting
// each it brought back in Updated as the restore left it.
func (u *upsertRun) revive(ctx context.Context, exec sqlexec.Executor, positions []int, keys []Key, byKey map[string]int) error {
	var deleted []Key
	for i, at := range positions {
		gone, err := u.r.softDeleted(u.found[at])
		if err != nil {
			return err
		}
		if gone {
			deleted = append(deleted, keys[i])
		}
	}
	if len(deleted) == 0 {
		return nil
	}
	req, target, err := u.r.composeRestore(ByKeys(deleted...), u.scope, u.composed.upsert.update)
	if err != nil {
		return err
	}
	sink := &updateSink{r: u.r, keys: len(target.ids)}
	err = exec.Update(ctx, req, sink)
	if err != nil {
		return err
	}
	res := sink.result()
	u.relations += res.relationRows
	err = u.keep(res.changed, byKey, outcomeUpdated)
	return err
}

// keep reports rows, rows a write of the existing rows returned, at the
// positions of their keys (byKey), as the write left them, and as outcome
// unless it is outcomeAsIs, which keeps the position's.
func (u *upsertRun) keep(rows rowSlice, byKey map[string]int, outcome upsertOutcome) error {
	for i := range rows.len() {
		row := rows.at(i)
		id, err := u.r.rowKey(row)
		if err != nil {
			return err
		}
		at, ok := byKey[id]
		if !ok {
			err = fmt.Errorf("quarry: %s: a merge returned a row no create row conflicted with", u.r.table)
			return err
		}
		u.rows.at(at).Set(row)
		if outcome != outcomeAsIs {
			u.outcomes[at] = outcome
		}
	}
	return nil
}

// result is the run's rows by outcome, each in the order of its requests,
// with their positions.
func (u *upsertRun) result() rowsCreate {
	indexes := &CreateIndexes{}
	res := rowsCreate{relationRows: u.relations, indexes: indexes}
	for at, outcome := range u.outcomes {
		row := u.rows.at(at)
		switch outcome {
		case outcomeCreated:
			res.created.push(row)
			indexes.Created = append(indexes.Created, at)
		case outcomeUpdated:
			res.updated.push(row)
			indexes.Updated = append(indexes.Updated, at)
		case outcomeExisting:
			res.existing.push(row)
			indexes.Existing = append(indexes.Existing, at)
		}
	}
	return res
}

// composeConflictRead composes the read of the existing rows holding
// values of the upsert's target under scope s: the floor a write in s
// selects its targets by (updateFilter), deleted rows included under
// Revive, every row in one page in key order and locked, so two creates
// resolving the same rows lock them in one order and neither waits on a
// lock the other holds. It is a get's read (OperationGet).
func (r *resourceCore) composeConflictRead(s Scope, upsert *composedUpsert, values []Key) (backend.ListRequest, error) {
	now := r.cfg.Now()
	scope, err := r.bindUpdateScope(s, now)
	if err != nil {
		return backend.ListRequest{}, err
	}
	deleted := r.deleted
	if upsert.resolution.revive {
		deleted = ""
	}
	policy := filter.ComposeConstraints(filter.RepositoryScope{TenantColumn: r.tenant, TenantID: scope.tenant, DeleteColumn: deleted}, nil, scope.policy)
	target := &filter.PolicyConstraint{Fields: upsert.target.columns, Operator: filter.OpIn, Value: values}
	policy.And = append(policy.And, &filter.PolicyConstraints{Constraints: []*filter.PolicyConstraint{target}})
	rows := len(values)
	lq, err := newListQuery(r.filterSchema, r.sortSchema, r.searchSchema, r.dialect, r.cfg)
	if err != nil {
		return backend.ListRequest{}, err
	}
	list, err := lq.Compose(
		filter.ListLimit(rows),
		filter.ListMaxLimit(rows),
		filter.ListPolicy(policy),
		filter.ListNow(scope.now),
		filter.ListSortResult(&filter.SortResult{}),
		filter.ListRelationScope(scope.relations()),
	)
	if err != nil {
		return backend.ListRequest{}, err
	}
	read := backend.ListRequest{Resource: r.desc, List: list, Catalog: r.provider.typing(), Lock: true, Op: OperationGet}
	return read, nil
}

// targetIdentity is row's identity on target, as targetValues gives a
// create row's: its key's for KeyConflict, otherwise its values of the
// unique constraint's columns as the database holds them, "" when one is
// NULL.
func (r *resourceCore) targetIdentity(target conflictTarget, row reflect.Value) (string, error) {
	if target.unique == nil {
		id, err := r.rowKey(row)
		return id, err
	}
	stored, err := r.storedColumns(row, target.columns)
	if err != nil {
		return "", err
	}
	id, _, err := r.uniqueIdentity(*target.unique, stored)
	return id, err
}

// storedColumns are row's values of columns as the database holds them
// (core.StorageValue).
func (r *resourceCore) storedColumns(row reflect.Value, columns []string) (map[string]any, error) {
	stored := make(map[string]any, len(columns))
	for _, column := range columns {
		value, err := r.columnValue(row, column)
		if err != nil {
			return nil, err
		}
		stored[column], err = core.StorageValue(r.columnTypeInfo(column), value)
		if err != nil {
			err = fmt.Errorf("quarry: %s: column %s: %w", r.table, column, err)
			return nil, err
		}
	}
	return stored, nil
}

// softDeleted reports whether row holds a value in the resource's deleted
// column: whether a list reads it only with IncludeDeleted.
func (r *resourceCore) softDeleted(row reflect.Value) (bool, error) {
	stored, err := r.storedColumns(row, []string{r.deleted})
	if err != nil {
		return false, err
	}
	_, present, err := core.StoredScalarOf(r.columnTypeInfo(r.deleted), stored[r.deleted])
	if err != nil {
		err = fmt.Errorf("quarry: %s: column %s: %w", r.table, r.deleted, err)
		return false, err
	}
	return present, nil
}
