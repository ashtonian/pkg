package logging_test

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"time"

	"github.com/ashtonian/pkg/httpx"
	"github.com/ashtonian/pkg/httpx/logging"
)

// pathHook logs the path of each request as the logging transport reports it.
type pathHook struct{}

func (pathHook) LogRequest(req *http.Request) {
	fmt.Println("logged", req.URL.Path)
}

func (pathHook) LogResponse(*http.Request, *http.Response, time.Duration, error) {}

// The slog hook writes one entry for each response to the logger it is given.
func ExampleNewSlogHook() {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = fmt.Fprint(w, "ok")
	}))
	defer server.Close()
	endpoint := server.URL
	// An application passes its own logger. This one leaves out what differs
	// from run to run, so the entry can be shown.
	repeatable := func(_ []string, attr slog.Attr) slog.Attr {
		switch attr.Key {
		case slog.TimeKey, "url", "duration":
			return slog.Attr{}
		}
		return attr
	}
	handler := slog.NewTextHandler(os.Stdout, &slog.HandlerOptions{ReplaceAttr: repeatable})
	logger := slog.New(handler)

	run := func(ctx context.Context) error {
		client, err := httpx.NewClient(
			httpx.WithLogging(logging.NewSlogHook(logger)),
		)
		if err != nil {
			return err
		}
		defer client.CloseIdleConnections()

		req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
		if err != nil {
			return err
		}
		resp, err := client.Do(req)
		if err != nil {
			return err
		}
		err = resp.Body.Close()
		return err
	}
	err := run(context.Background())
	if err != nil {
		fmt.Println(err)
	}
	// Output: level=INFO msg="outbound http response" method=GET status=200
}

// The redactor rewrites the URL the hook sees; the request keeps its path.
func ExampleWithURLRedactor() {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Println("served", r.URL.Path)
	}))
	defer server.Close()
	base := http.DefaultTransport
	hook := pathHook{}
	endpoint := server.URL + "/users/42/keys"

	run := func(ctx context.Context) error {
		transport, err := logging.New(base, hook,
			logging.WithURLRedactor(func(u url.URL) (url.URL, error) {
				u.Path = "/private-endpoint"
				return u, nil
			}),
		)
		if err != nil {
			return err
		}
		client := &http.Client{Transport: transport, Timeout: 10 * time.Second}
		defer client.CloseIdleConnections()

		req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
		if err != nil {
			return err
		}
		resp, err := client.Do(req)
		if err != nil {
			return err
		}
		err = resp.Body.Close()
		return err
	}
	err := run(context.Background())
	if err != nil {
		fmt.Println(err)
	}
	// Output:
	// logged /private-endpoint
	// served /users/42/keys
}
