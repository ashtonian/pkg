//go:build unit

package httpx

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// The README Quick Start is examples/quickstart/main.go verbatim, so the
// module build compiles exactly what the README shows.
func TestREADMEQuickStartIsTheCompiledExample(t *testing.T) {
	readme, err := os.ReadFile("README.md")
	if err != nil {
		t.Fatal(err)
	}
	program, err := os.ReadFile("examples/quickstart/main.go")
	if err != nil {
		t.Fatal(err)
	}
	const open = "## Quick Start\n\n```go\n"
	_, rest, ok := strings.Cut(string(readme), open)
	if !ok {
		t.Fatal("README has no Quick Start go block")
	}
	block, _, ok := strings.Cut(rest, "\n```\n")
	if !ok {
		t.Fatal("unterminated Quick Start block")
	}
	trimmed := strings.TrimSpace(block)
	s := strings.TrimSpace(string(program))
	if trimmed != s {
		t.Fatal("README Quick Start differs from examples/quickstart/main.go; copy the program into the README")
	}
}

// Every other Go block in the README and the guides is a run of whole lines
// from the body of an example, all shifted by the same indentation, so a
// snippet cannot drift from code that compiles, runs and appears on
// pkg.go.dev. A block that declares a type is that declaration verbatim from
// the package source.
func TestDocumentationGoBlocksAreExampleExcerpts(t *testing.T) {
	bodies := slices.Concat(
		functionBodies(t, "example_test.go"),
		functionBodies(t, "example_guides_test.go"),
	)
	declarations := typeDeclarations(t)
	guides, err := filepath.Glob("docs/*.md")
	if err != nil {
		t.Fatal(err)
	}
	documents := slices.Concat([]string{"README.md"}, guides)
	checked := 0
	for _, path := range documents {
		text, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		for _, block := range goBlocks(string(text)) {
			program := len(block.lines) > 0 && block.lines[0] == "package main"
			if program {
				continue // The quick start, which the test above checks.
			}
			checked++
			declaration := strings.Join(block.lines, "\n")
			if slices.Contains(declarations, declaration) {
				continue
			}
			excerpt := slices.ContainsFunc(bodies, func(body []string) bool {
				found := containsRun(body, block.lines)
				return found
			})
			if !excerpt {
				t.Errorf("%s:%d: the Go block is neither a run of whole lines from an example in example_test.go or example_guides_test.go nor a type declaration of the package", path, block.line)
			}
		}
	}
	if checked == 0 {
		t.Fatal("the documentation has no Go block to check")
	}
}

type goBlock struct {
	line  int // the line of the opening fence
	lines []string
}

func goBlocks(document string) []goBlock {
	var blocks []goBlock
	var lines []string
	open := 0
	documentLines := strings.Split(document, "\n")
	for i, line := range documentLines {
		switch {
		case open == 0 && line == "```go":
			open = i + 1
			lines = nil
		case open != 0 && line == "```":
			blocks = append(blocks, goBlock{line: open, lines: lines})
			open = 0
		case open != 0:
			lines = append(lines, line)
		}
	}
	return blocks
}

// functionBodies returns the lines of each function body in path.
func functionBodies(t *testing.T, path string) [][]string {
	t.Helper()
	src, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, path, src, 0)
	if err != nil {
		t.Fatal(err)
	}
	var bodies [][]string
	for _, decl := range file.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Body == nil {
			continue
		}
		lbrace := fset.Position(fn.Body.Lbrace)
		rbrace := fset.Position(fn.Body.Rbrace)
		text := string(src[lbrace.Offset+1 : rbrace.Offset])
		lines := strings.Split(text, "\n")
		bodies = append(bodies, lines)
	}
	return bodies
}

// typeDeclarations returns the source text of each type declaration in the
// package, without its doc comment.
func typeDeclarations(t *testing.T) []string {
	t.Helper()
	paths, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	var declarations []string
	for _, path := range paths {
		test := strings.HasSuffix(path, "_test.go")
		if test {
			continue
		}
		src, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		fset := token.NewFileSet()
		file, err := parser.ParseFile(fset, path, src, 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, decl := range file.Decls {
			gen, ok := decl.(*ast.GenDecl)
			if !ok || gen.Tok != token.TYPE {
				continue
			}
			start := fset.Position(gen.Pos()).Offset
			end := fset.Position(gen.End()).Offset
			declarations = append(declarations, string(src[start:end]))
		}
	}
	return declarations
}

// containsRun reports whether block occurs in body as consecutive lines.
func containsRun(body, block []string) bool {
	for start := 0; start+len(block) <= len(body); start++ {
		window := body[start : start+len(block)]
		if indentedLines(window, block) {
			return true
		}
	}
	return false
}

// indentedLines reports whether each of lines is the matching line of block
// behind one common run of tabs; empty lines match empty lines.
func indentedLines(lines, block []string) bool {
	indent := ""
	measured := false
	for i, want := range block {
		got := lines[i]
		if want == "" {
			if got != "" {
				return false
			}
			continue
		}
		if !measured {
			prefix, ok := strings.CutSuffix(got, want)
			tabs := strings.Trim(prefix, "\t")
			if !ok || tabs != "" {
				return false
			}
			indent = prefix
			measured = true
			continue
		}
		if got != indent+want {
			return false
		}
	}
	return measured
}
