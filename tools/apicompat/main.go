// Command apicompat compares the exported API of one Go module in two
// checkouts with golang.org/x/exp/apidiff and prints the changes as JSON.
//
//	apicompat -old DIR -new DIR
//
// Each side loads as its checkout builds it: through the checkout's go.work
// when that workspace uses the module, and with GOWORK=off otherwise. Only
// the packages of the module rooted at DIR count. A nested module's packages
// are that module's API, and a package below an internal directory is no
// importer's outside the tree that holds it.
//
// It exits 0 when every change is compatible, 1 when one is not, and 2 when
// it cannot compare the two.
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"syscall"
	"time"
)

const (
	exitCompatible   = 0
	exitIncompatible = 1
	exitFailed       = 2
)

func main() {
	code := runMain()
	os.Exit(code)
}

func runMain() int {
	oldDir := flag.String("old", "", "the module's directory in the earlier checkout")
	newDir := flag.String("new", "", "the module's directory in the later checkout")
	timeout := flag.Duration("timeout", 10*time.Minute, "how long loading both sides may take, module downloads included")
	flag.Parse()
	if flag.NArg() > 0 {
		fmt.Fprintln(os.Stderr, "usage: apicompat -old DIR -new DIR")
		return exitFailed
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	ctx, cancel := context.WithTimeout(ctx, *timeout)
	defer cancel()
	code := run(ctx, *oldDir, *newDir, os.Stdout, os.Stderr)
	return code
}

func run(ctx context.Context, oldDir, newDir string, stdout, stderr io.Writer) int {
	if oldDir == "" || newDir == "" {
		fmt.Fprintln(stderr, "usage: apicompat -old DIR -new DIR")
		return exitFailed
	}
	report, err := compare(ctx, oldDir, newDir)
	if err != nil {
		fmt.Fprintln(stderr, "apicompat:", err)
		return exitFailed
	}
	encoder := json.NewEncoder(stdout)
	encoder.SetIndent("", "  ")
	err = encoder.Encode(report)
	if err != nil {
		fmt.Fprintln(stderr, "apicompat: writing the report:", err)
		return exitFailed
	}
	if len(report.Incompatible) > 0 {
		return exitIncompatible
	}
	return exitCompatible
}
