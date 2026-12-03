// Command modarchive writes module directories as a file-based Go module
// proxy using golang.org/x/mod/zip, with the same file-selection rules as the
// go command. Each module uses its release-please manifest version; a 0.0.0
// bootstrap entry uses -initial-version instead.
//
// The output is one tab-separated module path, version and source directory
// per archive, suitable for a fresh-consumer build outside the workspace.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"golang.org/x/mod/modfile"
	"golang.org/x/mod/module"
	"golang.org/x/mod/semver"
)

func main() {
	out := flag.String("out", "", "proxy directory to write")
	manifest := flag.String("manifest", "", "release-please manifest in the repository root")
	initial := flag.String("initial-version", "v0.1.0", "candidate version for a 0.0.0 bootstrap entry")
	flag.Parse()
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	err := run(ctx, *out, *manifest, *initial, flag.Args(), os.Stdout)
	cancel()
	if err != nil {
		fmt.Fprintln(os.Stderr, "modarchive:", err)
		os.Exit(1)
	}
}

func run(ctx context.Context, out, manifest, initial string, dirs []string, index io.Writer) error {
	if out == "" || manifest == "" || len(dirs) == 0 {
		err := errors.New("usage: modarchive -out DIR -manifest FILE MODULE_DIR [MODULE_DIR]")
		return err
	}
	canonical := semver.Canonical(initial)
	if !semver.IsValid(initial) || canonical != initial {
		err := fmt.Errorf("initial version %q is not a canonical semantic version", initial)
		return err
	}
	root, versions, err := readManifest(manifest)
	if err != nil {
		return err
	}
	candidates, err := newCandidates(root, versions, initial, dirs)
	if err != nil {
		return err
	}
	err = archiveAll(ctx, out, candidates, index)
	return err
}

// readManifest is the directory of the release-please manifest at path, which
// its keys are relative to, and the versions it holds.
func readManifest(path string) (string, map[string]string, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return "", nil, err
	}
	data, err := os.ReadFile(abs)
	if err != nil {
		return "", nil, err
	}
	var versions map[string]string
	err = json.Unmarshal(data, &versions)
	if err != nil {
		return "", nil, err
	}
	root := filepath.Dir(abs)
	return root, versions, nil
}

// A candidate is a module directory and the version this run archives it
// at, checked as a published module must be: it carries its own license
// and resolves without replace.
type candidate struct {
	dir   string
	mod   module.Version
	gomod []byte
}

// newCandidates are the modules in dirs at their manifest versions; a 0.0.0
// bootstrap entry takes initial.
func newCandidates(root string, versions map[string]string, initial string, dirs []string) ([]candidate, error) {
	candidates := make([]candidate, 0, len(dirs))
	for _, dir := range dirs {
		abs, version, err := manifestVersion(root, versions, initial, dir)
		if err != nil {
			return nil, err
		}
		c, err := newCandidate(abs, version)
		if err != nil {
			err = fmt.Errorf("%s: %w", abs, err)
			return nil, err
		}
		candidates = append(candidates, c)
	}
	return candidates, nil
}

// manifestVersion is dir's absolute path and the version its manifest entry
// releases it at.
func manifestVersion(root string, versions map[string]string, initial, dir string) (string, string, error) {
	abs, err := filepath.Abs(dir)
	if err != nil {
		return "", "", err
	}
	if strings.ContainsAny(abs, "\t\r\n") {
		err = fmt.Errorf("module directory %q contains a line delimiter", abs)
		return "", "", err
	}
	rel, err := filepath.Rel(root, abs)
	if err != nil {
		return "", "", err
	}
	entry, ok := versions[filepath.ToSlash(rel)]
	if !ok {
		err = fmt.Errorf("%s: no release-please manifest entry", abs)
		return "", "", err
	}
	version := "v" + entry
	if version == "v0.0.0" {
		version = initial
	}
	return abs, version, nil
}

