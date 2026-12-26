package config

import (
	"context"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strconv"
	"strings"

	"github.com/go-viper/mapstructure/v2"

	"github.com/ashtonian/pkg/config/internal/deepcopy"
	"github.com/ashtonian/pkg/config/internal/defaults"
	"github.com/ashtonian/pkg/config/internal/diff"
	"github.com/ashtonian/pkg/config/internal/input"
	"github.com/ashtonian/pkg/config/internal/keypath"
	"github.com/ashtonian/pkg/config/internal/schema"
)

// SourceKind names the kind of source that set a value.
type SourceKind string

// Source kinds, lowest precedence first among the inputs.
const (
	SourceZero         SourceKind = "zero"              // no source set it: the type's zero value
	SourceTag          SourceKind = "tag_default"       // a default:"..." tag
	SourceCodeDefaults SourceKind = "code_defaults"     // a Defaulter's SetDefaults
	SourceDefaults     SourceKind = "defaults"          // WithDefaults
	SourceBase         SourceKind = "base_provider"     // WithBaseProvider; Name is its position
	SourceFile         SourceKind = "file"              // a config file; Name is its path
	SourceEnv          SourceKind = "environment"       // Name is the variable, Prefix the prefix it was read under
	SourceOverride     SourceKind = "override_provider" // WithOverrideProvider; Name is its position
	SourceFlag         SourceKind = "flag"              // a command-line flag, as an OriginProvider names it
	SourceSecrets      SourceKind = "secrets"           // the secret populator, as a transform
	SourcePostLoad     SourceKind = "post_load"         // a WithPostLoad hook, as a transform; Name is its position
	SourceMixed        SourceKind = "mixed"             // a value compared whole that more than one source set part of
	SourceUnknown      SourceKind = "unknown"           // decoding made the value: no source can be named
)

// Source names what set a value: its kind, and a name — a file's path, a
// variable, a flag, a provider's position. It never holds a value.
type Source struct {
	Kind SourceKind `json:"kind"`
	Name string     `json:"name,omitempty"`
	// Prefix is the [WithEnvPrefixes] prefix an environment variable was
	// read under, without its trailing "_": "APP_WORKER" for
	// APP_WORKER_DB_HOST. It is empty for a name an env tag lists, and for
	// every other kind of source.
	Prefix string `json:"prefix,omitempty"`
}

func (s Source) String() string {
	if s.Name == "" {
		text := string(s.Kind)
		return text
	}
	text := string(s.Kind) + " " + s.Name
	return text
}

// Origin is where one key's value came from: the input source that set it
// as the sources merged, and the pipeline stages that changed it after
// decoding.
type Origin struct {
	// Input is the source whose value the merge kept for the key: what the
	// key held when it was decoded, before any stage ran. A key no source
	// set holds its zero value.
	Input Source `json:"input"`
	// Transforms are the stages that changed the value after decoding, in
	// order: the secret populator, then post-load hooks by position. A stage
	// that wrote the value the key already held is not listed. With any
	// listed, the value is the last one's — computed from whatever it read —
	// and Input names only what it replaced.
	Transforms []Source `json:"transforms,omitempty"`
	// Exact is false when Input cannot be named with certainty: decoding
	// reshaped the input — a weakly decoded shape, or a decode hook that
	// rebuilt a map or list — so Input is the one source of what the value
	// was decoded from, or unknown.
	Exact bool `json:"exact"`
}

// OriginProvider is a map provider that names a source for each key it
// returns, read once with the load's context: kongprovider names the flag
// behind each value. Annotations are keyed in the package's key grammar; an
// annotation follows field aliases and case folding as the data does. An
// annotation on a section covers the keys beneath it, and a key with none is
// attributed to the provider. An annotation naming a key the data does not
// hold, using a selector of the wrong kind, naming a list element, or naming
// the key another annotation names with another source fails the load with
// [ErrSource]. A load reads the annotations when it attributes values:
// provenance ([LoadSnapshot], a [Loader] with [WithProvenance]) and
// shadowed-input reporting (every [Loader]'s load, and one [WithShadowedInputs]);
// any other load calls Read. They are used for providers loaded with a nil
// parser.
type OriginProvider interface {
	Provider
	ReadWithOrigins(ctx context.Context) (map[string]any, map[string]Source, error)
}

