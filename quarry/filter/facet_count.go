package filter

import (
	"encoding/json"
	"errors"
	"fmt"

	"github.com/ashtonian/pkg/quarry/core"
)

// facetField is req's field of schema and its facet configuration, as
// BuildFacetQuery facets it: refused, with ECodeUnknownField, when schema
// has no such facetable field, and when its configuration counts nothing
// every backend counts alike (checkFacet) or its relation is invalid.
func facetField(schema *ResourceSchema, req FacetRequest) (*FieldSchema, *FacetSchema, error) {
	f, ok := schema.Fields[req.Field]
	if !ok || !f.Facetable {
		err := core.NewError(ECodeUnknownField, fmt.Sprintf("field '%s' is not facetable", req.Field),
			core.WithField(req.Field))
		return nil, nil, err
	}
	cfg := f.facetConfig()
	err := checkFacet(f, cfg)
	if err != nil {
		err = fmt.Errorf("facet %q: %w", req.Field, err)
		return nil, nil, err
	}
	if f.Relation != nil {
		err = f.Relation.Check()
		if err != nil {
			err = fmt.Errorf("facet %q: %w", req.Field, err)
			return nil, nil, err
		}
	}
	return f, cfg, nil
}

// FacetCount counts one facet of a population for a backend that counts in
// Go, as BuildFacetQuery counts it: a terms facet's rows by the keys of
// their values (FacetKeys), a range facet's by the declared range their
// number falls in, and a relation facet's owners by the targets they pair
// with (ResolveRelationFacet, Merge).
type FacetCount struct {
	// Field is the facet's field, and Relation reports a relation facet,
	// whose counts come from its pairs (Merge) rather than a row's value.
	Field    *FieldSchema
	Relation bool
	cfg      *FacetSchema
	limit    int
	counts   map[string]int64
	// seen are the keys a row's list member has counted, cleared for each
	// row, so a Document's list counts each distinct element once without
	// allocating.
	seen map[string]struct{}
	// bounds are a path range facet's bounds as decimal texts, which a
	// Document's number member is compared with unboxed; nil when the facet
	// is no path's or a bound has no decimal text.
	bounds []rangeBounds
}

// rangeBounds are one range's bounds as canonical decimal texts, empty for
// an open end.
type rangeBounds struct {
	min, max string
}

// decimalBounds are ranges' bounds as canonical decimal texts
// (core.DecimalText), false when one has none.
func decimalBounds(ranges []FacetRange) ([]rangeBounds, bool) {
	out := make([]rangeBounds, len(ranges))
	for i, r := range ranges {
		if r.Min != nil {
			text, err := core.DecimalText(*r.Min)
			if err != nil {
				return nil, false
			}
			out[i].min = text
		}
		if r.Max != nil {
			text, err := core.DecimalText(*r.Max)
			if err != nil {
				return nil, false
			}
			out[i].max = text
		}
	}
	return out, true
}

// NewFacetCounts are the counts of each facet of schema facets names, in
// order, refused as BuildFacetQuery refuses them: a field that is not
// facetable (ECodeUnknownField), and a facet no backend counts alike.
func NewFacetCounts(schema *ResourceSchema, facets []FacetRequest) ([]*FacetCount, error) {
	if schema == nil {
		err := fmt.Errorf("counting facets: schema is required")
		return nil, err
	}
	out := make([]*FacetCount, len(facets))
	for i, req := range facets {
		f, cfg, err := facetField(schema, req)
		if err != nil {
			_, coded := errors.AsType[*core.ParseError](err)
			if coded {
				return nil, err
			}
			err = fmt.Errorf("counting facets: %w", err)
			return nil, err
		}
		limit := req.TermsLimit(cfg)
		if cfg.Type == FacetTypeRange {
			limit = 0
		}
		c := &FacetCount{Field: f, Relation: f.Relation != nil, cfg: cfg, limit: limit, counts: map[string]int64{}}
		matched := cfg.Type == FacetTypeRange && f.Path != nil && memberType(f.DataType).Type == core.FieldTypeDecimal
		if matched {
			bounds, ok := decimalBounds(cfg.Ranges)
			if ok {
				c.bounds = bounds
			}
		}
		out[i] = c
	}
	return out, nil
}

// Add counts one row of the population by v, its value of the field: the
// column's value as the store holds it, or for a JSON path its column's
// document. A NULL value, an absent member and a float's or a decimal's
// NaN or infinity count in no terms bucket; a number outside every range
// in no range bucket. A relation facet takes no row value (Merge).
func (c *FacetCount) Add(v any) error {
	if c.Relation {
		err := fmt.Errorf("facet %s: a relation facet counts its pairs (Merge), not a row's value", c.Field.ExternalName)
		return err
	}
	if c.cfg.Type == FacetTypeRange {
		key, ok, err := c.rangeKey(v)
		if err != nil || !ok {
			return err
		}
		c.counts[key]++
		return nil
	}
	if c.Field.Path == nil && c.Field.DataType != core.FieldTypeArray {
		// One key, counted without the list FacetKeys would allocate for it
		// on every row.
		key, ok, err := columnFacetKey(v, c.Field)
		if ok {
			c.counts[key]++
		}
		return err
	}
	if c.Field.Path == nil {
		// An array column, read as ColumnValue reads it: its Document
		// (DecodeArray), or a []any of its elements.
		value, present, err := ColumnValue(c.Field, v)
		if err != nil || !present {
			return err
		}
		a, err := columnArray(c.Field, value)
		if err != nil {
			err = facetKeyError(c.Field, err)
			return err
		}
		err = c.addElements(&a)
		return err
	}
	if c.Field.typedMember() {
		doc, held := asDocument(v)
		if held {
			err := c.addMember(doc)
			return err
		}
	}
	// NewFacetCounts checked the field's keys (checkFacet).
	keys, err := facetKeys(v, c.Field)
	if err != nil {
		return err
	}
	for _, k := range keys {
		c.counts[k]++
	}
	return nil
}

