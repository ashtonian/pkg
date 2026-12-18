package quarry

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"reflect"
	"slices"

	"github.com/ashtonian/pkg/quarry/core"
	"github.com/ashtonian/pkg/quarry/internal/backend"
	"github.com/ashtonian/pkg/quarry/internal/httpjson"
	"github.com/ashtonian/pkg/quarry/internal/sqlplan"
	"github.com/ashtonian/pkg/quarry/patch"
)

// ECodeStoredValueDiffers is a replace body naming a member the replace does
// not write — the key, the tenant, a lifecycle column, a `quarry:"create"`,
// `"server"` or read-only field — with a value other than the stored one.
const ECodeStoredValueDiffers = core.CodeStoredValueDiffers

// replaceOp is the operation a replace writes each member with: the whole
// member, a document whole rather than merged, a relation's memberships
// exactly.
const replaceOp = "replace"

// ReplaceRequest is a row's replacement, validated against its resource:
// the members a replace writes, each held to what a patch of its field
// takes, the members it resets, and the members the body names that a
// replace does not write, which must hold the stored values. Only a
// resource's parsers make one (ParseReplace, ParseReplaceRequest,
// ServerReplace), and only that resource's replaces write it (ErrForeign).
type ReplaceRequest struct {
	// writes replace the members the request names that the replace
	// writes, in member order.
	writes []patch.RawPatchOp
	// resets are the members a client's replace left out that Replace
	// resets (absentMembers), in member order; a server's replace resets
	// none.
	resets []resetMember
	// held are the members the body names that the replace does not write:
	// each must hold the stored value (E2092).
	held []heldMember
	// schema is the patch schema of the resource whose parser made it.
	schema *patch.PatchSchema
}

// resetMember is a member of the patch schema a client's replace left out:
// its path's key and schema.
type resetMember struct {
	key  string
	path *patch.PathSchema
}

// heldMember is a member a replace body names that the replace does not
// write: its JSON name, its column and the value the body gives it.
// clears marks a null of a nullable field whose operations allow no remove
// (patch.PathSchema.RefusesClear), held to the stored NULL rather than
// written: a body carrying back the null a get answered writes nothing,
// and one that would clear a stored value is refused as a patch's clear
// is (E2064).
type heldMember struct {
	name   string
	column string
	value  any
	clears bool
}

// ParseReplace validates body, one JSON object, as the replacement of one
// row: what a get answers for it, every member by its JSON name.
//
// Each member a patch may replace (`quarry:"patch"` and the memberships
// of Writable relations, unless their operations allow no replace) is held
// to what a patch of its field takes, as a replace operation of the whole
// member: a document is replaced, not merged, and a relation's memberships
// become exactly the keys given, none for null, which a get answers for a
// relation field it does not fill.
//
// A member a response carries that the replace does not write — the key,
// the tenant, a lifecycle column, a `quarry:"create"`, `"server"`,
// computed or read-only field, a patch field whose operations allow no
// replace (an append-only array's) — may be left out or carry the stored
// value, which Replace compares under the row's lock (E2092 otherwise). A
// member the resource stores no column of (a field the service fills) is
// E2091, as in a create: there is no stored value to hold it to, as is a
// member no response carries whose operations allow no replace. A member
// no field has is E2076, as in a patch.
//
// A null for a nullable field whose operations allow no remove
// (patch.PathSchema.RefusesClear) would clear what no patch may clear, so
// Replace holds it to the stored row as well: it passes where the stored
// value is NULL, so what a get answers goes back whole, and is E2064 where
// one is stored.
//
// A writable member a response carries that the body leaves out is reset
// at the replace: to its default (Default, GeneratedDefault), or NULL, and
// a relation's memberships emptied. One that is required, or that declares
// no default and whose field holds no NULL or allows no remove, is E2090.
// A writable member no response carries — a Writable relation T has no
// field of, a patch column the resource does not read (ReadColumns) — is
// not part of what the client read, so leaving it out keeps it as stored.
func (a *resourceAPI) ParseReplace(body []byte, opts ...PatchOption) (*ReplaceRequest, error) {
	r := a.core
	members, err := r.decodeMembers(body, "replace")
	if err != nil {
		return nil, err
	}
	req, err := r.clientReplace(members, opts)
	return req, err
}

