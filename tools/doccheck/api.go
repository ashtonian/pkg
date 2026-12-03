package main

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	pathpkg "path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

// packageAPI is what one package directory declares: its exported top-level
// names and, per type, its exported methods and fields and the types it
// embeds, through which members are promoted.
type packageAPI struct {
	name  string
	dir   string   // relative to the repository root, slash-separated
	path  string   // the import path
	files []string // non-test Go files that declare something, relative to the repository root
	// importable is false for a main package and for one under internal/.
	importable bool
	decls      map[string]bool
	// options are the exported functions and variables whose type is an
	// option: a type named *Option, as functional options are.
	options map[string]bool
	types   map[string]*typeAPI
	// imports are the names the package's files import other packages
	// under: the last element of the path without a major version suffix,
	// and any alias.
	imports map[string]string
}

type typeAPI struct {
	members  map[string]bool
	embedded []typeRef
}

// typeRef names a type: pkg is the qualifier as written, "" for the
// declaring package.
type typeRef struct{ pkg, name string }

// moduleAPI is the exported API of a module's packages, by package name:
// several directories may declare packages of one name.
type moduleAPI struct {
	packages map[string][]*packageAPI
	// repo is every module's packages of the repository, by import path:
	// a type may embed another module's, whose members it promotes.
	repo map[string]*packageAPI
}

// shadowed reports whether a package of the module imports another package
// it could be confused with in prose: a module package named like the
// library it wraps (a msgpack codec over a msgpack library). A qualifier of
// that name in Markdown may mean either, so it is not checked.
func (m *moduleAPI) shadowed(name string) bool {
	for _, pkgs := range m.packages {
		for _, p := range pkgs {
			path, imported := p.imports[name]
			if !imported {
				continue
			}
			local := func(q *packageAPI) bool {
				inModule := strings.HasSuffix(path, "/"+q.dir)
				return inModule
			}
			if !slices.ContainsFunc(m.packages[name], local) {
				return true
			}
		}
	}
	return false
}

func (m *moduleAPI) all() []*packageAPI {
	var out []*packageAPI
	for _, pkgs := range m.packages {
		out = append(out, pkgs...)
	}
	slices.SortFunc(out, func(a, b *packageAPI) int {
		order := strings.Compare(a.dir, b.dir)
		return order
	})
	return out
}

// loadAPI parses every non-test Go file of the directories of the module
// in modDir whose path is modPath, whatever its build constraints: a name
// declared for any platform or tag is one the documentation may name.
func loadAPI(root, modDir, modPath string, dirs []string) (*moduleAPI, error) {
	api := &moduleAPI{packages: map[string][]*packageAPI{}}
	fset := token.NewFileSet()
	for _, dir := range dirs {
		entries, err := os.ReadDir(filepath.Join(root, dir))
		if err != nil {
			err = fmt.Errorf("reading %s: %w", dir, err)
			return nil, err
		}
		var pkg *packageAPI
		for _, e := range entries {
			name := e.Name()
			if e.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
				continue
			}
			rel := pathJoin(dir, name)
			file, err := parser.ParseFile(fset, filepath.Join(root, rel), nil, parser.SkipObjectResolution)
			if err != nil {
				err = fmt.Errorf("parsing %s: %w", rel, err)
				return nil, err
			}
			if pkg == nil {
				pkg = &packageAPI{
					name:       file.Name.Name,
					dir:        dir,
					path:       importPath(modPath, modDir, dir),
					importable: file.Name.Name != "main" && !isInternal(dir),
					decls:      map[string]bool{},
					options:    map[string]bool{},
					types:      map[string]*typeAPI{},
					imports:    map[string]string{},
				}
			}
			// A file that declares nothing (doc.go) is the package's
			// documentation, not code a code map describes.
			if len(file.Decls) > 0 {
				pkg.files = append(pkg.files, rel)
			}
			pkg.add(file)
		}
		if pkg != nil {
			api.packages[pkg.name] = append(api.packages[pkg.name], pkg)
		}
	}
	return api, nil
}

