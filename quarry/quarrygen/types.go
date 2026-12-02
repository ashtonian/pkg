package quarrygen

import (
	"fmt"
	"go/token"
	"net/url"
	"reflect"
	"regexp"
	"strconv"
	"strings"

	"github.com/ashtonian/pkg/gowalker"
)

func (c *catalog) goType(t reflect.Type) (string, error) {
	typeName := t.Name()
	pkgPath := t.PkgPath()
	kind := t.Kind()
	if typeName != "" {
		if pkgPath != "" && pkgPath != c.local && !token.IsExported(typeName) {
			text := gowalker.TypeText(t)
			err := fmt.Errorf("type %s is private to its package", text)
			return "", err
		}
		base, args, generic := strings.Cut(typeName, "[")
		name := c.qualify(pkgPath, base)
		if generic {
			qualifiedArgs, err := c.typeArguments(args)
			if err != nil {
				return "", err
			}
			name += "[" + qualifiedArgs
		}
		return name, nil
	}
	switch kind {
	case reflect.Map:
		key := t.Key()
		k, err := c.goType(key)
		if err != nil {
			return "", err
		}
		elem := t.Elem()
		v, err := c.goType(elem)
		name := "map[" + k + "]" + v
		return name, err
	case reflect.Slice, reflect.Pointer, reflect.Array:
		prefix := "[]"
		if kind == reflect.Pointer {
			prefix = "*"
		}
		if kind == reflect.Array {
			size := t.Len()
			prefix = fmt.Sprintf("[%d]", size)
		}
		elem := t.Elem()
		v, err := c.goType(elem)
		name := prefix + v
		return name, err
	case reflect.Struct:
		var fields []string
		for f := range t.Fields() {
			if f.PkgPath != "" && f.PkgPath != c.local {
				err := fmt.Errorf("struct field %s is private to %s", f.Name, f.PkgPath)
				return "", err
			}
			field, err := c.goType(f.Type)
			if err != nil {
				return "", err
			}
			if !f.Anonymous {
				field = f.Name + " " + field
			}
			if f.Tag != "" {
				tagText := string(f.Tag)
				tag := strconv.Quote(tagText)
				field += " " + tag
			}
			fields = append(fields, field)
		}
		members := strings.Join(fields, "; ")
		name := "struct {" + members + "}"
		return name, nil
	case reflect.Interface:
		methodCount := t.NumMethod()
		if methodCount == 0 {
			return "any", nil
		}
		var methods []string
		for m := range t.Methods() {
			if m.PkgPath != "" && m.PkgPath != c.local {
				err := fmt.Errorf("method %s is private to %s", m.Name, m.PkgPath)
				return "", err
			}
			signature, err := c.signature(m.Type)
			if err != nil {
				return "", err
			}
			methods = append(methods, m.Name+signature)
		}
		members := strings.Join(methods, "; ")
		name := "interface {" + members + "}"
		return name, nil
	case reflect.Func:
		signature, err := c.signature(t)
		name := "func" + signature
		return name, err
	case reflect.Chan:
		elem := t.Elem()
		v, err := c.goType(elem)
		direction := t.ChanDir()
		dir := direction.String()
		name := dir + " (" + v + ")"
		return name, err
	}
	text := gowalker.TypeText(t)
	err := fmt.Errorf("unsupported Go field type %s", text)
	return "", err
}

func (c *catalog) signature(t reflect.Type) (string, error) {
	var inputs, outputs []string
	count := t.NumIn()
	for i := range count {
		param := t.In(i)
		prefix := ""
		if t.IsVariadic() && i == count-1 {
			param = param.Elem()
			prefix = "..."
		}
		arg, err := c.goType(param)
		if err != nil {
			return "", err
		}
		inputs = append(inputs, prefix+arg)
	}
	for i := range t.NumOut() {
		out := t.Out(i)
		result, err := c.goType(out)
		if err != nil {
			return "", err
		}
		outputs = append(outputs, result)
	}
	args := strings.Join(inputs, ", ")
	signature := "(" + args + ")"
	if len(outputs) != 0 {
		results := strings.Join(outputs, ", ")
		signature += " (" + results + ")"
	}
	return signature, nil
}

// The compiler qualifies instantiated type arguments by their linker package
// paths. Keep struct tags and variadic markers intact while importing those
// paths under the same aliases as every other catalog type.
var argumentToken = regexp.MustCompile(`"(?:\\.|[^"\\])*"|\.\.\.|[\pL\pN_%~+/-]+(?:\.[\pL\pN_%~+/-]+)+`)

func (c *catalog) typeArguments(args string) (string, error) {
	var failure error
	qualify := func(word string) string {
		if failure != nil || word[0] == '"' || word == "..." {
			return word
		}
		pos := strings.LastIndexByte(word, '.')
		name := word[pos+1:]
		path, err := url.PathUnescape(word[:pos])
		if err != nil {
			failure = err
			return word
		}
		if path != c.local && !token.IsExported(name) {
			failure = fmt.Errorf("type argument %s is private to %s", name, path)
			return word
		}
		qualified := c.qualify(path, name)
		return qualified
	}
	text := argumentToken.ReplaceAllStringFunc(args, qualify)
	return text, failure
}
