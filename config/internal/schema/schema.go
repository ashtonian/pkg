package schema

import (
	"cmp"
	"fmt"
	"reflect"
	"slices"
	"sync"

	"github.com/ashtonian/pkg/config/internal/cfgerr"
	"github.com/ashtonian/pkg/config/internal/decode"
	"github.com/ashtonian/pkg/config/internal/keypath"
	"github.com/ashtonian/pkg/gowalker"
)

// The schema graph is the one reading of a config type every walk shares:
// which fields are keys, which values decode whole, and what is a map or a
// list of entries. It follows the rules config.Fields documents.

// NodeKind is what a value holds keys as.
type NodeKind uint8

const (
	NodeLeaf    NodeKind = iota // decoded whole: a scalar, a self-decoding struct, a map whose keys have no text, []byte
	NodeBranch                  // a struct whose fields are keys
	NodeMap                     // a map whose entries are keys, named by their keys' text (see KeyCodec)
	NodeList                    // a slice or array
	NodeDynamic                 // an interface: its shape is known only per value
)

// Node is a type as a walk reads it. One type has one node, whichever path
// reaches it.
type Node struct {
	Type   reflect.Type // dereferenced
	Kind   NodeKind
	Fields []*NodeField // NodeBranch, squashed fields in place, in declaration order
	ByKey  map[string]*NodeField
	View   *gowalker.Schema // NodeBranch: shared field identities and matching
	Elem   *Node            // NodeMap, NodeList
	Keys   *KeyCodec        // NodeMap
	// remain is a NodeBranch's config:",remain" field — its own, or one of a
	// struct it squashes — which collects the keys no other field takes;
	// AcceptsUnknown reports one. remainErr is why its remain declaration
	// cannot collect them.
	AcceptsUnknown bool
	Remain         *RemainField
	remainErr      error
	// Unkeyed is the index, from the branch's type through the structs it
	// squashes, of each exported field tagged config:"-": state a typed
	// section carries that no key reaches (see input.UnkeyedSections).
	Unkeyed [][]int
	// OpaqueUnsafe reports a value decoded whole that could hold a func,
	// channel or unsafe pointer: a comparison looks inside it.
	OpaqueUnsafe bool
}

// Keyless reports a section no key reaches into, such as a url.Userinfo: only
// the value itself says what it holds.
func (n *Node) Keyless() bool {
	keyless := len(n.Fields) == 0 && n.Remain == nil
	return keyless
}

// NodeField is a struct field that is a key of its branch.
type NodeField struct {
	Reload      string
	Key         string
	StructField reflect.StructField // the field declaring the key
	index       []int               // from the branch's type, through squashed structs
	tagged      bool                // the field, or a squashed struct holding it, is tagged sensitive:"true"
	named       bool                // one of its names looks like a credential's (see nameSensitive)
	Node        *Node
	access      *gowalker.Accessor
}

// RemainField is a branch's config:",remain" field: a map keyed by strings,
// each of whose entries is a key directly beneath the branch. It owns each
// key it collects, as an interface field owns what its value holds, and
// the field's tags are that owner's.
type RemainField struct {
	StructField reflect.StructField
	index       []int     // from the branch's type, through squashed structs
	keys        *KeyCodec // the map's key type's
	tagged      bool      // the field, or a squashed struct holding it, is tagged sensitive:"true"
	named       bool      // one of its names looks like a credential's (see nameSensitive)
	Reload      string    // its reload tag, or the innermost squashed struct's
}

// Node is the node of r's map type, whose element is what each key r
// collects holds, read through tier (MetadataOf, Of) from the map
// type's own graph: the field is not part of its branch's graph, and an
// element type holding the branch's own type would otherwise build that
// graph again within itself.
func (r *RemainField) Node(tier func(reflect.Type) (*Node, error)) (*Node, error) {
	node, err := tier(r.StructField.Type)
	return node, err
}

// whole reports whether r, at a position sensitive or not, is one value
// rather than its keys: it is sensitive, so the keys it collects may
// themselves be secrets.
func (r *RemainField) whole(sensitive bool) bool {
	whole := sensitive || r.tagged || r.named
	return whole
}

// Collects reports whether n's remain field collects key segment s: n is a
// branch with one, s names a member — a field or a quoted map key — and no
// field of n reads s's name by any spelling, as decoding gives a key to a
// field before its remain field.
func (n *Node) Collects(s keypath.Segment) bool {
	if n.Remain == nil || s.Kind != keypath.SegField && s.Kind != keypath.SegKey {
		return false
	}
	f, _ := n.Lookup(s.Name)
	collects := f == nil
	return collects
}

