package quarry

import (
	"bytes"
	"encoding/json/jsontext"
	"errors"
	"fmt"
	"io"
	"maps"
	"reflect"
	"slices"

	"github.com/ashtonian/pkg/quarry/core"
	"github.com/ashtonian/pkg/quarry/internal/httpjson"
	"github.com/ashtonian/pkg/quarry/patch"
)

// The codes a create body and a create batch are refused with.
const (
	// ECodeRequiredMember is a create body without a member it must name: a
	// field whose required tag names create, a key column under ClientKeys,
	// or under ClientOrGeneratedKeys a key column that a body naming
	// another leaves out; and a replace body without one it must name
	// (replaceRequires).
	ECodeRequiredMember = core.CodeRequiredMember
	// ECodeMemberNotWritable is a create body naming a member the client
	// does not write on a create: a `quarry:"server"` or read-only field,
	// the tenant, soft-delete or a lifecycle column, a computed column, the
	// key under GeneratedKeys or DatabaseKeys, or a field whose operations
	// allow no replace.
	ECodeMemberNotWritable = core.CodeMemberNotWritable
	// ECodeTooManyCreateRows is a create batch of more rows than its
	// MaxRows (Limits).
	ECodeTooManyCreateRows = core.CodeTooManyCreateRows
	// ECodeDuplicateBatchRows is a create batch two of whose rows share a
	// key or the values of a declared unique constraint.
	ECodeDuplicateBatchRows = core.CodeDuplicateBatchRows
)

// CreateRequest is one row a create writes, validated against its
// resource: the members its body names, each written whole and held to what
// a replace of its field takes (type, enum, bounds, document schema,
// PatchPolicy). Only
// a resource's parsers make one (ParseCreate, ParseCreateBatch,
// ParseCreateRequest, ServerCreate, ServerCreateMap), and only that
// resource's creates write it (ErrForeign).
type CreateRequest struct {
	// body is the members a create schema validated: a client's, or the
	// key and create members of a server's.
	body *patch.ParsedPatch
	// server is the members only the server writes (`quarry:"server"`),
	// validated by the server patch schema; nil for a client's request.
	server *patch.ParsedPatch
	// members are every member the request names, by its JSON name, a
	// server's included: what a create that merges a conflicting row
	// writes into the existing one (OnConflict, MergeExisting).
	members map[string]any
	// opts are the options the members were validated under, which the
	// merge's patch is held to as well.
	opts []PatchOption
	// serverMade marks a request the server made (ServerCreateMap), whose
	// merge writes what a server's patch writes.
	serverMade bool
}

// ParseCreate validates body, one JSON object, as a create of one row: its
// members by their JSON names, each written whole and held to what a
// replace of its field takes, the memberships of Writable relations
// included. A typed document is stored as its type writes it: decoded into
// its Go type and encoded again, a member it leaves out at its zero value,
// and a null where its type holds none is E2077, as in a replace. A member
// the client does not write on a create is E2091 naming it; a member no
// field has is E2076, as in a patch; a required member, or a key column
// under ClientKeys, that the body leaves out is E2090. Under
// ClientOrGeneratedKeys the body names every key
// column but the tenant's, or none and takes the KeyGenerator's key, and
// one naming part of the key is E2090. A key value whose text (KeyTexts)
// is "", "." or ".." is E2077 naming its member: URL parsing drops such a
// segment from a path, so no item route would reach the row, and
// client.ItemPath refuses the value alike. A `null` member clears a
// nullable field. A member left out takes its default at the create
// (Default, GeneratedDefault), or NULL.
func (a *resourceAPI) ParseCreate(body []byte, opts ...PatchOption) (*CreateRequest, error) {
	r := a.core
	members, err := r.decodeMembers(body, "create")
	if err != nil {
		return nil, err
	}
	req, err := r.clientCreate(members, opts)
	return req, err
}

// decodeMembers is body, a request's JSON object, decoded by the JSON
// decoder (core.WithJSONDecoder) into its members: a body over MaxInputSize
// is E2063, and one that is not a JSON object E2086, naming request.
func (r *resourceCore) decodeMembers(body []byte, request string) (map[string]any, error) {
	cfg := r.cfg.Effective()
	if cfg.MaxInputSize > 0 && len(body) > cfg.MaxInputSize {
		err := core.NewError(patch.ECodeInputTooLarge, fmt.Sprintf("input size %d exceeds maximum %d bytes", len(body), cfg.MaxInputSize))
		return nil, err
	}
	var members map[string]any
	err := r.decoder.Decode(body, &members)
	if err != nil || members == nil {
		err = core.NewError(patch.ECodeInvalidJSON, "a "+request+" body is a JSON object", core.WithCause(err))
		return nil, err
	}
	return members, nil
}

