package quarry

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"math/big"
	"mime"
	"reflect"
	"slices"
	"strconv"

	"github.com/ashtonian/pkg/quarry/core"
	"github.com/ashtonian/pkg/quarry/internal/canonical"
	"github.com/ashtonian/pkg/quarry/internal/httpjson"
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
type heldMember struct {
	name   string
	column string
	value  any
}

// ParseReplace validates body, one JSON object, as the replacement of one
// row: what a get answers for it, every member by its JSON name.
//
// Each member a patch writes (`quarry:"patch"`, the memberships of
// Writable relations) is held to what a patch of its field takes, as a
// replace operation of the whole member: a document is replaced, not
// merged, and a relation's memberships become exactly the keys given, none
// for null, which a get answers for a relation field it does not fill.
//
// A member a response carries that the replace does not write — the key,
// the tenant, a lifecycle column, a `quarry:"create"`, `"server"`,
// computed or read-only field — may be left out or carry the stored value,
// which Replace compares under the row's lock (E2092 otherwise). A member
// the resource stores no column of (a field the service fills) is E2091,
// as in a create: there is no stored value to hold it to. A member no
// field has is E2076, as in a patch.
//
// A writable member a response carries that the body leaves out is reset
// at the replace: to its default (Default, DefaultFunc), or NULL, and a
// relation's memberships emptied. One that is required, or whose field
// holds no NULL and declares no default, is E2090. A writable member no
// response carries — a Writable relation T has no field of, a patch column
// the resource does not read (ReadColumns) — is not part of what the
// client read, so leaving it out keeps it as stored.
func (r *resourceCore) ParseReplace(body []byte, opts ...PatchOption) (*ReplaceRequest, error) {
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
// type is E2086. A read that fails is a *BodyReadError.
func (r *resourceCore) ParseReplaceRequest(contentType string, body io.Reader, opts ...PatchOption) (*ReplaceRequest, error) {
	media, _, err := mime.ParseMediaType(contentType)
	if err != nil || media != httpjson.MediaType {
		err = core.NewError(patch.ECodeInvalidJSON, "a replace body is "+httpjson.MediaType, core.WithParameter("content-type"))
		return nil, err
	}
	data, err := r.readBody(body, r.cfg.PatchBodyLimit(), "replace")
	if err != nil {
		return nil, err
	}
	req, err := r.ParseReplace(data, opts...)
	return req, err
}

// clientReplace validates members, a client's replace body decoded, as
// ParseReplace does.
func (r *resourceCore) clientReplace(members map[string]any, opts []PatchOption) (*ReplaceRequest, error) {
	req := &ReplaceRequest{schema: r.patchSchema}
	carried := r.responseColumns()
	for _, name := range slices.Sorted(maps.Keys(members)) {
		pointer := core.FormatPointer(name)
		ps, writable := r.patchSchema.Path(pointer)
		column, responds := carried[name]
		value := members[name]
		switch {
		case writable && ps.Relation != nil && value == nil:
			// A get answers a relation field it does not fill as null.
			value = []any{}
		case writable:
		case responds && column != "":
			req.held = append(req.held, heldMember{name: name, column: column, value: value})
			continue
		case responds:
			err := core.NewError(ECodeMemberNotWritable, fmt.Sprintf("member %q is not written by a replace: the resource stores no column of it", name),
				core.WithPath(pointer), core.WithField(name))
			return nil, err
		}
		// A member no field has stays among the writes, so the patch's
		// validation refuses it as a patch refuses it (E2076).
		req.writes = append(req.writes, patch.RawPatchOp{Op: replaceOp, Path: pointer, Value: value, HasValue: true})
	}
	parsed, err := patch.NewParser(r.patchSchema, r.cfg).ParseOps(req.writes)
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
// body, members, leaves out that a response carries (carried), in member
// order: each is reset at the replace. A left-out member that is required
// (patch.PathSchema.Required), or a column's whose field holds no NULL and
// that declares no default, which the replace could not reset, is E2090,
// naming the first in member order. A relation's member is never
// required: left out, its memberships empty.
func (r *resourceCore) replaceResets(members map[string]any, carried map[string]string) ([]resetMember, error) {
	var resets []resetMember
	var missing []string
	for key, ps := range r.patchSchema.Paths() {
		name, err := core.ParsePointer(key)
		if err != nil || len(name) != 1 {
			continue
		}
		_, named := members[name[0]]
		if named {
			continue
		}
		_, defaulted := r.writes.defaults[ps.SQLColumn]
		resettable := ps.Relation != nil || ps.Nullable() || defaulted
		_, responds := carried[name[0]]
		if ps.Required || (responds && !resettable) {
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
	err := core.NewError(ECodeRequiredMember, fmt.Sprintf("a replace body must name member %q", missing[0]),
		core.WithPath(core.FormatPointer(missing[0])), core.WithField(missing[0]))
	return nil, err
}

// ServerReplace is a replace the server makes of row: every field the
// server writes (`quarry:"patch"`, `"create"`, `"server"`, the
// memberships of Writable relations T has a field of), each taken from row
// as it is and held to what a server patch of its field takes, none left
// to a default; a nil relation field empties its memberships. The key, the
// tenant, the lifecycle columns and read-only fields are neither written
// nor compared, so row may be one the server read or built, and a Writable
// relation T has no field of keeps its memberships.
func (r *Resource[T]) ServerReplace(row T) (*ReplaceRequest, error) {
	rv := reflect.ValueOf(row)
	req := &ReplaceRequest{schema: r.patchSchema}
	for key, ps := range r.serverPatchSchema.Paths() {
		name, err := core.ParsePointer(key)
		if err != nil || len(name) != 1 {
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
		req.writes = append(req.writes, patch.RawPatchOp{Op: replaceOp, Path: key, Value: value, HasValue: true})
	}
	_, err := patch.NewParser(r.serverPatchSchema, r.cfg).ParseOps(req.writes)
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
// version, so its ETag does not move. Members the body named that the
// replace does not write are compared with the stored row once the row is
// locked, before anything is written: one that differs is E2092 and
// nothing is written. A key the scope reaches no row of is ErrNotFound: a
// replace never creates a row. A conditional replace runs in the caller's
// own transaction after a get with ForUpdate (Provider.Transact).
func (r *Resource[T]) Replace(ctx context.Context, req *ReplaceRequest, key Key, s Scope, opts ...UpdateOption) (UpdateResult[T], error) {
	err := r.ready(ctx, s)
	if err != nil {
		return UpdateResult[T]{}, err
	}
	parsed, err := r.composeReplace(ctx, req)
	if err != nil {
		return UpdateResult[T]{}, err
	}
	update, err := r.composeUpdate(parsed, ByKey(key), s, opts)
	if err != nil {
		return UpdateResult[T]{}, err
	}
	update.Operation = OperationReplace
	sink := &updateSink[T]{r: r, keys: 1}
	if len(req.held) > 0 {
		update.Judged = true
		sink.judge = func(targets []T) error {
			judged := r.judgeHeld(req.held, targets)
			return judged
		}
	}
	err = r.exec.Update(ctx, update, sink)
	if err != nil {
		return UpdateResult[T]{}, err
	}
	result := sink.result()
	if len(result.Changed) == 0 && len(result.Unchanged) == 0 {
		err = fmt.Errorf("quarry: %s: replace: %w", r.table, ErrNotFound)
		return UpdateResult[T]{}, err
	}
	return result, nil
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
	parsed, err := patch.NewParser(r.serverPatchSchema, r.cfg).ParseOps(ops)
	return parsed, err
}

// absentMembers are the operations that reset resets, the members a
// client's replace left out: a relation's memberships emptied, a column's
// value its default (Default, DefaultFunc called with ctx) or NULL. A
// DefaultFunc that fails, or a default its field does not take, is the
// server's error, never the request's.
func (r *resourceCore) absentMembers(ctx context.Context, resets []resetMember) ([]patch.RawPatchOp, error) {
	ops := make([]patch.RawPatchOp, 0, len(resets))
	for _, m := range resets {
		value, err := r.resetValue(ctx, m.path)
		if err != nil {
			return nil, err
		}
		ops = append(ops, patch.RawPatchOp{Op: replaceOp, Path: m.key, Value: value, HasValue: true})
	}
	_, err := patch.NewParser(r.serverPatchSchema, r.cfg).ParseOps(ops)
	if err != nil {
		err = fmt.Errorf("a reset member is not a value its field takes: %s", err.Error())
		return nil, err
	}
	return ops, nil
}

// resetValue is the value a replace resets the member of path ps to: no
// keys for a relation, else its column's default, or NULL.
func (r *resourceCore) resetValue(ctx context.Context, ps *patch.PathSchema) (any, error) {
	if ps.Relation != nil {
		return []any{}, nil
	}
	def, defaulted := r.writes.defaults[ps.SQLColumn]
	if !defaulted {
		return nil, nil
	}
	if def.kind != defaultFunc {
		return def.value, nil
	}
	value, err := def.fn(ctx)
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
func (r *Resource[T]) judgeHeld(held []heldMember, targets []T) error {
	codec := r.cfg.GetCodec()
	for _, row := range targets {
		rv := reflect.ValueOf(row)
		for _, m := range held {
			stored, err := r.columnValue(rv, m.column)
			if err != nil {
				return err
			}
			storedJSON, err := codec.Encode(stored)
			if err != nil {
				err = fmt.Errorf("quarry: %s: member %s: stored value: %w", r.table, m.name, err)
				return err
			}
			sentJSON, err := codec.Encode(m.value)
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
			refused := core.NewError(ECodeStoredValueDiffers, fmt.Sprintf("member %q is not written by a replace, and its value is not the stored one", m.name),
				core.WithPath(pointer), core.WithField(m.name))
			return refused
		}
	}
	return nil
}

// sameStoredValue reports whether sent, a replace body member's JSON, holds
// the value stored, the JSON a get answers for the member, of a column of
// type t: as JSON documents compare (canonical.Document: whatever the
// spacing and member order, a number by its value and scale), or else as
// the column compares its values: a number by its value (sameNumber), and
// a value type by its canonical text (canonical.KindOf), so 5.0 for an
// integer, a timestamp at the same instant or a UUID in either case is the
// stored value. A sent value the column's kind cannot read is not the
// stored one.
func sameStoredValue(t core.TypeInfo, stored, sent []byte) (bool, error) {
	storedDoc, err := canonical.Text(canonical.Document, stored)
	if err != nil {
		err = fmt.Errorf("stored value: %w", err)
		return false, err
	}
	sentDoc, err := canonical.Text(canonical.Document, sent)
	if err != nil {
		return false, nil
	}
	if storedDoc == sentDoc {
		return true, nil
	}
	kind, typed := canonical.KindOf(t)
	if !typed {
		same := sameNumber(t.Type, stored, sent)
		return same, nil
	}
	if kind == canonical.Document {
		return false, nil
	}
	var storedValue, sentValue any = stored, sent
	if !kind.IsArray() {
		var ok bool
		storedValue, ok = jsonScalar(stored)
		if !ok {
			return false, nil
		}
		sentValue, ok = jsonScalar(sent)
		if !ok {
			return false, nil
		}
	}
	storedText, err := canonical.Text(kind, storedValue)
	if err != nil {
		return false, nil
	}
	sentText, err := canonical.Text(kind, sentValue)
	if err != nil {
		return false, nil
	}
	same := storedText == sentText
	return same, nil
}

// jsonScalar is the string or number data, one JSON scalar, holds, a
// number as its literal's text; false for anything else.
// sameNumber reports whether stored and sent, JSON numbers or strings that
// spell one (`json:",string"`), hold one value of a column of type t: an
// integer's exactly, whatever the spelling (5, 5.0, 50e-1), a float's as a
// float64 holds it. A column of any other type canonical.KindOf leaves as
// stored (text, a boolean) has no value its document text does not give.
func sameNumber(t core.FieldType, stored, sent []byte) bool {
	if t != core.FieldTypeInt && t != core.FieldTypeFloat {
		return false
	}
	storedText, ok := numberText(stored)
	if !ok {
		return false
	}
	sentText, ok := numberText(sent)
	if !ok {
		return false
	}
	if t == core.FieldTypeFloat {
		storedFloat, err := strconv.ParseFloat(storedText, 64)
		if err != nil {
			return false
		}
		sentFloat, err := strconv.ParseFloat(sentText, 64)
		if err != nil {
			return false
		}
		same := storedFloat == sentFloat
		return same
	}
	storedRat, ok := new(big.Rat).SetString(storedText)
	if !ok {
		return false
	}
	sentRat, ok := new(big.Rat).SetString(sentText)
	if !ok {
		return false
	}
	same := storedRat.Cmp(sentRat) == 0
	return same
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