// Entry is what is read of one type, each part once per process.
type Entry struct {
	Node       *Node
	Err        error
	misspelt   error // the graph's misspelt tag keys, refused by every checked entry point
	check      sync.Once
	validation error
	remains    sync.Once
	reached    []*Entry  // see reachedRemains
	Rules      sync.Once // the default validator's reading of the validate tags
	RulesErr   error
	catalog    sync.Once
	fields     []Field
	variables  []Field
	Cycles     sync.Once // see mayHoldCycle
	MayCycle   bool
}

// schemaCache keeps each type's graph for as long as configView keeps its
// schema, which is every type: a program's config types are its own fixed set.
var schemaCache = gowalker.NewTypeCache(configView, buildSchema) //nolint:gochecknoglobals // process-wide cache of immutable per-type data, bounded by the program's types

// A type's declarations are checked in tiers, each entry point taking the
// one its output depends on. Each tier checks the graph of every remain
// field's map type the type reaches as it checks the type's own (see
// reachedRemains), since a remain field's element type is a type of the
// config like any field's:
//
//   - MetadataOf: structural — the graph builds, keys are unique, reload
//     tags read. Raw inspection (Fields, FieldFor, KeyOf, Tree) takes only
//     this, so it can still diagnose a type whose tags are wrong.
//   - DeclaredOf: structural, and no tag key misspells one config reads.
//     Checked redaction and inspect.TreeFunc with a callback take this: a misspelt
//     sensitivity tag would print a secret, yet a live value prints without
//     its defaults decoding.
//   - Of: declared, and every config tag's value decodes. Loading
//     and every output that shows defaults, examples or rules — usage, JSON
//     Schema, templates, environment listings — take this.
//   - loadSchema: Of, and the default validator parses every rule it
//     reads on every validation and can take each of its dives.

// MetadataOf builds structural metadata without decoding defaults or examples.
// Diagnostics can therefore inspect live values even when a tag is invalid.
func MetadataOf(t reflect.Type) (*Node, error) {
	e := EntryOf(t)
	err := e.refusal(tierStructural)
	return e.Node, err
}

// DeclaredOf is MetadataOf that also refuses misspelt tag keys.
func DeclaredOf(t reflect.Type) (*Node, error) {
	e := EntryOf(t)
	err := e.refusal(tierDeclared)
	return e.Node, err
}

// tier is how much of a type's declarations an entry point checks.
type tier int

const (
	tierStructural tier = iota // MetadataOf
	tierDeclared               // DeclaredOf
	tierDecoded                // Of
)

// refusal is why entry points at tier t refuse e's type: what they refuse
// in its own graph, or in the graph of a remain field's map type it
// reaches.
func (e *Entry) refusal(t tier) error {
	err := e.ownRefusal(t)
	if err != nil || e.Node == nil {
		return err
	}
	for _, r := range e.reachedRemains() {
		err = r.ownRefusal(t)
		if err != nil {
			return err
		}
	}
	return nil
}

// ownRefusal is refusal of e's own graph alone.
func (e *Entry) ownRefusal(t tier) error {
	switch {
	case e.Err != nil || t == tierStructural:
		return e.Err
	case t == tierDecoded:
		err := e.tagValues()
		if err != nil {
			return err
		}
	}
	return e.misspelt
}

// reachedRemains is the entry of every remain field's map type e's graph
// reaches, then of every one their graphs reach, each once and e's own
// type never: a remain field's map type is a graph of its own (see
// RemainField.Node), so no walk of e's graph visits it. Built once per
// entry; each entry's own checks run once, in its own entry, so a type
// reaching itself through remain fields is checked once and never waits on
// itself.
func (e *Entry) reachedRemains() []*Entry {
	e.remains.Do(func() {
		seen := map[reflect.Type]bool{e.Node.Type: true}
		var visit func(*Node)
		visit = func(n *Node) {
			n.EachBranch(func(b *Node) {
				if b.Remain == nil {
					return
				}
				t := DerefType(b.Remain.StructField.Type)
				if seen[t] {
					return
				}
				seen[t] = true
				r := EntryOf(t)
				e.reached = append(e.reached, r)
				if r.Node != nil {
					visit(r.Node)
				}
			})
		}
		visit(e.Node)
	})
	return e.reached
}

// EntryOf is t's entry, unchecked: its Err says why its graph does not build.
func EntryOf(t reflect.Type) *Entry {
	t = DerefType(t)
	e, err := schemaCache.Get(t)
	if err != nil {
		metadata := &Entry{Err: viewError(t, err)}
		return metadata
	}
	return e
}

