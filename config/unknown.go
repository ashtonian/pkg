package config

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strconv"
	"strings"

	"github.com/ashtonian/pkg/config/internal/input"
	"github.com/ashtonian/pkg/config/internal/keypath"
	"github.com/ashtonian/pkg/config/internal/schema"
	"github.com/ashtonian/pkg/gowalker"
)

// WithUnknownEntries lets the source set keys no field reads — the rows a
// settings store still holds for a field since removed, say — without
// failing the load: they go to report instead of the load's unknown-input
// handler. A nil return lets the load go on, and an error fails it with
// ErrValidation, the error kept as its cause. A nil report accepts them
// silently. report is called at every load and reload that finds any, with
// the keys sorted, each with the field it most likely misspells; a load
// whose context has ended reports nothing.
//
// A key is unknown exactly as [WithUnknownKeys] describes: the decoder
// leaves it unused as it decodes the merged sources, so a key beneath an
// interface, one a config:",remain" field collects and one a self-decoding
// value or a decode hook consumes are not. An entry of [WithBaseEntries] or
// [WithOverrideEntries] naming nothing config reads is unknown as well,
// and under [WithInvalidEntries] so are the keys inside a withheld
// entry's value: this source's report receives them in place of the
// load's handler.
//
// An unknown key is claimed only when every source that set any part of
// it — the key, or a key beneath it — has WithUnknownEntries, a source a
// higher one set over and an entry that never merged included, and no
// default is there; the highest-ranked of those sources reports it.
// Otherwise it is the load's, for [WithUnknownKeys] or the strict default
// that fails on it, so a claim never hides the same key in another source.
// Snapshot.UnknownKeys lists the keys this report accepts beside the
// load's.
//
// Finding a key's sources costs no decode: the load looks the key up in
// what each source merged and in an index of the keys it set that never
// merged, a few lookups per source for each unknown key, as deep as the
// key.
func WithUnknownEntries(report func(ctx context.Context, unknown []UnknownKey) error) SourceOption {
	sourceOption := func(s *providerSource) { s.claimsUnknown, s.unknown = true, report }
	return sourceOption
}

// claimUnknown divides the input no field reads between the sources under
// WithUnknownEntries and the load: unused, the decoder's names for the
// keys of merged it did not use, and each layer's keys that never merged.
// defaults is the merge of the defaults the layers merged over. claimed
// holds each layer's keys, by layer index; rest and additional are the
// load's, unused names and keys.
func (l *merger) claimUnknown(merged, defaults map[string]any, unused []string, layers []*layer) (claimed [][]UnknownKey, rest []string, additional []UnknownKey) {
	claimed = make([][]UnknownKey, len(layers))
	if !slices.ContainsFunc(layers, func(y *layer) bool { return y.claimsUnknown }) {
		for _, y := range layers {
			additional = append(additional, y.unknown...)
		}
		return claimed, unused, additional
	}
	s := newUnknownSetters(layers, defaults)
	for i, y := range layers {
		for k, u := range y.unknown {
			c, ok := s.claimant(s.unmergedRaw[i][k])
			if ok {
				claimed[c] = append(claimed[c], u)
				continue
			}
			additional = append(additional, u)
		}
	}
	for _, name := range unused {
		c, ok := s.claimant(unusedPath(l.schema, merged, name))
		if ok {
			claimed[c] = append(claimed[c], UnknownKey(input.UnusedKey(l.schema, merged, name)))
			continue
		}
		rest = append(rest, name)
	}
	return claimed, rest, additional
}

// unknownSetters finds the sources that set a key no field reads: what each
// merged, and the keys each set that never merged.
type unknownSetters struct {
	layers   []*layer
	defaults map[string]any
	// unmergedRaw is, for each layer, the raw path of each of its unknown
	// keys, in order. A key the grammar cannot parse, such as $, the root,
	// is the root's path, which every source sets part of.
	unmergedRaw [][][]string
	// unmerged indexes each layer's unknown keys by encoded raw path: true
	// at the key, false at each key holding it.
	unmerged []map[string]bool
}

func newUnknownSetters(layers []*layer, defaults map[string]any) *unknownSetters {
	s := &unknownSetters{layers: layers, defaults: defaults, unmergedRaw: make([][][]string, len(layers)), unmerged: make([]map[string]bool, len(layers))}
	for i, y := range layers {
		s.unmerged[i] = map[string]bool{}
		for _, u := range y.unknown {
			var raw []string
			p, err := keypath.Parse(u.Key)
			if err == nil {
				raw = p.Raw()
			}
			s.unmergedRaw[i] = append(s.unmergedRaw[i], raw)
			for n := range raw {
				at := string(encodePath(nil, raw[:n]))
				if !s.unmerged[i][at] {
					s.unmerged[i][at] = false
				}
			}
			s.unmerged[i][string(encodePath(nil, raw))] = true
		}
	}
	return s
}

