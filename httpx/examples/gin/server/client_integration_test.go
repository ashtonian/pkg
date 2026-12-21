//go:build integration

package main

import (
	"context"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func TestExampleClientExecutable(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	binary := filepath.Join(t.TempDir(), "httpx-example-client")
	if runtime.GOOS == "windows" {
		binary += ".exe"
	}
	// go test puts its own GOROOT/bin first on PATH; runtime.GOROOT is empty
	// in a binary built with -trimpath.
	build := exec.CommandContext(ctx, "go", "build", "-race", "-o", binary, "../client")
	buildOutput, err := build.CombinedOutput()
	if err != nil {
		t.Fatalf("building example client: %v\n%s", err, buildOutput)
	}
	srv := httptest.NewServer(newRouter(demoToken, discardLogger))
	defer srv.Close()
	cmd := exec.CommandContext(ctx, binary, "-base-url", srv.URL, "-deadline", "15s")
	cmd.Env = append(os.Environ(), "HTTPX_EXAMPLE_TOKEN="+demoToken)
	output, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("client demonstration: %v\n%s", err, output)
	}
	for _, marker := range []string{"Multiple Resource Types", "gzip decoded: true", "fwd-status=304", "Created:", "Deleted: status 204", "No auth: status 401", "20 concurrent requests completed", "Metrics Summary"} {
		if !strings.Contains(string(output), marker) {
			t.Errorf("client did not demonstrate %q\n%s", marker, output)
		}
	}

	// A status failure must make the command fail, not report zero-value data
	// and a successful completion as the original example did.
	cmd = exec.CommandContext(ctx, binary, "-base-url", srv.URL, "-deadline", "15s")
	cmd.Env = append(os.Environ(), "HTTPX_EXAMPLE_TOKEN=incorrect-demo-token")
	output, err = cmd.CombinedOutput()
	if err == nil || !strings.Contains(string(output), "unexpected HTTP 401") {
		t.Fatalf("wrong-token command must fail clearly: %v\n%s", err, output)
	}
}