// buildSchema records a type's graph and its structural errors in its entry:
// diagnostics read the graph of a type whose reload tags are invalid. The
// graph follows view's compiled shapes, so a section's node reads the same
// shape its parent's field reached, without compiling the section's type.
func buildSchema(view *gowalker.Schema) (*Entry, error) {
	b := &schemaBuilder{root: view, nodes: map[*gowalker.Shape]*Node{}}
	n := b.node(view.Root())
	if b.err == nil {
		b.err = checkReloadTags(view)
	}
	var misspelt []misspeltTagKey
	foreign := map[reflect.Type][]string{}
	n.EachBranch(func(n *Node) {
		misspelt = append(misspelt, misspeltTagKeys(n.View.Root(), foreign)...)
	})
	entry := &Entry{Node: n, Err: b.err, misspelt: misspeltError(misspelt)}
	return entry, nil
}

// EachBranch calls visit with every struct node n's graph reaches, once
// per node and in a fixed order: n, its fields' nodes in declaration order,
// then its element's. A type reached by several paths, or from within
// itself, is visited once: what a declaration says does not depend on the
// path that reached it.
func (n *Node) EachBranch(visit func(*Node)) {
	seen := map[*Node]bool{}
	var walk func(*Node)
	walk = func(n *Node) {
		if n == nil || seen[n] {
			return
		}
		seen[n] = true
		if n.View != nil {
			visit(n)
		}
		for _, f := range n.Fields {
			walk(f.Node)
		}
		walk(n.Elem)
	}
	walk(n)
}

// RefusePointer refuses t as a config type when it is a pointer to a config
// struct: every entry point hands out a *T, which would then point at a
// pointer that nothing fills. It is nil for any other type.
func RefusePointer(t reflect.Type) error {
	config := DerefType(t)
	if t == config || !IsBranch(config) {
		return nil
	}
	err := fmt.Errorf("%w: %s is a pointer; use the struct type %s", cfgerr.ErrSchema, gowalker.TypeText(t), gowalker.TypeText(config))
	return err
}

// RootMetadata is structural inspection without load-time tag decoding, for
// a type that must be a struct and not a pointer to one.
func RootMetadata(t reflect.Type) (*Node, error) {
	err := RefusePointer(t)
	if err != nil {
		return nil, err
	}
	n, err := MetadataOf(t)
	if err != nil {
		return nil, err
	}
	if n.Kind != NodeBranch {
		err = fmt.Errorf("%w: %s is not a struct", cfgerr.ErrSchema, gowalker.TypeText(t))
		return nil, err
	}
	return n, nil
}

// Of additionally validates load-time tags once per cached root, and
// refuses misspelt tag keys.
func Of(t reflect.Type) (*Node, error) {
	e := EntryOf(t)
	err := e.refusal(tierDecoded)
	return e.Node, err
}

// tagValues is why the values of e's own graph's config tags do not decode,
// checked once.
func (e *Entry) tagValues() error {
	e.check.Do(func() {
		b := &schemaBuilder{}
		e.Node.EachBranch(b.validateTags)
		if b.err == nil && e.Node.Kind == NodeBranch {
			b.err = checkEnvTags(e.Node)
		}
		e.validation = b.err
	})
	return e.validation
}

// Root is Of for a type that must be a struct and not a pointer to one.
func Root(t reflect.Type) (*Node, error) {
	err := RefusePointer(t)
	if err != nil {
		return nil, err
	}
	n, err := Of(t)
	if err != nil {
		return nil, err
	}
	if n.Kind != NodeBranch {
		err = fmt.Errorf("%w: %s is not a struct", cfgerr.ErrSchema, gowalker.TypeText(t))
		return nil, err
	}
	return n, nil
}

// schemaBuilder builds the graph of root's type from root's compiled shapes.
type schemaBuilder struct {
	root  *gowalker.Schema
	nodes map[*gowalker.Shape]*Node
	err   error
}

// Node is the node of shape, a shape of root's graph, past its pointers.
func (b *schemaBuilder) node(shape *gowalker.Shape) *Node {
	shape = shapeBase(shape)
	n, ok := b.nodes[shape]
	if ok {
		return n // a recursive type points back at its own node
	}
	t := shape.Type()
	n = &Node{Type: t, Kind: nodeKind(t)}
	b.nodes[shape] = n
	isMap := t.Kind() == reflect.Map
	switch {
	case n.Kind == NodeBranch:
		n.ByKey = map[string]*NodeField{}
		b.fields(n, shape)
	case n.Kind == NodeMap:
		n.Keys = KeyCodecOf(t.Key())
		n.Elem = b.node(shape.Elem())
	case n.Kind == NodeList:
		n.Elem = b.node(shape.Elem())
	case n.Kind == NodeLeaf && isMap && !Opaque(t):
		n.Elem = b.node(shape.Elem()) // decoded whole for diagnostics, but element tags still apply
	}
	n.OpaqueUnsafe = n.Kind == NodeLeaf && MayHoldUncomparable(t)
	return n
}

