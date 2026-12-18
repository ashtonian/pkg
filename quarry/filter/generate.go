package filter

import (
	"cmp"
	"database/sql/driver"
	"encoding"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"

	"github.com/ashtonian/pkg/quarry/core"
)

// rowColumn is the row column a field named name reads, the column the
// read-set checks hold to T's own. Without a column mapper (expr "") it is
// the column the field's SQL names, MappedExpr having held it to an
// identifier; a column tag of "-" leaves the field reading its
// conventional column, which a resource then refuses as none of T's. With
// a mapper it is FieldColumn's: "" for a column that is no identifier or a
// field that is no column, since only the mapper's own SQL reads it.
func rowColumn(g *core.SchemaGenerator, field *core.Field, name, expr string) (string, error) {
	if expr == "" {
		column, err := g.ColumnName(name, field.Tags().Column)
		return column, err
	}
	column, ok, err := g.FieldColumn(field)
	if err == nil && ok {
		return column, nil
	}
	return "", nil
}

// GenerateFilterSchema generates a ResourceSchema from struct tags on type T.
func GenerateFilterSchema[T any](g *core.SchemaGenerator) (*ResourceSchema, error) {
	t := reflect.TypeFor[T]()
	kind := t.Kind()
	if kind == reflect.Pointer {
		t = t.Elem()
	}
	filterSchema, err := generateFilterSchema(g, t)
	return filterSchema, err
}

