package quarryopenapi

import (
	"fmt"
	"maps"
	"slices"

	"github.com/ashtonian/pkg/quarry/client"
	"github.com/ashtonian/pkg/quarry/core"
	"github.com/ashtonian/pkg/quarry/filter"
)

// The members of a filter object that combine conditions rather than
// name a field.
const (
	keyAnd = "$" + string(filter.OpAnd)
	keyOr  = "$" + string(filter.OpOr)
	keyNot = "$" + string(filter.OpNot)
)

// The geo operands' members (filter.GeoDistance, GeoBoundingBox,
// GeoPolygon).
const (
	geoLat         = "lat"
	geoLon         = "lon"
	geoDistance    = "distance"
	geoTopLeft     = "top_left"
	geoBottomRight = "bottom_right"
	geoPoints      = "points"
	// geoMinPoints is the fewest points a polygon has.
	geoMinPoints = 3
	// patternDistance is a distance with its unit, as the filter grammar's
	// $near reads one: "5km", "500m", "3mi".
	patternDistance = `^\s*([0-9]+(\.[0-9]*)?|\.[0-9]+)([mM]|[kK][mM]|[mM][iI]|[fF][tT]|[yY][dD])\s*$`
)

// filterSchemas builds the filter grammar of resources as JSON Schema
// components: each resource's filter object, and the element conditions
// of its arrays, read from the resources' schema documents.
type filterSchemas struct {
	components map[string]*Schema
	// name is the component name of a resource's filter object.
	name func(resource string) (string, error)
	// open names the resources a request may see through a view that
	// declares fields their documents do not (quarry.RegisterResourceViews):
	// their filter objects admit other members.
	open map[string]bool
	// operatorKeys are the keys the parser reads as operators
	// (filter.OperatorKeys).
	operatorKeys []any
}

func newFilterSchemas(components map[string]*Schema, name func(resource string) (string, error), open map[string]bool) *filterSchemas {
	keys := filter.OperatorKeys()
	operatorKeys := make([]any, len(keys))
	for i, key := range keys {
		operatorKeys[i] = key
	}
	f := &filterSchemas{components: components, name: name, open: open, operatorKeys: operatorKeys}
	return f
}

// add adds doc's filter object, named filterName, to the components.
func (f *filterSchemas) add(doc *client.Schema, filterName string) error {
	if f.components[filterName] != nil {
		return nil
	}
	// Placed first, so a relation back to doc's resource refers to it.
	object := &Schema{Type: Types{"object"}}
	f.components[filterName] = object
	var fields map[string]client.FilterFieldSchema
	if doc.Filter != nil {
		fields = doc.Filter.Fields
	}
	properties, err := f.conditions(filterName, fields)
	if err != nil {
		err = fmt.Errorf("quarryopenapi: %s: %w", doc.Resource, err)
		return err
	}
	f.combine(properties, filterName)
	object.Description = fmt.Sprintf("A filter of %s: each member a field's condition, or %s, %s and %s combining filters.", doc.Resource, keyAnd, keyOr, keyNot)
	object.Properties = properties
	object.AdditionalProperties = Boolean(false)
	if f.open[doc.Resource] {
		object.AdditionalProperties = Boolean(true)
		object.Description += " A view of the resource may declare fields this document does not."
	}
	return nil
}

// conditions are each field's condition, by field name. owner names the
// component the conditions belong to, for the components their elements'
// conditions are.
func (f *filterSchemas) conditions(owner string, fields map[string]client.FilterFieldSchema) (map[string]*Schema, error) {
	properties := make(map[string]*Schema, len(fields)+3)
	for _, name := range slices.Sorted(maps.Keys(fields)) {
		condition, err := f.condition(owner, name, fields[name])
		if err != nil {
			err = fmt.Errorf("field %s: %w", name, err)
			return nil, err
		}
		properties[name] = condition
	}
	return properties, nil
}

// combine adds $and, $or and $not of the conditions self names to
// properties: $and and $or a non-empty array of non-empty conditions, and
// $not a non-empty condition.
func (f *filterSchemas) combine(properties map[string]*Schema, self string) {
	condition := nonEmpty(RefTo(self))
	one := 1
	branches := &Schema{Type: Types{"array"}, MinItems: &one, Items: condition}
	properties[keyAnd] = branches
	properties[keyOr] = branches
	properties[keyNot] = condition
}

