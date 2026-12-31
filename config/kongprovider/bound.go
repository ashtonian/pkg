package kongprovider

import (
	"fmt"
	"reflect"
	"slices"
	"strings"

	"github.com/alecthomas/kong"
)

// prefixesTag is the tag of a [Bound] field that lists its prefixes.
const prefixesTag = "envprefixes"

// Bound declares a command's config without a [Configured] method. Embed it in
// the command, with the environment prefixes its config reads in the
// envprefixes tag, most specific first and separated by commas:
//
//	type WorkerCmd struct {
//	    kongprovider.Bound[WorkerConfig] `envprefixes:"APP_WORKER,APP"`
//	}
//
//	func (c *WorkerCmd) Run(cfg *WorkerConfig) error { ... }
//
// [Commands] and [CommandConfigs] read it as [Bind] with those prefixes. The
// tag is required; envprefixes:"" reads no environment variable. A Bound field
// can also have a name, with an embed:"" tag, and either form takes the tags
// Kong reads on an embedded struct, such as prefix. A command declares one
// config, by one Bound or by the method: the method is for a config that
// reloads or takes a [BindOption].
type Bound[T any] struct {
	// Config is the config: Kong makes a flag of each of its fields, and holds
	// the loaded value once it has parsed.
	Config T `embed:""`
}

// bind is the binding b declares, read under envPrefixes. declaring is b: a
// struct that embeds a Bound has this method too, and is not one.
func (b *Bound[T]) bind(envPrefixes []string) (binding Binding, declaring any) {
	binding = Bind(&b.Config, envPrefixes)
	return binding, b
}

type boundConfig interface {
	bind(envPrefixes []string) (binding Binding, declaring any)
}

// bindingOf returns the config a command, branching argument or application
// declares, by its ConfigBinding method or by a Bound field.
func bindingOf(n *kong.Node) (binding Binding, declared bool, err error) {
	target := n.Target
	for target.IsValid() && target.Kind() == reflect.Pointer && !target.IsNil() {
		target = target.Elem()
	}
	if !target.IsValid() || !target.CanAddr() {
		return Binding{}, false, nil
	}
	address := target.Addr()
	if !address.CanInterface() {
		return Binding{}, false, nil
	}
	var fields []boundField
	kind := target.Kind()
	if kind == reflect.Struct {
		fields, err = boundFields(target)
		if err != nil {
			return Binding{}, false, err
		}
	}
	configured, ok := address.Interface().(Configured)
	switch {
	case ok && len(fields) > 0:
		err = fmt.Errorf("declares its config twice, by the field %s and by a ConfigBinding method", fields[0].name)
		return Binding{}, false, err
	case ok:
		binding = configured.ConfigBinding()
		return binding, true, nil
	case len(fields) > 1:
		err = fmt.Errorf("declares two configs, by the fields %s and %s", fields[0].name, fields[1].name)
		return Binding{}, false, err
	case len(fields) == 1:
		binding = fields[0].binding
		return binding, true, nil
	}
	return Binding{}, false, nil
}

// boundField is a Bound a command holds, and the field that holds it.
type boundField struct {
	name    string
	binding Binding
}

// boundFields returns the Bound fields of v, an addressable struct, and of what
// Kong embeds in it.
func boundFields(v reflect.Value) ([]boundField, error) {
	var found []boundField
	pluginsType := reflect.TypeFor[kong.Plugins]()
	t := v.Type()
	for i := range t.NumField() {
		sf := t.Field(i)
		if !embeds(sf) {
			continue
		}
		field := v.Field(i)
		embedded := []reflect.Value{field}
		if sf.Type == pluginsType {
			embedded = nil
			for position := range field.Len() {
				embedded = append(embedded, field.Index(position))
			}
		}
		for _, value := range embedded {
			fields, err := boundIn(sf, value)
			if err != nil {
				return nil, err
			}
			found = append(found, fields...)
		}
	}
	return found, nil
}

// boundIn returns the Bound that v, the value of the embedded field sf, is, or
// those of the struct it is.
func boundIn(sf reflect.StructField, v reflect.Value) ([]boundField, error) {
	for kind := v.Kind(); kind == reflect.Pointer || kind == reflect.Interface; kind = v.Kind() {
		if v.IsNil() {
			declares := v.Type().Implements(reflect.TypeFor[boundConfig]())
			if declares {
				err := fmt.Errorf("embeds the nil pointer %s, whose config Kong makes no flag of; embed it by value", sf.Name)
				return nil, err
			}
			return nil, nil
		}
		v = v.Elem()
	}
	kind := v.Kind()
	if kind != reflect.Struct || !v.CanAddr() {
		return nil, nil
	}
	// Kong writes through an embedded field of an unexported name, which
	// reflect hands out as an interface only from its address.
	address := reflect.NewAt(v.Type(), v.Addr().UnsafePointer())
	bound, ok := address.Interface().(boundConfig)
	if ok {
		tag, tagged := sf.Tag.Lookup(prefixesTag)
		binding, declaring := bound.bind(splitPrefixes(tag))
		declaringType := reflect.TypeOf(declaring)
		isBound := declaringType == address.Type()
		if isBound {
			if !tagged {
				err := fmt.Errorf("embeds the field %s with no %s tag to name the environment prefixes of its config", sf.Name, prefixesTag)
				return nil, err
			}
			fields := []boundField{{name: sf.Name, binding: binding}}
			return fields, nil
		}
	}
	fields, err := boundFields(v)
	return fields, err
}

// embeds reports that Kong reads the fields of sf as the fields of the struct
// that holds it.
func embeds(sf reflect.StructField) bool {
	kongTag, ok := sf.Tag.Lookup("kong")
	if kongTag == "-" {
		return false
	}
	if sf.Anonymous {
		return true
	}
	if ok {
		// Kong reads no other tag of a field that has its own.
		embedded := slices.Contains(strings.Split(kongTag, ","), "embed")
		return embedded
	}
	_, embedded := sf.Tag.Lookup("embed")
	return embedded
}

// splitPrefixes reads the prefixes of an envprefixes tag.
func splitPrefixes(tag string) []string {
	var prefixes []string
	for prefix := range strings.SplitSeq(tag, ",") {
		prefix = strings.TrimSpace(prefix)
		if prefix != "" {
			prefixes = append(prefixes, prefix)
		}
	}
	return prefixes
}