// nodeKind is the kind of the node of t, no pointer.
func nodeKind(t reflect.Type) NodeKind {
	kind := t.Kind()
	switch {
	case kind == reflect.Interface:
		return NodeDynamic
	case IsBranch(t):
		return NodeBranch
	case Opaque(t):
		return NodeLeaf
	case kind == reflect.Map && KeyCodecOf(t.Key()) != nil:
		return NodeMap
	case IsListType(t) && t.Elem().Kind() != reflect.Uint8:
		return NodeList
	}
	return NodeLeaf
}

// Fields annotates the shared view with config policy, retaining its handles
// and compiled access routes instead of rediscovering struct fields.
func (b *schemaBuilder) fields(n *Node, shape *gowalker.Shape) {
	view, err := b.root.At(shape)
	if err != nil {
		b.fail(viewError(n.Type, err))
		return
	}
	n.View = view
	for _, d := range view.Root().Declarations() {
		err = checkKoanfTag(d)
		if err != nil {
			b.fail(err)
			return
		}
	}
	remain, err := remainder(view.Root())
	if err != nil {
		n.remainErr = err
	} else if remain != nil {
		n.Remain = &RemainField{
			StructField: remain.GoField,
			index:       remain.Index,
			keys:        KeyCodecOf(remain.GoField.Type.Key()),
			tagged:      fieldSensitive(remain.GoField, remain.InlineParents),
			named:       nameSensitive(remain.GoField),
			Reload:      fieldReload(remain.GoField, remain.InlineParents),
		}
	}
	n.AcceptsUnknown = n.Remain != nil
	for _, d := range view.Root().Declarations() {
		matched := d.GoField.IsExported() && ConfigTag(d.GoField).Name == "-"
		if matched {
			n.Unkeyed = append(n.Unkeyed, d.Index)
		}
	}
	for _, field := range view.Root().Fields() {
		sf := field.GoField()
		access, err := view.AccessField(field)
		if err != nil {
			b.fail(fmt.Errorf("%w: %w", cfgerr.ErrSchema, err))
			return
		}
		parents := field.InlineParents()
		f := &NodeField{Key: field.Name(), Reload: fieldReload(sf, parents), StructField: sf, index: field.Index(), tagged: fieldSensitive(sf, parents), named: nameSensitive(sf), Node: b.node(field.Shape()), access: access}
		n.Fields = append(n.Fields, f)
		n.ByKey[f.Key] = f
	}
}

// remainder is the declaration of the field of shape, or of a struct it
// squashes, that a config:",remain" tag makes collect the keys no other field
// takes: nil when none is tagged, an ErrSchema when the tags name one
// decoding cannot fill. The decoder fills one map of strings to values it
// can set, so the field must be exported — promoted through an unexported
// embedded struct is fine — a map keyed by strings, the only one so tagged,
// and not squashed.
func remainder(shape *gowalker.Shape) (*gowalker.Declaration, error) {
	var found *gowalker.Declaration
	for _, d := range shape.Declarations() {
		tag := ConfigTag(d.GoField)
		if !tag.Has("remain") {
			continue
		}
		f := d.GoField
		t := f.Type
		switch {
		case found != nil:
			err := fmt.Errorf("%w: fields %s of %s and %s of %s are both tagged config:\",remain\"; decoding fills only one", cfgerr.ErrSchema, found.GoField.Name, gowalker.TypeText(found.DeclaringType), f.Name, gowalker.TypeText(d.DeclaringType))
			return nil, err
		case tag.Has("squash"):
			err := fmt.Errorf("%w: field %s of %s is tagged both squash and remain", cfgerr.ErrSchema, f.Name, gowalker.TypeText(d.DeclaringType))
			return nil, err
		case !f.IsExported():
			err := fmt.Errorf("%w: field %s of %s is tagged config:\",remain\", but decoding cannot set an unexported field; export it", cfgerr.ErrSchema, f.Name, gowalker.TypeText(d.DeclaringType))
			return nil, err
		case t.Kind() != reflect.Map || t.Key().Kind() != reflect.String:
			err := fmt.Errorf("%w: field %s of %s is tagged config:\",remain\", but it is a %s; the keys it collects need a map keyed by strings", cfgerr.ErrSchema, f.Name, gowalker.TypeText(d.DeclaringType), gowalker.TypeText(t))
			return nil, err
		}
		found = &d
	}
	return found, nil
}