// claimant is the index of the layer whose WithUnknownEntries report
// receives raw, a raw path no field reads, and true: the highest-ranked of
// the layers that set any part of it, when each of them claims its unknown
// keys and the defaults hold nothing there. layers are in rank order.
func (s *unknownSetters) claimant(raw []string) (int, bool) {
	if holdsRaw(s.defaults, raw) {
		return 0, false
	}
	found := -1
	for i, y := range s.layers {
		if !holdsRaw(y.merged, raw) && !s.setUnmerged(i, raw) {
			continue
		}
		if !y.claimsUnknown {
			return 0, false
		}
		found = i
	}
	ok := found >= 0
	return found, ok
}

// setUnmerged reports whether layer i set a key on raw's path that never
// merged: raw, a key beneath it, or a key holding it, whose value may hold
// raw.
func (s *unknownSetters) setUnmerged(i int, raw []string) bool {
	m := s.unmerged[i]
	_, ok := m[string(encodePath(nil, raw))]
	if ok {
		return true
	}
	for n := range raw {
		path := encodePath(nil, raw[:n])
		if m[string(path)] {
			return true
		}
	}
	return false
}

// holdsRaw reports whether tree, a source's tree or a merge of them, holds a
// value at raw, a raw path: the key's own, or one holding keys beneath it.
func holdsRaw(tree any, raw []string) bool {
	for _, key := range raw {
		var ok bool
		switch t := tree.(type) {
		case map[string]any:
			tree, ok = t[key]
		case input.WholeMap:
			tree, ok = t[key]
		case []any:
			i, err := strconv.Atoi(key)
			if err == nil && i >= 0 && i < len(t) {
				tree, ok = t[i], true
			}
		case input.ListEdit:
			i, err := strconv.Atoi(key)
			if err == nil {
				tree, ok = t[i]
			}
		}
		if !ok {
			return false
		}
	}
	return true
}

// unusedPath is the raw path, as the merge keys it, of the key the decoder
// names name in tree: the key input.TreeKey proves, through the one element of a
// list a map stands for as decoding reads it, and then the key no field
// took.
func unusedPath(root *schema.Node, tree any, name string) []string {
	p, _, used, exact := input.TreeKey(root, tree, name)
	var raw []string
	data := tree
	for _, s := range p {
		switch s.Kind {
		case keypath.SegIndex:
			_, ok := data.([]any)
			if !ok {
				continue // a map decoding reads as the list's one element
			}
			raw, data = append(raw, strconv.Itoa(s.Index)), input.TreeElement(data, s.Index)
		default:
			raw, data = append(raw, s.Name), input.TreeEntry(data, s.Name)
		}
	}
	if exact {
		return raw
	}
	rest := name[used:]
	if used == 0 || strings.HasPrefix(rest, ".") {
		raw = append(raw, strings.TrimPrefix(rest, "."))
	}
	return raw
}

// reportUnknown hands each layer's claimed keys to its WithUnknownEntries
// report, in rank order, and returns the keys the reports accepted. A load
// whose context has ended reports nothing: a report is the caller's code.
func reportUnknown(ctx context.Context, layers []*layer, claimed [][]UnknownKey) ([]UnknownKey, error) {
	var accepted []UnknownKey
	for i, y := range layers {
		keys := claimed[i]
		if len(keys) == 0 {
			continue
		}
		slices.SortFunc(keys, func(a, b UnknownKey) int {
			cmp := strings.Compare(a.Key, b.Key)
			return cmp
		})
		keys = slices.Compact(keys)
		if y.unknownReport != nil {
			err := abandoned(ctx)
			if err != nil {
				return nil, err
			}
			err = y.unknownReport(ctx, slices.Clone(keys))
			if err != nil {
				err = fmt.Errorf("reporting unknown keys in %s: %w: %w", y.name, ErrValidation, err)
				return nil, err
			}
		}
		accepted = append(accepted, keys...)
	}
	return accepted, nil
}

// withKeys is e with keys, keys no field reads that a source's
// WithUnknownEntries report accepted, added: what the load accepted of the
// input no field reads. It is a new error for t when e is nil.
func (e *UnknownKeysError) withKeys(t reflect.Type, keys []UnknownKey) *UnknownKeysError {
	if len(keys) == 0 {
		return e
	}
	out := e.clone()
	if out == nil {
		out = &UnknownKeysError{Type: t}
	}
	out.Keys = append(out.Keys, keys...)
	slices.SortFunc(out.Keys, func(a, b UnknownKey) int {
		cmp := strings.Compare(a.Key, b.Key)
		return cmp
	})
	out.Keys = slices.Compact(out.Keys)
	return out
}