// Snapshot is what one load read: the config, and where its values came from.
// It encodes to JSON without the config, for a status endpoint.
type Snapshot[T any] struct {
	// Config is the loaded config.
	Config *T `json:"-"`
	// UnknownKeys is the input the load accepted although no field reads it,
	// or nil when there is none.
	UnknownKeys *UnknownKeysError `json:"unknown_keys,omitempty"`
	// Provenance maps each key that holds a value to where it came from: the
	// input source the merge kept and the stages that changed it. Only
	// [LoadSnapshot] and a [Loader] with [WithProvenance] record it.
	Provenance map[string]Origin `json:"provenance,omitempty"`
	// Shadowed lists every input of the load that a higher-precedence source
	// outranks: a key a source sets whose value the merge takes from a source
	// above it — a config file's key that an environment variable or a typed
	// flag also sets — sorted by key, then source. Defaults and the layering
	// inside the environment are designed overrides and never listed (see
	// [WithShadowedInputs]).
	Shadowed []Shadow `json:"shadowed,omitempty"`
	// FormerKeys lists the keys the load's sources set under a former name,
	// for a field with an alias tag, sorted by key, then former name, then
	// source: what to rename before the alias goes.
	FormerKeys []FormerKey `json:"former_keys,omitempty"`
}

// WithProvenance records where every key's value came from on each load by a
// [Loader], a reloader's included: its [Loaded] carries an [Origin] for each
// key in Snapshot.Provenance. It costs a copy and a comparison of the decoded
// config around the secret populator and each post-load hook, per load.
// [LoadSnapshot] records without it. An entry point that returns no snapshot,
// such as [Load], ignores it.
func WithProvenance() Option {
	option := func(o *options) { o.provenance = true }
	return option
}

// LoadSnapshot runs [Load] and records where every key's value came from:
// the snapshot's Provenance holds an [Origin] for each key. Recording costs a tree of the merged sources, a copy and
// a comparison of the decoded config around the secret populator and each
// post-load hook, and one walk for the rows. The snapshot's Shadowed lists
// the inputs a higher-precedence source outranks. Load records nothing,
// unless [WithShadowedInputs] asks it to find shadowed inputs.
func LoadSnapshot[T any](ctx context.Context, opts ...Option) (Snapshot[T], error) {
	o := buildOptions(opts)
	o.provenance = true
	l, err := load[T](ctx, o, nil)
	if err != nil {
		return Snapshot[T]{}, err
	}
	snapshot := Snapshot[T]{Config: l.cfg, Provenance: l.origins, UnknownKeys: l.unknown, Shadowed: l.shadowed, FormerKeys: l.former}
	return snapshot, nil
}

// originNode is what set one value of the merged tree. It mirrors the merge
// (input.Merge): a map merges key by key, an empty one changing nothing, and
// any other value — a list, a typed map or section included — replaces what
// was there, so everything beneath it is the new source's. With provenance, a map's entries and a
// list's elements are nodes of their own, so what the element defaults add
// after the merge is told from what a source set; without it, the tree
// serves shadow detection alone and a value merged whole is one node.
type originNode struct {
	src Source
	// rank is the merge position of the source that set the node, which
	// tells a higher-precedence source from a lower one whatever their
	// Sources say.
	rank     int
	children map[string]*originNode // a map's entries; nil for anything else
	elems    []*originNode          // a list's elements; nil for anything else
	// merges reports a map a later source merges into key by key: any map
	// of a source's tree. whole reports one its source set whole, a typed
	// map or section, replacing every key beneath it that it lacks. list
	// reports a list, whose elements a key edit's input.ListEdit can set. sparse
	// reports a node that, without provenance, records only what edits set
	// beneath it — a list's edited elements at their indexes, nil for the
	// others, or an element an edit's map merged into — the rest being its
	// own source's.
	merges, whole, list, sparse bool
}

func newOriginRoot() *originNode {
	originRoot := &originNode{children: map[string]*originNode{}, merges: true}
	return originRoot
}

// labeler names the source of the values of one source's tree: one source
// for all of them, or one by raw path.
type labeler struct {
	fixed  Source
	byPath func(path []string) Source // nil: every value is fixed's
}

func constant(src Source) labeler {
	l := labeler{fixed: src}
	return l
}

// at is the source of the value at path, raw.
func (lb labeler) at(path []string) Source {
	if lb.byPath == nil {
		return lb.fixed
	}
	source := lb.byPath(path)
	return source
}

