package config

import (
	"errors"
	"fmt"
	"reflect"
	"slices"

	"github.com/ashtonian/pkg/config/internal/schema"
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
	env schema.Env
	err error
}

func newVariableClaim(t reflect.Type, envPrefixes []string) variableClaim {
	_, err := schema.Root(t)
	if err != nil {
		err = fmt.Errorf("claiming the variables of %s: %w", gowalker.TypeText(t), err)
		refused := variableClaim{err: err}
		return refused
	}
	prefixes := schema.EnvPrefixList(envPrefixes)
	if len(prefixes) == 0 {
		return variableClaim{}
	}
	env := schema.NewEnv(schema.VariableFields(t), prefixes)
	claim := variableClaim{env: env}
	return claim
}

// claimsVariable reports a variable a WithVariablesOf type reads.
func (o *options) claimsVariable(name string) bool {
	claims := slices.ContainsFunc(o.variableClaims, func(c variableClaim) bool {
		readings := c.env.Readings(name)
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

// referencedVariables reads the decoded values before secret resolution and
// post-load hooks, at the same boundary as unknown-key acceptance.
func referencedVariables(root *schema.Node, value reflect.Value) (map[string]bool, error) {
	names := map[string]bool{}
	visiting := map[schema.Visit]bool{}
	var walk func(*schema.Node, reflect.Value) error
	walk = func(n *schema.Node, v reflect.Value) error {
		if !v.IsValid() {
			return nil
		}
		for v.Kind() == reflect.Pointer {
			if v.IsNil() {
				return nil
			}
			at := schema.VisitOf(v)
			if visiting[at] {
				return nil
			}
			visiting[at] = true
			defer delete(visiting, at)
			v = v.Elem()
		}
		switch n.Kind {
		case schema.NodeBranch:
			for _, f := range n.Fields {
				fv, err := f.Value(v)
				if errors.Is(err, gowalker.ErrMissing) {
					continue
				}
				if err != nil {
					err = fmt.Errorf("%w: reading environment references: %w", ErrSchema, err)
					return err
				}
				envref := f.StructField.Tag.Get("envref")
				if envref == "true" {
					ref := schema.DerefValue(fv)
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
				err = walk(f.Node, fv)
				if err != nil {
					return err
				}
			}
		case schema.NodeMap, schema.NodeList:
			kind := v.Kind()
			if kind != reflect.Array {
				if v.IsNil() {
					return nil
				}
				at := schema.VisitOf(v)
				if visiting[at] {
					return nil
				}
				visiting[at] = true
				defer delete(visiting, at)
			}
			if n.Kind == schema.NodeMap {
				it := v.MapRange()
				for it.Next() {
					err := walk(n.Elem, it.Value())
					if err != nil {
						return err
					}
				}
			} else {
				for i := range v.Len() {
					err := walk(n.Elem, v.Index(i))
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
