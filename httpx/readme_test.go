//go:build unit

package httpx

import (
	"os"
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