// defaults reports a default layer's labeler. A default exists to be
// overridden, so what it sets is never reported as shadowed.
func (lb labeler) defaults() bool {
	if lb.byPath != nil {
		return false
	}
	switch lb.fixed.Kind {
	case SourceTag, SourceCodeDefaults, SourceDefaults:
		return true
	}
	return false
}

// originMerge merges one source's tree into the origins, tracking the raw
// path only for a labeler that reads it.
type originMerge struct {
	label labeler
	rank  int
	// provenance builds the nodes of a list's elements and of another map
	// type's entries, which only provenance reads: shadow detection stops at
	// a value that replaces what was there whole, and that value has one
	// source.
	provenance bool
	path       []string
}

func (m *originMerge) source() Source {
	source := m.label.at(m.path)
	return source
}

func (m *originMerge) enter(key string) {
	if m.label.byPath != nil {
		m.path = append(m.path, key)
	}
}

func (m *originMerge) leave() {
	if m.label.byPath != nil {
		m.path = m.path[:len(m.path)-1]
	}
}

// merge merges incoming, a map of the source's tree, into n, a map node.
func (n *originNode) merge(incoming map[string]any, m *originMerge) {
	for key, val := range incoming {
		m.enter(key)
		n.children[key] = m.into(n.children[key], val)
		m.leave()
	}
}

// into is the origin of val merged over n, what was there: n, with a map
// merged into it key by key or a input.ListEdit's elements into its list, or else
// val's own node.
func (m *originMerge) into(n *originNode, val any) *originNode {
	switch v := val.(type) {
	case map[string]any:
		if n != nil && n.merges {
			n.merge(v, m)
			return n
		}
	case input.ListEdit:
		if n != nil && n.list {
			n.edit(v, m)
			return n
		}
	}
	node := m.node(val)
	return node
}

// edit merges e's elements into n, a list node; its other elements, and the
// list itself, stay their sources'. With provenance n holds every element;
// without, only those edits set, so shadow detection can tell an input in
// an element from the one a higher edit of that element set (see sparse).
func (n *originNode) edit(e input.ListEdit, m *originMerge) {
	for _, i := range slices.Sorted(maps.Keys(e)) {
		m.enter(strconv.Itoa(i))
		switch {
		case m.provenance && i < len(n.elems):
			n.elems[i] = m.into(n.elems[i], e[i])
		case m.provenance:
			n.elems = append(n.elems, m.node(e[i]))
		default:
			n.sparse = true
			if i >= len(n.elems) {
				n.elems = append(n.elems, make([]*originNode, i+1-len(n.elems))...)
			}
			if n.elems[i] == nil {
				n.elems[i] = n.unrecorded()
			}
			n.elems[i] = m.into(n.elems[i], e[i])
		}
		m.leave()
	}
}

// unrecorded stands for an element of list n that n's own source set and
// that, without provenance, n does not record: a map an edit's map merges
// into, holding nothing yet.
func (n *originNode) unrecorded() *originNode {
	empty := &originNode{src: n.src, rank: n.rank, children: map[string]*originNode{}, merges: true, sparse: true}
	return empty
}

// node is the origin of val, set whole by the source at the merge's path.
func (m *originMerge) node(val any) *originNode {
	n := &originNode{src: m.source(), rank: m.rank}
	switch v := val.(type) {
	case input.WholeMap:
		whole := m.node(map[string]any(v))
		whole.whole = true
		return whole
	case map[string]any:
		n.merges = true
		n.children = make(map[string]*originNode, len(v))
		for key, child := range v {
			m.enter(key)
			n.children[key] = m.node(child)
			m.leave()
		}
	case input.ListEdit:
		n.list = true
		n.edit(v, m) // nothing was a list there: the edit's indexes count from 0
	case []any:
		n.list = true
		if m.provenance {
			n.elems = make([]*originNode, len(v))
			for i, e := range v {
				n.elems[i] = setBy(e, n.src, n.rank)
			}
		}
	default:
		n.list = schema.IsList(reflect.ValueOf(val))
		if m.provenance {
			n.children, n.elems = structureOf(val, n.src, n.rank)
		}
	}
	return n
}

// setBy is the origin of val and everything in it, all set by src, merged
// at rank: a list's element, which its list's source set.
func setBy(val any, src Source, rank int) *originNode {
	m := originMerge{label: constant(src), rank: rank, provenance: true}
	node := m.node(val)
	return node
}

