package filter

import "github.com/ashtonian/pkg/parse/core"

// CompiledLookupCond is a lookup condition prepared to match many rows:
// MatchLookupRow's answer on every row, with each typed WhereIn and
// WhereKeyIn (LookupCond.Types) indexed once by its values' canonical
// values (core.CanonicalValue), the identity a typed condition compares
// by, so a row's value is found among them by one lookup a column, where
// MatchLookupRow compares it with each. An untyped condition matches as
// MatchLookupRow matches it. A CompiledLookupCond is safe for concurrent
// use.
type CompiledLookupCond struct {
	cond   *LookupCond
	values map[*LookupCond]typedValues
	keys   map[*LookupCond]*typedKeys
}

// CompileLookupCond compiles cond, nil for the condition that selects
// every row. A typed set holding a value the database cannot read
// (lookupStored), or a key of another width than its columns, matches as
// MatchLookupRow matches it, so it fails as MatchLookupRow fails.
func CompileLookupCond(cond *LookupCond) *CompiledLookupCond {
	c := &CompiledLookupCond{cond: cond}
	c.compile(cond)
	return c
}

// Match reports whether the condition selects a row, given its column
// values, as MatchLookupRow reports it.
func (c *CompiledLookupCond) Match(column func(name string) (value any, ok bool)) (bool, error) {
	return c.match(c.cond, column)
}

func (c *CompiledLookupCond) compile(cond *LookupCond) {
	if cond == nil {
		return
	}
	if len(cond.And) > 0 || len(cond.Or) > 0 {
		for _, child := range cond.And {
			c.compile(child)
		}
		for _, child := range cond.Or {
			c.compile(child)
		}
		return
	}
	switch cond.Op {
	case LookupOpIn:
		c.compileValues(cond)
	case LookupOpKeyIn:
		c.compileKeys(cond)
	}
}

// valueSet is cond's compiled WhereIn, nil when it has none or c is nil.
func (c *CompiledLookupCond) valueSet(cond *LookupCond) typedValues {
	if c == nil {
		return nil
	}
	return c.values[cond]
}

// keySet is cond's compiled WhereKeyIn, nil when it has none or c is nil.
func (c *CompiledLookupCond) keySet(cond *LookupCond) *typedKeys {
	if c == nil {
		return nil
	}
	return c.keys[cond]
}

// typedValues are a typed WhereIn's values by canonical value. A value
// that is NULL, or has no canonical value as the column's type, equals no
// row's value (equalAs) and is left out.
type typedValues map[any]struct{}

func (c *CompiledLookupCond) compileValues(cond *LookupCond) {
	if len(cond.Types) == 0 {
		return
	}
	values := make(typedValues, len(cond.Values))
	for _, value := range cond.Values {
		want, err := lookupStored(cond.Column, value)
		if err != nil {
			return
		}
		if want == nil {
			continue
		}
		key, err := core.CanonicalValue(cond.Types[0], projectedValue(want))
		if err != nil {
			continue
		}
		values[key] = struct{}{}
	}
	if c.values == nil {
		c.values = map[*LookupCond]typedValues{}
	}
	c.values[cond] = values
}

// holds reports v, a row's stored value (lookupStored), nil for NULL, equal
// to one of the values as equalAs compares them, as the column's type t.
func (s typedValues) holds(t core.TypeInfo, v any) bool {
	if v == nil {
		return false
	}
	key, err := core.CanonicalValue(t, projectedValue(v))
	if err != nil {
		return false
	}
	_, ok := s[key]
	return ok
}

// typedKeys are a typed WhereKeyIn's keys by their values' canonical
// values, as each column's type. A key holding a value that is NULL, or
// has no canonical value, equals no row's key (equalAs) and is left out.
type typedKeys struct {
	types []core.TypeInfo
	keys  map[keyValues]struct{}
}

func (c *CompiledLookupCond) compileKeys(cond *LookupCond) {
	width := len(cond.Columns)
	if width == 0 || width > maxKeySetColumns || len(cond.Types) != width {
		return
	}
	keys := make(map[keyValues]struct{}, len(cond.Keys))
	for _, k := range cond.Keys {
		if len(k) != width {
			return
		}
		var at keyValues
		matchable := true
		for i, value := range k {
			want, err := lookupStored(cond.Columns[i], value)
			if err != nil {
				return
			}
			if want == nil {
				matchable = false
				continue
			}
			canonical, err := core.CanonicalValue(cond.Types[i], projectedValue(want))
			if err != nil {
				matchable = false
				continue
			}
			at[i] = canonical
		}
		if matchable {
			keys[at] = struct{}{}
		}
	}
	if c.keys == nil {
		c.keys = map[*LookupCond]*typedKeys{}
	}
	c.keys[cond] = &typedKeys{types: cond.Types, keys: keys}
}

// match is matchKey's answer for a row: its key columns, read as matchKey
// reads them, found among the keys by their canonical values.
func (k *typedKeys) match(cond *LookupCond, column func(name string) (value any, ok bool)) (bool, error) {
	var held keyValues
	width := len(cond.Columns)
	ok, err := readKeyColumns(cond.Columns, column, held[:width])
	if err != nil || !ok {
		return false, err
	}
	var at keyValues
	for i := range width {
		canonical, err := core.CanonicalValue(k.types[i], projectedValue(held[i]))
		if err != nil {
			return false, nil
		}
		at[i] = canonical
	}
	_, found := k.keys[at]
	return found, nil
}