// ParseReplaceRequest validates a replace body by its media type: JSON, as
// ParseReplace validates it, read no further than its limit
// (core.ParserConfig's PatchBodyLimit), a longer one E2063; another media
// type is E2123. A read that fails is a *BodyReadError.
func (a *resourceAPI) ParseReplaceRequest(contentType string, body io.Reader, opts ...PatchOption) (*ReplaceRequest, error) {
	r := a.core
	_, err := requestMedia(contentType, "replace", httpjson.MediaType)
	if err != nil {
		return nil, err
	}
	data, err := r.readBody(body, r.cfg.PatchBodyLimit(), "replace")
	if err != nil {
		return nil, err
	}
	req, err := a.ParseReplace(data, opts...)
	return req, err
}

// clientReplace validates members, a client's replace body decoded, as
// ParseReplace does.
func (r *resourceCore) clientReplace(members map[string]any, opts []PatchOption) (*ReplaceRequest, error) {
	req := &ReplaceRequest{schema: r.patchSchema}
	carried := r.responseColumns()
	for _, name := range slices.Sorted(maps.Keys(members)) {
		pointer := core.FormatPointer(name)
		ps, inSchema := r.patchSchema.Path(pointer)
		writable := inSchema && writesWhole(ps)
		column, responds := carried[name]
		value := members[name]
		switch {
		case writable && ps.Relation != nil && value == nil:
			// A get answers a relation field it does not fill as null.
			value = []any{}
		case writable && responds && column != "" && ps.RefusesClear(value):
			req.held = append(req.held, heldMember{name: name, column: column, clears: true})
			continue
		case writable:
		case responds && column != "":
			req.held = append(req.held, heldMember{name: name, column: column, value: value})
			continue
		case responds:
			err := core.NewError(ECodeMemberNotWritable, fmt.Sprintf("member %q is not written by a replace: the resource stores no column of it", name),
				core.WithPath(pointer), core.WithField(name))
			return nil, err
		case inSchema:
			err := core.NewError(ECodeMemberNotWritable, fmt.Sprintf("member %q is not written by a replace: its operations allow no replace", name),
				core.WithPath(pointer), core.WithField(name))
			return nil, err
		}
		// A member no field has stays among the writes, so the patch's
		// validation refuses it as a patch refuses it (E2076).
		req.writes = append(req.writes, patch.RawPatchOp{Op: replaceOp, Path: pointer, Value: value, HasValue: true})
	}
	parsed, err := patch.NewParser(r.patchSchema, r.cfg).ParseMembers(req.writes)
	if err != nil {
		return nil, err
	}
	_, err = applyPatchOptions(parsed, opts)
	if err != nil {
		return nil, err
	}
	req.resets, err = r.replaceResets(members, carried)
	if err != nil {
		return nil, err
	}
	return req, nil
}

// replaceResets are the members of the patch schema a client's replace
// body, members, leaves out that a response carries (carried) and that a
// replace writes (writesWhole), in key order: each is reset at the
// replace. A left-out member the replace requires (replaceRequires) is
// E2090, naming the first by member name, as a create's (checkRequired)
// and the clients' do: a key escapes "/" and "~", so key order is not
// member order.
func (r *resourceCore) replaceResets(members map[string]any, carried map[string]string) ([]resetMember, error) {
	var resets []resetMember
	var missing []string
	for key, ps := range r.patchSchema.Paths() {
		name, err := core.ParsePointer(key)
		if err != nil || len(name) != 1 {
			continue
		}
		_, named := members[name[0]]
		if named || !writesWhole(ps) {
			continue
		}
		def, declared := r.writes.defaults[ps.SQLColumn]
		defaulted := declared && def.appliesOn(core.WriteReplace)
		_, responds := carried[name[0]]
		if replaceRequires(ps, responds, defaulted) {
			missing = append(missing, name[0])
			continue
		}
		if responds {
			resets = append(resets, resetMember{key: key, path: ps})
		}
	}
	if len(missing) == 0 {
		return resets, nil
	}
	slices.Sort(missing)
	err := core.NewError(ECodeRequiredMember, fmt.Sprintf("a replace body must name member %q", missing[0]),
		core.WithPath(core.FormatPointer(missing[0])), core.WithField(missing[0]))
	return nil, err
}