// structureOf gives a map or list of any other type its entries' or
// elements' nodes, all set by src, merged at rank.
func structureOf(val any, src Source, rank int) (map[string]*originNode, []*originNode) {
	v := reflect.ValueOf(val)
	switch {
	case !v.IsValid():
	case v.Kind() == reflect.Map && !v.IsNil():
		children := make(map[string]*originNode, v.Len())
		for it := v.MapRange(); it.Next(); {
			children[schema.EntryName(it.Key())] = setBy(it.Value().Interface(), src, rank)
		}
		return children, nil
	case v.Kind() == reflect.Slice && !v.IsNil(), v.Kind() == reflect.Array:
		elems := make([]*originNode, v.Len())
		for i := range v.Len() {
			elems[i] = setBy(v.Index(i).Interface(), src, rank)
		}
		return nil, elems
	}
	return nil, nil
}

// fill attributes what merged, the tree after element defaults filled it,
// holds that n does not — the defaults — to the element's tags or its
// Defaulters, as filled recorded. It returns how many values merged holds:
// about the number of keys with an origin.
func (n *originNode) fill(merged any, filled *defaults.Elements) int {
	v := reflect.ValueOf(merged)
	switch {
	case n.children != nil && v.IsValid() && v.Kind() == reflect.Map && v.Len() > 0:
		count := 0
		for it := v.MapRange(); it.Next(); {
			key := schema.EntryName(it.Key())
			child := n.children[key]
			if child != nil {
				count += child.fill(it.Value().Interface(), filled)
			} else {
				child = filledOrigin(v, key, it.Value().Interface(), Source{Kind: SourceTag}, filled)
				n.children[key] = child
				count += child.values()
			}
		}
		return count
	case n.elems != nil && v.IsValid() && schema.IsList(v) && v.Len() > 0:
		count := 0
		for i := range min(v.Len(), len(n.elems)) {
			count += n.elems[i].fill(v.Index(i).Interface(), filled)
		}
		return count
	}
	return 1
}

// filledOrigin is the origin of val, which element defaults filled in at key
// of m: the kind filled recorded there, else inherited, and so on beneath.
// After every source merged, no source outranks what fills in.
func filledOrigin(m reflect.Value, key string, val any, inherited Source, filled *defaults.Elements) *originNode {
	src := inherited
	kind, ok := filled.FilledKind(m, key)
	if ok {
		src = defaultSource(kind)
	}
	entries, ok := val.(map[string]any)
	if !ok {
		origin := setBy(val, src, -1)
		return origin
	}
	n := &originNode{src: src, rank: -1, merges: true, children: make(map[string]*originNode, len(entries))}
	at := reflect.ValueOf(entries)
	for k, child := range entries {
		n.children[k] = filledOrigin(at, k, child, src, filled)
	}
	return n
}

// defaultSource is the source a load reports for a key an element default of
// that kind filled.
func defaultSource(kind defaults.Kind) Source {
	src := Source{Kind: SourceTag}
	if kind == defaults.FromCode {
		src.Kind = SourceCodeDefaults
	}
	return src
}

// values counts the values at and beneath n.
func (n *originNode) values() int {
	if len(n.children) == 0 && len(n.elems) == 0 {
		return 1
	}
	count := 0
	for _, child := range n.children {
		count += child.values()
	}
	for _, child := range n.elems {
		count += child.values()
	}
	return count
}

// uniform is the one source everything at and beneath n came from, or false
// when several did.
func (n *originNode) uniform() (Source, bool) {
	src, first, ok := n.src, true, true
	visit := func(s Source, same bool) {
		switch {
		case !same:
			ok = false
		case first:
			src, first = s, false
		case s != src:
			ok = false
		}
	}
	if n.sparse {
		visit(n.src, true) // what n does not record is its own source's
	}
	for _, child := range n.children {
		visit(child.uniform())
	}
	for _, child := range n.elems {
		if child != nil {
			visit(child.uniform())
		}
	}
	return src, ok
}