// addMember counts a row by its path's member in doc, keyed as FacetKeys
// keys it, a list's each distinct element once, read without boxing.
func (c *FacetCount) addMember(doc *Document) error {
	f := c.Field
	i, found := doc.path(f.Path.Segments)
	if !found {
		return nil
	}
	if f.DataType != core.FieldTypeArray {
		key, ok, err := memberFacetKey(doc.scalarAt(i), f.DataType)
		if ok {
			c.counts[key]++
		}
		err = facetKeyError(f, err)
		return err
	}
	a := memberArray(f, doc, i, found)
	err := c.addElements(&a)
	return err
}

// addElements counts a row by a, its list's elements, each distinct key
// once (FacetKeys), without allocating once the facet has seen as many
// keys in one row.
func (c *FacetCount) addElements(a *scalarArray) error {
	if c.seen == nil {
		c.seen = map[string]struct{}{}
	}
	clear(c.seen)
	for i := range a.len() {
		key, ok, err := a.key(i)
		if err != nil {
			err = facetKeyError(c.Field, err)
			return err
		}
		_, counted := c.seen[key]
		if !ok || counted {
			continue
		}
		c.seen[key] = struct{}{}
		c.counts[key]++
	}
	return nil
}

// memberRangeKey is rangeKey of doc's path member, its canonical decimal
// text compared with the bounds' as rangeKey compares the member's value
// (core.CompareDecimals), without boxing it.
func (c *FacetCount) memberRangeKey(doc *Document) (string, bool, error) {
	f := c.Field
	i, found := doc.path(f.Path.Segments)
	if !found {
		return "", false, nil
	}
	m, present, err := readPathScalar(doc.scalarAt(i), f.DataType)
	if err != nil || !present {
		err = facetKeyError(f, err)
		return "", false, err
	}
	for k, r := range c.bounds {
		matched := r.min != "" && core.CompareDecimalTexts(m.Text(), r.min) < 0
		if matched {
			continue
		}
		matched = r.max != "" && core.CompareDecimalTexts(m.Text(), r.max) >= 0
		if matched {
			continue
		}
		key := c.cfg.Ranges[k].Key
		return key, true, nil
	}
	return "", false, nil
}

// Merge adds counts, a relation facet's owners per target key
// (ResolveRelationFacet), to the facet's.
func (c *FacetCount) Merge(counts map[string]int64) {
	for k, n := range counts {
		c.counts[k] += n
	}
}

// Result is the facet's buckets in the order and number BuildFacetQuery
// returns them (FacetBuckets).
func (c *FacetCount) Result() FacetResult {
	result := FacetResult{Field: c.Field.ExternalName, Buckets: FacetBuckets(c.Field, c.counts, c.limit)}
	return result
}

// rangeKey is the key of the declared range a number v falls in: at least
// its Min and below its Max, compared exactly with the bounds, as
// BuildFacetQuery's CASE compares them. NaN orders after every number, as
// PostgreSQL orders it. A path's v is its column's document, whose member
// (PathValue) compares as a decimal, as Evaluate compares one.
func (c *FacetCount) rangeKey(v any) (string, bool, error) {
	if c.bounds != nil {
		doc, held := asDocument(v)
		if held {
			memberRangeKey, rangeKey, err := c.memberRangeKey(doc)
			return memberRangeKey, rangeKey, err
		}
	}
	read := ColumnValue
	if c.Field.Path != nil {
		read = func(f *FieldSchema, doc any) (any, bool, error) {
			pathValue, ok, err := PathValue(doc, f)
			return pathValue, ok, err
		}
	}
	value, present, err := read(c.Field, v)
	if err != nil || !present {
		return "", false, err
	}
	// The bounds are float64s compared with the value as it is held, not
	// rounded to a float32 field's precision.
	t := core.TypeInfo{Type: c.Field.DataType}
	_, member := value.(json.Number)
	if member {
		t = memberType(c.Field.DataType)
	}
	compare := func(bound float64) (int, error) {
		n, err := core.CompareCanonical(t, value, bound)
		if err != nil {
			err = fmt.Errorf("facet %s: range bound %v: %w", c.Field.ExternalName, bound, err)
			return 0, err
		}
		return n, nil
	}
	for _, r := range c.cfg.Ranges {
		if r.Min != nil {
			n, err := compare(*r.Min)
			if err != nil {
				return "", false, err
			}
			if n < 0 {
				continue
			}
		}
		if r.Max != nil {
			n, err := compare(*r.Max)
			if err != nil {
				return "", false, err
			}
			if n >= 0 {
				continue
			}
		}
		return r.Key, true, nil
	}
	return "", false, nil
}
