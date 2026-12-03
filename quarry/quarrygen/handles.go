package quarrygen

import (
	"fmt"
	"go/token"
	"maps"
	"reflect"
	"slices"
	"strings"

	"github.com/ashtonian/pkg/quarry/client"
)

const clientPath = "github.com/ashtonian/pkg/quarry/client"

type handle struct{ name, typ string }

func (c *catalog) fields(m model, row string, targets map[string]model) ([]handle, error) {
	fields := map[string]client.FilterFieldSchema{}
	if m.schema.Filter != nil {
		maps.Copy(fields, m.schema.Filter.Fields)
	}
	if m.schema.Sort != nil {
		for name := range m.schema.Sort.Fields {
			_, found := fields[name]
			if !found {
				fields[name] = client.FilterFieldSchema{}
			}
		}
	}
	writes := map[string]client.PatchPathSchema{}
	if m.schema.Patch != nil {
		for path, p := range m.schema.Patch.Paths {
			name, top := patchMember(path)
			if !top || (!p.Relation && !slices.Contains(p.AllowedOps, "array_append")) {
				continue
			}
			writes[name] = p
			_, exists := fields[name]
			if !exists {
				fields[name] = client.FilterFieldSchema{}
			}
		}
	}
	var handles []handle
	fieldNames := maps.Keys(fields)
	ordered := slices.Sorted(fieldNames)
	for _, name := range ordered {
		goName := identifier(name)
		if !token.IsExported(goName) || c.names[goName] {
			err := fmt.Errorf("ambiguous or invalid Go field %q for %q", goName, name)
			return nil, err
		}
		c.names[goName] = true
	}
	for _, name := range ordered {
		f := fields[name]
		goName := identifier(name)
		h := handle{goName, "field" + goName}
		typ, err := c.memberType(m.typ, name)
		if err != nil {
			return nil, err
		}
		err = c.field(h.typ, row, name, f, typ, targets)
		if err != nil {
			return nil, err
		}
		err = c.capabilities(h.typ, row, name, f, typ)
		if err != nil {
			return nil, err
		}
		p, writable := writes[name]
		if writable {
			c.imports[clientPath] = "client"
			if p.Relation {
				err = c.memberships(h.typ, row, name, p)
			} else {
				elementSchema := client.FilterFieldSchema{DataType: p.Elem, Wire: p.Wire, NumberKind: p.NumberKind}
				var element string
				element, err = c.operand(elementSchema, nil)
				if err == nil {
					source := fmt.Sprintf("client.NewArray[%s,%s](%q)", row, element, name)
					c.writeMethod(h.typ, source, method{"Append", "element " + element, "element", "client.Operation"})
				}
			}
			if err != nil {
				return nil, err
			}
		}
		if m.schema.Sort != nil {
			_, sorted := m.schema.Sort.Fields[name]
			if sorted {
				c.imports[clientPath] = "client"
				constructor := "client.NewSortKey"
				for _, dir := range []string{"Asc", "Desc"} {
					fmt.Fprintf(&c.Buffer, "func (%s) %s() client.Order[%s] { key := %s[%s](%q); order := key.%s(); return order }\n", h.typ, dir, row, constructor, row, name, dir)
				}
			}
		}
		handles = append(handles, h)
	}
	return handles, nil
}

func (c *catalog) memberType(row reflect.Type, path string) (reflect.Type, error) {
	for row != nil {
		row = dereference(row)
		kind := row.Kind()
		if kind == reflect.Slice || kind == reflect.Array {
			elem := row.Elem()
			row = dereference(elem)
			kind = row.Kind()
		}
		if kind != reflect.Struct {
			break
		}
		fields, err := c.fieldsOf(row)
		if err != nil {
			return nil, err
		}
		// A field tag may name a literal dotted member.
		field, found := fields.External(path)
		if found {
			t := field.Type()
			member := dereference(t)
			return member, nil
		}
		root, rest, nested := strings.Cut(path, ".")
		field, found = fields.External(root)
		if !nested || !found {
			break
		}
		row, path = field.Type(), rest
	}
	return nil, nil
}

func dereference(t reflect.Type) reflect.Type {
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	return t
}

func kindOf(t reflect.Type) reflect.Kind {
	if t == nil {
		return reflect.Invalid
	}
	kind := t.Kind()
	return kind
}

func (c *catalog) value(data, wire string, t reflect.Type) (string, error) {
	var v string
	switch data {
	case "timestamp":
		v = "client.Moment"
	case "int", "float", "bool":
		v = map[string]string{"int": "int64", "float": "float64", "bool": "bool"}[data]
		kind := kindOf(t)
		if kind >= reflect.Bool && kind <= reflect.Float64 && kind != reflect.Uintptr {
			v = kind.String()
		}
	case "object", "json", "any":
		if t != nil {
			name, err := c.goType(t)
			return name, err
		}
		v = c.qualify("encoding/json", "RawMessage")
	case "decimal", "time", "uuid", "string", "interval", "date", "inet", "cidr", "macaddr":
		v = "string"
	default:
		err := fmt.Errorf("unknown schema value type %q", data)
		return "", err
	}
	if wire == "string" {
		v = "client.Quoted[" + v + "]"
	}
	return v, nil
}