// originOf finds the input behind key p through the merged tree. found is
// false when no source set the key.
func (n *originNode) originOf(p keypath.Path) (o Origin, found bool) {
	node := n
	for _, s := range p {
		switch {
		case node.children == nil && node.elems == nil:
			// A value that is no map or list — a scalar, or null — that the
			// key lies within: decoded whole from what that source set.
			o = Origin{Input: node.src, Exact: true}
			return o, true
		case s.Kind == keypath.SegIndex && node.elems != nil:
			if s.Index >= len(node.elems) {
				o = reshaped(node)
				return o, true
			}
			node = node.elems[s.Index]
		case s.Kind == keypath.SegIndex && s.Index == 0:
			// Weak decoding takes a map as a list's one element.
		case s.Kind == keypath.SegIndex:
			o = reshaped(node)
			return o, true
		case node.children != nil:
			child := node.children[s.Name]
			if child == nil {
				return Origin{}, false
			}
			node = child
		default:
			// Weak decoding merges a list of maps into one map, a later
			// element's entry replacing an earlier one's.
			var child *originNode
			for _, e := range slices.Backward(node.elems) {
				child = e.children[s.Name]
				if child != nil {
					break
				}
			}
			if child == nil {
				return Origin{}, false
			}
			node = child
		}
	}
	if node.children == nil && node.elems == nil {
		o = Origin{Input: node.src, Exact: true}
		return o, true
	}
	// A map or list decoded whole: a leaf, a sensitive one, an empty one.
	src, ok := node.uniform()
	if ok {
		o = Origin{Input: src, Exact: true}
		return o, true
	}
	o = Origin{Input: Source{Kind: SourceMixed}, Exact: true}
	return o, true
}

func reshaped(n *originNode) Origin {
	src, ok := n.uniform()
	if ok {
		origin := Origin{Input: src}
		return origin
	}
	origin := Origin{Input: Source{Kind: SourceUnknown}}
	return origin
}

// envLabeler attributes each value of the environment layer to the variable
// that set it and the prefix it was read under; flat maps each flat key to
// its variable. A value no variable is found for is the layer's, named by
// pattern.
func envLabeler(pattern string, flat map[string]schema.EnvVariable) labeler {
	l := labeler{byPath: func(path []string) Source {
		// A key beneath one a variable set whole — a map's entries, a JSON
		// value's keys — is that variable's.
		for i := len(path); i > 0; i-- {
			v, ok := flat[strings.Join(path[:i], ".")]
			if ok {
				source := Source{Kind: SourceEnv, Name: v.Name, Prefix: v.Prefix}
				return source
			}
		}
		source := Source{Kind: SourceEnv, Name: pattern}
		return source
	}}
	return l
}

// annotationLabeler attributes values by an OriginProvider's annotations; a
// key with none takes its nearest annotated section's, then fallback. Each
// annotation must name a key of root that tree holds, by selectors of the
// right kind — a field, or a map entry — and no two may name one key with
// different sources.
func annotationLabeler(root *schema.Node, tree map[string]any, annotations map[string]Source, fallback Source) (labeler, error) {
	byPath := make(map[string]Source, len(annotations))
	named := make(map[string]string, len(annotations)) // raw path → the annotation naming it
	for _, key := range slices.Sorted(maps.Keys(annotations)) {
		src := annotations[key]
		p, err := keypath.Parse(key)
		if err != nil {
			return labeler{}, err
		}
		p = annotationPath(root, p)
		shown := schema.DiagnosticPath(root, p)
		_, _, err = root.WalkTo(schema.Cursor{}, p)
		if err != nil {
			if len(shown) < len(p) {
				err = fmt.Errorf("annotation %s: invalid key within sensitive contents", shown)
				return labeler{}, err
			}
			err = fmt.Errorf("annotation %s: %w", key, err)
			return labeler{}, err
		}
		raw := make([]string, len(p))
		for i, s := range p {
			if s.Kind != keypath.SegField && s.Kind != keypath.SegKey {
				err = fmt.Errorf("annotation %s: annotate a list as a whole, not an element", shown)
				return labeler{}, err
			}
			raw[i] = s.Name
		}
		if !rawPresent(tree, raw) {
			err = fmt.Errorf("annotation %s names a key the provider did not return", shown)
			return labeler{}, err
		}
		at := strings.Join(raw, "\x00")
		prev, ok := named[at]
		if ok && byPath[at] != src {
			err = fmt.Errorf("annotations %s and %s name one key with different sources", prev, shown)
			return labeler{}, err
		}
		byPath[at], named[at] = src, shown.String()
	}
	l := labeler{byPath: func(path []string) Source {
		for i := len(path); i > 0; i-- {
			src, ok := byPath[strings.Join(path[:i], "\x00")]
			if ok {
				return src
			}
		}
		return fallback
	}}
	return l, nil
}