func generateFilterSchema(g *core.SchemaGenerator, t reflect.Type) (*ResourceSchema, error) {
	kind := t.Kind()
	if kind != reflect.Struct {
		err := fmt.Errorf("expected struct type, got %s", t.Kind())
		return nil, err
	}

	tableName, err := g.TableName(t)
	if err != nil {
		return nil, err
	}
	walk, err := g.StructFields(t)
	if err != nil {
		return nil, err
	}
	fields := make(map[string]*FieldSchema)
	// candidates are the walk's fields as server policies may name them, in
	// walk order.
	var candidates []policyCandidate
	var withheld map[string]*writtenText

	for field := range walk.Fields() {
		tags := field.Tags()
		enum := field.Enum()
		if len(enum) > 0 {
			err = enumField(g, field)
			if err != nil {
				err = fmt.Errorf("field %s: %w", field.GoName(), err)
				return nil, err
			}
		}
		fieldName := field.External()
		if tags.Relation != "" {
			fieldName = field.RelationName()
		}
		if !tags.Quarry.Filter || fieldName == "" {
			c, ok := policyColumn(g, tableName, field)
			if ok {
				candidates = append(candidates, c)
			}
			continue
		}
		_, exists := fields[fieldName]
		if exists {
			err = fmt.Errorf("field %s: duplicate filter field name %q", field.GoName(), fieldName)
			return nil, err
		}

		info, err := g.FieldType(field)
		if err != nil {
			err = fmt.Errorf("field %s: %w", field.GoName(), err)
			return nil, err
		}
		fieldType := info.Type

		// Geo tag overrides field type detection.
		var geoConfig *GeoFieldConfig
		if tags.Geo != "" {
			fieldType = core.FieldTypeGeo
			geoConfig, err = parseGeoTag(&tags)
			if err != nil {
				err = fmt.Errorf("field %s: %w", field.GoName(), err)
				return nil, err
			}
		}

		expr, err := g.MappedExpr(tableName, fieldName, fieldType, tags.Column)
		if err != nil {
			err = fmt.Errorf("field %s: %w", field.GoName(), err)
			return nil, err
		}

		var allowedOps []FilterOperator
		opsTag := tags.FilterOps
		if opsTag != "" {
			allowedOps, err = parseOperatorList(strings.Split(opsTag, ","))
			if err != nil {
				err = fmt.Errorf("field %s: %w", field.GoName(), err)
				return nil, err
			}
		} else {
			defaults, err := defaultFilterOpsFor(g, fieldType)
			if err != nil {
				err = fmt.Errorf("field %s: %w", field.GoName(), err)
				return nil, err
			}
			if info.Enum != nil {
				defaults = enumOnly(defaults)
			}
			allowedOps = defaults
		}

		fs := &FieldSchema{
			ExternalName:     fieldName,
			Table:            tableName,
			Expr:             expr,
			DataType:         fieldType,
			NumberKind:       info.NumberKind,
			Wire:             field.Wire(),
			Elem:             info.Elem,
			AllowedOperators: allowedOps,
			Indexed:          tags.Indexed,
			EnumValues:       enum,
			Enum:             info.Enum,
			Label:            tags.Label,
			Description:      tags.Description,
			Facetable:        tags.Quarry.Facet,
			Searchable:       tags.Quarry.Search,
			Includable:       tags.Quarry.Include,
		}

		if tags.Relation == "" {
			fs.Column, err = rowColumn(g, field, fieldName, expr)
			if err != nil {
				err = fmt.Errorf("field %s: %w", field.GoName(), err)
				return nil, err
			}
		}

		if tags.Facet != "" {
			if !fs.Facetable {
				err = fmt.Errorf("field %s: facet:%q on a field without the facet capability", field.GoName(), tags.Facet)
				return nil, err
			}
			facetSchema, err := parseFacetTag(tags.Facet)
			if err != nil {
				err = fmt.Errorf("field %s: facet:%q: %w", field.GoName(), tags.Facet, err)
				return nil, err
			}
			facetSchema.Field = fieldName
			fs.FacetSchema = facetSchema
		}

		if tags.Relation != "" {
			rel, err := g.RelationTag(walk, field)
			if err != nil {
				err = fmt.Errorf("field %s: %w", field.GoName(), err)
				return nil, err
			}
			fs.Elem = ""
			fs.Relation = rel
			if len(rel.TargetColumns) == 1 {
				// Relation operators compare target keys, so values
				// normalize and advertise as the key's type, not "array".
				fs.DataType = rel.TargetTypes[0].Type
				fs.NumberKind = rel.TargetTypes[0].NumberKind
				fs.Enum = rel.TargetTypes[0].Enum
				if tags.FilterOps == "" {
					fs.AllowedOperators = []FilterOperator{OpEq, OpNe, OpIn, OpNin, OpNull, OpNotNull}
				}
			} else {
				// A key of several columns is no one value: the field
				// compares none, as a declared relation's does, and only
				// asks whether the owner has pairs.
				fs.DataType, fs.NumberKind = core.FieldTypeArray, reflect.Invalid
				if tags.FilterOps == "" {
					fs.AllowedOperators = []FilterOperator{OpNull, OpNotNull}
				}
				for _, op := range fs.AllowedOperators {
					if !isNullTest(op) {
						err = fmt.Errorf("field %s: relation target key %s has %d columns, which $%s cannot name; it takes $null", field.GoName(), strings.Join(rel.TargetColumns, "+"), len(rel.TargetColumns), op)
						return nil, err
					}
				}
			}
		}

		if geoConfig != nil {
			fs.GeoConfig = geoConfig
		}

		err = applyStorage(g, fs, field)
		if err != nil {
			err = fmt.Errorf("field %s: %w", field.GoName(), err)
			return nil, err
		}
		fs.written, err = fieldWrittenText(g, field, fs.DataType)
		if err != nil {
			err = fmt.Errorf("field %s: %w", field.GoName(), err)
			return nil, err
		}
		if opsTag == "" {
			// Of its type's defaults, a document whose column holds the text
			// its type writes takes the NULL tests alone (FieldOperators): a
			// request naming another is refused with why (operatorRefusal).
			fs.AllowedOperators = slices.DeleteFunc(fs.AllowedOperators, fs.refuses)
		}
		err = CheckOperators(fs)
		if err != nil {
			err = fmt.Errorf("field %s: %w", field.GoName(), err)
			return nil, err
		}
		// After storage, which can make a document field a scalar.
		if fs.Facetable {
			err = checkFacet(fs, fs.facetConfig())
			if err != nil {
				err = fmt.Errorf("field %s: %w", field.GoName(), err)
				return nil, err
			}
		}
		if isScalarArray(fs) {
			fs.Element = newElement(fs)
		}
		fields[fieldName] = fs
		candidates = append(candidates, requestCandidate(field, fs))
		if core.IsDocument(fs.DataType) {
			err = declaresBelowWrittenText(fs.written, tags)
			if err != nil {
				err = fmt.Errorf("field %s: %w", field.GoName(), err)
				return nil, err
			}
			paths, err := documentPathFields(g, field, fs)
			if err != nil {
				err = fmt.Errorf("field %s: %w", field.GoName(), err)
				return nil, err
			}
			if fs.written.settled() {
				// The paths of its type's members tagged filter, which
				// declaring the column JSON offers.
				withheld = withhold(withheld, fs.written, pathNames(paths))
				paths = nil
			}
			for _, p := range paths {
				_, exists = fields[p.ExternalName]
				if exists {
					err = fmt.Errorf("field %s: path %q collides with another field", field.GoName(), p.ExternalName)
					return nil, err
				}
				fields[p.ExternalName] = p
				candidates = append(candidates, policyCandidate{goName: field.GoName(), name: p.ExternalName, request: true, field: p})
			}
			elems, err := documentElements(g, field, fs)
			if err != nil {
				err = fmt.Errorf("field %s: %w", field.GoName(), err)
				return nil, err
			}
			switch {
			case elems != nil && fs.written.settled():
				fs.written.elements = true
			case elems != nil:
				fs.Elements = elems
				fs.AllowedOperators = append(fs.AllowedOperators, OpSome, OpNone, OpEvery)
			}
		} else if tags.Paths != "" || tags.Elements != "" {
			fieldErr := fmt.Errorf("field %s: paths are declared on json or object fields, not %s", field.GoName(), fs.DataType)
			return nil, fieldErr
		}
	}

	policyFields, refused := indexPolicyNames(candidates)
	filterSchema := &ResourceSchema{Name: tableName, Fields: fields, PolicyFields: policyFields, policyRefused: refused, withheld: withheld}
	return filterSchema, nil
}

