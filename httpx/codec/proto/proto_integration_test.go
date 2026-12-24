//go:build integration

package proto_test

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ashtonian/pkg/httpx"
	"github.com/ashtonian/pkg/httpx/codec/proto"
	wire "google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/wrapperspb"
)

func TestProtocolBuffersHTTPInteroperability(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		contentType := r.Header.Get("Content-Type")
		if contentType != httpx.ContentTypeProtobuf {
			t.Error("request content type is not protobuf")
		}
		body, err := httpx.ReadAtMost(r.Body, 1<<20)
		if err != nil {
			t.Error(err)
			http.Error(w, "read request", 400)
			return
		}
		var input wrapperspb.StringValue
		err = wire.Unmarshal(body, &input)
		if err != nil {
			t.Error(err)
			http.Error(w, "decode request", 400)
			return
		}
		s := input.GetValue()
		if s != "Ada" {
			t.Errorf("wire request = %q", input.GetValue())
		}
		output, err := wire.Marshal(wrapperspb.String("hello, " + input.GetValue()))
		if err != nil {
			t.Error(err)
			http.Error(w, "encode response", 500)
			return
		}
		w.Header().Set("Content-Type", httpx.ContentTypeProtobuf)
		_, err = w.Write(output)
		if err != nil {
			t.Error(err)
		}
	}))
	defer srv.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, srv.URL, nil)
	if err != nil {
		t.Fatal(err)
	}
	err = httpx.EncodeRequest(req, proto.Codec, wrapperspb.String("Ada"))
	if err != nil {
		t.Fatal(err)
	}
	got, resp, err := httpx.Do[*wrapperspb.StringValue](srv.Client(), req, httpx.WithResponseCodecs(proto.Codec))
	if resp != nil {
		defer resp.Body.Close()
	}
	if err != nil {
		t.Fatal(err)
	}
	unexpected := resp.StatusCode != 200 || got.GetValue() != "hello, Ada"
	if unexpected {
		t.Fatalf("status=%d message=%v", resp.StatusCode, got)
	}
}

// An origin that serves protobuf whenever a request accepts it. A request
// accepts protobuf only when its call selects the codec, so a consumer of
// plain DTOs and one of messages share a client, concurrently.
func TestEndpointsSelectTheirResponseCodecs(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		accept := r.Header.Get("Accept")
		if strings.Contains(accept, httpx.ContentTypeProtobuf) {
			output, err := wire.Marshal(wrapperspb.String("item"))
			if err != nil {
				t.Error(err)
				return
			}
			w.Header().Set("Content-Type", httpx.ContentTypeProtobuf)
			_, _ = w.Write(output)
			return
		}
		w.Header().Set("Content-Type", httpx.ContentTypeJSON)
		_, _ = w.Write([]byte(`{"name":"item"}`))
	}))
	defer srv.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	type item struct {
		Name string `json:"name"`
	}

	plain, resp, err := httpx.Get[item](ctx, srv.Client(), srv.URL)
	closeErr := closeBody(resp)
	if closeErr != nil {
		t.Fatal(closeErr)
	}
	if err != nil || plain.Name != "item" {
		t.Fatalf("a call that selects no codec was sent protobuf: %+v, %v", plain, err)
	}

	jsonOnly := httpx.WithResponseCodecs(httpx.JSON)
	protobufOnly := httpx.WithResponseCodecs(proto.Codec)
	var wg sync.WaitGroup
	errs := make(chan error, 40)
	for range 20 {
		wg.Go(func() {
			v, resp, err := httpx.Get[item](ctx, srv.Client(), srv.URL, jsonOnly)
			if err == nil && v.Name != "item" {
				err = fmt.Errorf("DTO %+v", v)
			}
			errs <- errors.Join(err, closeBody(resp))
		})
		wg.Go(func() {
			msg, resp, err := httpx.Get[*wrapperspb.StringValue](ctx, srv.Client(), srv.URL, protobufOnly)
			matched := err == nil && msg.GetValue() != "item"
			if matched {
				err = fmt.Errorf("message %v", msg)
			}
			errs <- errors.Join(err, closeBody(resp))
		})
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
}

// closeBody closes the body of a response a typed helper returned, which it
// returns alongside a decode error too.
func closeBody(resp *http.Response) error {
	if resp == nil {
		return nil
	}
	err := resp.Body.Close()
	return err
}

// A protobuf endpoint that selects proto.Codec refuses an answer in another
// media type, which it would otherwise decode as JSON without an error; a
// plain Go type decoded with proto.Codec gets the codec's not-a-message error.
func TestProtobufEndpointsSelectTheCodec(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/protobuf" {
			output, err := wire.Marshal(wrapperspb.String("item"))
			if err != nil {
				t.Error(err)
				return
			}
			w.Header().Set("Content-Type", httpx.ContentTypeProtobuf)
			_, _ = w.Write(output)
			return
		}
		w.Header().Set("Content-Type", httpx.ContentTypeJSON)
		_, _ = w.Write([]byte(`{"error":"maintenance"}`))
	}))
	defer srv.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	msg, resp, err := httpx.Get[*wrapperspb.StringValue](ctx, srv.Client(), srv.URL+"/json")
	closeErr := closeBody(resp)
	if closeErr != nil {
		t.Fatal(closeErr)
	}
	value := msg.GetValue()
	if err != nil || value != "" {
		t.Fatalf("without a selection a JSON answer decodes silently: %v, %v", msg, err)
	}

	protobufOnly := httpx.WithResponseCodecs(proto.Codec)
	_, resp, err = httpx.Get[*wrapperspb.StringValue](ctx, srv.Client(), srv.URL+"/json", protobufOnly)
	closeErr = closeBody(resp)
	if closeErr != nil {
		t.Fatal(closeErr)
	}
	if !errors.Is(err, httpx.ErrNoCodec) {
		t.Fatalf("selected protobuf, JSON answer: %v", err)
	}

	type item struct {
		Name string `json:"name"`
	}
	_, resp, err = httpx.Get[item](ctx, srv.Client(), srv.URL+"/protobuf", protobufOnly)
	closeErr = closeBody(resp)
	if closeErr != nil {
		t.Fatal(closeErr)
	}
	if err == nil {
		t.Fatal("plain type, protobuf answer: no error")
	}
	message := err.Error()
	if !strings.Contains(message, "is neither a proto.Message nor a pointer to one") {
		t.Fatalf("plain type, protobuf answer: %v", err)
	}
}
