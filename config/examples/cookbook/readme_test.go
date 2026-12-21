package cookbook

import (
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// makeVariable is a variable the repository's Makefile declares for the
// cookbook, which a caller may set.
var makeVariable = regexp.MustCompile(`(?m)^(COOKBOOK_[A-Z_]+) \?=`)

// Every Make variable the repository's Makefile declares for the cookbook
// is in this README's tables.
func TestREADMENamesEveryMakeVariable(t *testing.T) {
	makefile, err := os.ReadFile("../../../Makefile")
	if err != nil {
		t.Fatal(err)
	}
	readme, err := os.ReadFile("README.md")
	if err != nil {
		t.Fatal(err)
	}
	declared := makeVariable.FindAllStringSubmatch(string(makefile), -1)
	if len(declared) == 0 {
		t.Fatal("the Makefile declares no COOKBOOK_ variable")
	}
	for _, d := range declared {
		if !strings.Contains(string(readme), "`"+d[1]+"`") {
			t.Errorf("README names no Make variable %s", d[1])
		}
	}
}

// recipe marks a documentation block with the cookbook file it is taken
// from.
var recipe = regexp.MustCompile("(?m)^<!-- recipe: ([a-z/]+\\.go) -->\n\n```go\n((?s:.*?))\n```$")

// Every recipe block in this README, and in the config guides that quote the
// cookbook, is a run of whole lines of the compiled, tested file it names,
// all shifted by the same indentation, so the documentation shows only code
// that builds.
func TestREADMERecipesAreCompiledCode(t *testing.T) {
	guides, err := filepath.Glob("../../docs/*.md")
	if err != nil {
		t.Fatal(err)
	}
	if len(guides) == 0 {
		t.Fatal("no config guides at ../../docs")
	}
	documents := slices.Concat([]string{"README.md"}, guides)
	readmeBlocks := 0
	for _, document := range documents {
		text, err := os.ReadFile(document)
		if err != nil {
			t.Fatal(err)
		}
		blocks := recipe.FindAllStringSubmatch(string(text), -1)
		if document == "README.md" {
			readmeBlocks = len(blocks)
		}
		for _, b := range blocks {
			file, block := b[1], b[2]
			src, err := os.ReadFile(file)
			if err != nil {
				t.Errorf("%s: a recipe names %s: %v", document, file, err)
				continue
			}
			sourceLines := strings.Split(string(src), "\n")
			blockLines := strings.Split(block, "\n")
			if !containsRun(sourceLines, blockLines) {
				t.Errorf("%s: a recipe block is not an excerpt of %s; copy it from the file:\n%s", document, file, block)
			}
		}
	}
	if readmeBlocks == 0 {
		t.Fatal("the README marks no recipe blocks")
	}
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
