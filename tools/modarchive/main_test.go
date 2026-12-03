package main

import (
	"archive/zip"
	"bytes"
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/mod/module"
)

func writeFixture(t *testing.T, root, name, content string) {
	t.Helper()
	path := filepath.Join(root, filepath.FromSlash(name))
	err := os.MkdirAll(filepath.Dir(path), 0o755)
	if err != nil {
		t.Fatal(err)
	}
	err = os.WriteFile(path, []byte(content), 0o644)
	if err != nil {
		t.Fatal(err)
	}
}

// archiveAlone archives dir at version as the one module of its run.
func archiveAlone(ctx context.Context, out, version, dir string) error {
	c, err := newCandidate(dir, version)
	if err != nil {
		return err
	}
	err = archive(ctx, out, c, map[module.Version]bool{c.mod: true})
	return err
}

func TestArchivesUseModuleBoundariesAndManifestVersions(t *testing.T) {
	root := t.TempDir()
	writeFixture(t, root, ".release-please-manifest.json", `{"httpx":"0.0.0","httpx/codec/proto":"0.2.3"}`)
	writeFixture(t, root, "httpx/go.mod", "module example.com/pkg/httpx\n\ngo 1.26.0\n")
	writeFixture(t, root, "httpx/LICENSE", "parent license\n")
	writeFixture(t, root, "httpx/client.go", "package httpx\n")
	writeFixture(t, root, "httpx/codec/proto/go.mod", "module example.com/pkg/httpx/codec/proto\n\ngo 1.26.0\n")
	writeFixture(t, root, "httpx/codec/proto/LICENSE", "optional license\n")
	writeFixture(t, root, "httpx/codec/proto/codec.go", "package proto\n")
	proxy := t.TempDir()
	var index bytes.Buffer
	runErr := run(t.Context(), proxy, filepath.Join(root, ".release-please-manifest.json"), "v0.1.0",
		[]string{filepath.Join(root, "httpx"), filepath.Join(root, "httpx/codec/proto")}, &index)
	if runErr != nil {
		t.Fatal(runErr)
	}
	unexpected := !strings.Contains(index.String(), "example.com/pkg/httpx\tv0.1.0\t") ||
		!strings.Contains(index.String(), "example.com/pkg/httpx/codec/proto\tv0.2.3\t")
	if unexpected {
		t.Fatalf("wrong consumer index: %s", index.String())
	}
	for _, tc := range []struct{ path, version string }{
		{"example.com/pkg/httpx", "v0.1.0"},
		{"example.com/pkg/httpx/codec/proto", "v0.2.3"},
	} {
		z, err := zip.OpenReader(filepath.Join(proxy, tc.path, "@v", tc.version+".zip"))
		if err != nil {
			t.Fatal(err)
		}
		prefix := tc.path + "@" + tc.version + "/"
		licensed := false
		for _, f := range z.File {
			licensed = licensed || f.Name == prefix+"LICENSE"
			if tc.path == "example.com/pkg/httpx" && strings.HasPrefix(f.Name, prefix+"codec/proto/") {
				t.Errorf("parent archive includes nested module: %s", f.Name)
			}
		}
		err = z.Close()
		if err != nil {
			t.Fatal(err)
		}
		if !licensed {
			t.Errorf("%s archive has no LICENSE", tc.path)
		}
	}
}

func TestArchiveRejectsMissingLicenseAndLocalReplacements(t *testing.T) {
	root := t.TempDir()
	writeFixture(t, root, "go.mod", "module example.com/pkg/httpx\n\ngo 1.26.0\n")
	err := archiveAlone(t.Context(), t.TempDir(), "v0.1.0", root)
	unexpected := err == nil || !strings.Contains(err.Error(), "LICENSE")
	if unexpected {
		t.Fatalf("missing license: %v", err)
	}
	writeFixture(t, root, "LICENSE", "license\n")
	writeFixture(t, root, "go.mod", "module example.com/pkg/httpx\n\ngo 1.26.0\n\nreplace example.com/private => ../private\n")
	err = archiveAlone(t.Context(), t.TempDir(), "v0.1.0", root)
	unexpected = err == nil || !strings.Contains(err.Error(), "replace")
	if unexpected {
		t.Fatalf("local replacement: %v", err)
	}
}