func newCandidate(dir, version string) (candidate, error) {
	gomod, err := os.ReadFile(filepath.Join(dir, "go.mod"))
	if err != nil {
		return candidate{}, err
	}
	f, err := modfile.Parse("go.mod", gomod, nil)
	if err != nil {
		return candidate{}, err
	}
	if f.Module == nil {
		err = errors.New("go.mod declares no module path")
		return candidate{}, err
	}
	if len(f.Replace) != 0 {
		err = errors.New("published module must not contain replace directives")
		return candidate{}, err
	}
	license, err := os.ReadFile(filepath.Join(dir, "LICENSE"))
	if err != nil {
		err = fmt.Errorf("module-local LICENSE: %w", err)
		return candidate{}, err
	}
	trimmed := strings.TrimSpace(string(license))
	if trimmed == "" {
		err = errors.New("module-local LICENSE is empty")
		return candidate{}, err
	}
	mod := module.Version{Path: f.Module.Mod.Path, Version: version}
	err = module.Check(mod.Path, mod.Version)
	if err != nil {
		return candidate{}, err
	}
	canonical := semver.Canonical(version)
	if canonical != version {
		err = fmt.Errorf("version %q is not canonical", version)
		return candidate{}, err
	}
	c := candidate{dir: dir, mod: mod, gomod: gomod}
	return c, nil
}

// archiveAll archives each candidate and writes its line of the index. A
// module's archive leaves out the sums of every candidate (dropArchivedSums).
func archiveAll(ctx context.Context, out string, candidates []candidate, index io.Writer) error {
	archived := make(map[module.Version]bool, len(candidates))
	for _, c := range candidates {
		archived[c.mod] = true
	}
	for _, c := range candidates {
		err := archive(ctx, out, c, archived)
		if err != nil {
			err = fmt.Errorf("%s: %w", c.dir, err)
			return err
		}
		_, err = fmt.Fprintf(index, "%s\t%s\t%s\n", c.mod.Path, c.mod.Version, c.dir)
		if err != nil {
			return err
		}
	}
	return nil
}

// archive writes <escaped module>/@v/{list,version.info,version.mod,version.zip}
// for c. archived are the modules this run archives, c among them, at the
// versions it archives them at.
func archive(ctx context.Context, out string, c candidate, archived map[module.Version]bool) error {
	escaped, err := module.EscapePath(c.mod.Path)
	if err != nil {
		return err
	}
	vdir := filepath.Join(out, filepath.FromSlash(escaped), "@v")
	err = os.MkdirAll(vdir, 0o755)
	if err != nil {
		return err
	}
	version := c.mod.Version
	zipPath := filepath.Join(vdir, version+".zip")
	zf, err := os.Create(zipPath)
	if err != nil {
		return err
	}
	// A failed archive is removed, never left for a consumer to download.
	err = createWorkingTreeArchive(ctx, zf, c.mod, c.dir)
	if err != nil {
		err = errors.Join(err, zf.Close(), os.Remove(zipPath))
		return err
	}
	err = zf.Close()
	if err != nil {
		err = errors.Join(err, os.Remove(zipPath))
		return err
	}
	err = dropArchivedSums(zipPath, c.mod, archived)
	if err != nil {
		err = errors.Join(err, os.Remove(zipPath))
		return err
	}
	err = checkPublicArchive(zipPath, c.mod.Path+"@"+version+"/")
	if err != nil {
		err = errors.Join(err, os.Remove(zipPath))
		return err
	}
	err = os.WriteFile(filepath.Join(vdir, version+".mod"), c.gomod, 0o644)
	if err != nil {
		return err
	}
	info, err := json.Marshal(struct {
		Version string
		Time    time.Time
	}{version, time.Now().UTC()})
	if err != nil {
		return err
	}
	err = os.WriteFile(filepath.Join(vdir, version+".info"), info, 0o644)
	if err != nil {
		return err
	}
	err = os.WriteFile(filepath.Join(vdir, "list"), []byte(version+"\n"), 0o644)
	return err
}