// Annotations follow the same field spelling and aliases as provider data,
// a key a remain field collects written as its element type reads it.
func annotationPath(root *schema.Node, p keypath.Path) keypath.Path {
	n := root
	for i := range p {
		switch n.Kind {
		case schema.NodeBranch:
			if n.Collects(p[i]) {
				m, _ := n.MemberAt(p[i])
				elem, err := m.Node(schema.MetadataOf)
				if err != nil {
					return p
				}
				p[i], n = m.Seg, elem
				continue
			}
			if p[i].Kind != keypath.SegField {
				return p
			}
			f, _ := n.Lookup(p[i].Name)
			if f == nil {
				return p
			}
			p[i].Name, n = f.Key, f.Node
		case schema.NodeMap, schema.NodeList:
			n = n.Elem
		default:
			return p
		}
	}
	return p
}

func rawPresent(tree map[string]any, path []string) bool {
	var cur any = tree
	for _, name := range path {
		m, ok := cur.(map[string]any)
		if !ok {
			return false
		}
		cur, ok = m[name]
		if !ok {
			return false
		}
	}
	return true
}

// originRecorder records provenance for one load: the merge's origins, the
// types a decode hook rebuilt, and the stages that changed the decoded
// config.
type originRecorder struct {
	schema *schema.Node
	tree   *originNode
	// rebuilt are the types a custom decode hook gave a map or list other
	// than the one it was handed: what is in them cannot be traced.
	rebuilt map[reflect.Type]bool
	// decoded is the config as decoding left it, before any stage: a copy,
	// once a stage has run.
	decoded reflect.Value
	stages  []stageChanges
	// values is about how many keys have an origin, for sizing them.
	values int
}

// stageChanges is what one stage changed: keys, and keys compared whole
// whose every key beneath changed with them.
type stageChanges struct {
	src   Source
	keys  map[string]bool
	under []keypath.Path
}

func newOriginRecorder(root *schema.Node) *originRecorder {
	recorder := &originRecorder{schema: root, tree: newOriginRoot(), rebuilt: map[reflect.Type]bool{}}
	return recorder
}

// observeHook wraps hook, the composed custom decode hooks, to note each
// target type it hands a map or list other than the one it was given.
func (r *originRecorder) observeHook(hook mapstructure.DecodeHookFunc) mapstructure.DecodeHookFunc {
	observeHook := func(from, to reflect.Value) (any, error) {
		out, err := mapstructure.DecodeHookExec(hook, from, to)
		if err == nil && replacedStructure(from, out) {
			r.rebuilt[schema.DerefType(to.Type())] = true
		}
		return out, err
	}
	return observeHook
}

// replacedStructure reports a map or list in that out is not: a hook that
// passes a value on returns it as it came.
func replacedStructure(in reflect.Value, out any) bool {
	for in.Kind() == reflect.Interface && !in.IsNil() {
		in = in.Elem()
	}
	matched := in.Kind() != reflect.Map && in.Kind() != reflect.Slice
	if matched {
		return false
	}
	o := reflect.ValueOf(out)
	ok := !o.IsValid() || o.Type() != in.Type() || o.Pointer() != in.Pointer() || o.Len() != in.Len()
	return ok
}

// stage runs one stage that may change cfg and records what it changed.
func (r *originRecorder) stage(cfg reflect.Value, src Source, run func() error) error {
	before := deepcopy.Value(cfg)
	if !r.decoded.IsValid() {
		r.decoded = before
	}
	err := run()
	if err != nil {
		return err
	}
	st := stageChanges{src: src, keys: map[string]bool{}}
	err = diff.Compare(r.schema, before, cfg, func(d *diff.Delta) {
		if d.Whole {
			st.under = append(st.under, slices.Clone(d.Path))
		} else {
			st.keys[d.Path.String()] = true
		}
	})
	if err != nil {
		err = fmt.Errorf("recording provenance: %w", err)
		return err
	}
	r.stages = append(r.stages, st)
	return nil
}

