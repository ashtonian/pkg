package inspect

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"time"

	"go.yaml.in/yaml/v3"

	"github.com/ashtonian/pkg/config/internal/keypath"
	"github.com/ashtonian/pkg/config/internal/redact"
	"github.com/ashtonian/pkg/config/internal/schema"
	"github.com/ashtonian/pkg/gowalker"

	"github.com/ashtonian/pkg/config"
)

// outNode is a value laid out for output, in order: a scalar, a mapping, a
// sequence or null. Configs, templates and environment output are built as
// outNode trees and written by one writer per format.
type outNode struct {
	kind     outKind
	scalar   any    // outScalar: string, bool, int64, uint64 or float64
	text     string // the text the decoder reads scalar from, where it is not how scalar prints
	redacted bool   // a scalar standing in for a sensitive value
	entries  []outEntry
	items    []*outNode
}

func (n *outNode) hasRedaction() bool {
	if n == nil {
		return false
	}
	if n.redacted {
		return true
	}
	for _, e := range n.entries {
		if e.node.hasRedaction() {
			return true
		}
	}
	hasRedaction := slices.ContainsFunc(n.items, (*outNode).hasRedaction)
	return hasRedaction
}

type outKind uint8

const (
	outNull outKind = iota
	outScalar
	outMap
	outList
)

// outEntry is one key of a mapping. A template comments an entry out — it,
// and everything beneath it — and gives it comment lines; a config's tree
// has neither.
type outEntry struct {
	key       string
	node      *outNode
	comments  []string
	commented bool
}

func scalarNode(v any) *outNode {
	node := &outNode{kind: outScalar, scalar: v}
	return node
}

func redactedNode() *outNode {
	node := &outNode{kind: outScalar, scalar: redact.Placeholder, redacted: true}
	return node
}

// valueTree shares key and scalar projection across raw and redacted output.
// Sensitive containers stay whole so policies can also withhold their keys.
// raw output withholds nothing. structural output reads a type's
// structural tier only; any other judges sensitivity, and refuses a type
// whose tag keys may misspell sensitive.
type valueTree struct {
	raw        bool
	structural bool
	leaf       func(string, config.Field, any) any
	err        error
	visiting   map[schema.Visit]bool
}

func (w *valueTree) root(cfg any) *outNode {
	v := reflect.ValueOf(cfg)
	// Judged by type first: a pointer chain that never reaches a struct can
	// hold its own address, and following its values would never end.
	matched := !v.IsValid() || !schema.IsBranch(schema.DerefType(v.Type()))
	if matched {
		empty := &outNode{kind: outMap}
		return empty
	}
	for v.Kind() == reflect.Pointer {
		if v.IsNil() {
			root := &outNode{kind: outMap}
			return root
		}
		v = v.Elem()
	}
	n := &outNode{kind: outMap}
	w.fields(n, v, schema.Cursor{})
	return n
}

// fields adds struct val's keys to mapping n, squashed structs' in place:
// its members (see members.go), each keyed by its name. A sensitive remain
// field is one entry, keyed [*], unless the tree withholds nothing or a
// policy returns a map for it (see spliceCollected).
func (w *valueTree) fields(n *outNode, val reflect.Value, c schema.Cursor) {
	if w.err != nil {
		return
	}
	metadata := schema.DeclaredOf
	if w.structural {
		metadata = schema.MetadataOf
	}
	root, err := metadata(val.Type())
	if err != nil {
		w.err = err
		return
	}
	whole := (!w.raw || w.leaf != nil) && root.RemainWhole(c.Sensitive())
	for m, vals := range root.Members(schema.Side{V: val, Present: true}, schema.Side{}, whole) {
		if !vals[0].IsValid() {
			continue // beneath a nil embedded pointer
		}
		node := w.atValue(vals[0], m.Cursor(c))
		if m.Kind != schema.MemberRemain {
			n.entries = append(n.entries, outEntry{key: m.Seg.Name, node: node})
			continue
		}
		collected, ok := node.scalar.(map[string]any)
		if ok && w.leaf != nil {
			w.spliceCollected(n, root, c.Path, collected)
			continue
		}
		n.entries = append(n.entries, outEntry{key: keypath.Path{m.Seg}.String(), node: node})
	}
}

