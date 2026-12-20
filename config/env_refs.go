package config

import (
	"errors"
	"fmt"
	"reflect"
	"slices"

	"github.com/ashtonian/pkg/gowalker"
)

// WithKnownVariables claims exact, case-sensitive environment variable names
// read by the caller. They are omitted from unknown-variable reports; normal
// configuration decoding and unknown-key checks are unchanged. Calls accumulate.
func WithKnownVariables(names ...string) Option {
	owned := append([]string(nil), names...)
	option := func(o *options) {
		if o.knownVariables == nil {
			o.knownVariables = map[string]bool{}
		}
		for _, name := range owned {
			o.knownVariables[name] = true
		}
	}
	return option
}

// WithVariableFilter claims otherwise unmatched environment variable names for
// which claimed returns true. It sees names only, never values. A nil predicate
// clears the filter. The last call wins.
func WithVariableFilter(claimed func(name string) bool) Option {
	option := func(o *options) { o.variableFilter = claimed }
	return option
}

// WithVariablesOf claims the variables config type T reads under
// envPrefixes, as [WithEnvPrefixes] takes them: those of another service
// that shares the environment. They are omitted from unknown-variable
// reports. A worker reading APP_WORKER_* above APP_* claims the variables of
// the publisher beside it:
//
//	config.Load[WorkerConfig](ctx,
//	    config.WithEnvPrefixes("APP_WORKER", "APP"),
//	    config.WithVariablesOf[PublisherConfig]("APP_PUBLISHER", "APP"),
//	    config.WithUnknownKeys(report),
//	)
//
// APP_PUBLISHER_QUEUE_URL and APP_QUEUE_URL then stay out of the worker's
// report, and a misspelling neither reads, such as APP_DB_HSOT, stays in it.
// A name is claimed when a load of T would read it: a key's variable under
// one of the prefixes, a name an env tag lists, or a map entry's variable.
// With no prefix a load of T reads no variable, so nothing is claimed. Calls
// accumulate. A T that a load would refuse fails the load with [ErrSchema].
func WithVariablesOf[T any](envPrefixes ...string) Option {
	claim := newVariableClaim(reflect.TypeFor[T](), envPrefixes)
	option := func(o *options) {
		o.variableClaims = append(o.variableClaims, claim)
	}
	return option
}

// variableClaim is the environment layer of a type WithVariablesOf names,
// or the reason that type has none.
type variableClaim struct {
	env envSchema
	err error
}

func newVariableClaim(t reflect.Type, envPrefixes []string) variableClaim {
	_, err := rootSchema(t)
	if err != nil {
		err = fmt.Errorf("claiming the variables of %s: %w", gowalker.TypeText(t), err)
		refused := variableClaim{err: err}
		return refused
	}
	prefixes := envPrefixList(envPrefixes)
	if len(prefixes) == 0 {
		return variableClaim{}
	}
	env := newEnvSchema(variableFields(t), prefixes)
	claim := variableClaim{env: env}
	return claim
}

// claimsVariable reports a variable a WithVariablesOf type reads.
func (o *options) claimsVariable(name string) bool {
	claims := slices.ContainsFunc(o.variableClaims, func(c variableClaim) bool {
		readings := c.env.readings(name)
		read := len(readings) > 0
		return read
	})
	return claims
}

// checkVariableClaims returns the first WithVariablesOf type a load would
// refuse.
func (o *options) checkVariableClaims() error {
	for _, c := range o.variableClaims {
		if c.err != nil {
			return c.err
		}
	}
	return nil
}

func checkEnvRef(f reflect.StructField) error {
	value, tagged := f.Tag.Lookup("envref")
	if !tagged {
		return nil
	}
	t := derefType(f.Type)
	valid := t.Kind() == reflect.String || t.Kind() == reflect.Slice && t.Elem().Kind() == reflect.String
	if (value != "true" && value != "false") || !valid {
		err := fmt.Errorf("%w: field %s has envref:%q; want true or false on a string or []string", ErrSchema, f.Name, value)
		return err
	}
	return nil
}

// referencedVariables reads the decoded values before secret resolution and
// post-load hooks, at the same boundary as unknown-key acceptance.
func referencedVariables(root *schemaNode, value reflect.Value) (map[string]bool, error) {
	names := map[string]bool{}
	visiting := map[visit]bool{}
	var walk func(*schemaNode, reflect.Value) error
	walk = func(n *schemaNode, v reflect.Value) error {
		if !v.IsValid() {
			return nil
		}
		for v.Kind() == reflect.Pointer {
			if v.IsNil() {
				return nil
			}
			at := visitOf(v)
			if visiting[at] {
				return nil
			}
			visiting[at] = true
			defer delete(visiting, at)
			v = v.Elem()
		}
		switch n.kind {
		case nodeBranch:
			for _, f := range n.fields {
				fv, err := f.value(v)
				if errors.Is(err, gowalker.ErrMissing) {
					continue
				}
				if err != nil {
					err = fmt.Errorf("%w: reading environment references: %w", ErrSchema, err)
					return err
				}
				envref := f.sf.Tag.Get("envref")
				if envref == "true" {
					ref := derefValue(fv)
					kind := ref.Kind()
					switch kind {
					case reflect.String:
						names[ref.String()] = true
					case reflect.Slice:
						for i := range ref.Len() {
							names[ref.Index(i).String()] = true
						}
					}
				}
				err = walk(f.node, fv)
				if err != nil {
					return err
				}
			}
		case nodeMap, nodeList:
			kind := v.Kind()
			if kind != reflect.Array {
				if v.IsNil() {
					return nil
				}
				at := visitOf(v)
				if visiting[at] {
					return nil
				}
				visiting[at] = true
				defer delete(visiting, at)
			}
			if n.kind == nodeMap {
				it := v.MapRange()
				for it.Next() {
					err := walk(n.elem, it.Value())
					if err != nil {
						return err
					}
				}
			} else {
				for i := range v.Len() {
					err := walk(n.elem, v.Index(i))
					if err != nil {
						return err
					}
				}
			}
		}
		return nil
	}
	err := walk(root, value)
	return names, err
}
