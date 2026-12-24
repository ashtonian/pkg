package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"

	"github.com/ashtonian/pkg/httpx"
)

// page is the part of the reply the program prints. httpbin answers with
// the URL it was asked for.
type page struct {
	URL string `json:"url"`
}

func main() {
	err := run(context.Background(), os.Getenv("API_URL"), os.Stdout)
	if err != nil {
		slog.Error("request", "error", err)
		os.Exit(1)
	}
}

func run(ctx context.Context, endpoint string, out io.Writer) (err error) {
	if endpoint == "" {
		endpoint = "https://httpbin.org/etag/httpx-demo"
	}
	// Compression, safe retries and timeouts, plus an opt-in cache whose
	// background work the Lifecycle stops.
	var background httpx.Lifecycle
	defer func() { err = errors.Join(err, background.Close()) }()
	client, err := httpx.NewStandard(httpx.WithCache(nil), httpx.WithLifecycle(&background))
	if err != nil {
		return err
	}

	for range 2 { // The server's cache headers decide: fresh hit or revalidation.
		var got page
		var resp *http.Response
		// A status outside 2xx is an error; the body is decoded and closed.
		got, resp, err = httpx.Get[page](ctx, client, endpoint)
		if err != nil {
			return err
		}
		_, err = fmt.Fprintf(out, "HTTP %d; %s\n%s\n", resp.StatusCode, resp.Header.Get("Cache-Status"), got.URL)
		if err != nil {
			return err
		}
	}
	return nil
}