// GenerateSortSchema generates a SortSchema from struct tags on type T.
func GenerateSortSchema[T any](g *core.SchemaGenerator) (*SortSchema, error) {
	t := reflect.TypeFor[T]()
	kind := t.Kind()
	if kind == reflect.Pointer {
		t = t.Elem()
	}
	sortSchema, err := generateSortSchema(g, t)
	return sortSchema, err
}

func generateSortSchema(g *core.SchemaGenerator, t reflect.Type) (*SortSchema, error) {
	tKind := t.Kind()
	if tKind != reflect.Struct {
		err := fmt.Errorf("expected struct type, got %s", t.Kind())
		return nil, err
	}

	tableName, err := g.TableName(t)
	if err != nil {
		return nil, err
	}
	walk, err := g.StructFields(t)
	if err != nil {
		return nil, err
	}
	fields := make(map[string]*SortFieldSchema)
	var withheld map[string]*writtenText
	var defaultField string
	var defaultDir SortDirection

	for field := range walk.Fields() {
		tags := field.Tags()
		info, err := g.FieldType(field)
		if err != nil {
			err = fmt.Errorf("field %s: %w", field.GoName(), err)
			return nil, err
		}

		// One sort grammar: a scalar field is sortable when it opts in
		// with quarry:"…,sort".
		if !tags.Quarry.Excluded {
			dt := info.Type
			if core.IsDocument(dt) {
				withheld, err = addDocSortPaths(g, fields, withheld, tableName, field, dt)
				if err != nil {
					err = fmt.Errorf("field %s: %w", field.GoName(), err)
					return nil, err
				}
			}
		}
		if !tags.Quarry.Sort {
			if tags.SortDefault != "" {
				err = fmt.Errorf("field %s: sort_default:%q on a field without the sort capability", field.GoName(), tags.SortDefault)
				return nil, err
			}
			continue
		}
		if tags.Relation != "" {
			// A relation has no row column to sort or resume a cursor on.
			err = fmt.Errorf("field %s: relation fields are not sortable", field.GoName())
			return nil, err
		}
		fieldName := field.External()
		if fieldName == "" {
			continue
		}
		ft := field.Type()
		nullable := core.IsNullableType(ft)
		fieldType, kind := info.Type, info.NumberKind
		if !sortable(ft, fieldType) {
			// A cursor carries a scalar per key; a document, array or geo
			// value has no portable order, and an interval or network
			// value's text order is not its order.
			err = fmt.Errorf("field %s: %s fields are not sortable", field.GoName(), fieldType)
			return nil, err
		}
		if fieldType == core.FieldTypeObject {
			// A struct orders as the scalar its column holds, as it filters
			// (applyStorage). Only its declaration names that scalar: an
			// undeclared one would order as the database orders the
			// column (PostgreSQL text by its collation), not as its
			// cursor compares.
			scalar, err := ScalarStorage(g, field)
			if err != nil {
				err = fmt.Errorf("field %s: %w", field.GoName(), err)
				return nil, err
			}
			if scalar.Type == "" {
				err = fmt.Errorf("field %s: a struct sorts as the scalar its column holds: declare it with storage:\"scalar:<type>\" (<type> is %s)", field.GoName(), pathTypeNames)
				return nil, err
			}
			fieldType, kind = scalar.Type, scalar.NumberKind
		}
		// A mapper sees the field's own type, as the filter schema's does.
		expr, err := g.MappedExpr(tableName, fieldName, info.Type, tags.Column)
		if err != nil {
			err = fmt.Errorf("field %s: %w", field.GoName(), err)
			return nil, err
		}
		column, err := g.ColumnName(fieldName, tags.Column)
		if err != nil {
			err = fmt.Errorf("field %s: %w", field.GoName(), err)
			return nil, err
		}
		fields[fieldName] = &SortFieldSchema{
			Table:      tableName,
			Column:     column,
			Expr:       expr,
			DataType:   fieldType,
			NumberKind: kind,
			Enum:       info.Enum,
			Nullable:   nullable,
			Indexed:    tags.Indexed,
		}

		defaultTag := tags.SortDefault
		if defaultTag != "" {
			if defaultField != "" {
				err = fmt.Errorf("field %s: sort_default:%q: %s already declares the default sort", field.GoName(), defaultTag, defaultField)
				return nil, err
			}
			switch SortDirection(defaultTag) {
			case SortAsc, SortDesc:
				defaultField, defaultDir = fieldName, SortDirection(defaultTag)
			default:
				err = fmt.Errorf("field %s: sort_default:%q is neither %q nor %q", field.GoName(), defaultTag, SortAsc, SortDesc)
				return nil, err
			}
		}
	}

	maxFields := g.SortMaxFields()
	if maxFields <= 0 {
		maxFields = 3 // default
	}
	sortSchema := &SortSchema{
		Fields: fields, DefaultField: defaultField, DefaultDir: defaultDir, MaxFields: maxFields, withheld: withheld,
	}
	return sortSchema, nil
}