// replaceRequires reports whether a replace body must name the member of
// path p: one required on replace, or one a response carries (responds)
// that declares no default a replace applies (defaulted) and whose field
// holds no NULL or allows no remove, which a replace that left it out
// could not reset to NULL. A relation's member never is: left out, its
// memberships empty. The schema document's replace section marks each such
// member required.
func replaceRequires(p *patch.PathSchema, responds, defaulted bool) bool {
	if p.Required.Has(core.WriteReplace) {
		return true
	}
	if !responds || p.Relation != nil || defaulted {
		return false
	}
	resettable := p.Nullable() && p.AllowsOp(patch.PatchOpRemove)
	requires := !resettable
	return requires
}

// ServerReplace is a replace the server makes of row: every field the
// server writes (`quarry:"patch"`, `"create"`, `"server"`, the
// memberships of Writable relations T has a field of), each taken from row
// as it is and held to what a server patch of its field takes, none left
// to a default; a nil relation field empties its memberships. The key, the
// tenant, the lifecycle columns, read-only fields and a field whose
// operations allow no replace (an append-only array's) are neither
// written nor compared, so row may be one the server read or built, and a
// Writable relation T has no field of keeps its memberships. A nil field
// whose operations allow no remove is held to the stored NULL, as
// ParseReplace holds a client's null (E2064 where a value is stored).
func (r *Resource[T]) ServerReplace(row T) (*ReplaceRequest, error) {
	rv := reflect.ValueOf(&row).Elem()
	req, err := r.core.serverReplace(rv)
	return req, err
}

// serverReplace is ServerReplace of row, a T.
func (r *resourceCore) serverReplace(rv reflect.Value) (*ReplaceRequest, error) {
	req := &ReplaceRequest{schema: r.patchSchema}
	for key, ps := range r.serverPatchSchema.Paths() {
		name, err := core.ParsePointer(key)
		if err != nil || len(name) != 1 || !writesWhole(ps) {
			continue
		}
		value, held, err := r.memberValue(rv, name[0], ps)
		if err != nil {
			return nil, err
		}
		if !held {
			continue
		}
		if ps.Relation != nil && isNilSlice(value) {
			value = []any{}
		}
		if ps.SQLColumn != "" && ps.RefusesClear(value) {
			req.held = append(req.held, heldMember{name: name[0], column: ps.SQLColumn, clears: true})
			continue
		}
		req.writes = append(req.writes, patch.RawPatchOp{Op: replaceOp, Path: key, Value: value, HasValue: true})
	}
	_, err := patch.NewParser(r.serverPatchSchema, r.cfg).ParseMembers(req.writes)
	if err != nil {
		return nil, err
	}
	return req, nil
}

// isNilSlice reports whether v is nil or a nil slice: a relation field
// that holds no keys, whose memberships a server's replace empties.
func isNilSlice(v any) bool {
	if v == nil {
		return true
	}
	rv := reflect.ValueOf(v)
	isNil := rv.Kind() == reflect.Slice && rv.IsNil()
	return isNil
}

