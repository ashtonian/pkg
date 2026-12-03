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
	manifest, err := filepath.Abs(manifest)
	if err != nil {
		return err
	}
	data, err := os.ReadFile(manifest)
	if err != nil {
		return err
	}
	var versions map[string]string
	err = json.Unmarshal(data, &versions)
	if err != nil {
		return err
	}
	for _, dir := range dirs {
		dir, err := filepath.Abs(dir)
		if err != nil {
			return err
		}
		if strings.ContainsAny(dir, "\t\r\n") {
			err = fmt.Errorf("module directory %q contains a line delimiter", dir)
			return err
		}
		rel, err := filepath.Rel(filepath.Dir(manifest), dir)
		if err != nil {
			return err
		}
		version, ok := versions[filepath.ToSlash(rel)]
		if !ok {
			err = fmt.Errorf("%s: no release-please manifest entry", dir)
			return err
		}
		version = "v" + version
		if version == "v0.0.0" {
			version = initial
		}
		path, err := archive(ctx, out, version, dir)
		if err != nil {
			err = fmt.Errorf("%s: %w", dir, err)
			return err
		}
		_, err = fmt.Fprintf(index, "%s\t%s\t%s\n", path, version, dir)
		if err != nil {
			return err
		}
	}
	return nil
}

// archive writes <escaped module>/@v/{list,version.info,version.mod,version.zip}.
// Published modules must carry their own license and resolve without replace.
func archive(ctx context.Context, out, version, dir string) (string, error) {
	gomod, err := os.ReadFile(filepath.Join(dir, "go.mod"))
	if err != nil {
		return "", err
	}
	f, err := modfile.Parse("go.mod", gomod, nil)
	if err != nil {
		return "", err
	}
	if f.Module == nil {
		err = errors.New("go.mod declares no module path")
		return "", err
	}
	if len(f.Replace) != 0 {
		err = errors.New("published module must not contain replace directives")
		return "", err
	}
	license, err := os.ReadFile(filepath.Join(dir, "LICENSE"))
	if err != nil {
		err = fmt.Errorf("module-local LICENSE: %w", err)
		return "", err
	}
	trimmed := strings.TrimSpace(string(license))
	if trimmed == "" {
		err = errors.New("module-local LICENSE is empty")
		return "", err
	}
	path := f.Module.Mod.Path
	err = module.Check(path, version)
	if err != nil {
		return "", err
	}
	canonical := semver.Canonical(version)
	if canonical != version {
		err = fmt.Errorf("version %q is not canonical", version)
		return "", err
	}
	escaped, err := module.EscapePath(path)
	if err != nil {
		return "", err
	}
	vdir := filepath.Join(out, filepath.FromSlash(escaped), "@v")
	err = os.MkdirAll(vdir, 0o755)
	if err != nil {
		return "", err
	}
	zipPath := filepath.Join(vdir, version+".zip")
	zf, err := os.Create(zipPath)
	if err != nil {
		return "", err
	}
	// A failed archive is removed, never left for a consumer to download.
	err = createWorkingTreeArchive(ctx, zf, module.Version{Path: path, Version: version}, dir)
	if err != nil {
		err = errors.Join(err, zf.Close(), os.Remove(zipPath))
		return "", err
	}
	err = zf.Close()
	if err != nil {
		err = errors.Join(err, os.Remove(zipPath))
		return "", err
	}
	err = checkPublicArchive(zipPath, path+"@"+version+"/")
	if err != nil {
		err = errors.Join(err, os.Remove(zipPath))
		return "", err
	}
	err = os.WriteFile(filepath.Join(vdir, version+".mod"), gomod, 0o644)
	if err != nil {
		return "", err
	}
	info, err := json.Marshal(struct {
		Version string
		Time    time.Time
	}{version, time.Now().UTC()})
	if err != nil {
		return "", err
	}
	err = os.WriteFile(filepath.Join(vdir, version+".info"), info, 0o644)
	if err != nil {
		return "", err
	}
	err = os.WriteFile(filepath.Join(vdir, "list"), []byte(version+"\n"), 0o644)
	if err != nil {
		return "", err
	}
	return path, nil
}