// origins attributes every value of cfg, the final config: each key that
// holds a value rather than keys of its own.
func (r *originRecorder) origins(cfg reflect.Value) (map[string]Origin, error) {
	decoded := r.decoded
	if !decoded.IsValid() {
		decoded = cfg
	}
	out := make(map[string]Origin, r.values)
	err := diff.CompareEvery(r.schema, cfg, func(d *diff.Delta) {
		s := d.Sides[0]
		if d.Mode == diff.DeltaShape && !d.Whole && !emptyContainer(s) {
			return // its values have rows of their own
		}
		key := d.Path.String()
		var o Origin
		last := len(d.Path) - 1
		if last >= 0 && d.Path[last].Kind == keypath.SegAny {
			o = r.collectedOrigin(cfg, decoded, d.Path[:last])
		} else {
			o = r.originAt(decoded, d.Path)
		}
		for _, st := range r.stages {
			if st.keys[key] || slices.ContainsFunc(st.under, func(p keypath.Path) bool {
				ok := len(d.Path) >= len(p) && slices.Equal(d.Path[:len(p)], p)
				return ok
			}) {
				o.Transforms = append(o.Transforms, st.src)
			}
		}
		out[key] = o
	})
	if err != nil {
		err = fmt.Errorf("recording provenance: %w", err)
		return nil, err
	}
	return out, nil
}

// originAt is the input behind key p of the final config; decoded is the
// config as decoding left it, which tells a key no source set apart.
func (r *originRecorder) originAt(decoded reflect.Value, p keypath.Path) Origin {
	o, found := r.tree.originOf(p)
	if !found {
		at, _, _ := diff.Locate(r.schema, decoded, p)
		if at.Present && !at.IsNil && at.V.IsValid() && !at.V.IsZero() {
			o = Origin{Input: Source{Kind: SourceUnknown}} // a decoder made it
		} else {
			o = Origin{Input: Source{Kind: SourceZero}, Exact: true}
		}
	}
	if o.Exact && len(r.rebuilt) > 0 && r.rebuiltAt(p) {
		o.Exact = false
	}
	return o
}

// collectedOrigin is the input behind the keys a sensitive remain field of
// the section at key p collects in cfg, the final config, which Diff
// compares whole (section[*]): the input every key came from, or mixed, and
// exact when each key's is.
func (r *originRecorder) collectedOrigin(cfg, decoded reflect.Value, p keypath.Path) Origin {
	s, n, _ := diff.Locate(r.schema, cfg, p)
	if n == nil || n.Kind != schema.NodeBranch || n.Remain == nil {
		unknown := Origin{Input: Source{Kind: SourceUnknown}}
		return unknown
	}
	var out Origin
	for i, k := range n.Collected(s).Keys {
		o := r.originAt(decoded, p.Member(k.Name))
		switch {
		case i == 0:
			out = Origin{Input: o.Input, Exact: o.Exact}
		case o.Input != out.Input:
			out.Input = Source{Kind: SourceMixed}
		}
		out.Exact = out.Exact && o.Exact
	}
	return out
}

// rebuiltAt reports whether a custom decode hook rebuilt a map or list on
// the way to key p: for its declared type, or one it lies within.
func (r *originRecorder) rebuiltAt(p keypath.Path) bool {
	n := r.schema
	if r.rebuilt[n.Type] {
		return true
	}
	for _, s := range p {
		switch n.Kind {
		case schema.NodeBranch:
			m, ok := n.MemberAt(s)
			if !ok {
				return false
			}
			mn, err := m.SlotNode(schema.Of)
			if err != nil {
				return false
			}
			if m.Kind != schema.MemberField && r.rebuilt[mn.Type] {
				return true // the remain field's map
			}
			n, err = m.Node(schema.Of)
			if err != nil {
				return false
			}
		case schema.NodeMap, schema.NodeList:
			n = n.Elem
		default:
			return false // beneath a value decoded whole or an interface: judged at it
		}
		if r.rebuilt[n.Type] {
			return true
		}
	}
	return false
}

// emptyContainer reports a struct, map or list with nothing beneath it to
// attribute: nil, or a map or list with no entries.
func emptyContainer(s schema.Side) bool {
	if s.IsNil {
		return true
	}
	ok := s.V.IsValid() && (s.V.Kind() == reflect.Map || s.V.Kind() == reflect.Slice) && s.V.Len() == 0
	return ok
}

// positionSource is the Source of the provider at position i of kind.
func positionSource(kind SourceKind, i int) Source {
	source := Source{Kind: kind, Name: strconv.Itoa(i)}
	return source
}