// clientCreate validates members, a client's create body decoded, as
// ParseCreate does.
func (r *resourceCore) clientCreate(members map[string]any, opts []PatchOption) (*CreateRequest, error) {
	err := r.checkCreateMembers(members, r.createSchema)
	if err != nil {
		return nil, err
	}
	body, err := patch.ParseCreateMembers(members, r.createSchema, r.cfg)
	if err != nil {
		return nil, err
	}
	body, err = applyPatchOptions(body, opts)
	if err != nil {
		return nil, err
	}
	err = r.checkRequired(members)
	if err != nil {
		return nil, err
	}
	err = r.checkWholeKey(members)
	if err != nil {
		return nil, err
	}
	err = r.checkKeyPath(body)
	if err != nil {
		return nil, err
	}
	req := &CreateRequest{body: body, members: members, opts: opts}
	return req, nil
}

// checkWholeKey refuses members, a create body's under
// ClientOrGeneratedKeys, that name some of the key's members and leave
// another out: E2090 naming the first left out in key order, since a row's
// key is its body's or the KeyGenerator's, never part of each.
func (r *resourceCore) checkWholeKey(members map[string]any) error {
	named := false
	missing := ""
	for _, member := range r.optionalKey {
		_, present := members[member]
		if present {
			named = true
			continue
		}
		if missing == "" {
			missing = member
		}
	}
	if !named || missing == "" {
		return nil
	}
	err := core.NewError(ECodeRequiredMember, fmt.Sprintf("a create body naming part of the key must name member %q", missing),
		core.WithPath(core.FormatPointer(missing)), core.WithField(missing))
	return err
}

// checkKeyPath refuses body, a client's create under ClientKeys or
// ClientOrGeneratedKeys, naming a key value no item path carries: one
// whose text is "", "." or "..", which URL parsing drops from a path
// (E2077 on its member). A value its column cannot hold is left to the
// create's own refusal (ErrKeyInvalid).
func (r *resourceCore) checkKeyPath(body *patch.ParsedPatch) error {
	if !r.writes.keys.bodyNames() {
		return nil
	}
	kc := r.keyColumns()
	for _, op := range body.Operations {
		column := slices.Index(kc.names, op.Schema.SQLColumn)
		if column < 0 {
			continue
		}
		types := kc.types[column : column+1]
		normalized, err := core.NormalizeKey(types, core.Key{op.Value})
		if err != nil {
			continue
		}
		text, err := core.CanonicalText(types[0], normalized[0])
		if err != nil {
			continue
		}
		switch text {
		case "", ".", "..":
		default:
			continue
		}
		name, err := core.ParsePointer(op.Path)
		if err != nil {
			return err
		}
		refused := core.NewError(patch.ECodePatchValueInvalid,
			fmt.Sprintf("invalid value for path '%s': key value %q has no item path, since URL parsing drops it from a path", op.Path, text),
			core.WithPath(op.Path), core.WithField(name[0]))
		return refused
	}
	return nil
}

// checkCreateMembers refuses a member of members, a create body's, that
// schema does not write (writesWhole) and that names a response field or
// a path of schema: E2091, naming the first in member order. A member no
// field has is left to the members' validation (E2076).
func (r *resourceCore) checkCreateMembers(members map[string]any, schema *patch.PatchSchema) error {
	responseColumns := r.responseColumns()
	for _, name := range slices.Sorted(maps.Keys(members)) {
		pointer := core.FormatPointer(name)
		ps, inSchema := schema.Path(pointer)
		_, responds := responseColumns[name]
		if inSchema && writesWhole(ps) {
			continue
		}
		if !inSchema && !responds {
			continue
		}
		err := core.NewError(ECodeMemberNotWritable, fmt.Sprintf("member %q is not written by a create", name),
			core.WithPath(pointer), core.WithField(name))
		return err
	}
	return nil
}

// writesWhole reports whether a create or a replace writes the member of
// path p: one its operations (patch_ops) let a patch replace, since either
// writes the member whole. A member they leave unwritable, an append-only
// array's, is written by the patches that may, never by a body.
func writesWhole(p *patch.PathSchema) bool {
	writes := p.AllowsOp(patch.PatchOpReplace)
	return writes
}

// responseColumns are the JSON members of the fields a response carries
// (maskable), each with its column: "" for a field the resource fills
// from no column of its own.
func (r *resourceCore) responseColumns() map[string]string {
	columns := memberColumns(r.maskable)
	return columns
}

// memberColumns are the JSON members of maskable's fields, each with its
// column ("" for none); nil for no fields.
func memberColumns(maskable map[string]maskField) map[string]string {
	if maskable == nil {
		return nil
	}
	columns := make(map[string]string, len(maskable))
	for _, f := range maskable {
		if f.member != "" {
			columns[f.member] = f.column
		}
	}
	return columns
}

