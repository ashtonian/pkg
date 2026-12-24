//go:build integration

package msgpack_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/ashtonian/pkg/httpx"
	"github.com/ashtonian/pkg/httpx/codec/msgpack"
	wire "github.com/vmihailenco/msgpack/v5"
)

func TestMessagePackHTTPInteroperability(t *testing.T) {
	type message struct {
		ID   int    `json:"id" msgpack:"id"`
		Name string `json:"name" msgpack:"name"`
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		contentType := r.Header.Get("Content-Type")
		if contentType != httpx.ContentTypeMsgpack {
			t.Error("request content type is not MessagePack")
		}
		var input message
		err := wire.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&input)
		if err != nil {
			t.Error(err)
			http.Error(w, "decode request", 400)
			return
		}
		if input.ID != 7 || input.Name != "Ada" {
			t.Errorf("wire request: %+v", input)
		}
		w.Header().Set("Content-Type", httpx.ContentTypeMsgpack)
		err = wire.NewEncoder(w).Encode(message{ID: input.ID, Name: input.Name + " saved"})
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
	err = httpx.EncodeRequest(req, msgpack.Codec, message{ID: 7, Name: "Ada"})
	if err != nil {
		t.Fatal(err)
	}
	got, resp, err := httpx.Do[message](srv.Client(), req, httpx.WithResponseCodecs(msgpack.Codec))
	if resp != nil {
		defer resp.Body.Close()
	}
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != 200 || got.ID != 7 || got.Name != "Ada saved" {
		t.Fatalf("status=%d message=%+v", resp.StatusCode, got)
	}
}
