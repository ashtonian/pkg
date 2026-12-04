//go:build integration

package corpus_test

import (
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The corpus's tests are package corpus_test, and its checks exported
// (CheckCapabilityMatrix): a test file in package corpus makes every load
// of the package with its tests (go test, go vet, staticcheck,
// golangci-lint) compile the corpus twice at once, the test variant beside
// the package its providers' tests import, and the corpus is the module's
// largest compile.
func TestTestsAreExternal(t *testing.T) {
	files, err := filepath.Glob("*_test.go")
	require.NoError(t, err)
	require.NotEmpty(t, files)
	fset := token.NewFileSet()
	for _, name := range files {
		var f *ast.File
		f, err = parser.ParseFile(fset, name, nil, parser.PackageClauseOnly)
		require.NoError(t, err, name)
		assert.Equal(t, "corpus_test", f.Name.Name, "%s: declare corpus's tests in package corpus_test, exporting what they check", name)
	}
}