// checkRequired refuses members, a create body's, that leave out a member
// the create schema requires on create (patch.PathSchema.Required): E2090,
// naming the first such member in member order.
func (r *resourceCore) checkRequired(members map[string]any) error {
	var missing []string
	for key, ps := range r.createSchema.Paths() {
		if !ps.Required.Has(core.WriteCreate) {
			continue
		}
		name, err := core.ParsePointer(key)
		if err != nil || len(name) != 1 {
			continue
		}
		_, present := members[name[0]]
		if !present {
			missing = append(missing, name[0])
		}
	}
	if len(missing) == 0 {
		return nil
	}
	slices.Sort(missing)
	err := core.NewError(ECodeRequiredMember, fmt.Sprintf("a create body must name member %q", missing[0]),
		core.WithPath(core.FormatPointer(missing[0])), core.WithField(missing[0]))
	return err
}

// ParseCreateBatch validates body, a JSON array of objects, as a create of
// a row an element, each validated as ParseCreate validates one, an
// element's error carrying its index. An array of more elements than the
// resource's MaxRows (WriteLimits) is E2096, refused as the element past
// the bound is read.
func (a *resourceAPI) ParseCreateBatch(body []byte, opts ...PatchOption) ([]*CreateRequest, error) {
	r := a.core
	cfg := r.cfg.Effective()
	if cfg.MaxInputSize > 0 && len(body) > cfg.MaxInputSize {
		err := core.NewError(patch.ECodeInputTooLarge, fmt.Sprintf("input size %d exceeds maximum %d bytes", len(body), cfg.MaxInputSize))
		return nil, err
	}
	limits, err := r.limits(Limits{})
	if err != nil {
		return nil, err
	}
	dec := jsontext.NewDecoder(bytes.NewReader(body))
	start, err := dec.ReadToken()
	kind := start.Kind()
	if err != nil || kind != '[' {
		err = core.NewError(patch.ECodeInvalidJSON, "a create batch is a JSON array of objects", core.WithCause(err))
		return nil, err
	}
	var (
		reqs    []*CreateRequest
		element jsontext.Value
		req     *CreateRequest
	)
	for dec.PeekKind() != ']' {
		i := len(reqs)
		if i == limits.MaxRows {
			err = core.NewError(ECodeTooManyCreateRows, fmt.Sprintf("a create batch holds at most %d rows", limits.MaxRows),
				core.WithIndex(i), core.WithCause(ErrTooManyRows))
			return nil, err
		}
		element, err = dec.ReadValue()
		if err != nil {
			err = core.NewError(patch.ECodeInvalidJSON, "a create batch is a JSON array of objects", core.WithIndex(i), core.WithCause(err))
			return nil, err
		}
		req, err = a.ParseCreate(element, opts...)
		if err != nil {
			err = batchRowError(err, i)
			return nil, err
		}
		reqs = append(reqs, req)
	}
	_, err = dec.ReadToken()
	if err == nil {
		_, err = dec.ReadToken()
	}
	if !errors.Is(err, io.EOF) {
		err = core.NewError(patch.ECodeInvalidJSON, "a create batch is one JSON array", core.WithCause(err))
		return nil, err
	}
	return reqs, nil
}

// batchRowError is err, a batch row's, carrying the row's index i when it
// is a *core.Error that names none.
func batchRowError(err error, i int) error {
	pe, ok := errors.AsType[*core.Error](err)
	if !ok || pe.Index != nil {
		return err
	}
	indexed := new(*pe)
	indexed.Index = &i
	return indexed
}

// ParseCreateRequest reads a create from an HTTP request body of
// contentType, application/json: one JSON object is a create of one row
// (ParseCreate), and a JSON array a batch (ParseCreateBatch). The body is
// read no further than its limit (core.ParserConfig's PatchBodyLimit), and
// a longer one is E2063; another media type is E2123. A read that fails is
// a *BodyReadError.
func (a *resourceAPI) ParseCreateRequest(contentType string, body io.Reader, opts ...PatchOption) ([]*CreateRequest, error) {
	r := a.core
	_, err := requestMedia(contentType, "create", httpjson.MediaType)
	if err != nil {
		return nil, err
	}
	data, err := r.readBody(body, r.cfg.PatchBodyLimit(), "create")
	if err != nil {
		return nil, err
	}
	trimmed := bytes.TrimLeft(data, " \t\r\n")
	if len(trimmed) > 0 && trimmed[0] == '[' {
		var reqs []*CreateRequest
		reqs, err = a.ParseCreateBatch(data, opts...)
		return reqs, err
	}
	req, err := a.ParseCreate(data, opts...)
	if err != nil {
		return nil, err
	}
	reqs := []*CreateRequest{req}
	return reqs, nil
}