func isInternal(dir string) bool {
	contains := slices.Contains(strings.Split(dir, "/"), "internal")
	return contains
}

// importPath is the import path of the package in dir of the module in
// modDir whose path is modPath, both directories relative to the
// repository root.
func importPath(modPath, modDir, dir string) string {
	switch {
	case dir == modDir:
		return modPath
	case modDir == ".":
		path := modPath + "/" + dir
		return path
	}
	path := modPath + "/" + strings.TrimPrefix(dir, modDir+"/")
	return path
}

// modulePath is the path go.mod's module directive declares.
func modulePath(gomod string) (string, bool) {
	for line := range strings.Lines(gomod) {
		fields := strings.Fields(line)
		if len(fields) >= 2 && fields[0] == "module" {
			trimmed := strings.Trim(fields[1], `"`)
			return trimmed, true
		}
	}
	return "", false
}

func (p *packageAPI) typ(name string) *typeAPI {
	t := p.types[name]
	if t == nil {
		t = &typeAPI{members: map[string]bool{}}
		p.types[name] = t
	}
	return t
}

var majorVersion = regexp.MustCompile(`^v[0-9]+$`)

func (p *packageAPI) add(file *ast.File) {
	for _, imp := range file.Imports {
		path := strings.Trim(imp.Path.Value, `"`)
		name := pathpkg.Base(path)
		if majorVersion.MatchString(name) {
			name = pathpkg.Base(pathpkg.Dir(path))
		}
		// Prose names a library as its own documentation does, whatever the
		// alias this file gives it.
		p.imports[name] = path
		if imp.Name != nil {
			p.imports[imp.Name.Name] = path
		}
	}
	for _, decl := range file.Decls {
		switch d := decl.(type) {
		case *ast.FuncDecl:
			if d.Recv == nil {
				if d.Name.IsExported() {
					p.decls[d.Name.Name] = true
					r := d.Type.Results
					if r != nil && len(r.List) == 1 && len(r.List[0].Names) <= 1 && isOptionType(r.List[0].Type) {
						p.options[d.Name.Name] = true
					}
				}
				continue
			}
			recv := receiverName(d.Recv.List[0].Type)
			if recv != "" && d.Name.IsExported() {
				p.typ(recv).members[d.Name.Name] = true
			}
		case *ast.GenDecl:
			for _, spec := range d.Specs {
				switch s := spec.(type) {
				case *ast.TypeSpec:
					if s.Name.IsExported() {
						p.decls[s.Name.Name] = true
					}
					p.addType(p.typ(s.Name.Name), s)
				case *ast.ValueSpec:
					for _, n := range s.Names {
						if n.IsExported() {
							p.decls[n.Name] = true
							if s.Type != nil && isOptionType(s.Type) {
								p.options[n.Name] = true
							}
						}
					}
				}
			}
		}
	}
}

func (p *packageAPI) addType(t *typeAPI, s *ast.TypeSpec) {
	if s.Assign.IsValid() {
		// An alias has the members of the type it names.
		ref, ok := refOf(s.Type)
		if ok {
			t.embedded = append(t.embedded, ref)
		}
		return
	}
	switch typ := s.Type.(type) {
	case *ast.StructType:
		for _, f := range typ.Fields.List {
			if len(f.Names) == 0 {
				ref, ok := refOf(f.Type)
				if ok {
					t.embedded = append(t.embedded, ref)
					t.members[ref.name] = ast.IsExported(ref.name)
				}
				continue
			}
			for _, n := range f.Names {
				if n.IsExported() {
					t.members[n.Name] = true
				}
			}
		}
	case *ast.InterfaceType:
		for _, m := range typ.Methods.List {
			if len(m.Names) == 0 {
				ref, ok := refOf(m.Type)
				if ok {
					t.embedded = append(t.embedded, ref)
				}
				continue
			}
			for _, n := range m.Names {
				if n.IsExported() {
					t.members[n.Name] = true
				}
			}
		}
	}
}

