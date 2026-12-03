//go:build unit

package quarrygen

import (
	"encoding/json"
	"fmt"
	"go/ast"
	"go/importer"
	"go/parser"
	"go/token"
	"go/types"
	"io"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/ashtonian/pkg/quarry"
	"github.com/ashtonian/pkg/quarry/core"
	"github.com/ashtonian/pkg/quarry/quarrygen/testdata/shapes"
)

type imports struct {
	models *types.Package
	std    types.Importer
}

func (i imports) Import(path string) (*types.Package, error) {
	modelsPath := i.models.Path()
	if path == modelsPath {
		return i.models, nil
	}
	pkg, err := i.std.Import(path)
	return pkg, err
}

func TestGeneratedCatalog(t *testing.T) {
	data, err := os.ReadFile("../testdata/filter_conformance.json")
	if err != nil {
		t.Fatal(err)
	}
	var corpus struct{ Schemas map[string]json.RawMessage }
	err = json.Unmarshal(data, &corpus)
	if err != nil {
		t.Fatal(err)
	}
	patchData, err := os.ReadFile("../testdata/patch_conformance.json")
	if err != nil {
		t.Fatal(err)
	}
	var patchCorpus struct{ Schema json.RawMessage }
	err = json.Unmarshal(patchData, &patchCorpus)
	if err != nil {
		t.Fatal(err)
	}
	corpus.Schemas["conf_patches"] = patchCorpus.Schema
	corpus.Schemas["schema_only"] = json.RawMessage(`{"version":2,"resource":"schema_only"}`)
	var list []json.RawMessage
	rows := map[string]string{"conf_tags": "example.org/f.ConfTags"}
	for _, name := range slices.Sorted(maps.Keys(corpus.Schemas)) {
		list = append(list, corpus.Schemas[name])
		rows[name] = "example.org/f." + identifier(name)
	}
	wire, err := json.Marshal(map[string]any{"schemas": list})
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	err = WriteSchema(dir, wire, rows)
	if err != nil {
		t.Fatal(err)
	}
	fset := token.NewFileSet()
	std := catalogImporter(t, fset)
	models := types.NewPackage("example.org/f", "model")
	for name := range rows {
		decl := types.NewTypeName(token.NoPos, models, identifier(name), nil)
		types.NewNamed(decl, types.NewStruct(nil, nil), nil)
		models.Scope().Insert(decl)
	}
	models.MarkComplete()
	conf := types.Config{Importer: imports{models: models, std: std}}
	for _, tt := range []struct {
		name, catalog, expr string
		valid               bool
	}{
		{"schema without fields", "schema_onlyq", "_ = Patch{}", true},
		{"declared operators", "conf_entitiesq", `Name.OptionalLike(nil); Count.Gte(0); Tags.Some(Tags.Element().Eq("x"))`, true},
		{"declared relation target", "conf_entitiesq", `Parts.None(client.NewText[pkg0.Parts]("state").Eq("ok"))`, true},
		{"wrong relation target", "conf_entitiesq", `Parts.None(Name.Eq("x"))`, false},
		{"missing field", "conf_entitiesq", `Absent.Eq(1)`, false},
		{"value type", "conf_entitiesq", `Count.Eq("3")`, false},
		{"disallowed operator", "conf_entitiesq", `Status.Like("x%")`, false},
		{"wrong resource", "conf_entitiesq", `_ = client.ListParams[pkg0.Parts]{Filter:Name.Eq("x")}`, false},
		{"write-only array", "conf_patchesq", `Tags.Append("red"); Members.Add("one"); Members.Replace("two"); Members.Remove("one")`, true},
		{"wrong member key", "conf_patchesq", `Members.Add(100)`, false},
		{"merge document", "conf_patchesq", `_ = Patch{Name: client.Set("new")}`, true},
		{"relation outside merge", "conf_patchesq", `_ = Patch{Members: client.Set([]string{"x"})}`, false},
		{"undeclared append", "conf_entitiesq", `Tags.Append("x")`, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			path := filepath.Join(dir, tt.catalog, "catalog_gen.go")
			file, readErr := parser.ParseFile(fset, path, nil, 0)
			if readErr != nil {
				t.Fatal(readErr)
			}
			src := "package " + tt.catalog + "\nimport client \"" + clientPath + "\"\nimport pkg0 \"example.org/f\"\nvar _ client.Cond[pkg0.Parts]\nfunc _(){" + tt.expr + "}"
			snippet, parseErr := parser.ParseFile(fset, "snippet.go", src, 0)
			if parseErr != nil {
				t.Fatal(parseErr)
			}
			_, checkErr := conf.Check("example.org/"+tt.catalog, fset, []*ast.File{file, snippet}, nil)
			if (checkErr == nil) != tt.valid {
				t.Fatalf("type checking %s: %v", tt.expr, checkErr)
			}
		})
	}
}

type localRow struct {
	OwnerID string `json:"owner_id" db:"owner_id"`
	ID      string `json:"id" db:"id" quarry:"filter"`
	Name    string `json:"name" db:"name" quarry:"filter,patch"`
}