// spliceCollected adds collected, what a policy returned for the sensitive
// remain field of the struct at path, to that struct's mapping n as keys
// of their own, as the remain field holds them: a policy that returns what
// it is given gives [Tree]'s keys, as it does for a sensitive map. A key a
// field of the struct reads is no key the remain field could hold.
func (w *valueTree) spliceCollected(n *outNode, root *schema.Node, path keypath.Path, collected map[string]any) {
	for _, name := range slices.Sorted(maps.Keys(collected)) {
		s := keypath.MemberSegment(name)
		if !root.Collects(s) {
			w.err = fmt.Errorf("config: the policy's result for %s sets %s, which a field reads, not its remain field", path.Any(), path.Member(name))
			return
		}
		n.entries = append(n.entries, outEntry{key: name, node: scalarNode(collected[name])})
	}
}

func (w *valueTree) value(v reflect.Value, s schema.Site) *outNode {
	c := schema.Cursor{Tagged: s.Sensitive, Covered: s.Named, Owner: schema.Field{Type: v.Type()}}
	atValue := w.atValue(v, c)
	return atValue
}

func (w *valueTree) atValue(v reflect.Value, c schema.Cursor) *outNode {
	elem := v
	interfaceValue := false
	for elem.Kind() == reflect.Pointer || elem.Kind() == reflect.Interface {
		interfaceValue = interfaceValue || elem.Kind() == reflect.Interface
		if elem.IsNil() {
			atValue := w.project(c, &outNode{kind: outNull})
			return atValue
		}
		kind := elem.Kind()
		if kind == reflect.Pointer {
			if !w.enter(elem) {
				atValue := w.project(c, scalarNode(redact.CyclePlaceholder))
				return atValue
			}
			defer delete(w.visiting, schema.VisitOf(elem))
		}
		elem = elem.Elem()
	}
	c.Dynamic = c.Dynamic || interfaceValue
	sensitive := c.Sensitive()
	whole := expandable(elem.Type()) || interfaceValue
	if sensitive && whole && w.leaf != nil {
		inner := *w
		inner.raw = true
		inner.leaf = nil
		// Pointer guards are already held; descend from the dereferenced value.
		n := inner.atValue(elem, c)
		w.err = inner.err
		atValue := w.project(c, n)
		return atValue
	}
	switch {
	case schema.IsBranch(elem.Type()):
		if !w.raw && sensitive && interfaceValue {
			atValue := redactedNode()
			return atValue
		}
		n := &outNode{kind: outMap}
		w.fields(n, elem, c)
		return n
	case expandable(elem.Type()):
		matched := (elem.Kind() == reflect.Map || elem.Kind() == reflect.Slice) && elem.IsNil()
		if matched {
			atValue := w.project(c, &outNode{kind: outNull})
			return atValue
		}
		if !w.raw && sensitive {
			atValue := redactedNode()
			return atValue
		}
		kind := elem.Kind()
		if kind != reflect.Array {
			if !w.enter(elem) {
				atValue := w.project(c, scalarNode(redact.CyclePlaceholder))
				return atValue
			}
			defer delete(w.visiting, schema.VisitOf(elem))
		}
		kind = elem.Kind()
		if kind == reflect.Map {
			n := &outNode{kind: outMap}
			for _, e := range schema.SortedEntries(elem) {
				n.entries = append(n.entries, outEntry{key: e.Name, node: w.atValue(e.Value, c.IntoEntry(keypath.Segment{Kind: keypath.SegKey, Name: e.Name}, elem.Type().Elem()))})
			}
			if len(n.entries) == 0 {
				atValue := w.project(c, n)
				return atValue
			}
			return n
		}
		n := &outNode{kind: outList}
		for i := range elem.Len() {
			n.items = append(n.items, w.atValue(elem.Index(i), c.IntoEntry(keypath.Segment{Kind: keypath.SegIndex, Index: i}, elem.Type().Elem())))
		}
		if len(n.items) == 0 {
			atValue := w.project(c, n)
			return atValue
		}
		return n
	}
	if schema.UncheckedHolder(elem) {
		c.Owner.Sensitive = true
	}
	if !w.raw && c.Sensitive() {
		atValue := redactedNode()
		return atValue
	}
	if !w.raw {
		masked, changed := redact.ByteText(elem)
		if changed {
			atValue := w.project(c, &outNode{kind: outScalar, scalar: masked, redacted: true})
			return atValue
		}
	}
	value, err := scalarOf(elem)
	if err != nil {
		w.err = fmt.Errorf("config: projecting %s: %w", c.Path.OrRoot(), err)
		atValue := &outNode{kind: outNull}
		return atValue
	}
	node := scalarNode(value)
	elemType := elem.Type()
	if elemType == schema.FileModeType {
		node.text = schema.FileModeText(elem.Uint())
	}
	atValue := w.project(c, node)
	return atValue
}

