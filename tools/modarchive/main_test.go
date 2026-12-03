package main

import (
	"archive/zip"
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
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
	_, err := archive(t.Context(), t.TempDir(), "v0.1.0", root)
	unexpected := err == nil || !strings.Contains(err.Error(), "LICENSE")
	if unexpected {
		t.Fatalf("missing license: %v", err)
	}
	writeFixture(t, root, "LICENSE", "license\n")
	writeFixture(t, root, "go.mod", "module example.com/pkg/httpx\n\ngo 1.26.0\n\nreplace example.com/private => ../private\n")
	_, err = archive(t.Context(), t.TempDir(), "v0.1.0", root)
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
			_, err := archive(t.Context(), out, "v0.1.0", root)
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
	_, err := archive(t.Context(), t.TempDir(), "v0.1.0", root)
	if err != nil {
		t.Fatalf("public standards or an excluded nested module blocked the parent archive: %v", err)
	}
	_, err = archive(t.Context(), t.TempDir(), "v0.1.0", filepath.Join(root, "nested"))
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
	_, err := archive(ctx, out, "v0.1.0", root)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
	_, err = os.Stat(filepath.Join(out, "example.com/pkg/httpx/@v/v0.1.0.zip"))
	if !os.IsNotExist(err) {
		t.Fatalf("an unfinished archive remains publishable: %v", err)
	}
}