type method struct{ name, args, pass, result string }

func (c *catalog) writeMethod(receiver, source string, m method) {
	fmt.Fprintf(&c.Buffer, "func (%s) %s(%s) %s { field := %s; result := field.%s(%s); return result }\n", receiver, m.name, m.args, m.result, source, m.name, m.pass)
}

func (c *catalog) field(receiver, row, name string, f client.FilterFieldSchema, t reflect.Type, targets map[string]model) error {
	fmt.Fprintf(&c.Buffer, "type %s struct{}\n", receiver)
	if f.DataType == "" && len(f.Operators) == 0 {
		return nil
	}
	c.imports[clientPath] = "client"
	var kind string
	args := row
	v := ""
	nested := ""
	switch {
	case f.Relation != nil:
		key := "struct{}"
		var err error
		if f.DataType != "array" {
			key, err = c.operand(f, nil)
		}
		if err != nil {
			return err
		}
		v = key
		kind = "Field"
		args += "," + v
		if f.Relation.Target != "" {
			target := targets[f.Relation.Target]
			if target.name == "" {
				err = fmt.Errorf("%s: missing row for relation target %s", name, f.Relation.Target)
				return err
			}
			nested, err = c.rowName(target)
			if err != nil {
				return err
			}
			args = row + "," + nested + "," + v
			kind = "Relation"
			if f.Relation.Kind == "belongs_to" {
				kind = "Reference"
			}
		}
	case f.DataType == "geo":
		kind = "Geo"
	case f.DataType == "array":
		var elemType reflect.Type
		rowKind := kindOf(t)
		if rowKind == reflect.Slice || rowKind == reflect.Array {
			elemType = t.Elem()
		}
		elem := f.Element
		if elem == nil {
			elem = &client.FilterFieldSchema{DataType: f.Elem}
		}
		var err error
		v, err = c.operand(*elem, elemType)
		if err != nil {
			return err
		}
		kind = "Array"
		args += "," + v
		nested = "client.ArrayElement[" + v + "]"
		if len(elem.Operators) > 0 {
			child := receiver + "_value"
			err = c.field(child, nested, "", *elem, elemType, targets)
			if err != nil {
				return err
			}
			fmt.Fprintf(&c.Buffer, "func (%s) Element() %s {return %s{}}\n", receiver, child, child)
		}
	case len(f.Elements) > 0:
		var err error
		v, err = c.value("json", "", t)
		if err != nil {
			return err
		}
		nested = receiver + "_element"
		fmt.Fprintf(&c.Buffer, "type %s struct{}\n", nested)
		kind = "Elements"
		args += "," + nested + "," + v
		reserved := map[string]bool{"Asc": true, "Desc": true, "FacetField": true, "IncludeField": true, "ExpandField": true}
		for _, op := range f.Operators {
			methodName := identifier(op)
			reserved[methodName] = true
			if op == "eq" {
				reserved["OptionalEq"] = true
			}
		}
		used := make(map[string]bool, len(f.Elements))
		members := maps.Keys(f.Elements)
		for _, member := range slices.Sorted(members) {
			accessor := identifier(member)
			if !token.IsExported(accessor) || used[accessor] {
				err = fmt.Errorf("%s: ambiguous or invalid Go element member %q for %q", name, accessor, member)
				return err
			}
			used[accessor] = true
			if reserved[accessor] {
				accessor = "Member_" + accessor
			}
			child := receiver + "_member" + accessor
			elemType, memberErr := c.memberType(t, member)
			if memberErr != nil {
				return memberErr
			}
			err = c.field(child, nested, member, f.Elements[member], elemType, targets)
			if err != nil {
				return err
			}
			fmt.Fprintf(&c.Buffer, "func (%s) %s() %s {return %s{}}\n", receiver, accessor, child, child)
		}
	default:
		var err error
		v, err = c.operand(f, t)
		if err != nil {
			return err
		}
		switch f.DataType {
		case "json", "object", "any":
			kind = "Document"
			args += "," + v
		case "string":
			kind = "Text"
		default:
			kind = "Ordered"
			args += "," + v
		}
	}
	source := fmt.Sprintf("client.New%s[%s](%q)", kind, args, name)
	cond := "client.Cond[" + row + "]"
	for _, op := range f.Operators {
		m := method{identifier(op), "v " + v, "v", cond}
		switch op {
		case "exists":
			fmt.Fprintf(&c.Buffer, "func (%s) Exists(v bool) %s { field := %s; if v {result:=field.NotNull();return result}; result:=field.Null();return result }\n", receiver, cond, source)
			continue
		case "gt", "gte", "lt", "lte", "eq", "ne", "like", "contains":
			if op == "contains" && kind == "Array" {
				m.args = "v ..." + v
				m.pass = "v..."
			}
		case "ilike":
			m.name = "ILike"
		case "in", "nin":
			m.args = "v ..." + v
			m.pass = "v..."
		case "null", "not_null":
			m.args = ""
			m.pass = ""
		case "has_key":
			m.args = "v string"
		case "near":
			m.args = "p client.Point, meters float64"
			m.pass = "p,meters"
		case "within", "intersects":
			m.args = "v client.Shape"
		case "some", "none", "every", "is", "is_not":
			m.args = "v client.Cond[" + nested + "]"
		default:
			err := fmt.Errorf("%s: unknown operator %q", name, op)
			return err
		}
		c.writeMethod(receiver, source, m)
		if op == "eq" || op == "like" || op == "ilike" {
			fmt.Fprintf(&c.Buffer, "func (f %s) Optional%s(v *%s) %s {if v==nil {return %s{}}; result:=f.%s(*v);return result}\n", receiver, m.name, v, cond, cond, m.name)
		}
	}
	return nil
}

