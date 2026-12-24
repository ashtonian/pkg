package inspect

import (
	"fmt"
	"reflect"
	"slices"
	"strings"

	"github.com/ashtonian/pkg/config/internal/keypath"
	"github.com/ashtonian/pkg/config/internal/schema"
	"github.com/ashtonian/pkg/gowalker"

	"github.com/ashtonian/pkg/config"
)

// PrintTemplate writes a config file for T, built from its struct: the file an
// application ships, or an operator starts from. Every key appears in
// declaration order with its default as the value decoding produces — a
// duration as 30s, a list as a list — preceded by its `desc` and a line naming
// its type, whether it is required or sensitive, and the environment
// variables that set it under envPrefix and the [WithFallbackEnvPrefixes]
// prefixes, in precedence order (none when there is no prefix). A key with no
// default is commented out with its printable example, if any; a sensitive key
// and a default [config.Field.PrintableDefault] withholds have no value. A map or
// list with no default is commented out with one example entry built from its
// element's defaults. A struct with no key to set is commented out whole: with
// every key beneath it commented, it would set nothing.
//
// Loading the file gives the same config as loading no source at all, and
// strict keys accept it. [WithFormat] selects FormatYAML (the default) or
// FormatJSON, which has no comments and leaves the commented keys out;
// [WithWriter] and WithFallbackEnvPrefixes apply. Tag and [config.Defaulter]
// defaults are decoded as a load decodes them without [config.WithDecodeHook]: a
// default only a custom hook can decode is an [config.ErrValidation] error.
func PrintTemplate[T any](envPrefix string, opts ...PrintOption) error {
	po := defaultPrintOptions()
	for _, opt := range opts {
		opt(&po)
	}
	t := reflect.TypeFor[T]()
	n, err := templateOf(t, po.envPrefixes(envPrefix))
	if err != nil {
		return err
	}
	s := po.formatOr(FormatYAML)
	switch s {
	case FormatYAML:
		y := &yamlWriter{ew: &errWriter{w: po.writer}}
		y.ew.printf("# Configuration for %s: every key with its default. A commented key has\n# no default, or one that is not shown; uncomment it to set it.\n", gowalker.TypeText(t))
		y.mapping(n, 0, false, 0, "")
		return y.ew.err
	case FormatJSON:
		err = writeJSON(po.writer, n)
		return err
	default:
		err = fmt.Errorf("config: unknown template format %q (want %q or %q)", po.format, FormatYAML, FormatJSON)
		return err
	}
}

// templateOf builds T's template tree, naming variables under prefixes, an
// schema.EnvPrefixList.
func templateOf(t reflect.Type, prefixes []string) (*outNode, error) {
	root, err := schema.Root(t)
	if err != nil {
		return nil, err
	}
	defaults, err := readDefaults(t)
	if err != nil {
		return nil, err
	}
	b := &templateBuilder{defaults: defaults, walking: map[reflect.Type]bool{}}
	n := &outNode{kind: outMap}
	err = b.branch(n, root, schema.Cursor{}, defaults.value, schema.RootEnvNames(prefixes))
	if err != nil {
		return nil, err
	}
	return n, nil
}

func decodedDefaults(t reflect.Type) (reflect.Value, error) {
	d, err := readDefaults(t)
	return d.value, err
}

type templateBuilder struct {
	defaults declaredDefaults
	walking  map[reflect.Type]bool // the structs on the current path: a recursive type stops
}

// branch adds node's keys to n from val, a node value holding defaults; env
// names the variables that address node.
func (b *templateBuilder) branch(n *outNode, node *schema.Node, c schema.Cursor, val reflect.Value, env schema.EnvNames) error {
	if b.walking[node.Type] {
		return nil
	}
	matched := val.IsValid() && val.Kind() != reflect.Struct
	if matched {
		val = reflect.Value{} // a nil pointer: no defaults beneath it
	}
	b.walking[node.Type] = true
	defer delete(b.walking, node.Type)
	for _, f := range node.Fields {
		fc := c.IntoField(f)
		fv := reflect.Value{}
		if val.IsValid() {
			fv, _ = f.Value(val)
		}
		fenv := env.Field(f.Key)
		e := outEntry{key: f.Key}
		desc := f.StructField.Tag.Get("desc")
		if desc != "" {
			e.comments = strings.Split(desc, "\n")
		}
		matched = f.Node.Kind == schema.NodeBranch && b.defaults.has(fc.Path) && schema.DerefValue(fv).Kind() != reflect.Struct
		if matched {
			e.node = &outNode{kind: outNull}
			n.entries = append(n.entries, e)
			continue
		}
		if f.Node.Kind == schema.NodeBranch {
			if schema.JsonFormat(f.StructField.Tag) {
				e.comments = append(e.comments, meta(f, fc, fenv))
			}
			child := &outNode{kind: outMap}
			err := b.branch(child, f.Node, fc, schema.DerefValue(fv), fenv)
			if err != nil {
				return err
			}
			e.node, e.commented = child, !child.live()
		} else {
			e.comments = append(e.comments, meta(f, fc, fenv))
			var err error
			e.node, e.commented, err = b.leaf(f, fc, fv, fenv)
			if err != nil {
				return err
			}
		}
		n.entries = append(n.entries, e)
	}
	return nil
}

