package config

import (
	"os"
	"path/filepath"
	"regexp"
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
	_, rest, ok := strings.Cut(string(readme), "## Quick start\n\n```go\n")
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

// recipeMarker names the cookbook file a documentation block quotes. The
// cookbook is a module of its own, outside this one's archive, so its
// readme_test checks those blocks.
var recipeMarker = regexp.MustCompile(`^<!-- recipe: ([a-z/]+\.go) -->$`)

// Every Go block in the README and the guides is a run of whole lines from
// example_test.go or example_guides_test.go, all shifted by the same
// indentation, so a snippet cannot drift from code that compiles, runs and
// appears on pkg.go.dev. A block marked as a cookbook recipe quotes the
// cookbook instead, and the quick start is a whole program the test above
// checks.
func TestDocumentationGoBlocksAreExampleExcerpts(t *testing.T) {
	var sources [][]string
	for _, path := range []string{"example_test.go", "example_guides_test.go"} {
		src, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		lines := strings.Split(string(src), "\n")
		sources = append(sources, lines)
	}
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
			if program || block.recipe != "" {
				continue
			}
			checked++
			excerpt := slices.ContainsFunc(sources, func(source []string) bool {
				found := containsRun(source, block.lines)
				return found
			})
			if !excerpt {
				t.Errorf("%s:%d: the Go block is not a run of whole lines from example_test.go or example_guides_test.go; copy it from the example it shows", path, block.line)
			}
		}
	}
	if checked == 0 {
		t.Fatal("the documentation has no Go block to check")
	}
}

type goBlock struct {
	line   int    // the line of the opening fence
	recipe string // the cookbook file a recipe marker names, or ""
	lines  []string
}

// goBlocks returns the Go blocks of a Markdown document, each line without
// the indentation of its fence, so a block inside a list item reads as the
// code it shows.
func goBlocks(document string) []goBlock {
	var blocks []goBlock
	var current goBlock
	fence := ""
	open := false
	marker := ""
	for i, line := range strings.Split(document, "\n") {
		trimmed := strings.TrimLeft(line, " ")
		switch {
		case !open && trimmed == "```go":
			open = true
			fence = line[:len(line)-len(trimmed)]
			current = goBlock{line: i + 1, recipe: marker}
		case open && line == fence+"```":
			blocks = append(blocks, current)
			open = false
		case open:
			code := strings.TrimPrefix(line, fence)
			current.lines = append(current.lines, code)
		case trimmed == "":
			// A blank line keeps the marker above it for the fence below.
		default:
			marker = ""
			match := recipeMarker.FindStringSubmatch(trimmed)
			if match != nil {
				marker = match[1]
			}
		}
	}
	return blocks
}

// containsRun reports whether block occurs in source as consecutive lines.
func containsRun(source, block []string) bool {
	for start := 0; start+len(block) <= len(source); start++ {
		window := source[start : start+len(block)]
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
