package path_test

import (
	"errors"
	"fmt"
	"strings"

	"github.com/ashtonian/pkg/gowalker/path"
)

func ExampleParse() {
	p, err := path.Parse(`Servers["primary.eu"].Ports[0]`)
	if err != nil {
		panic(err)
	}
	for _, step := range p.Steps() {
		kind := step.Kind()
		switch kind {
		case path.FieldKind:
			fmt.Println("field", step.Name())
		case path.KeyKind:
			fmt.Printf("key %q\n", step.Key())
		case path.IndexKind:
			fmt.Println("index", step.Index())
		}
	}
	_, err = path.Parse("log-level")
	fmt.Println(errors.Is(err, path.ErrSyntax))
	// Output:
	// field Servers
	// key "primary.eu"
	// field Ports
	// index 0
	// true
}

// A tag name that is not a Go identifier, such as log-level, has no text
// form; a typed path selects it.
func ExampleOf() {
	p := path.Of(path.Field("log-level"))
	fmt.Println(p.Len(), p.Steps()[0].Name())
	_, err := p.MarshalText()
	fmt.Println(errors.Is(err, path.ErrUnrepresentable))
	// Output:
	// 1 log-level
	// true
}

// A library showing a path in its own message, such as a gowalker Error's,
// falls back to the steps when the path has no text form.
func ExamplePath_MarshalText() {
	type region string
	show := func(p path.Path) string {
		text, err := p.MarshalText()
		if err == nil {
			rendered := string(text)
			return rendered
		}
		var parts []string
		for _, step := range p.Steps() {
			kind := step.Kind()
			switch kind {
			case path.FieldKind:
				parts = append(parts, step.Name())
			case path.KeyKind:
				parts = append(parts, fmt.Sprintf("[%v]", step.Key()))
			case path.IndexKind:
				parts = append(parts, fmt.Sprintf("[%d]", step.Index()))
			case path.DerefKind:
				parts = append(parts, "*")
			}
		}
		joined := strings.Join(parts, " ")
		return joined
	}
	fmt.Println(show(path.Of(path.Field("Servers"), path.Key("eu"), path.Field("Port"))))
	fmt.Println(show(path.Of(path.Field("Servers"), path.Key(region("eu")), path.Field("Port"))))
	fmt.Println(show(path.Of(path.Field("Value"), path.Deref())))
	// Output:
	// Servers["eu"].Port
	// Servers [eu] Port
	// Value *
}
