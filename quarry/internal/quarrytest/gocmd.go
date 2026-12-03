//go:build unit || integration

package quarrytest

import (
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// GoOutput is the standard output of the go command run with args (the
// subcommand first) from the test's directory, failing t with the
// command's standard error when it fails.
//
// Outside a workspace the test's module is the main module. The release
// check runs it from the read-only module cache, and its go.sum carries no
// sums of the modules released with it, so the command reads a copy of its
// go.mod and writes the sums it resolves beside that copy (-modfile).
func GoOutput(t *testing.T, args ...string) []byte {
	t.Helper()
	if len(args) == 0 {
		t.Fatal("GoOutput: no go subcommand")
	}
	ctx := t.Context()
	env, err := exec.CommandContext(ctx, "go", "env", "GOWORK", "GOMOD").Output()
	if err != nil {
		t.Fatalf("go env GOWORK GOMOD: %v", err)
	}
	vars := strings.Split(string(env), "\n")
	if len(vars) < 2 {
		t.Fatalf("go env GOWORK GOMOD printed %q", env)
	}
	workspace := strings.TrimSpace(vars[0])
	goMod := strings.TrimSpace(vars[1])
	inWorkspace := workspace != "" && workspace != "off"
	inModule := goMod != "" && goMod != os.DevNull
	if !inWorkspace && inModule {
		modFile := copyModFiles(t, filepath.Dir(goMod))
		args = slices.Insert(args, 1, "-mod=mod", "-modfile="+modFile)
	}
	out, err := exec.CommandContext(ctx, "go", args...).Output()
	exitErr, exited := errors.AsType[*exec.ExitError](err)
	if exited {
		t.Fatalf("go %s: %v: %s", strings.Join(args, " "), err, exitErr.Stderr)
	}
	if err != nil {
		t.Fatalf("go %s: %v", strings.Join(args, " "), err)
	}
	return out
}

// copyModFiles copies root's go.mod, and its go.sum when it has one, into
// a directory of t's, and returns the copy of go.mod.
func copyModFiles(t *testing.T, root string) string {
	t.Helper()
	dir := t.TempDir()
	for _, name := range []string{"go.mod", "go.sum"} {
		data, err := os.ReadFile(filepath.Join(root, name))
		if name == "go.sum" && errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			t.Fatalf("copying the module's %s: %v", name, err)
		}
		err = os.WriteFile(filepath.Join(dir, name), data, 0o600)
		if err != nil {
			t.Fatalf("copying the module's %s: %v", name, err)
		}
	}
	modFile := filepath.Join(dir, "go.mod")
	return modFile
}