// --- Defaults ---

// defaultFilterOps maps FieldType to the operators a bare `quarry:"filter"`
// field gets; each is a subset of typeOperators. It is unexported so no
// caller can change another's defaults; DefaultFilterOps returns a copy.
//
// `$in` and `$nin` come as a pair. JSON documents default to containment,
// and arrays to containment and element conditions (`$some` / `$none` /
// `$every`), which every backend evaluates.
// Struct-typed (object) fields get no default: a struct the database holds
// as a scalar declares it with `storage:"scalar:<type>"` and takes that
// type's defaults, and a document opts in with filter_ops.
var defaultFilterOps = map[core.FieldType][]FilterOperator{
	core.FieldTypeString:    {OpEq, OpNe, OpContains, OpLike, OpILike, OpIn, OpNin},
	core.FieldTypeInt:       {OpEq, OpNe, OpGt, OpGte, OpLt, OpLte, OpIn, OpNin},
	core.FieldTypeFloat:     {OpEq, OpNe, OpGt, OpGte, OpLt, OpLte, OpIn, OpNin},
	core.FieldTypeDecimal:   {OpEq, OpNe, OpGt, OpGte, OpLt, OpLte, OpIn, OpNin},
	core.FieldTypeBool:      {OpEq, OpNe},
	core.FieldTypeTimestamp: {OpEq, OpNe, OpGt, OpGte, OpLt, OpLte},
	core.FieldTypeDate:      {OpEq, OpNe, OpGt, OpGte, OpLt, OpLte},
	core.FieldTypeTime:      {OpEq, OpNe, OpGt, OpGte, OpLt, OpLte},
	core.FieldTypeInterval:  {OpEq, OpNe, OpIn, OpNin},
	core.FieldTypeInet:      {OpEq, OpNe, OpIn, OpNin},
	core.FieldTypeCIDR:      {OpEq, OpNe, OpIn, OpNin},
	core.FieldTypeMACAddr:   {OpEq, OpNe, OpIn, OpNin},
	core.FieldTypeUUID:      {OpEq, OpNe, OpIn, OpNin},
	core.FieldTypeJSON:      {OpEq, OpNe, OpContains, OpHasKey, OpExists, OpNull},
	core.FieldTypeArray:     {OpContains, OpSome, OpNone, OpEvery, OpNull},
	core.FieldTypeGeo:       {OpNear, OpWithin},
}

// defaultFilterOpsFor returns a fresh copy of the default operators for a
// field type: GeneratorOptions.DefaultFilterOps when it names the type,
// otherwise the package defaults. Every schema owns its slice, so
// configuring one resource's operators cannot change another's.
func defaultFilterOpsFor(g *core.SchemaGenerator, ft core.FieldType) ([]FilterOperator, error) {
	names, ok := g.DefaultFilterOps(ft)
	if ok {
		ops, err := parseOperatorList(names)
		if err != nil {
			err = fmt.Errorf("DefaultFilterOps[%s]: %w", ft, err)
			return nil, err
		}
		return ops, nil
	}
	filterOpsFor := slices.Clone(defaultFilterOps[ft])
	return filterOpsFor, nil
}