// WithKeysOf claims the keys config type T reads: those of another program
// or command that shares a file, provider or entry source with this one.
// A key no field of the loaded type reads is left out of unknown-key
// reports — the strict default's error, the [WithUnknownKeys] handler's and
// a [WithUnknownEntries] source's — when it names something T reads, as
// [CanonicalKey] for T accepts it, and an entry of [WithBaseEntries] or
// [WithOverrideEntries] naming such a key is dropped from its source. A
// serve command sharing a worker's file claims the worker's keys:
//
//	config.Load[ServeConfig](ctx,
//	    config.WithFile(path),
//	    config.WithKeysOf[WorkerConfig](),
//	)
//
// queue_url, which only WorkerConfig reads, then loads, and a key neither
// reads, such as listen_adr, still fails the load. A section the loaded
// type reads none of is claimed whole when T reads it: the keys beneath it
// are T's to check when T loads. Keys are matched as a source writes them,
// so a section one type declares as a struct and the other as a map is
// claimed by either. Calls accumulate. A T that a load would refuse fails
// the load with [ErrSchema].
func WithKeysOf[T any]() Option {
	claim := newKeyClaim(reflect.TypeFor[T]())
	option := func(o *options) {
		o.keyClaims = append(o.keyClaims, claim)
	}
	return option
}

// keyClaim is the schema of a type WithKeysOf names, or the reason that
// type has none.
type keyClaim struct {
	schema *schema.Node
	err    error
}

func newKeyClaim(t reflect.Type) keyClaim {
	root, err := schema.Root(t)
	if err != nil {
		err = fmt.Errorf("claiming the keys of %s: %w", gowalker.TypeText(t), err)
		refused := keyClaim{err: err}
		return refused
	}
	claim := keyClaim{schema: root}
	return claim
}

// keyClaims is a load's WithKeysOf types.
type keyClaims []keyClaim

// check returns the first WithKeysOf type a load would refuse.
func (c keyClaims) check() error {
	for _, k := range c {
		if k.err != nil {
			return k.err
		}
	}
	return nil
}

// claims reports whether a WithKeysOf type reads key. Each name in key is
// matched as a source writes it (see resolveWrittenPath), since the loaded
// type's shape, which made it a field or an entry, is not the claiming
// type's.
func (c keyClaims) claims(key keypath.Path) bool {
	for _, k := range c {
		written := slices.Clone(key)
		ke := resolveWrittenPath(k.schema, written)
		if ke == nil {
			return true
		}
	}
	return false
}

// unclaimed is unused, the decoder's names for the keys of tree no field of
// root reads, without root's extensions and those a WithKeysOf type reads. A
// name whose whole key the tree does not prove stays.
func (c keyClaims) unclaimed(root *schema.Node, tree map[string]any, unused []string) []string {
	if len(unused) == 0 {
		return unused
	}
	extensions := root.AcceptsExtensions()
	kept := slices.DeleteFunc(slices.Clone(unused), func(name string) bool {
		// A name begins with its top-level key, which no field has here.
		if extensions && strings.HasPrefix(name, schema.ExtensionPrefix) {
			return true
		}
		if len(c) == 0 {
			return false
		}
		key, proven := input.UnusedKeyPath(root, tree, name)
		claimed := proven && c.claims(key)
		return claimed
	})
	return kept
}

// dropClaimedEntries deletes from entries each one whose key names nothing
// root reads and that is an extension of root's or a WithKeysOf type reads.
func (c keyClaims) dropClaimedEntries(root *schema.Node, entries map[string]any) {
	extensions := root.AcceptsExtensions()
	for key := range entries {
		extension := extensions && strings.HasPrefix(key, schema.ExtensionPrefix)
		if !extension && len(c) == 0 {
			continue
		}
		_, _, _, ke := resolveKey(root, key)
		if ke == nil || !ke.namesNothing() {
			continue
		}
		p, err := keypath.Parse(key)
		if err != nil {
			continue
		}
		if extension || c.claims(p) {
			delete(entries, key)
		}
	}
}

// WithKnownVariables claims exact, case-sensitive environment variable names
// read by the caller. They are omitted from unknown-variable reports; normal
// configuration decoding and unknown-key checks are unchanged. Calls accumulate.
func WithKnownVariables(names ...string) Option {
	owned := append([]string(nil), names...)
	option := func(o *options) {
		if o.knownVariables == nil {
			o.knownVariables = map[string]bool{}
		}
		for _, name := range owned {
			o.knownVariables[name] = true
		}
	}
	return option
}

// WithVariableFilter claims otherwise unmatched environment variable names for
// which claimed returns true. It sees names only, never values. A nil predicate
// clears the filter. The last call wins.
func WithVariableFilter(claimed func(name string) bool) Option {
	option := func(o *options) { o.variableFilter = claimed }
	return option
}