// live reports a mapping with at least one entry not commented out.
func (n *outNode) live() bool {
	live := slices.ContainsFunc(n.entries, func(e outEntry) bool {
		ok := !e.commented
		return ok
	})
	return live
}

// leaf lays out a key that is not a struct: its default, or a commented-out
// placeholder or example.
func (b *templateBuilder) leaf(f *schema.NodeField, c schema.Cursor, fv reflect.Value, env schema.EnvNames) (*outNode, bool, error) {
	printable := !c.Sensitive() && !schema.MayHoldSensitive(f.StructField.Type, map[reflect.Type]bool{})
	_, has := f.StructField.Tag.Lookup("default")
	if (has || b.defaults.has(c.Path)) && printable {
		w := &valueTree{visiting: map[schema.Visit]bool{}}
		n := w.value(fv, schema.Site{})
		if n.hasRedaction() {
			return nil, true, w.err
		}
		return n, false, w.err
	}
	ex, has := f.StructField.Tag.Lookup("example")
	if has && printable {
		v, err := schema.DecodeTag(f.StructField.Type, f.StructField.Tag, ex)
		if err != nil {
			err = fmt.Errorf("decoding the example of %s: %w: %w", c.Path.OrRoot(), config.ErrSchema, err)
			return nil, true, err
		}
		w := &valueTree{visiting: map[schema.Visit]bool{}}
		n := w.value(v, schema.Site{})
		return n, true, w.err
	}
	n, err := b.example(f.Node, c, env)
	return n, true, err
}

// example lays out one example entry of a map or list, built from its
// element's defaults; any other key has none.
func (b *templateBuilder) example(node *schema.Node, c schema.Cursor, env schema.EnvNames) (*outNode, error) {
	if node.Kind != schema.NodeMap && node.Kind != schema.NodeList {
		return nil, nil
	}
	var elemEnv schema.EnvNames // a list element has no variable
	if node.Kind == schema.NodeMap {
		elemEnv = env.Entries(node.Type)
	}
	var elem *outNode
	switch node.Elem.Kind {
	case schema.NodeBranch:
		defaults, err := decodedDefaults(node.Elem.Type)
		if err != nil {
			return nil, err
		}
		elem = &outNode{kind: outMap}
		err = b.branch(elem, node.Elem, c.IntoEntry(keypath.Segment{Kind: keypath.SegAny}, node.Type.Elem()), defaults, elemEnv)
		if err != nil {
			return nil, err
		}
	default:
		elem = scalarNode("<" + gowalker.TypeText(node.Type.Elem()) + ">")
	}
	if node.Kind == schema.NodeList {
		example := &outNode{kind: outList, items: []*outNode{elem}}
		return example, nil
	}
	entry := outEntry{key: "<name>", node: elem}
	names := elemEnv.Set("", node.Type.Elem())
	if len(names) > 0 && node.Elem.Kind != schema.NodeBranch {
		entry.comments = []string{"env " + strings.Join(names, ", ")}
	}
	example := &outNode{kind: outMap, entries: []outEntry{entry}}
	return example, nil
}

// meta is a key's type line: its Go type, whether it is required or
// sensitive, and the variables that set it.
func meta(f *schema.NodeField, c schema.Cursor, env schema.EnvNames) string {
	parts := []string{gowalker.TypeText(f.StructField.Type)}
	values := strings.Split(f.StructField.Tag.Get("validate"), ",")
	if slices.Contains(values, "required") {
		parts = append(parts, "required")
	}
	if c.Sensitive() {
		parts = append(parts, "sensitive")
	}
	text := strings.Join(parts, ", ")
	names := env.Set(f.StructField.Tag, f.StructField.Type)
	if len(names) > 0 {
		text += "; env " + strings.Join(names, ", ")
		if schema.JsonFormat(f.StructField.Tag) {
			text += " (JSON)"
		}
	}
	return text
}
