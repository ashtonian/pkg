package core

import (
	"fmt"
	"reflect"
	"strconv"
)

// Bounds are a field's inclusive value bounds, from its minlen, maxlen, min,
// max, minitems and maxitems tags. A length bound counts a string's
// characters: Unicode code points, as a CHAR(n) or VARCHAR(n) column and
// PostgreSQL's char_length count them. A numeric bound is an exact decimal.
// On an array field each length and numeric bound applies to every element,
// as enum does; minitems and maxitems count the elements, as PostgreSQL's
// cardinality does.
type Bounds struct {
	// MinLen and MaxLen are the fewest and most characters; nil is
	// unbounded.
	MinLen, MaxLen *int
	// Min and Max are the least and greatest number as canonical decimal
	// text (DecimalText); empty is unbounded.
	Min, Max string
	// MinItems and MaxItems are the fewest and most elements of an array;
	// nil is unbounded.
	MinItems, MaxItems *int
}

// Clone returns a copy of b that shares no pointer with it.
func (b Bounds) Clone() Bounds {
	b.MinLen, b.MaxLen = cloneInt(b.MinLen), cloneInt(b.MaxLen)
	b.MinItems, b.MaxItems = cloneInt(b.MinItems), cloneInt(b.MaxItems)
	return b
}

func cloneInt(p *int) *int {
	if p == nil {
		return nil
	}
	ptr := new(*p)
	return ptr
}

// IsZero reports bounds that bound nothing.
func (b Bounds) IsZero() bool {
	isZero := b.MinLen == nil && b.MaxLen == nil && b.Min == "" && b.Max == "" && !b.CountsItems()
	return isZero
}

// BoundsValues reports bounds on a value, or on each element of an array:
// a length or a number.
func (b Bounds) BoundsValues() bool {
	boundsValues := b.MinLen != nil || b.MaxLen != nil || b.Min != "" || b.Max != ""
	return boundsValues
}

// CountsItems reports bounds on an array's number of elements.
func (b Bounds) CountsItems() bool {
	countsItems := b.MinItems != nil || b.MaxItems != nil
	return countsItems
}

// Check refuses bounds the field's type cannot hold: length bounds belong to
// a string or an array of strings, numeric bounds to an int, float or
// decimal or an array of them, element counts to an array.
func (b Bounds) Check(info TypeInfo) error {
	err := b.check(info, info.Type == FieldTypeArray)
	return err
}

// CheckMember refuses bounds a typed document's member of Go type t cannot
// hold, as Check refuses a field's, but for element counts, which count a
// list of any element: the document holds a list of structs, documents or
// decimals as a JSON array too.
func (b Bounds) CheckMember(t reflect.Type) error {
	info := MemberTypeOf(t)
	list := info.Type == FieldTypeArray || writesArray(t)
	err := b.check(info, list)
	return err
}

// writesArray reports whether encoding/json writes a value of t, behind any
// pointers, as a JSON array: a slice or an array, but []byte, which it
// writes as base64 text, and a type that writes its own JSON.
func writesArray(t reflect.Type) bool {
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	kind := t.Kind()
	sequence := kind == reflect.Slice || kind == reflect.Array
	if !sequence {
		return false
	}
	elem := t.Elem().Kind()
	if elem == reflect.Uint8 {
		return false
	}
	writes := !MarshalsJSON(t)
	return writes
}

// check is Check of info, whose element counts list reports it takes.
func (b Bounds) check(info TypeInfo, list bool) error {
	elem := info.Type
	if elem == FieldTypeArray {
		elem = info.Elem
	}
	if (b.MinLen != nil || b.MaxLen != nil) && elem != FieldTypeString {
		err := fmt.Errorf("minlen and maxlen bound strings and arrays of strings, not %s", describeType(info))
		return err
	}
	if (b.Min != "" || b.Max != "") && elem != FieldTypeInt && elem != FieldTypeFloat && elem != FieldTypeDecimal {
		err := fmt.Errorf("min and max bound numbers and arrays of numbers, not %s", describeType(info))
		return err
	}
	if b.CountsItems() && !list {
		err := fmt.Errorf("minitems and maxitems bound arrays, not %s", describeType(info))
		return err
	}
	return nil
}

func describeType(info TypeInfo) string {
	if info.Type == FieldTypeArray && info.Elem != "" {
		s := fmt.Sprintf("an array of %s", info.Elem)
		return s
	}
	s := string(info.Type)
	return s
}

func readBounds(tag reflect.StructTag) (Bounds, error) {
	var b Bounds
	var err error
	b.MinLen, err = lengthTag(tag, ConstraintMinLen)
	if err != nil {
		return Bounds{}, err
	}
	b.MaxLen, err = lengthTag(tag, ConstraintMaxLen)
	if err != nil {
		return Bounds{}, err
	}
	if b.MinLen != nil && b.MaxLen != nil && *b.MinLen > *b.MaxLen {
		err = fmt.Errorf("minlen %d exceeds maxlen %d", *b.MinLen, *b.MaxLen)
		return Bounds{}, err
	}
	b.Min, err = numberTag(tag, ConstraintMin)
	if err != nil {
		return Bounds{}, err
	}
	b.Max, err = numberTag(tag, ConstraintMax)
	if err != nil {
		return Bounds{}, err
	}
	matched := b.Min != "" && b.Max != "" && compareDecimalText(b.Min, b.Max) > 0
	if matched {
		err = fmt.Errorf("min %s exceeds max %s", b.Min, b.Max)
		return Bounds{}, err
	}
	b.MinItems, err = lengthTag(tag, ConstraintMinItems)
	if err != nil {
		return Bounds{}, err
	}
	b.MaxItems, err = lengthTag(tag, ConstraintMaxItems)
	if err != nil {
		return Bounds{}, err
	}
	if b.MinItems != nil && b.MaxItems != nil && *b.MinItems > *b.MaxItems {
		err = fmt.Errorf("minitems %d exceeds maxitems %d", *b.MinItems, *b.MaxItems)
		return Bounds{}, err
	}
	return b, nil
}

func lengthTag(tag reflect.StructTag, name string) (*int, error) {
	text, ok := tag.Lookup(name)
	if !ok {
		return nil, nil
	}
	n, err := strconv.Atoi(text)
	if err != nil || n < 0 {
		err = fmt.Errorf("%s %q is not a non-negative integer", name, text)
		return nil, err
	}
	p := &n
	return p, nil
}

func numberTag(tag reflect.StructTag, name string) (string, error) {
	text, ok := tag.Lookup(name)
	if !ok {
		return "", nil
	}
	canonical, err := parseDecimal(text)
	if err != nil {
		err = fmt.Errorf("%s: %w", name, err)
		return "", err
	}
	return canonical, nil
}