func TestArchiveRejectsInternalPlanningArtifacts(t *testing.T) {
	for _, tc := range []struct{ name, content string }{
		{"docs/spec/.llm/reports/review.md", "Internal review notes.\n"},
		{".llm/review.md", "Internal review notes.\n"},
		{"_review/probe.go", "package review\n"},
		{"docs/plans/client.md", "Internal implementation plan.\n"},
		{"docs/reports/readiness.md", "Internal release assessment.\n"},
		{"docs/audits/client.md", "Internal audit findings.\n"},
		{"docs/reviews/client.md", "Internal review findings.\n"},
		{"docs/adoption/client.md", "Private consumer evidence.\n"},
		{"docs/final-review.md", "Internal final review.\n"},
		{"docs/implementation-plan.md", "Internal implementation plan.\n"},
		{"docs/promotion/checklist.md", "Internal promotion checklist.\n"},
		{"AUDIT.md", "Internal audit findings.\n"},
		{"docs/rfcs/rfc-0001-client.md", "Internal design decision.\n"},
		{"client.go", "package httpx\n// Follows RFC-0001.\n"},
		{"README.md", "See internal RFC-0002.\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			writeFixture(t, root, "go.mod", "module example.com/pkg/httpx\n\ngo 1.26.0\n")
			writeFixture(t, root, "LICENSE", "license\n")
			writeFixture(t, root, tc.name, tc.content)
			out := t.TempDir()
			err := archiveAlone(t.Context(), out, "v0.1.0", root)
			unexpected := err == nil || !strings.Contains(err.Error(), "internal")
			if unexpected {
				t.Fatalf("internal artifact was not rejected: %v", err)
			}
			_, err = os.Stat(filepath.Join(out, "example.com/pkg/httpx/@v/v0.1.0.zip"))
			if !os.IsNotExist(err) {
				t.Fatalf("rejected archive remains publishable: %v", err)
			}
		})
	}
}

func TestArchiveAllowsHTTPStandardsAndRespectsNestedModules(t *testing.T) {
	root := t.TempDir()
	writeFixture(t, root, "go.mod", "module example.com/pkg/httpx\n\ngo 1.26.0\n")
	writeFixture(t, root, "LICENSE", "license\n")
	writeFixture(t, root, "client.go", "package httpx\n// Implements HTTP semantics from RFC 9110 and RFC 9111.\n")
	writeFixture(t, root, "docs/rfcs/rfc-9110.md", "HTTP Semantics: RFC-9110; HTTP Caching: RFC 9111.\n")
	writeFixture(t, root, "docs/status-reports.md", "Report HTTP response status and duration.\n")
	writeFixture(t, root, "nested/go.mod", "module example.com/pkg/httpx/nested\n\ngo 1.26.0\n")
	writeFixture(t, root, "nested/LICENSE", "license\n")
	writeFixture(t, root, "nested/docs/reports/review.md", "Internal review.\n")
	err := archiveAlone(t.Context(), t.TempDir(), "v0.1.0", root)
	if err != nil {
		t.Fatalf("public standards or an excluded nested module blocked the parent archive: %v", err)
	}
	err = archiveAlone(t.Context(), t.TempDir(), "v0.1.0", filepath.Join(root, "nested"))
	unexpected := err == nil || !strings.Contains(err.Error(), "internal")
	if unexpected {
		t.Fatalf("nested module's own archive did not reject its internal report: %v", err)
	}
}