// validateTags checks every field the view selects, through the structs it
// squashes, shadowed ones included, and the remain field n's keys reach:
// its declaration, and its sensitive tag, which the keys it collects take.
// An unexported field the view leaves out may carry no tag config reads.
func (b *schemaBuilder) validateTags(n *Node) {
	if n.remainErr != nil {
		b.fail(n.remainErr)
	}
	for _, d := range n.View.Root().Declarations() {
		var err error
		switch {
		case d.State != gowalker.Skipped:
			err = checkTags(d.DeclaringType, d.GoField)
		case ConfigTag(d.GoField).Has("remain"):
			err = checkSensitiveTag(d.DeclaringType, d.GoField)
		case !d.GoField.IsExported():
			err = checkUnexported(d)
		}
		if err != nil {
			b.fail(err)
		}
	}
}

// checkKoanfTag refuses a koanf tag on d where config:"..." is missing: the
// field would take its lowercased name as its key, or be loaded where the tag
// says "-", without a word. It is structural, unlike the other tag checks: a
// diff or redaction by the wrong key misnames a change or misses a secret. A
// field may have both, for a struct koanf decodes too.
func checkKoanfTag(d gowalker.Declaration) error {
	written, ok := d.GoField.Tag.Lookup("koanf")
	if !ok {
		return nil
	}
	_, named := d.GoField.Tag.Lookup(TagKey)
	if named {
		return nil
	}
	err := fmt.Errorf("%w: field %s of %s is tagged koanf:%q, which config does not read; rename the tag to config:%q", cfgerr.ErrSchema, d.GoField.Name, gowalker.TypeText(d.DeclaringType), written, written)
	return err
}

// checkUnexported refuses a tag config reads on d, an unexported field:
// decoding cannot set the field, so the tag would be ignored without a word.
// One tagged config:"-" says that itself.
func checkUnexported(d gowalker.Declaration) error {
	key := ConfigTag(d.GoField)
	if key.Name == "-" {
		return nil
	}
	for tagKey := range d.TagKeys() {
		if slices.Contains(tagKeys, tagKey) {
			err := fmt.Errorf("%w: field %s of %s is tagged %s, but decoding cannot set an unexported field; export it or drop the tag", cfgerr.ErrSchema, d.GoField.Name, gowalker.TypeText(d.DeclaringType), tagKey)
			return err
		}
	}
	return nil
}

// checkSensitiveTag refuses a sensitive tag on field f of t other than
// "true" or "false" — sensitive:"yes" would otherwise leave the field
// unprotected — and a secret field opting out of redaction.
func checkSensitiveTag(t reflect.Type, f reflect.StructField) error {
	v, ok := f.Tag.Lookup("sensitive")
	switch {
	case !ok:
	case v != "true" && v != "false":
		err := fmt.Errorf("%w: field %s of %s has sensitive:%q; want \"true\" or \"false\"", cfgerr.ErrSchema, f.Name, gowalker.TypeText(t), v)
		return err
	case v == "false" && taggedSensitive(f.Tag):
		err := fmt.Errorf("%w: field %s of %s names a secret and is tagged sensitive:\"false\"", cfgerr.ErrSchema, f.Name, gowalker.TypeText(t))
		return err
	}
	return nil
}