func (w *valueTree) project(c schema.Cursor, n *outNode) *outNode {
	if !w.raw && n.kind == outScalar {
		text, ok := n.scalar.(string)
		if ok {
			masked := redact.Text(text)
			n.scalar, n.redacted = masked, n.redacted || masked != text
		}
	}
	if w.leaf == nil {
		return n
	}
	field := schema.CloneField(c.Owner)
	field.Sensitive = c.Sensitive()
	project := scalarNode(w.leaf(c.Path.String(), config.Field(field), n.plain()))
	return project
}

func (w *valueTree) enter(v reflect.Value) bool {
	k := schema.VisitOf(v)
	if w.visiting[k] {
		return false
	}
	w.visiting[k] = true
	return true
}

// expandable reports a map whose keys have text (see schema.KeyCodec), or a slice
// or array, whose entries the tree shows one by one.
func expandable(t reflect.Type) bool {
	if schema.Opaque(t) {
		return false
	}
	kind := t.Kind()
	switch kind {
	case reflect.Map:
		ok := schema.KeyCodecOf(t.Key()) != nil
		return ok
	case reflect.Slice, reflect.Array:
		ok := t.Elem().Kind() != reflect.Uint8
		return ok
	}
	return false
}

// scalarOf uses the decoder's scalar forms; custom decoders must accept their
// text marshaler's representation.
func scalarOf(v reflect.Value) (any, error) {
	vType := v.Type()
	if vType == schema.DurationType {
		duration := time.Duration(v.Int()).String()
		return duration, nil
	}
	m, ok := schema.TextMarshaler(v)
	if ok {
		b, err := m.MarshalText()
		s := string(b)
		return s, err
	}
	kind := v.Kind()
	switch kind {
	case reflect.Bool:
		matched := v.Bool()
		return matched, nil
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		vInt := v.Int()
		return vInt, nil
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64, reflect.Uintptr:
		vUint := v.Uint()
		return vUint, nil
	case reflect.Float32, reflect.Float64:
		float := v.Float()
		return float, nil
	case reflect.String:
		vString := v.String()
		return vString, nil
	case reflect.Slice:
		elem := v.Type().Elem().Kind()
		if elem == reflect.Uint8 {
			if v.IsNil() {
				return nil, nil
			}
			s := string(v.Bytes())
			return s, nil
		}
	case reflect.Array:
		elem := v.Type().Elem().Kind()
		if elem == reflect.Uint8 {
			values := make([]any, v.Len())
			for i := range v.Len() {
				values[i] = v.Index(i).Uint()
			}
			return values, nil
		}
	}
	err := fmt.Errorf("%w: %s has no scalar representation; implement encoding.TextMarshaler", config.ErrSchema, gowalker.TypeText(v.Type()))
	return nil, err
}

// plain converts an outNode tree to maps, slices and scalars.
func (n *outNode) plain() any {
	switch n.kind {
	case outScalar:
		return n.scalar
	case outMap:
		m := make(map[string]any, len(n.entries))
		for _, e := range n.entries {
			if !e.commented {
				m[e.key] = e.node.plain()
			}
		}
		return m
	case outList:
		l := make([]any, len(n.items))
		for i, item := range n.items {
			l[i] = item.plain()
		}
		return l
	}
	return nil
}

// RedactedTree returns cfg's keys and values as a nested tree — maps keyed as
// the config's keys are, lists, and scalars of the types the config decodes
// from (a duration as "30s", a time as its text) — with every sensitive value
// replaced by "[REDACTED]", as [PrintRedacted] judges it; a sensitive map,
// list or interface is replaced whole, its keys included, and so are the
// keys a sensitive koanf:",remain" field collects, as the "[*]" entry of
// their section. Marshal it with any koanf parser to show a loaded config as
// YAML, JSON, TOML or dotenv. Loading supported finite values back gives the
// same config, apart from redaction; [Tree] describes the scalar and cycle
// limits. It returns nil on error; use [RedactedTreeChecked] to receive the
// error.
func RedactedTree(cfg any) map[string]any {
	result, _ := RedactedTreeChecked(cfg)
	return result
}