// DefaultFilterOps returns a defensive copy of the package's default
// FieldType -> operators map. Callers can mutate the returned map without
// affecting the package-level defaults or other callers.
func DefaultFilterOps() map[core.FieldType][]FilterOperator {
	out := make(map[core.FieldType][]FilterOperator, len(defaultFilterOps))
	for k, v := range defaultFilterOps {
		ops := make([]FilterOperator, len(v))
		copy(ops, v)
		out[k] = ops
	}
	return out
}

// sortable reports whether a keyset can order and resume on a field: a scalar
// type, or a struct whose value reduces to one (driver.Valuer,
// encoding.TextMarshaler), which its storage tag declares.
func sortable(t reflect.Type, ft core.FieldType) bool {
	switch ft {
	case core.FieldTypeString, core.FieldTypeInt, core.FieldTypeFloat, core.FieldTypeDecimal,
		core.FieldTypeBool, core.FieldTypeTimestamp, core.FieldTypeDate, core.FieldTypeTime, core.FieldTypeUUID:
		return true
	case core.FieldTypeObject:
		for t.Kind() == reflect.Pointer {
			t = t.Elem()
		}
		pt := reflect.PointerTo(t)
		ok := t.Implements(valuerType) || pt.Implements(valuerType) ||
			t.Implements(textMarshalerType) || pt.Implements(textMarshalerType)
		return ok
	}
	return false
}

var (
	valuerType        = reflect.TypeFor[driver.Valuer]()
	textMarshalerType = reflect.TypeFor[encoding.TextMarshaler]()
)

// addDocSortPaths adds the path sort keys a document field declares to
// fields. Where the field's column holds the text its type writes
// (writtenText), it refuses a paths tag and returns withheld with the
// names of the keys its type's members' sort tags imply instead, which
// declaring the column JSON offers.
func addDocSortPaths(g *core.SchemaGenerator, fields map[string]*SortFieldSchema, withheld map[string]*writtenText, tableName string, field *core.Field, dt core.FieldType) (map[string]*writtenText, error) {
	name := field.External()
	if name == "" {
		return withheld, nil
	}
	expr, err := g.MappedExpr(tableName, name, dt, field.Tags().Column)
	if err != nil {
		return nil, err
	}
	column, err := g.ColumnName(name, field.Tags().Column)
	if err != nil {
		return nil, err
	}
	scalar, err := ScalarStorage(g, field)
	if err != nil {
		return nil, err
	}
	written, err := fieldWrittenText(g, field, cmp.Or(scalar.Type, dt))
	if err != nil {
		return nil, err
	}
	err = declaresBelowWrittenText(written, field.Tags())
	if err != nil {
		return nil, err
	}
	keys, err := docSortPaths(g, field, dt, tableName, column, expr)
	if err != nil {
		return nil, err
	}
	if written.settled() {
		withheld = withhold(withheld, written, slices.Sorted(maps.Keys(keys)))
		return withheld, nil
	}
	for n, k := range keys {
		_, dup := fields[n]
		if dup {
			err = fmt.Errorf("sort path %q collides with another sort field", n)
			return nil, err
		}
		fields[n] = k
	}
	return withheld, nil
}

// enumField refuses an enum on a field whose values are not strings: the
// allowlist is text, compared with a string value or each element of an
// array of strings, and on any other type it would be read and never
// checked.
func enumField(g *core.SchemaGenerator, field *core.Field) error {
	tags := field.Tags()
	if tags.Geo != "" {
		err := errEnumType(core.FieldTypeGeo, "")
		return err
	}
	info, err := g.FieldType(field)
	if err != nil {
		return err
	}
	if !enumApplies(info.Type, info.Elem) {
		err = errEnumType(info.Type, info.Elem)
		return err
	}
	return nil
}

// enumApplies reports whether an enum constrains values of t (elements of
// elem for an array): string fields and arrays of strings.
func enumApplies(t, elem core.FieldType) bool {
	ok := t == core.FieldTypeString || t == core.FieldTypeArray && elem == core.FieldTypeString
	return ok
}

func errEnumType(t, elem core.FieldType) error {
	if t == core.FieldTypeArray {
		t = core.FieldType("array of " + string(elem))
	}
	err := fmt.Errorf("enum on a %s field; enum takes string fields and arrays of strings", t)
	return err
}