func (c *catalog) capabilities(receiver, row, name string, f client.FilterFieldSchema, t reflect.Type) error {
	write := func(kind, args string) {
		fmt.Fprintf(&c.Buffer, "func (%s) %s() client.%s[%s] {return %q}\n", receiver, kind, kind, args, name)
	}
	if f.Includable {
		write("IncludeField", row)
	}
	if f.Expandable {
		write("ExpandField", row)
	}
	if f.Facetable {
		v := "string"
		data := f.DataType
		if data == "array" {
			data = f.Elem
			kind := kindOf(t)
			if kind == reflect.Slice {
				t = t.Elem()
			}
		}
		if !f.RangeFacet && (data == "int" || data == "float" || data == "bool") {
			var err error
			v, err = c.value(data, "", t)
			if err != nil {
				return err
			}
			if f.NumberKind != "" {
				v, err = numericKind(f.NumberKind)
				if err != nil {
					return err
				}
			}
		}
		write("FacetField", row+","+v)
	}
	return nil
}

func numericKind(kind string) (string, error) {
	switch kind {
	case "int", "int8", "int16", "int32", "int64", "uint", "uint8", "uint16", "uint32", "uint64", "float32", "float64":
		return kind, nil
	default:
		err := fmt.Errorf("invalid numeric kind %q", kind)
		return "", err
	}
}

func (c *catalog) operand(f client.FilterFieldSchema, t reflect.Type) (string, error) {
	if f.NumberKind != "" && (f.DataType == "int" || f.DataType == "float") {
		v, err := numericKind(f.NumberKind)
		if err != nil {
			return "", err
		}
		if f.Wire == "string" {
			v = "client.Quoted[" + v + "]"
		}
		return v, nil
	}
	v, err := c.value(f.DataType, f.Wire, t)
	return v, err
}

func (c *catalog) memberships(receiver, row, name string, p client.PatchPathSchema) error {
	key := ""
	if len(p.Key) > 0 {
		base := strings.TrimPrefix(receiver, "field")
		key = base + "Key"
		if c.names[key] {
			key = base + "_Key"
		}
		fmt.Fprintf(&c.Buffer, "type %s struct {", key)
		for i, k := range p.Key {
			f := client.FilterFieldSchema{DataType: k.DataType, Wire: k.Wire, NumberKind: k.NumberKind}
			v, err := c.operand(f, nil)
			if err != nil {
				return err
			}
			fmt.Fprintf(&c.Buffer, "Part%d %s\n", i+1, v)
		}
		fmt.Fprintln(&c.Buffer, "}")
		var values []string
		for i := range p.Key {
			part := fmt.Sprintf("k.Part%d", i+1)
			values = append(values, part)
		}
		marshal := c.qualify("encoding/json", "Marshal")
		fmt.Fprintf(&c.Buffer, "func(k %s) MarshalJSON()([]byte,error){data,err:=%s([...]any{%s});return data,err}\n", key, marshal, strings.Join(values, ","))
	} else {
		f := client.FilterFieldSchema{DataType: p.Elem, Wire: p.Wire, NumberKind: p.NumberKind}
		var err error
		key, err = c.operand(f, nil)
		if err != nil {
			return err
		}
	}
	source := fmt.Sprintf("client.NewRelation[%s,struct{},%s](%q)", row, key, name)
	for _, op := range p.AllowedOps {
		if op == "add" || op == "replace" || op == "remove" {
			methodName := identifier(op)
			membership := method{methodName, "keys ..." + key, "keys...", "client.Operation"}
			c.writeMethod(receiver, source, membership)
		}
	}
	return nil
}