// RedactedTreeChecked returns [RedactedTree]'s values, or nil and an error
// when a reached type has invalid keys, a misspelt tag key or no scalar
// representation, or its text marshaler fails. No partial tree is returned.
// It does not decode default or example tags.
func RedactedTreeChecked(cfg any) (map[string]any, error) {
	redactedTreeChecked, err := (&valueTree{visiting: map[schema.Visit]bool{}}).tree(cfg)
	return redactedTreeChecked, err
}

// Tree returns cfg as nested maps, lists and decoder-compatible scalars,
// including sensitive values. The result is detached from cfg. Cycles are
// represented as [CYCLE], as in RedactedTree, and cannot round-trip. Opaque
// types without a scalar/text representation return [config.ErrSchema]; MarshalText
// errors are returned with the key. Custom decoders must accept that text.
// Like [config.Fields], it checks only that a type's structure is sound, so it can
// export a type whose tags are wrong. Each key a koanf:",remain" field
// collects is a key of its section, sensitive or not.
func Tree(cfg any) (map[string]any, error) {
	tree, err := TreeFunc(cfg, nil)
	return tree, err
}

// TreeFunc projects cfg into a tree, replacing each leaf with leaf's result.
// The key uses [config.ParseKey]'s grammar; Field carries the declared metadata.
// Sensitive maps, lists and interfaces are passed once, whole, including
// their keys, and so is a sensitive koanf:",remain" field, keyed
// section[*]: a map it returns sets keys of the section, as the field
// holds them, and anything else is the section's "[*]" entry. A key a
// remain field that is not sensitive collects is a leaf of its section,
// its Field the remain field. Empty or nil containers are leaves. A nil callback is identity,
// and is [Tree]. The callback receives detached tree values and may change
// them freely.
//
// A callback judges each leaf by its Field, so with one TreeFunc checks
// declarations as [RedactedTreeChecked] does: a reached type with a tag key
// that misspells one config reads (sensitve:"true") returns [config.ErrSchema], since
// its Field would not say what the tag meant.
func TreeFunc(cfg any, leaf func(key string, f config.Field, v any) any) (map[string]any, error) {
	w := &valueTree{visiting: map[schema.Visit]bool{}, raw: true, structural: leaf == nil, leaf: leaf}
	treeFunc, err := w.tree(cfg)
	return treeFunc, err
}

func (w *valueTree) tree(cfg any) (map[string]any, error) {
	n := w.root(cfg)
	if w.err != nil {
		return nil, w.err
	}
	m, _ := n.plain().(map[string]any)
	return m, nil
}

// yamlWriter writes an outNode mapping as block YAML, in entry order, with
// comments and commented-out entries.
type yamlWriter struct {
	ew *errWriter
}

func (y *yamlWriter) line(indent int, commented bool, commentIndent int, text string) {
	if commented {
		y.ew.printf("%s# %s%s\n", strings.Repeat(" ", commentIndent), strings.Repeat(" ", indent-commentIndent), text)
		return
	}
	y.ew.printf("%s%s\n", strings.Repeat(" ", indent), text)
}

// mapping writes n's entries at indent. Within a commented-out entry every
// line is commented at commentIndent, the entry's own indentation. lead, when
// set, starts the first entry's line ("- " for a list item) at indent-len(lead).
func (y *yamlWriter) mapping(n *outNode, indent int, commented bool, commentIndent int, lead string) {
	for i, e := range n.entries {
		at, prefix := indent, ""
		if i == 0 && lead != "" {
			at, prefix = indent-len(lead), lead
		}
		// An entry's comments describe it, so they stay comments when the
		// entry is commented out; inside a commented-out entry they are
		// commented out with everything else.
		for _, text := range e.comments {
			y.line(at, commented, commentIndent, "# "+text)
		}
		c, ci := commented, commentIndent
		if e.commented && !commented {
			c, ci = true, at
		}
		y.entry(at, prefix, e.key, e.node, indent, c, ci)
	}
}