// WithVariablesOf claims the variables config type T reads under
// envPrefixes, as [WithEnvPrefixes] takes them: those of another service
// that shares the environment. They are omitted from unknown-variable
// reports. A worker reading APP_WORKER_* above APP_* claims the variables of
// the publisher beside it:
//
//	config.Load[WorkerConfig](ctx,
//	    config.WithEnvPrefixes("APP_WORKER", "APP"),
//	    config.WithVariablesOf[PublisherConfig]("APP_PUBLISHER", "APP"),
//	    config.WithUnknownKeys(report),
//	)
//
// APP_PUBLISHER_QUEUE_URL and APP_QUEUE_URL then stay out of the worker's
// report, and a misspelling neither reads, such as APP_DB_HSOT, stays in it.
// A name is claimed when a load of T would read it: a key's variable under
// one of the prefixes, a name an env tag lists, or a map entry's variable.
// With no prefix a load of T reads no variable, so nothing is claimed. Calls
// accumulate. A T that a load would refuse fails the load with [ErrSchema].
func WithVariablesOf[T any](envPrefixes ...string) Option {
	claim := newVariableClaim(reflect.TypeFor[T](), envPrefixes)
	option := func(o *options) {
		o.variableClaims = append(o.variableClaims, claim)
	}
	return option
}

// variableClaim is the environment layer of a type WithVariablesOf names,
// or the reason that type has none.
type variableClaim struct {
	env schema.Env
	err error
}

func newVariableClaim(t reflect.Type, envPrefixes []string) variableClaim {
	_, err := schema.Root(t)
	if err != nil {
		err = fmt.Errorf("claiming the variables of %s: %w", gowalker.TypeText(t), err)
		refused := variableClaim{err: err}
		return refused
	}
	prefixes := schema.EnvPrefixList(envPrefixes)
	if len(prefixes) == 0 {
		return variableClaim{}
	}
	env := schema.NewEnv(schema.VariableFields(t), prefixes)
	claim := variableClaim{env: env}
	return claim
}

// claimsVariable reports a variable a WithVariablesOf type reads.
func (o *options) claimsVariable(name string) bool {
	claims := slices.ContainsFunc(o.variableClaims, func(c variableClaim) bool {
		readings := c.env.Readings(name)
		read := len(readings) > 0
		return read
	})
	return claims
}

// checkVariableClaims returns the first WithVariablesOf type a load would
// refuse.
func (o *options) checkVariableClaims() error {
	for _, c := range o.variableClaims {
		if c.err != nil {
			return c.err
		}
	}
	return nil
}

// referencedVariables reads the decoded values before secret resolution and
// post-load hooks, at the same boundary as unknown-key acceptance.
func referencedVariables(root *schema.Node, value reflect.Value) (map[string]bool, error) {
	names := map[string]bool{}
	visiting := map[schema.Visit]bool{}
	var walk func(*schema.Node, reflect.Value) error
	walk = func(n *schema.Node, v reflect.Value) error {
		if !v.IsValid() {
			return nil
		}
		for v.Kind() == reflect.Pointer {
			if v.IsNil() {
				return nil
			}
			at := schema.VisitOf(v)
			if visiting[at] {
				return nil
			}
			visiting[at] = true
			defer delete(visiting, at)
			v = v.Elem()
		}
		switch n.Kind {
		case schema.NodeBranch:
			for _, f := range n.Fields {
				fv, err := f.Value(v)
				if errors.Is(err, gowalker.ErrMissing) {
					continue
				}
				if err != nil {
					err = fmt.Errorf("%w: reading environment references: %w", ErrSchema, err)
					return err
				}
				envref := f.StructField.Tag.Get("envref")
				if envref == "true" {
					ref := schema.DerefValue(fv)
					kind := ref.Kind()
					switch kind {
					case reflect.String:
						names[ref.String()] = true
					case reflect.Slice:
						for i := range ref.Len() {
							names[ref.Index(i).String()] = true
						}
					}
				}
				err = walk(f.Node, fv)
				if err != nil {
					return err
				}
			}
		case schema.NodeMap, schema.NodeList:
			kind := v.Kind()
			if kind != reflect.Array {
				if v.IsNil() {
					return nil
				}
				at := schema.VisitOf(v)
				if visiting[at] {
					return nil
				}
				visiting[at] = true
				defer delete(visiting, at)
			}
			if n.Kind == schema.NodeMap {
				it := v.MapRange()
				for it.Next() {
					err := walk(n.Elem, it.Value())
					if err != nil {
						return err
					}
				}
			} else {
				for i := range v.Len() {
					err := walk(n.Elem, v.Index(i))
					if err != nil {
						return err
					}
				}
			}
		}
		return nil
	}
	err := walk(root, value)
	return names, err
}