// checkTags refuses a tag that cannot mean what it says: a sensitive tag
// checkSensitiveTag refuses, a sep tag on anything but a list of values, a
// format other than json or on a value JSON cannot shape, an env tag no
// variable can serve, a default on a section, and a default or example its
// field cannot hold.
func checkTags(t reflect.Type, f reflect.StructField) error {
	err := checkSensitiveTag(t, f)
	if err != nil {
		return err
	}
	tag, ok := f.Tag.Lookup("sep")
	if ok {
		lt := DerefType(f.Type)
		switch {
		case lt.Kind() != reflect.Slice || lt.Elem().Kind() == reflect.Uint8 || decodesItself(lt) || IsBranch(DerefType(lt.Elem())):
			err = fmt.Errorf("%w: field %s of %s has a sep tag, but only a list of values is split", cfgerr.ErrSchema, f.Name, gowalker.TypeText(t))
			return err
		case tag == "":
			err = fmt.Errorf("%w: field %s of %s has an empty sep tag; name a separator, or none", cfgerr.ErrSchema, f.Name, gowalker.TypeText(t))
			return err
		}
	}
	v, ok := f.Tag.Lookup("format")
	if ok {
		ft := DerefType(f.Type)
		_, sep := f.Tag.Lookup("sep")
		shaped := IsBranch(ft) || ft.Kind() == reflect.Map || ft.Kind() == reflect.Interface ||
			(ft.Kind() == reflect.Slice || ft.Kind() == reflect.Array) && ft.Elem().Kind() != reflect.Uint8
		switch {
		case v != "json":
			err = fmt.Errorf("%w: field %s of %s has format:%q; the one format is \"json\"", cfgerr.ErrSchema, f.Name, gowalker.TypeText(t), v)
			return err
		case !shaped || decodesItself(ft):
			err = fmt.Errorf("%w: field %s of %s has format:\"json\", which is for a section, map, list or interface", cfgerr.ErrSchema, f.Name, gowalker.TypeText(t))
			return err
		case sep:
			err = fmt.Errorf("%w: field %s of %s has format:\"json\" and a sep tag; JSON is not split", cfgerr.ErrSchema, f.Name, gowalker.TypeText(t))
			return err
		}
	}
	v, ok = f.Tag.Lookup("env")
	if ok {
		if !VariableSetsField(f.Tag, f.Type) {
			err = fmt.Errorf("%w: field %s of %s has an env tag, but no variable can set a %s", cfgerr.ErrSchema, f.Name, gowalker.TypeText(t), gowalker.TypeText(f.Type))
			return err
		}
		for _, name := range envTagNames(f.Tag) {
			if !envVarName.MatchString(name) {
				err = fmt.Errorf("%w: field %s of %s has env:%q; %q is not a variable name", cfgerr.ErrSchema, f.Name, gowalker.TypeText(t), v, name)
				return err
			}
		}
	}
	ex, ok := f.Tag.Lookup("example")
	if ok {
		value := DerefType(f.Type)
		if IsBranch(value) {
			err = fmt.Errorf("%w: field %s of %s has an example tag, but %s is a section; give its fields examples", cfgerr.ErrSchema, f.Name, gowalker.TypeText(t), f.Name)
			return err
		}
		// The value is not quoted: an example on a sensitive field may be one.
		_, err = DecodeTag(f.Type, f.Tag, ex)
		if err != nil {
			err = fmt.Errorf("%w: field %s of %s has an example that does not decode into %s", cfgerr.ErrSchema, f.Name, gowalker.TypeText(t), gowalker.TypeText(f.Type))
			return err
		}
	}
	def, ok := f.Tag.Lookup("default")
	switch {
	case !ok:
	case IsBranch(DerefType(f.Type)):
		err = fmt.Errorf("%w: field %s of %s has a default tag, but %s is a section; give its fields defaults", cfgerr.ErrSchema, f.Name, gowalker.TypeText(t), f.Name)
		return err
	case JsonFormat(f.Tag):
		// The value is not quoted: a default on a sensitive field may be one.
		_, err = DecodeTag(f.Type, f.Tag, def)
		if err != nil {
			err = fmt.Errorf("%w: field %s of %s has a default that does not decode into %s", cfgerr.ErrSchema, f.Name, gowalker.TypeText(t), gowalker.TypeText(f.Type))
			return err
		}
	case PlanOf(DerefType(f.Type)).ReadsEntries():
		_, err = decode.ReadEntries(def)
		if err != nil {
			err = fmt.Errorf("%w: field %s of %s has a default that is not key=value entries: %w", cfgerr.ErrSchema, f.Name, gowalker.TypeText(t), err)
			return err
		}
	}
	return nil
}

// checkEnvTags refuses env tags a variable cannot address: one on a field of
// a list element or map entry, which no single key is, and a variable two
// fields name.
func checkEnvTags(root *Node) error {
	owners := map[string]string{}
	type visit struct {
		node    *Node
		crossed bool
	}
	walking := map[visit]bool{}
	var walk func(n *Node, path keypath.Path, crossed bool) error
	walk = func(n *Node, path keypath.Path, crossed bool) error {
		at := visit{n, crossed}
		if walking[at] {
			return nil
		}
		walking[at] = true
		defer delete(walking, at)
		switch {
		case (n.Kind == NodeList || n.Type.Kind() == reflect.Map) && n.Elem != nil:
			err := walk(n.Elem, path.Any(), true)
			return err
		case n.Kind != NodeBranch:
			return nil
		}
		for _, f := range n.Fields {
			at := path.Field(f.Key)
			names := envTagNames(f.StructField.Tag)
			if len(names) > 0 && crossed {
				err := fmt.Errorf("%w: field %s of %s has an env tag, but %s is a key of every list element or map entry, which no one variable sets", cfgerr.ErrSchema, f.StructField.Name, gowalker.TypeText(n.Type), at)
				return err
			}
			for _, name := range names {
				other, dup := owners[name]
				if dup {
					err := fmt.Errorf("%w: %s and %s both name the environment variable %s", cfgerr.ErrSchema, other, at, name)
					return err
				}
				owners[name] = at.String()
			}
			err := walk(f.Node, at, crossed)
			if err != nil {
				return err
			}
		}
		return nil
	}
	err := walk(root, nil, false)
	return err
}

