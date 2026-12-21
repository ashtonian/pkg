package proto_test

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"time"

	"google.golang.org/protobuf/types/known/wrapperspb"

	"github.com/ashtonian/pkg/httpx"
	"github.com/ashtonian/pkg/httpx/codec/proto"
)

// greeter answers a protobuf StringValue with a greeting in the same type.
func greeter(w http.ResponseWriter, r *http.Request) {
	data, err := httpx.ReadAtMost(r.Body, 1<<20)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	in := new(wrapperspb.StringValue)
	err = proto.Codec.Decode(data, in)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	out, err := proto.Codec.Encode(wrapperspb.String("hello, " + in.GetValue()))
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", proto.Codec.ContentType())
	_, err = w.Write(out)
	if err != nil {
		return
	}
}

// EncodeRequest sends a message as protobuf, and Do decodes the reply into the
// message pointer its type parameter names. Selecting proto.Codec makes any
// other media type fail instead of decoding as JSON.
func Example() {
	server := httptest.NewServer(http.HandlerFunc(greeter))
	defer server.Close()
	client := server.Client()
	endpoint := server.URL

	run := func(ctx context.Context) error {
		// import "github.com/ashtonian/pkg/httpx/codec/proto"
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, nil)
		if err != nil {
			return err
		}
		err = httpx.EncodeRequest(req, proto.Codec, wrapperspb.String("Ada"))
		if err != nil {
			return err
		}
		reply, resp, err := httpx.Do[*wrapperspb.StringValue](client, req, httpx.WithResponseCodecs(proto.Codec))
		if resp != nil {
			defer func() { _ = resp.Body.Close() }() // Also on a decoding error.
		}
		if err != nil {
			return err
		}
		if resp.StatusCode != http.StatusOK {
			err = fmt.Errorf("greeting: HTTP %d", resp.StatusCode)
			return err
		}
		fmt.Println(reply.GetValue())
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	err := run(ctx)
	if err != nil {
		fmt.Println(err)
	}
	// Output: hello, Ada
}

// With proto.Codec selected, a 200 JSON answer such as an error page fails
// with ErrNoCodec instead of decoding into the message.
func Example_rejectOtherMediaTypes() {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprint(w, `{"value":"from a JSON page"}`)
	}))
	defer server.Close()
	client := server.Client()
	endpoint := server.URL

	run := func(ctx context.Context) error {
		reply, resp, err := httpx.Get[*wrapperspb.StringValue](ctx, client, endpoint,
			httpx.WithResponseCodecs(proto.Codec))
		if resp != nil {
			defer func() { _ = resp.Body.Close() }()
		}
		if errors.Is(err, httpx.ErrNoCodec) {
			err = fmt.Errorf("getting greeting: %s is not protobuf: %w", resp.Header.Get("Content-Type"), err)
			return err
		}
		if err != nil {
			return err
		}
		fmt.Println(reply.GetValue())
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	err := run(ctx)
	fmt.Println("refused:", errors.Is(err, httpx.ErrNoCodec))
	// Output: refused: true
}

// DecodeResponse decodes a response you received with client.Do into a nil
// message pointer, which the codec allocates.
func Example_decodeResponse() {
	server := httptest.NewServer(http.HandlerFunc(greeter))
	defer server.Close()
	client := server.Client()
	endpoint := server.URL

	run := func(ctx context.Context) error {
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, nil)
		if err != nil {
			return err
		}
		err = httpx.EncodeRequest(req, proto.Codec, wrapperspb.String("Grace"))
		if err != nil {
			return err
		}
		resp, err := client.Do(req)
		if err != nil {
			return err
		}
		defer func() { _ = resp.Body.Close() }()
		if resp.StatusCode != http.StatusOK {
			err = fmt.Errorf("greeting: HTTP %d", resp.StatusCode)
			return err
		}
		var reply *wrapperspb.StringValue
		err = httpx.DecodeResponse(resp, proto.Codec, &reply, httpx.WithMaxResponseBytes(1<<20))
		if err != nil {
			return err
		}
		fmt.Println(reply.GetValue())
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	err := run(ctx)
	if err != nil {
		fmt.Println(err)
	}
	// Output: hello, Grace
}