// ServerCreate is a create of row the server makes: every field a create
// body or the server writes (`quarry:"patch"`, `"create"`, `"server"`, the
// memberships of Writable relations T has a field of) and the key under
// ClientKeys, each taken from row as it is, none left to a default. Under
// ClientOrGeneratedKeys it takes the key too, unless each of the key's
// fields holds its type's zero value, which leaves the key to the
// KeyGenerator. A value its field does not take is refused as a body's
// would be.
func (r *Resource[T]) ServerCreate(row T) (*CreateRequest, error) {
	members, err := r.core.serverCreateMembers(reflect.ValueOf(&row).Elem())
	if err != nil {
		return nil, err
	}
	req, err := r.ServerCreateMap(members)
	return req, err
}

// serverCreateMembers are the members ServerCreate takes from row, a T, by
// their JSON names (ServerCreateMap).
func (r *resourceCore) serverCreateMembers(rv reflect.Value) (map[string]any, error) {
	members := map[string]any{}
	for _, schema := range []*patch.PatchSchema{r.createSchema, r.serverPatchSchema} {
		for key, ps := range schema.Paths() {
			name, err := core.ParsePointer(key)
			if err != nil || len(name) != 1 {
				continue
			}
			_, done := members[name[0]]
			if done || !writesWhole(ps) {
				continue
			}
			value, held, err := r.memberValue(rv, name[0], ps)
			if err != nil {
				return nil, err
			}
			if held {
				members[name[0]] = value
			}
		}
	}
	r.leaveZeroKey(members)
	return members, nil
}

// leaveZeroKey removes the key's members from members, a ServerCreate's
// of a row, when each holds its type's zero value, so the KeyGenerator
// makes the key of a row that holds none (ClientOrGeneratedKeys).
func (r *declaration) leaveZeroKey(members map[string]any) {
	for _, member := range r.optionalKey {
		value := members[member]
		held := value != nil && !reflect.ValueOf(value).IsZero()
		if held {
			return
		}
	}
	for _, member := range r.optionalKey {
		delete(members, member)
	}
}

// ServerCreateMap is a create the server makes of values, a body's members
// by their JSON names: those a create body takes, and those only the server
// writes (`quarry:"server"`), each written whole as ParseCreate writes it.
// A member left out takes its default at the create, or NULL; a
// required member or a key column under ClientKeys left out is E2090, as
// is part of the key under ClientOrGeneratedKeys, where values naming none
// of the key take the KeyGenerator's, and a member no write sets E2091.
func (a *resourceAPI) ServerCreateMap(values map[string]any) (*CreateRequest, error) {
	r := a.core
	bodyMembers := map[string]any{}
	serverMembers := map[string]any{}
	for name, value := range values {
		pointer := core.FormatPointer(name)
		ps, created := r.createSchema.Path(pointer)
		if created && writesWhole(ps) {
			bodyMembers[name] = value
			continue
		}
		serverMembers[name] = value
	}
	err := r.checkCreateMembers(serverMembers, r.serverPatchSchema)
	if err != nil {
		return nil, err
	}
	body, err := patch.ParseCreateMembers(bodyMembers, r.createSchema, r.cfg)
	if err != nil {
		return nil, err
	}
	err = r.checkRequired(values)
	if err != nil {
		return nil, err
	}
	err = r.checkWholeKey(values)
	if err != nil {
		return nil, err
	}
	req := &CreateRequest{body: body, members: maps.Clone(values), serverMade: true}
	if len(serverMembers) == 0 {
		return req, nil
	}
	req.server, err = patch.ParseCreateMembers(serverMembers, r.serverPatchSchema, r.cfg)
	if err != nil {
		return nil, err
	}
	return req, nil
}

// memberValue is the value row, a reflect.Value of T, holds for member, a
// create schema's path ps: its column's field, or a relation field's;
// false for a relation T declares no field of (Related).
func (r *declaration) memberValue(rv reflect.Value, member string, ps *patch.PathSchema) (any, bool, error) {
	if ps.SQLColumn != "" {
		value, err := r.columnValue(rv, ps.SQLColumn)
		held := err == nil
		return value, held, err
	}
	fields, err := core.JSONFieldsOf(r.rowType)
	if err != nil {
		return nil, false, err
	}
	f, ok := fields.External(member)
	if !ok {
		return nil, false, nil
	}
	for rv.Kind() == reflect.Pointer && !rv.IsNil() {
		rv = rv.Elem()
	}
	fv, err := f.Value(rv)
	if err != nil {
		err = fmt.Errorf("quarry: %s: member %s: %w", r.table, member, err)
		return nil, false, err
	}
	value := fv.Interface()
	return value, true, nil
}