// Replace writes req over the row of key under scope s, as Update writes a
// patch by key: under the floor a list in s reads (the tenant, live rows,
// s.Policy), in one transaction, or under a savepoint of the caller's
// (In), with the declared lifecycle columns, the call's options and the
// resource's observer, its stages reported as OperationReplace. A row
// whose columns the replace leaves as they are counts as written unless
// SkipUnchanged, which reports it Unchanged and leaves its stamps and
// version, so its ETag does not move, unless the replace moves its
// relation memberships: that writes the row. Members the body named that the
// replace does not write are compared with the stored row once the row is
// locked, before anything is written: one that differs is E2092 and
// nothing is written. A key the scope reaches no row of is ErrNotFound: a
// replace never creates a row. A conditional replace runs in the caller's
// own transaction after a get with ForUpdate (Provider.Transact).
func (r *Resource[T]) Replace(ctx context.Context, req *ReplaceRequest, key Key, s Scope, opts ...UpdateOption) (UpdateResult[T], error) {
	replaced, err := r.core.replace(ctx, req, key, s, opts)
	if err != nil {
		return UpdateResult[T]{}, err
	}
	res := typedUpdate[T](replaced)
	return res, nil
}

// replace is Replace's result.
func (r *resourceCore) replace(ctx context.Context, req *ReplaceRequest, key Key, s Scope, opts []UpdateOption) (rowsUpdate, error) {
	err := r.ready(ctx, s)
	if err != nil {
		return rowsUpdate{}, err
	}
	cfg := newUpdateConfig(opts)
	update, err := r.composeReplaceUpdate(ctx, req, key, s, cfg)
	if err != nil {
		return rowsUpdate{}, err
	}
	sink := &updateSink{r: r, keys: 1}
	judge := r.judging(ctx, cfg, update.Options, onePatch(update.Patch))
	sink.judge = func(targets rowSlice) error {
		heldErr := r.judgeHeld(req.held, targets)
		if heldErr != nil || judge == nil {
			return heldErr
		}
		judged := judge(targets)
		return judged
	}
	err = r.exec.Update(ctx, update, sink)
	if err != nil {
		err = refusedBy(err)
		return rowsUpdate{}, err
	}
	replaced := sink.result()
	changed := replaced.changed.len()
	unchanged := replaced.unchanged.len()
	if changed == 0 && unchanged == 0 {
		err = fmt.Errorf("quarry: %s: replace: %w", r.table, ErrNotFound)
		return rowsUpdate{}, err
	}
	return replaced, nil
}

// ReplacePlan is a replace compiled for its resource's provider
// (BuildReplace): the update Replace runs, described under
// OperationReplace, and the judgment of the members its body named that
// it does not write (Judge).
type ReplacePlan[T any] struct {
	*UpdatePlan
	core *resourceCore
	held []heldMember
}

// Judges reports whether the replace's body named members it does not
// write, which Judge compares with the row as it stands: the plan then has
// Current, unless Owner writes no column (Assigns), when Owner's SELECT
// reads and locks the row Judge compares.
func (p *ReplacePlan[T]) Judges() bool {
	judges := len(p.held) > 0
	return judges
}

// Judge refuses the replace when a member its body named that it does not
// write differs from the stored value of targets, the row as it stands
// under its lock: E2092, or E2064 for a null that would clear a value no
// patch may clear, naming the first in member order, and nothing is to be
// written. Call it with the rows Current returned, before Owner runs, or
// for a plan without Current with the rows Owner returned, before
// Relations; then roll back on its error. A plan that judges nothing
// (Judges) passes every row.
func (p *ReplacePlan[T]) Judge(targets []T) error {
	err := p.core.judgeHeld(p.held, rowsOf(targets))
	return err
}

// BuildReplace compiles a replace of req over the row of key under scope s
// into the plan Replace runs, composed as Replace composes it, with opts
// and ctx passed to the DefaultFuncs of the members it resets. Run it in
// one transaction: Current, Lock and Conflict when the plan has them, then
// Judge of the rows Current returned, then Owner, then, for the keys of the
// rows Owner and Current returned, Relations, Touch and Reread (UpdatePlan);
// a plan without Current judges Owner's rows before Relations. Neither
// Current nor Owner returning a row is ErrNotFound: a replace never
// creates one. The SQL is the provider's dialect's, typed as BuildList's
// is by the catalog the provider's checks have read.
func (r *Resource[T]) BuildReplace(ctx context.Context, req *ReplaceRequest, key Key, s Scope, opts ...UpdateOption) (*ReplacePlan[T], error) {
	update, err := r.core.buildReplace(ctx, req, key, s, opts)
	if err != nil {
		return nil, err
	}
	plan := &ReplacePlan[T]{UpdatePlan: update, core: r.core, held: req.held}
	return plan, nil
}

