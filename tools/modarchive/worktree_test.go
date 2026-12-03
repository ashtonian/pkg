package main

import (
	"archive/zip"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func gitFixture(t *testing.T, dir string, args ...string) {
	t.Helper()
	out, err := gitCommand(t.Context(), dir, args...).CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
}

func TestArchiveUsesCurrentGitSourceWithoutIgnoredBuildOutput(t *testing.T) {
	root := t.TempDir()
	writeFixture(t, root, "go.mod", "module example.com/pkg/parse\n\ngo 1.26.0\n")
	writeFixture(t, root, "LICENSE", "license\n")
	writeFixture(t, root, ".gitignore", "node_modules/\ndist/\n")
	writeFixture(t, root, "parse.go", "package parse\n// Original.\n")
	writeFixture(t, root, "deleted.go", "package parse\n")
	writeFixture(t, root, "linked/child.go", "package child\n")
	writeFixture(t, root, "dist/intentional.txt", "tracked output\n")
	gitFixture(t, root, "init", "--quiet")
	gitFixture(t, root, "add", "go.mod", "LICENSE", ".gitignore", "parse.go", "deleted.go", "linked/child.go")
	gitFixture(t, root, "add", "--force", "dist/intentional.txt")
	writeFixture(t, root, "parse.go", "package parse\n// Current.\n")
	writeFixture(t, root, "new.go", "package parse\n")
	writeFixture(t, root, "node_modules/dependency/README.md", "See internal RFC-0001.\n")
	writeFixture(t, root, "dist/generated.js", "generated build output\n")
	writeFixture(t, root, "nested/go.mod", "module example.com/pkg/parse/nested\n\ngo 1.26.0\n")
	writeFixture(t, root, "nested/docs/reports/review.md", "internal review\n")
	err := os.Remove(filepath.Join(root, "deleted.go"))
	if err != nil {
		t.Fatal(err)
	}
	err = os.RemoveAll(filepath.Join(root, "linked"))
	if err != nil {
		t.Fatal(err)
	}
	external := t.TempDir()
	writeFixture(t, external, "child.go", "package child\n// Private RFC-0001.\n")
	err = os.Symlink(external, filepath.Join(root, "linked"))
	if err != nil {
		t.Fatal(err)
	}
	out := t.TempDir()
	err = archiveAlone(t.Context(), out, "v0.1.0", root)
	if err != nil {
		t.Fatal(err)
	}
	z, err := zip.OpenReader(filepath.Join(out, "example.com/pkg/parse/@v/v0.1.0.zip"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		closeErr := z.Close()
		if closeErr != nil {
			t.Error(closeErr)
		}
	})
	prefix := "example.com/pkg/parse@v0.1.0/"
	files := make(map[string]string)
	for _, f := range z.File {
		data, err := readArchiveFile(f)
		if err != nil {
			t.Fatal(err)
		}
		files[strings.TrimPrefix(f.Name, prefix)] = string(data)
	}
	for _, name := range []string{"go.mod", "LICENSE", ".gitignore", "parse.go", "new.go", "dist/intentional.txt"} {
		_, ok := files[name]
		if !ok {
			t.Errorf("candidate omits source file %q", name)
		}
	}
	if files["parse.go"] != "package parse\n// Current.\n" {
		t.Errorf("candidate does not contain current tracked source: %q", files["parse.go"])
	}
	for _, name := range []string{"deleted.go", "linked/child.go", "node_modules/dependency/README.md", "dist/generated.js", "nested/go.mod", "nested/docs/reports/review.md"} {
		_, ok := files[name]
		if ok {
			t.Errorf("candidate includes excluded file %q", name)
		}
	}
	writeFixture(t, root, "parse.go", "package parse\n// Internal RFC-0001.\n")
	archiveErr := archiveAlone(t.Context(), t.TempDir(), "v0.1.0", root)
	unexpected := archiveErr == nil || !strings.Contains(archiveErr.Error(), "internal")
	if unexpected {
		t.Fatalf("private current source was not rejected: %v", archiveErr)
	}
}

func TestArchiveDoesNotFallBackOnGitFailure(t *testing.T) {
	root := t.TempDir()
	writeFixture(t, root, "go.mod", "module example.com/pkg/parse\n\ngo 1.26.0\n")
	writeFixture(t, root, "LICENSE", "license\n")
	gitFixture(t, root, "init", "--quiet")
	writeFixture(t, root, ".git/index", "broken index\n")
	err := archiveAlone(t.Context(), t.TempDir(), "v0.1.0", root)
	unexpected := err == nil || !strings.Contains(err.Error(), "list archive source")
	if unexpected {
		t.Fatalf("invalid Git state was not rejected: %v", err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	err = archiveAlone(ctx, t.TempDir(), "v0.1.0", root)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled archive did not preserve cancellation: %v", err)
	}
}