func (b *schemaBuilder) fail(err error) {
	if b.err == nil {
		b.err = err
	}
}

// Cursor is a walk's position: the key reached, its schema pattern, the
// declared field that owns it, and what makes it sensitive. It is a value;
// each step returns a new one.
type Cursor struct {
	Path    keypath.Path
	pattern keypath.Path
	index   []int // the owner's index sequence; nil once a collection or interface is crossed
	Owner   Field // the nearest declared field: the key's own, an element's synthesized one, or the field holding an interface
	Tagged  bool  // beneath a field or squashed struct tagged sensitive:"true"
	Covered bool  // beneath a map, list or interface named like a credential, or a map key that is
	Dynamic bool  // the declared interface owns metadata beneath its dynamic value
}

// Sensitive reports whether the value at c is redacted: the rule
// inspect.PrintRedacted applies.
func (c Cursor) Sensitive() bool {
	sensitive := c.Owner.Sensitive || c.Tagged || c.Covered
	return sensitive
}

// IntoField steps into field f of a branch.
func (c Cursor) IntoField(f *NodeField) Cursor {
	next := c
	next.Path = c.Path.Field(f.Key)
	next.Tagged = c.Tagged || f.tagged
	named := f.named
	next.pattern = c.pattern.Field(f.Key)
	if c.index != nil || len(c.Path) == 0 {
		next.index = append(slices.Clone(c.index), f.index...)
	}
	// A field's name covers the leaf, map, list or interface it holds, but
	// not a struct: an Auth block's fields are judged by their own names.
	if named && f.Node.Kind != NodeBranch {
		next.Covered = true
	}
	next.Owner = Field{
		Path:      next.pattern.String(),
		Tag:       f.StructField.Tag,
		EnvRef:    f.StructField.Tag.Get("envref") == "true",
		Reload:    cmp.Or(f.Reload, c.Owner.Reload, ReloadRestart),
		Type:      f.StructField.Type,
		Sensitive: next.Tagged || next.Covered,
		Index:     next.index,
	}
	if c.Dynamic {
		next.Owner = CloneField(c.Owner)
		next.Owner.Sensitive = next.Tagged || next.Covered || c.Owner.Sensitive
		next.index = nil
	}
	return next
}

// IntoEntry steps into one entry of a map or list whose elements have type
// elem: s is its key, its index, or [*] for any.
func (c Cursor) IntoEntry(s keypath.Segment, elem reflect.Type) Cursor {
	next := c
	next.Path = append(slices.Clip(c.Path), s)
	if s.Kind == keypath.SegKey {
		next.Covered = c.Covered || IsSensitiveName(s.Name) && TextCapable(elem)
	}
	next.pattern = c.pattern.Any()
	next.index = nil
	next.Owner = Field{
		Path:      next.pattern.String(),
		Type:      elem,
		Reload:    cmp.Or(c.Owner.Reload, ReloadRestart),
		Sensitive: next.Tagged || next.Covered,
	}
	if c.Dynamic {
		next.Owner = CloneField(c.Owner)
		next.Owner.Sensitive = next.Tagged || next.Covered || c.Owner.Sensitive
	}
	return next
}

// intoRemain steps into r, the config:",remain" field of the branch at c:
// the map whose entries are the keys no other field of the branch reads.
// Those keys sit directly beneath the branch, so the path stays the
// branch's; the pattern, and the Path of r's Field, name any key r
// collects (section[*]). The field's name covers the map, as it covers any
// map a field holds.
func (c Cursor) intoRemain(r *RemainField) Cursor {
	next := c
	next.Tagged = c.Tagged || r.tagged
	next.Covered = c.Covered || r.named
	next.pattern = c.pattern.Any()
	if c.index != nil || len(c.Path) == 0 {
		next.index = append(slices.Clone(c.index), r.index...)
	}
	next.Owner = Field{
		Path:      next.pattern.String(),
		Tag:       r.StructField.Tag,
		Reload:    cmp.Or(r.Reload, c.Owner.Reload, ReloadRestart),
		Type:      r.StructField.Type,
		Sensitive: next.Tagged || next.Covered,
		Index:     next.index,
	}
	if c.Dynamic {
		next.Owner = CloneField(c.Owner)
		next.Owner.Sensitive = next.Tagged || next.Covered || c.Owner.Sensitive
		next.index = nil
	}
	return next
}