// buildReplace is the update BuildReplace's plan runs.
func (r *resourceCore) buildReplace(ctx context.Context, req *ReplaceRequest, key Key, s Scope, opts []UpdateOption) (*UpdatePlan, error) {
	cfg := newUpdateConfig(opts)
	err := cfg.unjudged(r.table, "BuildReplace")
	if err != nil {
		return nil, err
	}
	update, err := r.composeReplaceUpdate(ctx, req, key, s, cfg)
	if err != nil {
		return nil, err
	}
	compiled, err := sqlplan.CompileUpdate(r.dialect, update)
	if err != nil {
		return nil, err
	}
	plan := r.updatePlan(compiled, update)
	return plan, nil
}

// composeReplaceUpdate composes req over the row of key under s as the
// update Replace runs (composeReplace, composeUpdate), reported under
// OperationReplace, and judged (backend.UpdateRequest.Judged) when the
// body named members the replace does not write. The DefaultFuncs of the
// members it resets read the instant the update stamps from (WriteTime).
func (r *resourceCore) composeReplaceUpdate(ctx context.Context, req *ReplaceRequest, key Key, s Scope, cfg updateConfig) (backend.UpdateRequest, error) {
	now := r.cfg.Now()
	parsed, err := r.composeReplace(withWriteTime(ctx, now), req)
	if err != nil {
		return backend.UpdateRequest{}, err
	}
	update, err := r.composeUpdate(parsed, ByKey(key), s, cfg, now)
	if err != nil {
		return backend.UpdateRequest{}, err
	}
	update.Operation = OperationReplace
	update.Judged = update.Judged || len(req.held) > 0
	return update, nil
}

// composeReplace is req as the patch Update runs: its writes, then each
// member it resets (absentMembers), held to the server patch schema.
func (r *resourceCore) composeReplace(ctx context.Context, req *ReplaceRequest) (*patch.ParsedPatch, error) {
	if req == nil || req.schema != r.patchSchema {
		err := fmt.Errorf("quarry: %s: replace: %w", r.table, ErrForeign)
		return nil, err
	}
	resets, err := r.absentMembers(ctx, req.resets)
	if err != nil {
		err = fmt.Errorf("quarry: %s: replace: %w", r.table, err)
		return nil, err
	}
	ops := slices.Concat(req.writes, resets)
	parsed, err := patch.NewParser(r.serverPatchSchema, r.cfg).ParseMembers(ops)
	return parsed, err
}

// absentMembers are the operations that reset resets, the members a
// client's replace left out: a relation's memberships emptied, a column's
// value its default (Default, GeneratedDefault's DefaultFunc called with
// ctx) or NULL. A DefaultFunc that fails, or a default its field does not
// take, is the server's error, never the request's.
func (r *resourceCore) absentMembers(ctx context.Context, resets []resetMember) ([]patch.RawPatchOp, error) {
	ops := make([]patch.RawPatchOp, 0, len(resets))
	for _, m := range resets {
		value, err := r.resetValue(ctx, m.path)
		if err != nil {
			return nil, err
		}
		ops = append(ops, patch.RawPatchOp{Op: replaceOp, Path: m.key, Value: value, HasValue: true})
	}
	_, err := patch.NewParser(r.serverPatchSchema, r.cfg).ParseMembers(ops)
	if err != nil {
		err = fmt.Errorf("a reset member is not a value its field takes: %s", err.Error())
		return nil, err
	}
	return ops, nil
}

