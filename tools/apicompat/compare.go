package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"

	"golang.org/x/exp/apidiff"
	"golang.org/x/mod/modfile"
	"golang.org/x/tools/go/packages"
)

// Report is what apicompat prints.
type Report struct {
	Old Side `json:"old"`
	New Side `json:"new"`
	// Incompatible and Compatible are apidiff's messages. Each names its
	// package relative to the module ("./filter.Document.Root: removed"),
	// or by import path for a package added or removed.
	Incompatible []string `json:"incompatible"`
	Compatible   []string `json:"compatible"`
}

// Side is one checkout's module, as loaded.
type Side struct {
	Module string `json:"module"`
	Dir    string `json:"dir"`
	// Workspace is the go.work the module loaded through, or "" when it
	// loaded with GOWORK=off.
	Workspace string `json:"workspace"`
	// Packages are the import paths compared, sorted.
	Packages []string `json:"packages"`
}

func compare(ctx context.Context, oldDir, newDir string) (Report, error) {
	oldModule, oldSide, err := load(ctx, oldDir)
	if err != nil {
		return Report{}, err
	}
	newModule, newSide, err := load(ctx, newDir)
	if err != nil {
		return Report{}, err
	}
	changes := apidiff.ModuleChanges(oldModule, newModule)
	report := Report{Old: oldSide, New: newSide, Incompatible: []string{}, Compatible: []string{}}
	for _, change := range changes.Changes {
		if change.Compatible {
			report.Compatible = append(report.Compatible, change.Message)
			continue
		}
		report.Incompatible = append(report.Incompatible, change.Message)
	}
	return report, nil
}

// load type-checks the packages of the module rooted at dir.
func load(ctx context.Context, dir string) (*apidiff.Module, Side, error) {
	root, err := canonical(dir)
	if err != nil {
		err = fmt.Errorf("loading the module in %s: %w", dir, err)
		return nil, Side{}, err
	}
	goMod, err := os.ReadFile(filepath.Join(root, "go.mod"))
	if err != nil {
		err = fmt.Errorf("loading the module in %s: %w", root, err)
		return nil, Side{}, err
	}
	modulePath := modfile.ModulePath(goMod)
	if modulePath == "" {
		err = fmt.Errorf("loading the module in %s: its go.mod names no module", root)
		return nil, Side{}, err
	}
	// A GOWORK the caller set would name one checkout's workspace for both.
	env := slices.DeleteFunc(os.Environ(), func(entry string) bool {
		return strings.HasPrefix(entry, "GOWORK=")
	})
	workspace, err := workspaceOf(ctx, root, env)
	if err != nil {
		err = fmt.Errorf("loading %s in %s: %w", modulePath, root, err)
		return nil, Side{}, err
	}
	if workspace == "" {
		env = append(env, "GOWORK=off")
	}
	config := &packages.Config{
		Context: ctx,
		Dir:     root,
		Env:     env,
		Mode:    packages.NeedName | packages.NeedTypes | packages.NeedModule,
	}
	// A directory pattern stops at a nested go.mod, so it lists this
	// module's packages alone in either mode.
	loaded, err := packages.Load(config, "./...")
	if err != nil {
		err = fmt.Errorf("loading %s in %s: %w", modulePath, root, err)
		return nil, Side{}, err
	}
	module := &apidiff.Module{Path: modulePath}
	side := Side{Module: modulePath, Dir: root, Workspace: workspace, Packages: []string{}}
	var errs []error
	for _, pkg := range loaded {
		if pkg.Module == nil || pkg.Module.Path != modulePath || isInternal(pkg.PkgPath) {
			continue
		}
		for _, pkgErr := range pkg.Errors {
			errs = append(errs, fmt.Errorf("%s: %s", pkg.PkgPath, pkgErr.Error()))
		}
		if len(pkg.Errors) > 0 {
			continue
		}
		module.Packages = append(module.Packages, pkg.Types)
		side.Packages = append(side.Packages, pkg.PkgPath)
	}
	if len(errs) > 0 {
		err = fmt.Errorf("loading %s in %s: %w", modulePath, root, errors.Join(errs...))
		return nil, Side{}, err
	}
	slices.Sort(side.Packages)
	return module, side, nil
}

// workspaceOf returns the go.work the go command finds above root when that
// workspace uses the module at root, and "" otherwise: a checkout keeps
// some modules out of its workspace, and those build alone.
func workspaceOf(ctx context.Context, root string, env []string) (string, error) {
	command := exec.CommandContext(ctx, "go", "env", "GOWORK")
	command.Dir = root
	command.Env = env
	out, err := command.Output()
	if err != nil {
		err = fmt.Errorf("go env GOWORK: %w%s", err, stderrOf(err))
		return "", err
	}
	path := strings.TrimSpace(string(out))
	if path == "" || path == "off" {
		return "", nil
	}
	data, err := os.ReadFile(path)
	if err != nil {
		err = fmt.Errorf("reading the workspace: %w", err)
		return "", err
	}
	work, err := modfile.ParseWork(path, data, nil)
	if err != nil {
		err = fmt.Errorf("reading the workspace: %w", err)
		return "", err
	}
	for _, use := range work.Use {
		used := use.Path
		if !filepath.IsAbs(used) {
			used = filepath.Join(filepath.Dir(path), used)
		}
		// The go command refuses a workspace whose use names a missing
		// directory; that one is not root either way.
		usedRoot, err := canonical(used)
		if err != nil {
			continue
		}
		if usedRoot == root {
			return path, nil
		}
	}
	return "", nil
}

// canonical resolves dir to the absolute, symlink-free path the go command
// reports a module's directory by.
func canonical(dir string) (string, error) {
	abs, err := filepath.Abs(dir)
	if err != nil {
		return "", err
	}
	resolved, err := filepath.EvalSymlinks(abs)
	if err != nil {
		return "", err
	}
	return resolved, nil
}

// isInternal reports a package only the tree above its internal directory
// may import. That holds by import path across module boundaries, so a
// module whose own path has an internal element exports nothing.
func isInternal(pkgPath string) bool {
	elements := strings.Split(pkgPath, "/")
	internal := slices.Contains(elements, "internal")
	return internal
}

func stderrOf(err error) string {
	var exitErr *exec.ExitError
	if !errors.As(err, &exitErr) || len(exitErr.Stderr) == 0 {
		return ""
	}
	detail := ": " + strings.TrimSpace(string(exitErr.Stderr))
	return detail
}
