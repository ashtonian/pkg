package filter

import (
	"fmt"
	"reflect"
	"strings"

	"github.com/ashtonian/pkg/quarry/core"
)

// elementColumn is the SQL an unbound element field or element path reads
// until a predicate on the elements binds it to its own element alias. It
// only labels the placeholder: FieldSchema.role, not this text, marks one.
const elementColumn = "elem__"

// documentElements derives the element schema of a JSON array document
// the members of a slice-of-struct's elements tagged
// `quarry:"filter"`, or the `elements` tag's paths (grammar of `paths`) for
// any JSON array. A document with element paths takes `$some` / `$none`,
// whose filters one element must satisfy together. Nil when it has none.
func documentElements(g *core.SchemaGenerator, field *core.Field, doc *FieldSchema) (*ResourceSchema, error) {
	var decls []PathDecl
	var kinds []reflect.Kind
	t := field.Type()
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	var elem reflect.Type
	matched := t.Kind() == reflect.Slice || t.Kind() == reflect.Array
	if matched {
		elem = t.Elem()
		for elem.Kind() == reflect.Pointer {
			elem = elem.Elem()
		}
		memberTypeOf := core.MemberTypeOf(elem)
		if memberTypeOf.Type == core.FieldTypeObject {
			d, k, err := structPaths(g, elem, nil, core.CapabilityFilter)
			if err != nil {
				err = fmt.Errorf("elements: %w", err)
				return nil, err
			}
			decls, kinds = d, k
		}
	}
	elements := field.Tags().Elements
	if elements != "" {
		d, err := parsePathsTag(elements)
		if err != nil {
			err = fmt.Errorf("elements: %w", err)
			return nil, err
		}
		for _, decl := range d {
			if elem != nil {
				err = checkDeclaredMember(g, elem, decl.Path)
				if err != nil {
					err = fmt.Errorf("elements: %w", err)
					return nil, err
				}
			}
			decls = append(decls, decl)
			kinds = append(kinds, kindOf(decl.elemOrType()))
		}
	}
	if len(decls) == 0 {
		return nil, nil
	}
	placeholder := &FieldSchema{Expr: elementColumn, Storage: StorageJSONB}
	fields := make(map[string]*FieldSchema, len(decls))
	for i, d := range decls {
		segs := strings.Split(d.Path, ".")
		d.Facet = nil // elements have no facets: a facet counts rows
		f, err := newPathField(placeholder, segs, d, kinds[i])
		if err != nil {
			err = fmt.Errorf("element path %s: %w", d.Path, err)
			return nil, err
		}
		f.role = roleElementPath
		f.ExternalName = d.Path
		if f.Element != nil {
			f.Element.ExternalName = d.Path
		}
		_, dup := fields[f.ExternalName]
		if dup {
			err = fmt.Errorf("element path %s is declared twice", d.Path)
			return nil, err
		}
		fields[f.ExternalName] = f
	}
	resourceSchema := &ResourceSchema{Name: elementColumn, Fields: fields}
	return resourceSchema, nil
}