func TestArchiveRemovesAnArchiveItCouldNotFinish(t *testing.T) {
	root := t.TempDir()
	writeFixture(t, root, "go.mod", "module example.com/pkg/httpx\n\ngo 1.26.0\n")
	writeFixture(t, root, "LICENSE", "license\n")
	writeFixture(t, root, "client.go", "package httpx\n")
	ctx, cancel := context.WithCancel(t.Context())
	cancel() // stops the archive at its first git command
	out := t.TempDir()
	err := archiveAlone(ctx, out, "v0.1.0", root)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
	_, err = os.Stat(filepath.Join(out, "example.com/pkg/httpx/@v/v0.1.0.zip"))
	if !os.IsNotExist(err) {
		t.Fatalf("an unfinished archive remains publishable: %v", err)
	}
}

// Modules that release together are archived at the version release-please
// last published, whose contents the working tree has since changed, so a
// sum another of them records for that version would refuse the candidate.
func TestArchiveLeavesOutSumsOfTheModulesArchivedBesideIt(t *testing.T) {
	root := t.TempDir()
	writeFixture(t, root, ".release-please-manifest.json", `{"a":"0.4.0","b":"0.4.0","c":"0.4.0"}`)
	for _, name := range []string{"a", "b", "c"} {
		writeFixture(t, root, name+"/go.mod", "module example.com/pkg/"+name+"\n\ngo 1.26.0\n")
		writeFixture(t, root, name+"/LICENSE", "license\n")
		writeFixture(t, root, name+"/"+name+".go", "package "+name+"\n")
	}
	const (
		other    = "example.com/other v1.0.0 h1:AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA=\nexample.com/other v1.0.0/go.mod h1:BBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBB=\n"
		previous = "example.com/pkg/a v0.3.0 h1:CCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCC=\nexample.com/pkg/a v0.3.0/go.mod h1:DDDDDDDDDDDDDDDDDDDDDDDDDDDDDDDDDDDDDDDDDDD=\n"
		released = "example.com/pkg/a v0.4.0 h1:EEEEEEEEEEEEEEEEEEEEEEEEEEEEEEEEEEEEEEEEEEE=\nexample.com/pkg/a v0.4.0/go.mod h1:FFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFF=\n"
		// c is published at 0.4.0 too, but this run does not archive it.
		unarchived = "example.com/pkg/c v0.4.0 h1:GGGGGGGGGGGGGGGGGGGGGGGGGGGGGGGGGGGGGGGGGGG=\nexample.com/pkg/c v0.4.0/go.mod h1:HHHHHHHHHHHHHHHHHHHHHHHHHHHHHHHHHHHHHHHHHHH=\n"
	)
	writeFixture(t, root, "b/go.sum", other+previous+released+unarchived)
	writeFixture(t, root, "a/go.sum", other+unarchived)
	proxy := t.TempDir()
	var index bytes.Buffer
	err := run(t.Context(), proxy, filepath.Join(root, ".release-please-manifest.json"), "v0.1.0",
		[]string{filepath.Join(root, "a"), filepath.Join(root, "b")}, &index)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ module, want string }{
		{module: "example.com/pkg/b", want: other + previous + unarchived},
		{module: "example.com/pkg/a", want: other + unarchived},
	} {
		got := archivedFile(t, proxy, tc.module, "v0.4.0", "go.sum")
		if got != tc.want {
			t.Errorf("%s go.sum:\n%s\nwant:\n%s", tc.module, got, tc.want)
		}
	}
}

// archivedFile is the content of name in the archive of module at version
// under proxy.
func archivedFile(t *testing.T, proxy, module, version, name string) string {
	t.Helper()
	z, err := zip.OpenReader(filepath.Join(proxy, module, "@v", version+".zip"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		closeErr := z.Close()
		if closeErr != nil {
			t.Error(closeErr)
		}
	}()
	data, err := fs.ReadFile(z, module+"@"+version+"/"+name)
	if err != nil {
		t.Fatal(err)
	}
	content := string(data)
	return content
}