// resetValue is the value a replace resets the member of path ps to: no
// keys for a relation, else its column's default on replace, or NULL.
func (r *resourceCore) resetValue(ctx context.Context, ps *patch.PathSchema) (any, error) {
	if ps.Relation != nil {
		return []any{}, nil
	}
	def, declared := r.writes.defaults[ps.SQLColumn]
	if !declared || !def.appliesOn(core.WriteReplace) {
		return nil, nil
	}
	if def.kind != defaultGenerated {
		return def.value, nil
	}
	fn := r.bindings.defaultFuncs[ps.SQLColumn]
	value, err := fn(ctx)
	if err != nil {
		err = fmt.Errorf("DefaultFunc of column %s: %w", ps.SQLColumn, err)
		return nil, err
	}
	return value, nil
}

// judgeHeld refuses targets, a replace's row as it stands under its lock,
// when a member held, one the body named that the replace does not write,
// differs from the stored value (sameStoredValue): E2092, naming the first
// in member order.
func (r *resourceCore) judgeHeld(held []heldMember, targets rowSlice) error {
	for i := range targets.len() {
		err := r.judgeRow(held, targets.at(i))
		if err != nil {
			return err
		}
	}
	return nil
}

// judgeRow is judgeHeld of one row.
func (r *resourceCore) judgeRow(held []heldMember, row reflect.Value) error {
	for _, m := range held {
		stored, err := r.columnValue(row, m.column)
		if err != nil {
			return err
		}
		storedJSON, err := json.Marshal(stored)
		if err != nil {
			err = fmt.Errorf("quarry: %s: member %s: stored value: %w", r.table, m.name, err)
			return err
		}
		sentJSON, err := json.Marshal(m.value)
		if err != nil {
			err = fmt.Errorf("quarry: %s: member %s: %w", r.table, m.name, err)
			return err
		}
		same, err := sameStoredValue(r.columnTypeInfo(m.column), storedJSON, sentJSON)
		if err != nil {
			err = fmt.Errorf("quarry: %s: member %s: %w", r.table, m.name, err)
			return err
		}
		if same {
			continue
		}
		pointer := core.FormatPointer(m.name)
		if m.clears {
			refused := core.NewError(patch.ECodeOpNotAllowed, fmt.Sprintf("member %q is null, which clears the stored value, and its operations allow no remove", m.name),
				core.WithPath(pointer), core.WithField(m.name))
			return refused
		}
		refused := core.NewError(ECodeStoredValueDiffers, fmt.Sprintf("member %q is not written by a replace, and its value is not the stored one", m.name),
			core.WithPath(pointer), core.WithField(m.name))
		return refused
	}
	return nil
}

// sameStoredValue reports whether sent, a replace body member's JSON, holds
// the value stored, the JSON a get answers for the member, of a column of
// type t: whether the two have one stored text (storedText), so 5.0 for an
// integer, a timestamp at the same instant, a UUID in either case or a
// document with its members in another order is the stored value. A sent
// value that is no JSON is not the stored one.
func sameStoredValue(t core.TypeInfo, stored, sent []byte) (bool, error) {
	storedValue, err := storedText(t, stored)
	if err != nil {
		err = fmt.Errorf("stored value: %w", err)
		return false, err
	}
	sentValue, err := storedText(t, sent)
	if err != nil {
		return false, nil
	}
	same := storedValue == sentValue
	return same, nil
}

// numberText is the JSON number literal data holds, as a number or as a
// string that spells one; false for any other value.
func numberText(data []byte) (string, bool) {
	text, ok := jsonScalar(data)
	if !ok || text == "" {
		return "", false
	}
	// A JSON number starts with a minus or a digit; json.Valid then holds
	// the rest of it to the grammar, which no literal true, null or string
	// passes from that start.
	start := text[0]
	numeric := start == '-' || ('0' <= start && start <= '9')
	if !numeric || !json.Valid([]byte(text)) {
		return "", false
	}
	return text, true
}

func jsonScalar(data []byte) (string, bool) {
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()
	var v any
	err := decoder.Decode(&v)
	if err != nil {
		return "", false
	}
	switch s := v.(type) {
	case string:
		return s, true
	case json.Number:
		text := s.String()
		return text, true
	}
	return "", false
}
