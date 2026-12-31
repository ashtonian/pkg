package transport_test

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"time"

	"github.com/ashtonian/pkg/httpx/transport"
)

// The policy checks the resolved address at dial time and refuses a
// loopback destination.
func ExampleNewEgressPolicy() {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	defer server.Close()
	endpoint := server.URL

	run := func(ctx context.Context) error {
		policy := transport.NewEgressPolicy()
		base, err := transport.New(transport.WithEgressPolicy(policy))
		if err != nil {
			return err
		}
		client := &http.Client{Transport: base, Timeout: 10 * time.Second}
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
	fmt.Println(errors.Is(err, transport.ErrDestinationRefused))
	// Output: true
}

func ExampleWithEgressProxy() {
	run := func(ctx context.Context) error {
		policy := transport.NewEgressPolicy()
		proxy, err := url.Parse("http://agent:secret@proxy.example.com:3128")
		if err != nil {
			return err
		}
		base, err := transport.New(transport.WithEgressPolicy(policy), transport.WithEgressProxy(proxy))
		if err != nil {
			return err
		}
		client := &http.Client{Transport: base, Timeout: 10 * time.Second}
		defer client.CloseIdleConnections()

		req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://127.0.0.1/", nil)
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
	fmt.Println(errors.Is(err, transport.ErrDestinationRefused))
	// Output: true
}