func TestOwnPackage(t *testing.T) {
	def, err := quarry.Define[localRow]("local_rows")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	err = (Options{OwnPackage: true}).Write(dir, def)
	if err != nil {
		t.Fatal(err)
	}
	fset := token.NewFileSet()
	filename := filepath.Join(dir, "catalog_gen.go")
	file, err := parser.ParseFile(fset, filename, nil, parser.SkipObjectResolution)
	if err != nil {
		t.Fatal(err)
	}
	if file.Name.Name != "quarrygen" {
		t.Fatalf("package %s", file.Name.Name)
	}
	src, err := os.ReadFile(filename)
	if err != nil {
		t.Fatal(err)
	}
	generated := string(src)
	for _, tt := range []struct {
		name, fragment string
		want           bool
	}{
		{"fields", "var Fields struct", true}, {"local row", "client.Cond[localRow]", true},
		{"patch field", "Name client.Nullable[string]", true}, {"read only", "ID client.Nullable", false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			got := strings.Contains(generated, tt.fragment)
			if got != tt.want {
				t.Errorf("generated contains %q: %t", tt.fragment, got)
			}
		})
	}
}

type localOwner struct {
	ID string `json:"id" db:"id" quarry:"filter"`
}

func TestModelOwnPackageSelection(t *testing.T) {
	rows, err := quarry.Define[localRow]("local_rows")
	if err != nil {
		t.Fatal(err)
	}
	owners, err := quarry.Define[localOwner]("local_owners")
	if err != nil {
		t.Fatal(err)
	}
	reference := quarry.BelongsTo(owners, "owner_id")
	relation := quarry.Related(rows, "owner", reference)
	graph, err := quarry.NewModel(relation)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	opts := Options{OwnPackage: true}
	err = opts.WriteModel(dir, graph, rows)
	if err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(dir, "catalog_gen.go")
	src, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	got := string(src)
	if !strings.Contains(got, "Is(v client.Cond[localOwner]) client.Cond[localRow]") {
		t.Fatal("selected catalog does not take its related model row")
	}
	outside, err := quarry.Define[localRow]("unrelated_rows")
	if err != nil {
		t.Fatal(err)
	}
	err = opts.WriteModel(dir, graph, outside)
	if err == nil {
		t.Fatal("accepted a definition outside the model")
	}
}

func catalogImporter(t *testing.T, fset *token.FileSet) types.Importer {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), "go", "list", "-deps", "-export", "-f", "{{.ImportPath}}={{.Export}}", clientPath)
	// Use a writable consumer directory when the tests run from a module archive.
	workspace := os.Getenv("GOWORK")
	if workspace == "off" {
		cmd.Dir = t.TempDir()
		mod, readErr := os.ReadFile("../go.mod")
		if readErr != nil {
			t.Fatal(readErr)
		}
		err := os.WriteFile(filepath.Join(cmd.Dir, "go.mod"), mod, 0600)
		if err != nil {
			t.Fatal(err)
		}
	}
	exports, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("reading Go export data: %v: %s", err, exports)
	}
	archives := map[string]string{}
	for line := range strings.SplitSeq(string(exports), "\n") {
		path, archive, _ := strings.Cut(line, "=")
		archives[path] = archive
	}
	lookup := func(path string) (io.ReadCloser, error) { f, openErr := os.Open(archives[path]); return f, openErr }
	std := importer.ForCompiler(fset, "gc", lookup)
	return std
}

func TestDefinitionCatalogTypes(t *testing.T) {
	nameTag := core.WithFieldNameTag("bson")
	generator := core.WithGeneratorOptions(nameTag)
	options := quarry.ParserOptions(generator)
	def, err := quarry.Define[shapes.Row]("rows", options)
	if err != nil {
		t.Fatal(err)
	}
	const modelPath = "github.com/ashtonian/pkg/quarry/quarrygen/testdata/shapes"
	const useCatalog = `package %[1]s
%[2]s
import client "%[3]s"
func use(row %[4]sRow) {
	_ = Patch{Spec: client.Set(row.Document), Stamped: client.Set(row.Stamped), Archive: client.Set(row.Archive), Inline: client.Set(row.Inline)}
	%[5]sParts.Some(%[5]sParts.Member_Contains().Eq("x"))
	%[5]sSpec.Eq(row.Document)
	%[5]sInline.Eq(row.Inline)
	%[5]sTags.Some(%[5]sTags.Element().Eq("a"))
	%[5]sTagsValue.Eq("a")
}`
	for _, tt := range []struct {
		name, pkg, subdir, modelImport, qualifier, handles string
		own                                                bool
	}{
		{"sibling", "rowsq", "rowsq", `import model "` + modelPath + `"`, "model.", "", false},
		{"own", "shapes", "", "", "", "Fields.", true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			opts := Options{OwnPackage: tt.own}
			writeErr := opts.Write(dir, def)
			if writeErr != nil {
				t.Fatal(writeErr)
			}
			fset := token.NewFileSet()
			std := catalogImporter(t, fset)
			modelFile, parseErr := parser.ParseFile(fset, "testdata/shapes/row.go", nil, 0)
			if parseErr != nil {
				t.Fatal(parseErr)
			}
			config := types.Config{Importer: std}
			files := []*ast.File{modelFile}
			if !tt.own {
				models, checkErr := config.Check(modelPath, fset, files, nil)
				if checkErr != nil {
					t.Fatal(checkErr)
				}
				config.Importer = imports{models: models, std: std}
				files = nil
			}
			file := filepath.Join(dir, tt.subdir, "catalog_gen.go")
			generated, parseErr := parser.ParseFile(fset, file, nil, 0)
			if parseErr != nil {
				t.Fatal(parseErr)
			}
			source := fmt.Sprintf(useCatalog, tt.pkg, tt.modelImport, clientPath, tt.qualifier, tt.handles)
			use, parseErr := parser.ParseFile(fset, "use.go", source, 0)
			if parseErr != nil {
				t.Fatal(parseErr)
			}
			files = append(files, generated, use)
			_, checkErr := config.Check("example.org/"+tt.pkg, fset, files, nil)
			if checkErr != nil {
				t.Fatal(checkErr)
			}
		})
	}
}