// nonEmpty is the component ref refers to, holding at least one member.
// The bound is a keyword beside the reference, which JSON Schema 2020-12
// applies with it; an allOf would say the same, but a code generator
// merges an allOf's members into a type of its own at each place it
// appears, and $and, $or and $not nest without end.
func nonEmpty(ref *Schema) *Schema {
	one := 1
	held := &Schema{Ref: ref.Ref, MinProperties: &one}
	return held
}

// condition is the condition a filter object holds for field: its
// operator object, beside the value an equality names when the field
// takes $eq.
func (f *filterSchemas) condition(owner, name string, field client.FilterFieldSchema) (*Schema, error) {
	ops := make(map[filter.FilterOperator]bool, len(field.Operators))
	for _, op := range field.Operators {
		ops[filter.FilterOperator(op)] = true
	}
	operands, err := f.operands(owner, name, field, ops)
	if err != nil {
		return nil, err
	}
	one := 1
	object := &Schema{Type: Types{"object"}, Properties: operands, AdditionalProperties: Boolean(false), MinProperties: &one}
	if !ops[filter.OpEq] {
		return object, nil
	}
	equal := f.equality(field)
	condition := &Schema{AnyOf: []*Schema{equal, object}}
	return condition, nil
}

// equality is the value a field equals when its condition names it
// alone: the operand of $eq, or, for a document, any JSON but an object
// the parser reads as an operator object, which holds an operator key or
// only keys starting with "$".
func (f *filterSchemas) equality(field client.FilterFieldSchema) *Schema {
	document := isDocument(field)
	if !document {
		operand := operandOf(field)
		return operand
	}
	scalar := &Schema{Type: Types{"string", "number", "boolean", "array"}}
	one := 1
	dollarKeys := &Schema{PropertyNames: &Schema{Pattern: `^\$`}, MinProperties: &one}
	object := &Schema{Type: Types{"object"}, PropertyNames: &Schema{Not: &Schema{Enum: f.operatorKeys}}, Not: dollarKeys}
	equal := &Schema{AnyOf: []*Schema{scalar, object}}
	return equal
}

// isDocument reports that field compares JSON documents: a JSON or object
// field, which equals a whole document.
func isDocument(field client.FilterFieldSchema) bool {
	dataType := core.FieldType(field.DataType)
	document := dataType == core.FieldTypeJSON || dataType == core.FieldTypeObject
	return document
}

// operandOf is what field's comparisons take: a document for a JSON field,
// any JSON but null; a related row's key for a relation; and its value
// otherwise.
func operandOf(field client.FilterFieldSchema) *Schema {
	document := isDocument(field)
	if document {
		notNull := &Schema{Not: &Schema{Type: Types{"null"}}}
		return notNull
	}
	operand := filterValue(field).operand()
	return operand
}

// operands are the members of field's operator object: each operator it
// takes, with its operand.
func (f *filterSchemas) operands(owner, name string, field client.FilterFieldSchema, ops map[filter.FilterOperator]bool) (map[string]*Schema, error) {
	operand := operandOf(field)
	members := make(map[string]*Schema, len(ops))
	set := &Schema{Type: Types{"array"}, Items: operand}
	for op := range ops {
		key := "$" + string(op)
		switch op {
		case filter.OpEq, filter.OpNe, filter.OpGt, filter.OpGte, filter.OpLt, filter.OpLte:
			members[key] = operand
		case filter.OpIn, filter.OpNin:
			members[key] = set
		case filter.OpLike, filter.OpILike:
			members[key] = &Schema{Type: Types{"string"}, Pattern: patternLike}
		case filter.OpHasKey:
			members[key] = &Schema{Type: Types{"string"}}
		case filter.OpContains:
			members[key] = contains(field, operand)
		case filter.OpNull, filter.OpNotNull, filter.OpExists:
			// Declaring one null test allows the three.
			test := &Schema{Type: Types{"boolean"}}
			members["$"+string(filter.OpNull)] = test
			members["$"+string(filter.OpNotNull)] = test
			members["$"+string(filter.OpExists)] = test
		case filter.OpNear:
			members[key] = geoNear()
		case filter.OpWithin, filter.OpIntersects:
			members[key] = geoArea()
		case filter.OpSome, filter.OpNone, filter.OpEvery, filter.OpIs, filter.OpIsNot:
			// A relation that pairs keys alone names no target whose
			// filter a quantifier takes, and the parser refuses one.
			pairsKeys := field.Relation != nil && field.Relation.Target == ""
			if pairsKeys {
				continue
			}
			quantified, err := f.quantified(owner, name, field, op)
			if err != nil {
				return nil, err
			}
			members[key] = quantified
		default:
			err := fmt.Errorf("operator %s has no operand this package describes", op)
			return nil, err
		}
	}
	return members, nil
}

