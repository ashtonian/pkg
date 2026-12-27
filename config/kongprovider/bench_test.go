package kongprovider

import (
	"fmt"
	"io"
	"reflect"
	"testing"

	"github.com/alecthomas/kong"
)

type benchSettings struct {
	A string `config:"a" default:"x" help:"a"`
	B string `config:"b" default:"x" help:"b"`
	C string `config:"c" default:"x" help:"c"`
	D string `config:"d" default:"x" help:"d"`
	E string `config:"e" default:"x" help:"e"`
}

type benchCommand struct {
	Settings benchSettings `embed:""`
}

func (c *benchCommand) ConfigBinding() Binding {
	binding := Bind(&c.Settings, []string{"APP"})
	return binding
}

func (c *benchCommand) Run() error { return nil }

// benchCLI is the type of a CLI of n commands, each with a config of its
// own.
func benchCLI(n int) reflect.Type {
	fields := make([]reflect.StructField, n)
	for i := range fields {
		fields[i] = reflect.StructField{
			Name: fmt.Sprintf("C%d", i),
			Type: reflect.TypeFor[benchCommand](),
			Tag:  reflect.StructTag(fmt.Sprintf(`cmd:"" name:"c%d"`, i)),
		}
	}
	cli := reflect.StructOf(fields)
	return cli
}

// BenchmarkStart is the start of a CLI whose every command declares a config:
// Kong builds the parser, which describes each config's flags, and parses a
// command line that selects one command, which loads that command's config.
// Its time and its bytes follow the CLI's flags: twice the commands, twice
// of each.
func BenchmarkStart(b *testing.B) {
	for _, commands := range []int{10, 20, 40, 80, 160} {
		b.Run(fmt.Sprintf("%d commands", commands), func(b *testing.B) {
			cliType := benchCLI(commands)
			b.ReportAllocs()
			for b.Loop() {
				cli := reflect.New(cliType).Interface()
				parser, err := kong.New(cli, kong.Writers(io.Discard, io.Discard), Commands(b.Context(), emptyEnvironment))
				if err != nil {
					b.Fatal(err)
				}
				_, err = parser.Parse([]string{"c0"})
				if err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}
