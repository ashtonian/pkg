package filter

import (
	"maps"
	"slices"
)

// Clone returns a deep copy of the schema: its fields and every schema they
// reach (relation targets, document elements, array elements), with their
// slices, maps and pointers. A change to the copy changes nothing s parses.
// Validate functions are shared. A field held under two names, or a schema
// reached twice (a relation back to its owner), is one value in the copy as
// in s.
func (s *ResourceSchema) Clone() *ResourceSchema {
	schema := newSchemaCloner().schema(s)
	return schema
}

// CloneSchemas deep-copies schemas as one graph, as Clone copies one: a
// schema one of them reaches through a relation (FieldSchema.Related) that
// is among schemas, or that two of them reach, is one copy, so the copies
// relate to each other as schemas do. The result is in schemas' order.
func CloneSchemas(schemas ...*ResourceSchema) []*ResourceSchema {
	cloner := newSchemaCloner()
	out := make([]*ResourceSchema, len(schemas))
	for i, s := range schemas {
		out[i] = cloner.schema(s)
	}
	return out
}

// Clone returns a deep copy of the sort schema.
func (s *SortSchema) Clone() *SortSchema {
	if s == nil {
		return nil
	}
	out := *s
	if s.Fields != nil {
		out.Fields = make(map[string]*SortFieldSchema, len(s.Fields))
		for name, f := range s.Fields {
			out.Fields[name] = f.clone()
		}
	}
	sortSchema := &out
	return sortSchema
}

func (f *SortFieldSchema) clone() *SortFieldSchema {
	if f == nil {
		return nil
	}
	out := *f
	out.Path = f.Path.clone()
	sortFieldSchema := &out
	return sortFieldSchema
}

// Clone returns a copy of the search schema.
func (s *SearchSchema) Clone() *SearchSchema {
	if s == nil {
		return nil
	}
	out := *s
	out.Fields = slices.Clone(s.Fields)
	searchSchema := &out
	return searchSchema
}

func (p *JSONPath) clone() *JSONPath {
	if p == nil {
		return nil
	}
	out := *p
	out.Segments = slices.Clone(p.Segments)
	jsonPath := &out
	return jsonPath
}

func (s *FacetSchema) clone() *FacetSchema {
	if s == nil {
		return nil
	}
	out := *s
	out.Ranges = slices.Clone(s.Ranges)
	for i, r := range out.Ranges {
		out.Ranges[i].Min, out.Ranges[i].Max = cloneFloat(r.Min), cloneFloat(r.Max)
	}
	facetSchema := &out
	return facetSchema
}

func cloneFloat(p *float64) *float64 {
	if p == nil {
		return nil
	}
	v := *p
	float := &v
	return float
}

// schemaCloner copies a schema graph once per node, so shared and cyclic
// references stay shared and cyclic in the copy.
type schemaCloner struct {
	schemas map[*ResourceSchema]*ResourceSchema
	fields  map[*FieldSchema]*FieldSchema
}

func newSchemaCloner() *schemaCloner {
	cloner := &schemaCloner{schemas: map[*ResourceSchema]*ResourceSchema{}, fields: map[*FieldSchema]*FieldSchema{}}
	return cloner
}

func (c *schemaCloner) schema(s *ResourceSchema) *ResourceSchema {
	if s == nil {
		return nil
	}
	out, ok := c.schemas[s]
	if ok {
		return out
	}
	out = new(ResourceSchema)
	*out = *s
	c.schemas[s] = out
	out.PrimaryKey = slices.Clone(s.PrimaryKey)
	out.Fields = c.fieldMap(s.Fields)
	out.SystemFields = c.fieldMap(s.SystemFields)
	out.PolicyFields = c.fieldMap(s.PolicyFields)
	out.policyRefused = maps.Clone(s.policyRefused)
	out.Computed = slices.Clone(s.Computed)
	return out
}

func (c *schemaCloner) fieldMap(m map[string]*FieldSchema) map[string]*FieldSchema {
	if m == nil {
		return nil
	}
	out := make(map[string]*FieldSchema, len(m))
	for name, f := range m {
		out[name] = c.field(f)
	}
	return out
}

func (c *schemaCloner) field(f *FieldSchema) *FieldSchema {
	if f == nil {
		return nil
	}
	out, ok := c.fields[f]
	if ok {
		return out
	}
	out = new(FieldSchema)
	*out = *f
	c.fields[f] = out
	out.AllowedOperators = slices.Clone(f.AllowedOperators)
	out.EnumValues = slices.Clone(f.EnumValues)
	out.Relation = f.Relation.Clone()
	out.Related = c.schema(f.Related)
	if f.RelatedBy != nil {
		out.RelatedBy = make([]*FieldSchema, len(f.RelatedBy))
		for i, by := range f.RelatedBy {
			out.RelatedBy[i] = c.field(by)
		}
	}
	out.Path = f.Path.clone()
	out.Elements = c.schema(f.Elements)
	out.Element = c.field(f.Element)
	out.FacetSchema = f.FacetSchema.clone()
	if f.GeoConfig != nil {
		geo := *f.GeoConfig
		out.GeoConfig = &geo
	}
	return out
}