// contains is the operand of field's $contains: a substring of a string,
// a document a JSON field contains, or for an array the elements it
// holds, a list or one element.
func contains(field client.FilterFieldSchema, operand *Schema) *Schema {
	dataType := core.FieldType(field.DataType)
	if dataType != core.FieldTypeArray {
		return operand
	}
	element := elementOperand(field)
	list := &Schema{Type: Types{"array"}, Items: element}
	either := &Schema{AnyOf: []*Schema{list, element}}
	return either
}

// elementOperand is what an array's element comparisons take.
func elementOperand(field client.FilterFieldSchema) *Schema {
	if field.Element != nil {
		operand := operandOf(*field.Element)
		return operand
	}
	element := value{dataType: core.FieldType(field.Elem), numberKind: field.NumberKind}
	operand := element.operand()
	return operand
}

// quantified is the operand of a quantifier: a related resource's filter
// for a relation's, a condition on one element for an array's. $every
// takes no empty condition, which every row or element meets.
func (f *filterSchemas) quantified(owner, name string, field client.FilterFieldSchema, op filter.FilterOperator) (*Schema, error) {
	var condition *Schema
	switch {
	case field.Relation != nil:
		target, err := f.name(field.Relation.Target)
		if err != nil {
			return nil, err
		}
		condition = RefTo(target)
	default:
		element, err := f.element(owner, name, field)
		if err != nil {
			return nil, err
		}
		condition = element
	}
	if op == filter.OpEvery {
		every := nonEmpty(condition)
		return every, nil
	}
	return condition, nil
}

// element is the condition on one element of field, an array, as a
// component of its own, since $and, $or and $not nest it: on an array of
// objects, the conditions of the members its elements declare; on an
// array of scalars, the element type's operators but the null tests.
func (f *filterSchemas) element(owner, name string, field client.FilterFieldSchema) (*Schema, error) {
	component := owner + "." + name + ".element"
	ref := RefTo(component)
	if f.components[component] != nil {
		return ref, nil
	}
	object := &Schema{Type: Types{"object"}, AdditionalProperties: Boolean(false)}
	f.components[component] = object
	var properties map[string]*Schema
	var err error
	switch {
	case field.Elements != nil:
		object.Description = fmt.Sprintf("A condition on one element of %s, by the members its elements declare.", name)
		properties, err = f.conditions(component, field.Elements)
	case field.Element != nil:
		object.Description = fmt.Sprintf("A condition on one element of %s.", name)
		ops := make(map[filter.FilterOperator]bool, len(field.Element.Operators))
		for _, op := range field.Element.Operators {
			ops[filter.FilterOperator(op)] = true
		}
		properties, err = f.operands(component, name, *field.Element, ops)
	default:
		err = fmt.Errorf("an array quantifier on a field whose document declares no element")
	}
	if err != nil {
		return nil, err
	}
	f.combine(properties, component)
	object.Properties = properties
	return ref, nil
}

// geoPoint is a point's operand: its latitude and longitude, numbers.
func geoPoint() *Schema {
	lat := &Schema{Type: Types{"number"}}
	lon := &Schema{Type: Types{"number"}}
	point := &Schema{Type: Types{"object"}, Required: []string{geoLat, geoLon}, Properties: map[string]*Schema{geoLat: lat, geoLon: lon}}
	return point
}

// geoNear is $near's operand: a point and a distance with its unit.
func geoNear() *Schema {
	near := geoPoint()
	near.Required = append(near.Required, geoDistance)
	near.Properties[geoDistance] = &Schema{Type: Types{"string"}, Pattern: patternDistance}
	return near
}

// geoArea is the operand of $within and $intersects: a box by its
// top-left and bottom-right corners, or a polygon of three points or
// more.
func geoArea() *Schema {
	box := &Schema{
		Type: Types{"object"}, Required: []string{geoTopLeft, geoBottomRight},
		Properties: map[string]*Schema{geoTopLeft: geoPoint(), geoBottomRight: geoPoint()},
	}
	minPoints := geoMinPoints
	points := &Schema{Type: Types{"array"}, Items: geoPoint(), MinItems: &minPoints}
	polygon := &Schema{Type: Types{"object"}, Required: []string{geoPoints}, Properties: map[string]*Schema{geoPoints: points}}
	area := &Schema{AnyOf: []*Schema{box, polygon}}
	return area
}
