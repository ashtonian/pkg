//go:build unit

package msgpack_test

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"slices"
	"strings"
	"testing"
)

// Every Go block in the README is a run of whole lines from the body of an
// example in example_test.go or native/example_test.go, all shifted by the
// same indentation. The
// examples compile, run and appear on pkg.go.dev, so a README snippet cannot
// drift from code that works.
func TestREADMEGoBlocksAreExampleExcerpts(t *testing.T) {
	readme, err := os.ReadFile("README.md")
	if err != nil {
		t.Fatal(err)
	}
	bodies := slices.Concat(
		functionBodies(t, "example_test.go"),
		functionBodies(t, "native/example_test.go"),
	)
	blocks := goBlocks(string(readme))
	if len(blocks) == 0 {
		t.Fatal("README has no Go block")
	}
	for _, block := range blocks {
		excerpt := slices.ContainsFunc(bodies, func(body []string) bool {
			found := containsRun(body, block.lines)
			return found
		})
		if !excerpt {
			t.Errorf("README.md:%d: the Go block is not a run of whole lines from an example in example_test.go or native/example_test.go", block.line)
		}
	}
}

type goBlock struct {
	line  int // the line of the opening fence
	lines []string
}

func goBlocks(readme string) []goBlock {
	var blocks []goBlock
	var lines []string
	open := 0
	readmeLines := strings.Split(readme, "\n")
	for i, line := range readmeLines {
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
