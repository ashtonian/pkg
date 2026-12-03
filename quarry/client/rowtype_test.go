//go:build unit

package client

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
	"go/importer"
	"go/parser"
	"go/token"
	"go/types"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// A condition carries the row type of the handles that built it, so the
// compiler refuses one where another row's is asked for. Each snippet is
// type-checked as a function of this package, over its rows row and other.
func TestCond_TheCompilerHoldsEachConditionToItsRow(t *testing.T) {
	tests := []struct {
		name    string
		snippet string
		refused bool
	}{
		{"one row's conditions combined", `_ = And(NewField[row, int]("a").Eq(1), NewText[row]("b").Like("x%"))`, false},
		{"another row's condition combined", `_ = And(NewField[row, int]("a").Eq(1), NewField[other, int]("b").Eq(2))`, true},
		{"another row's condition as a list's filter", `_ = ListParams[row]{Filter: NewField[other, int]("a").Eq(1)}`, true},
		{"another row's sort key", `_ = ListParams[row]{Sort: Sort[row]{NewSortKey[other]("a").Asc()}}`, true},
		{"the target's condition in a relation", `_ = NewRelation[row, other, string]("parts").Some(NewField[other, int]("a").Eq(1))`, false},
		{"the row's own condition in a relation", `_ = NewRelation[row, other, string]("parts").Some(NewField[row, int]("a").Eq(1))`, true},
		{"the target's condition in a reference", `_ = NewReference[row, other, string]("owner").Is(NewText[other]("name").Eq("a"))`, false},
		{"the row's own condition in a reference", `_ = NewReference[row, other, string]("owner").IsNot(NewText[row]("name").Eq("a"))`, true},
		{"the element's condition in its array", `tags := NewTextArray[row]("tags"); _ = tags.Some(Not(tags.Element().Like("a%")))`, false},
		{"a field's condition in an array's Some", `_ = NewTextArray[row]("tags").Some(NewText[row]("name").Eq("a"))`, true},
		{"an element's condition as a list's filter", `_ = ListParams[row]{Filter: NewTextArray[row]("tags").Element().Eq("a")}`, true},
		{"an element's condition beside a field's", `_ = Or(NewText[row]("name").Eq("a"), NewTextArray[row]("tags").Element().Eq("a"))`, true},
		{"an element's condition in a relation", `_ = NewRelation[row, other, string]("parts").Some(NewTextArray[other]("tags").Element().Eq("a"))`, true},
		{"an element's condition in a document array", `_ = NewElements[row, other, []other]("lines").Some(NewTextArray[other]("tags").Element().Eq("a"))`, true},
		{"another element type's condition", `_ = NewOrderedArray[row, int]("sizes").Some(NewTextArray[row]("tags").Element().Eq("a"))`, true},
	}
	check := newSnippetChecker(t)
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := check(tt.snippet)
			if tt.refused && err == nil {
				t.Fatalf("%s compiles", tt.snippet)
			}
			if !tt.refused && err != nil {
				t.Fatalf("%s: %v", tt.snippet, err)
			}
		})
	}
}

// newSnippetChecker parses this package's sources once and returns a check
// that type-checks them with a function holding a snippet, returning the
// first error. Imports are read from the export data go list builds, once:
// the source importer finds the standard library through runtime.GOROOT,
// which a test binary built with -trimpath, as the release checks build it,
// reports empty unless GOROOT is set.
func newSnippetChecker(t *testing.T) func(snippet string) error {
	t.Helper()
	fset := token.NewFileSet()
	sources, err := filepath.Glob("*.go")
	must(t, err)
	var files []*ast.File
	for _, name := range sources {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		file, err := parser.ParseFile(fset, name, nil, 0)
		must(t, err)
		files = append(files, file)
	}
	exports := exportData(t)
	imports := importer.ForCompiler(fset, "gc", func(path string) (io.ReadCloser, error) {
		export, ok := exports[path]
		if !ok {
			err := fmt.Errorf("no export data for %s", path)
			return nil, err
		}
		file, err := os.Open(export)
		return file, err
	})
	conf := types.Config{Importer: imports}
	check := func(snippet string) error {
		src := "package client\n\ntype (\n\trow   struct{}\n\tother struct{}\n)\n\nfunc _() {\n\t" + snippet + "\n}\n"
		file, err := parser.ParseFile(fset, "snippet.go", src, 0)
		if err != nil {
			return err
		}
		withSnippet := append(slices.Clip(files), file)
		_, err = conf.Check("github.com/ashtonian/pkg/quarry/client", fset, withSnippet, nil)
		return err
	}
	return check
}

// exportData is the export data file of each package this one imports,
// directly or not, by import path. go test puts its own go command first on
// PATH.
func exportData(t *testing.T) map[string]string {
	t.Helper()
	args := []string{"list", "-export", "-deps", "-json=ImportPath,Export", "."}
	out, err := exec.CommandContext(t.Context(), "go", args...).Output()
	exitErr, exited := errors.AsType[*exec.ExitError](err)
	if exited {
		t.Fatalf("go %s: %v: %s", strings.Join(args, " "), err, exitErr.Stderr)
	}
	must(t, err, "go", args)
	exports := make(map[string]string)
	dec := json.NewDecoder(bytes.NewReader(out))
	for {
		var listed struct{ ImportPath, Export string }
		err := dec.Decode(&listed)
		if errors.Is(err, io.EOF) {
			break
		}
		must(t, err, "decoding go list's output")
		if listed.Export != "" {
			exports[listed.ImportPath] = listed.Export
		}
	}
	return exports
}
