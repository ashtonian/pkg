//go:build unit

package state_test

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"slices"
	"strings"
	"testing"
)

// Every Go block in the README after the quick start is a run of whole
// lines from the body of a function in example_test.go or
// example_unix_test.go. The examples compile,
// run and appear on pkg.go.dev, so a README snippet cannot drift from code
// that works. The quick start is a whole program, which make
// native-release-check runs from the release archive.
func TestREADMEGoBlocksAreExampleExcerpts(t *testing.T) {
	readme, err := os.ReadFile("README.md")
	if err != nil {
		t.Fatal(err)
	}
	portable := functionBodies(t, "example_test.go")
	unix := functionBodies(t, "example_unix_test.go")
	bodies := slices.Concat(portable, unix)
	blocks := goBlocks(string(readme))
	if len(blocks) < 2 {
		t.Fatal("README has no Go block after the quick start")
	}
	for _, block := range blocks[1:] {
		excerpt := slices.ContainsFunc(bodies, func(body string) bool {
			contains := strings.Contains(body, "\n"+block.text+"\n")
			return contains
		})
		if !excerpt {
			t.Errorf("README.md:%d: the Go block is not a run of whole lines from a function body in an example file", block.line)
		}
	}
}

type goBlock struct {
	line int // the line of the opening fence
	text string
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
			text := strings.Join(lines, "\n")
			blocks = append(blocks, goBlock{line: open, text: text})
			open = 0
		case open != 0:
			lines = append(lines, line)
		}
	}
	return blocks
}

// functionBodies returns the body of each function in path with one tab of
// indentation removed, so it starts and ends with a newline.
func functionBodies(t *testing.T, path string) []string {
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
	var bodies []string
	for _, decl := range file.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Body == nil {
			continue
		}
		lbrace := fset.Position(fn.Body.Lbrace)
		rbrace := fset.Position(fn.Body.Rbrace)
		text := string(src[lbrace.Offset+1 : rbrace.Offset])
		lines := strings.Split(text, "\n")
		for i, line := range lines {
			lines[i] = strings.TrimPrefix(line, "\t")
		}
		body := strings.Join(lines, "\n")
		bodies = append(bodies, body)
	}
	return bodies
}