// intoCollected steps from the remain field at c into the key name it
// collects, whose value has type elem. The remain field stays its owner;
// a name like a credential's covers its value, as a map key's does.
func (c Cursor) intoCollected(name string, elem reflect.Type) Cursor {
	next := c
	next.Path = c.Path.Member(name)
	next.Covered = c.Covered || IsSensitiveName(name) && TextCapable(elem)
	next.index = nil
	next.Owner.Sensitive = c.Owner.Sensitive || next.Covered
	return next
}

// withholdsBeneath reports whether diagnostics withhold s, a key beneath
// node n at cursor c, and every key beneath it, since the keys a sensitive
// value holds may themselves be secrets: any key beneath a sensitive map,
// list or interface, or a struct decoded whole (canHoldKeys), and each key
// a sensitive remain field collects (RemainWhole). A sensitive struct's
// fields stay named: their keys are its declaration's, not its value's.
func (n *Node) withholdsBeneath(c Cursor, s keypath.Segment) bool {
	if n.Kind == NodeBranch {
		withholdsBeneath := n.Collects(s) && n.RemainWhole(c.Sensitive())
		return withholdsBeneath
	}
	withholdsBeneath := c.Sensitive() && canHoldKeys(n.Type)
	return withholdsBeneath
}

// WalkTo follows p from n, starting at c, and returns where it ends: the
// cursor, and the node there — the interface's or the whole-decoded value's
// when p continues beneath one. A key it cannot follow is a *KeyFault
// naming c's path and p.
func (n *Node) WalkTo(c Cursor, p keypath.Path) (Cursor, *Node, error) {
	start := c.Path
	fault := func(format string, args ...FaultArg) error {
		err := NotRead(slices.Concat(start, p), format, args...)
		return err
	}
	for _, s := range p {
		switch n.Kind {
		case NodeBranch:
			m, ok := n.MemberAt(s)
			switch {
			case !ok && s.Kind != keypath.SegField:
				err := fault("%s is a struct; select one of its fields", c.Path)
				return Cursor{}, nil, err
			case !ok:
				err := fault("%s has no field %s", c.Path, fieldName(c.Path.Field(s.Name)))
				return Cursor{}, nil, err
			case m.Kind == MemberRemain:
				m = n.RemainMember(c.Sensitive()) // in a pattern, [*] is any key it collects
			}
			next, err := m.Node(MetadataOf)
			if err != nil {
				return Cursor{}, nil, err
			}
			c, n = m.Cursor(c), next
		case NodeMap:
			if s.Kind != keypath.SegKey && s.Kind != keypath.SegAny {
				err := fault("%s is a map; select an entry with a quoted key", c.Path)
				return Cursor{}, nil, err
			}
			c, n = c.IntoEntry(s, n.Type.Elem()), n.Elem
		case NodeList:
			if s.Kind != keypath.SegIndex && s.Kind != keypath.SegAny {
				err := fault("%s is a list; select an element by index", c.Path)
				return Cursor{}, nil, err
			}
			matched := s.Kind == keypath.SegIndex && n.Type.Kind() == reflect.Array && s.Index >= n.Type.Len()
			if matched {
				err := fault("%s has %s elements", c.Path, elementCount(n.Type.Len()))
				return Cursor{}, nil, err
			}
			c, n = c.IntoEntry(s, n.Type.Elem()), n.Elem
		case NodeDynamic:
			return c, n, nil // the interface's field owns everything its value holds
		default:
			if ownsBeneath(n.Type) {
				return c, n, nil // decoded whole; its field owns what lies beneath it
			}
			err := fault("%s is a %s, which has no keys beneath it", c.Path, TypeText{n.Type})
			return Cursor{}, nil, err
		}
	}
	return c, n, nil
}

// ownsBeneath reports a value decoded whole whose source can still hold
// keys beneath it: a type that decodes itself from whatever its source
// holds (see [decode.Unmarshaler]), or a map whose keys have no text (see
// KeyCodec). A scalar, []byte and a value read from text, such as a
// netip.Prefix, have no keys beneath them.
func ownsBeneath(t reflect.Type) bool {
	ok := t.Kind() == reflect.Map || decode.DecodesItself(t)
	return ok
}

// canHoldKeys reports whether a value of type t could have structure
// beneath it: a struct, a map, a list, or an interface, which can hold any
// of them.
func canHoldKeys(t reflect.Type) bool {
	kind := t.Kind()
	switch kind {
	case reflect.Struct, reflect.Map, reflect.Slice, reflect.Array, reflect.Interface:
		return true
	}
	return false
}

var AnyType = reflect.TypeFor[any]() //nolint:gochecknoglobals // immutable reflect type
