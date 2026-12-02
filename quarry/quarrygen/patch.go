package quarrygen

import (
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strconv"
	"strings"

	"github.com/ashtonian/pkg/quarry/client"
)

// patch emits the members a merge document can replace or clear. A relation
// carries membership operations on its field handle instead.
func (c *catalog) patch(m model) error {
	fmt.Fprintln(&c.Buffer, "type Patch struct {")
	if m.schema.Patch != nil {
		used := map[string]bool{}
		paths := maps.Keys(m.schema.Patch.Paths)
		for _, path := range slices.Sorted(paths) {
			p := m.schema.Patch.Paths[path]
			name, top := patchMember(path)
			if !top || p.Relation {
				continue
			}
			if !slices.Contains(p.AllowedOps, "replace") && !slices.Contains(p.AllowedOps, "remove") {
				continue
			}
			id := identifier(name)
			if id == "" || used[id] {
				err := fmt.Errorf("invalid or ambiguous patch member %q", name)
				return err
			}
			used[id] = true
			typ, err := c.memberType(m.typ, name)
			if err != nil {
				return err
			}
			v, err := c.patchType(p, typ)
			if err != nil {
				return err
			}
			tag := "json:" + strconv.Quote(name+",omitzero")
			c.imports[clientPath] = "client"
			literal := strconv.Quote(tag)
			if strconv.CanBackquote(tag) {
				literal = string('`') + tag + string('`')
			}
			fmt.Fprintf(&c.Buffer, "%s client.Nullable[%s] %s\n", id, v, literal)
		}
	}
	fmt.Fprintln(&c.Buffer, "}")
	return nil
}

func (c *catalog) patchType(p client.PatchPathSchema, t reflect.Type) (string, error) {
	array := p.DataType == "array"
	data := p.DataType
	if array {
		data = p.Elem
		kind := kindOf(t)
		if kind == reflect.Slice {
			t = t.Elem()
		}
	}
	f := client.FilterFieldSchema{DataType: data, Wire: p.Wire, NumberKind: p.NumberKind}
	v, err := c.operand(f, t)
	if err != nil {
		return "", err
	}
	if data == "timestamp" {
		v = c.qualify("time", "Time")
	}
	if array {
		v = "[]" + v
	}
	return v, nil
}

// Merge Patch resolves a member at a single top-level JSON Pointer.
func patchMember(path string) (string, bool) {
	token, ok := strings.CutPrefix(path, "/")
	if !ok || strings.Contains(token, "/") {
		return "", false
	}
	raw := strings.ReplaceAll(token, "~1", "/")
	name := strings.ReplaceAll(raw, "~0", "~")
	return name, true
}