// entry writes one key at indent, its first line led by prefix; what it holds
// is written beneath it at nested+2.
func (y *yamlWriter) entry(indent int, prefix, key string, n *outNode, nested int, commented bool, commentIndent int) {
	k := prefix + yamlScalar(key)
	switch {
	case n == nil:
		y.line(indent, commented, commentIndent, k+":")
	case n.kind == outMap && len(n.entries) > 0:
		y.line(indent, commented, commentIndent, k+":")
		y.mapping(n, nested+2, commented, commentIndent, "")
	case n.kind == outList && len(n.items) > 0:
		y.line(indent, commented, commentIndent, k+":")
		y.sequence(n, nested+2, commented, commentIndent)
	default:
		y.line(indent, commented, commentIndent, k+": "+yamlInline(n))
	}
}

// sequence writes n's items at indent, each led by "- ".
func (y *yamlWriter) sequence(n *outNode, indent int, commented bool, commentIndent int) {
	for _, item := range n.items {
		switch {
		case item.kind == outMap && len(item.entries) > 0:
			y.mapping(item, indent+2, commented, commentIndent, "- ")
		case item.kind == outList && len(item.items) > 0:
			y.line(indent, commented, commentIndent, "-")
			y.sequence(item, indent+2, commented, commentIndent)
		default:
			y.line(indent, commented, commentIndent, "- "+yamlInline(item))
		}
	}
}

// yamlInline writes a scalar, null, or an empty mapping or sequence.
func yamlInline(n *outNode) string {
	switch n.kind {
	case outScalar:
		inline := yamlScalar(n.scalar)
		return inline
	case outMap:
		return "{}"
	case outList:
		return "[]"
	}
	return "null"
}

// yamlScalar writes v as one YAML scalar, quoted where YAML would read it as
// something else; text YAML would write over several lines is written as a
// JSON string, which YAML reads as a double-quoted scalar.
func yamlScalar(v any) string {
	b, err := yaml.Marshal(v)
	text := strings.TrimSuffix(string(b), "\n")
	if err != nil || strings.Contains(text, "\n") {
		j, _ := json.Marshal(v)
		scalar := string(j)
		return scalar
	}
	return text
}

// writeJSON writes an outNode as indented JSON in entry order, leaving out
// commented entries.
func writeJSON(w io.Writer, n *outNode) error {
	var b bytes.Buffer
	jsonValue(&b, n, 0)
	b.WriteByte('\n')
	_, err := w.Write(b.Bytes())
	return err
}

func jsonValue(b *bytes.Buffer, n *outNode, indent int) {
	pad := func(i int) { b.WriteString(strings.Repeat("  ", i)) }
	switch n.kind {
	case outScalar:
		j, _ := json.Marshal(n.scalar)
		b.Write(j)
	case outMap:
		var live []outEntry
		for _, e := range n.entries {
			if !e.commented {
				live = append(live, e)
			}
		}
		if len(live) == 0 {
			b.WriteString("{}")
			return
		}
		b.WriteString("{\n")
		for i, e := range live {
			pad(indent + 1)
			k, _ := json.Marshal(e.key)
			b.Write(k)
			b.WriteString(": ")
			jsonValue(b, e.node, indent+1)
			if i < len(live)-1 {
				b.WriteByte(',')
			}
			b.WriteByte('\n')
		}
		pad(indent)
		b.WriteByte('}')
	case outList:
		if len(n.items) == 0 {
			b.WriteString("[]")
			return
		}
		b.WriteString("[\n")
		for i, item := range n.items {
			pad(indent + 1)
			jsonValue(b, item, indent+1)
			if i < len(n.items)-1 {
				b.WriteByte(',')
			}
			b.WriteByte('\n')
		}
		pad(indent)
		b.WriteByte(']')
	default:
		b.WriteString("null")
	}
}

// scalarText is n, a scalar, as the environment layer reads it.
func (n *outNode) scalarText() string {
	if n.text != "" {
		return n.text
	}
	switch s := n.scalar.(type) {
	case string:
		return s
	case bool:
		text := strconv.FormatBool(s)
		return text
	case int64:
		text := strconv.FormatInt(s, 10)
		return text
	case uint64:
		text := strconv.FormatUint(s, 10)
		return text
	case float64:
		text := strconv.FormatFloat(s, 'g', -1, 64)
		return text
	}
	text := fmt.Sprint(n.scalar)
	return text
}

// settable reports a scalar a variable can set: an empty variable is not
// set, and no source sets a float that is not finite.
func (n *outNode) settable() bool {
	f, ok := n.scalar.(float64)
	if ok {
		finite := schema.Finite(f)
		return finite
	}
	hasText := n.scalarText() != ""
	return hasText
}