// isOptionType reports whether a type expression names an option type: one
// whose name ends in Option, in this package or another.
func isOptionType(expr ast.Expr) bool {
	_, ok := expr.(*ast.StarExpr)
	if ok {
		return false
	}
	ref, ok := refOf(expr)
	option := ok && strings.HasSuffix(ref.name, "Option")
	return option
}

// receiverName is the type a method's receiver names, without pointer or
// type parameters.
func receiverName(expr ast.Expr) string {
	ref, ok := refOf(expr)
	if !ok || ref.pkg != "" {
		return ""
	}
	return ref.name
}

func refOf(expr ast.Expr) (typeRef, bool) {
	switch e := expr.(type) {
	case *ast.StarExpr:
		ref, ok := refOf(e.X)
		return ref, ok
	case *ast.IndexExpr:
		ref, ok := refOf(e.X)
		return ref, ok
	case *ast.IndexListExpr:
		ref, ok := refOf(e.X)
		return ref, ok
	case *ast.Ident:
		ref := typeRef{name: e.Name}
		return ref, true
	case *ast.SelectorExpr:
		x, ok := e.X.(*ast.Ident)
		if ok {
			ref := typeRef{pkg: x.Name, name: e.Sel.Name}
			return ref, true
		}
	}
	return typeRef{}, false
}

// hasDecl reports whether a package named pkg declares name, or, with
// prefix, a name starting with it.
func (m *moduleAPI) hasDecl(pkg, name string, prefix bool) bool {
	for _, p := range m.packages[pkg] {
		if !p.importable {
			continue
		}
		for decl := range p.decls {
			if decl == name || prefix && strings.HasPrefix(decl, name) {
				return true
			}
		}
	}
	return false
}

// typeNamed reports whether any package declares an exported type name.
func (m *moduleAPI) typeNamed(name string) bool {
	for _, pkgs := range m.packages {
		for _, p := range pkgs {
			t := p.types[name]
			if t != nil && p.decls[name] {
				return true
			}
		}
	}
	return false
}

// hasMember reports whether a type named typ, in the package named pkg or,
// when pkg is "", in any package, has member, declared or promoted.
func (m *moduleAPI) hasMember(pkg, typ, member string, prefix bool) bool {
	for name, pkgs := range m.packages {
		if pkg != "" && name != pkg {
			continue
		}
		for _, p := range pkgs {
			if m.memberOf(p, typ, member, prefix, map[*typeAPI]bool{}) {
				return true
			}
		}
	}
	return false
}

func (m *moduleAPI) memberOf(p *packageAPI, typ, member string, prefix bool, seen map[*typeAPI]bool) bool {
	t := p.types[typ]
	if t == nil || seen[t] {
		return false
	}
	seen[t] = true
	for name, exported := range t.members {
		if exported && (name == member || prefix && strings.HasPrefix(name, member)) {
			return true
		}
	}
	for _, ref := range t.embedded {
		if ref.pkg == "" {
			if m.memberOf(p, ref.name, member, prefix, seen) {
				return true
			}
			continue
		}
		for _, q := range m.qualified(p, ref.pkg) {
			if m.memberOf(q, ref.name, member, prefix, seen) {
				return true
			}
		}
	}
	return false
}

// qualified are the packages qualifier names in p's code: the package p
// imports under it when the repository has it, another module's included,
// else the module's packages of that name.
func (m *moduleAPI) qualified(p *packageAPI, qualifier string) []*packageAPI {
	path, ok := p.imports[qualifier]
	if ok {
		q := m.repo[path]
		if q != nil {
			qualified := []*packageAPI{q}
			return qualified
		}
	}
	qualified := m.packages[qualifier]
	return qualified
}

// declaredAnywhere reports whether any package declares name at top level
// or as a member of a type.
func (m *moduleAPI) declaredAnywhere(name string) bool {
	for _, pkgs := range m.packages {
		for _, p := range pkgs {
			if p.decls[name] {
				return true
			}
			for _, t := range p.types {
				if t.members[name] {
					return true
				}
			}
		}
	}
	return false
}

func pathJoin(dir, name string) string {
	if dir == "" || dir == "." {
		return name
	}
	joined := dir + "/" + name
	return joined
}
