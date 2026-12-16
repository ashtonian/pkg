//go:build unit

package msgpack

import (
	"bytes"
	"fmt"
	"io"
	"net/http"
	"testing"

	"github.com/ashtonian/pkg/httpx"
)

type testUser struct {
	ID   int    `msgpack:"id"`
	Name string `msgpack:"name"`
}

func TestMsgpackRegistered(t *testing.T) {
	// The init() function should have registered msgpack
	if !httpx.HasCodec(httpx.ContentTypeMsgpack) {
		t.Error("expected msgpack to be registered")
	}
}

func TestMsgpackCodec(t *testing.T) {
	user := testUser{ID: 1, Name: "John"}

	data, err := Codec.Encode(user)
	if err != nil {
		t.Fatalf("encode failed: %v", err)
	}

	contentType := Codec.ContentType()
	if contentType != httpx.ContentTypeMsgpack {
		t.Errorf("expected content type %s, got %s", httpx.ContentTypeMsgpack, Codec.ContentType())
	}

	var decoded testUser
	err = Codec.Decode(data, &decoded)
	if err != nil {
		t.Fatalf("decode failed: %v", err)
	}

	if decoded.ID != user.ID || decoded.Name != user.Name {
		t.Errorf("expected %+v, got %+v", user, decoded)
	}
}

// The native package tests its bounds; this fails if NativeCodec stops using
// them.
func TestNativeCodecRefusesAFalseLength(t *testing.T) {
	data := []byte{0xdf, 0x00, 0x20, 0x00, 0x00}
	err := NativeCodec.Decode(data, new(any))
	text := fmt.Sprint(err)
	if text != "msgpack: map of length 2097152 at byte 0: at least 4194304 more bytes are due and 0 remain: unexpected EOF" {
		t.Fatalf("error %v", err)
	}
}

// A nil MessagePack value is the JSON data model's null: Do leaves a pointer
// nil, as DecodeResponse does, and a zero-valued map still yields a non-nil
// pointer. Both codecs follow it.
func TestNilLeavesAPointerNil(t *testing.T) {
	type item struct {
		Name string `json:"name" msgpack:"name"`
	}
	for _, codec := range []httpx.Codec{Codec, NativeCodec} {
		for _, tt := range []struct {
			name    string
			value   any
			wantNil bool
		}{
			{"nil", nil, true},
			{"zero-valued map", map[string]any{}, false},
			{"value", item{Name: "Ada"}, false},
		} {
			t.Run(fmt.Sprintf("%T/%s", codec, tt.name), func(t *testing.T) {
				data, err := codec.Encode(tt.value)
				if err != nil {
					t.Fatal(err)
				}
				client := &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
					h := http.Header{"Content-Type": {httpx.ContentTypeMsgpack}}
					resp := &http.Response{StatusCode: http.StatusOK, Header: h, Body: io.NopCloser(bytes.NewReader(data)), Request: r}
					return resp, nil
				})}
				req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "https://api.example.com/item", nil)
				if err != nil {
					t.Fatal(err)
				}
				got, fetched, err := httpx.Do[*item](client, req, httpx.WithResponseCodecs(codec))
				if err != nil || (got == nil) != tt.wantNil {
					t.Fatalf("Do[*item] = %v, %v", got, err)
				}
				closeErr := fetched.Body.Close()
				if closeErr != nil {
					t.Fatal(closeErr)
				}
				resp := &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {httpx.ContentTypeMsgpack}}, Body: io.NopCloser(bytes.NewReader(data))}
				var explicit *item
				err = httpx.DecodeResponse(resp, codec, &explicit)
				if err != nil || (explicit == nil) != tt.wantNil {
					t.Fatalf("DecodeResponse = %v, %v", explicit, err)
				}
				if !tt.wantNil && *got != *explicit {
					t.Fatalf("Do decoded %+v, DecodeResponse %+v", *got, *explicit)
				}
			})
		}
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) {
	roundTrip, err := f(r)
	return roundTrip, err
}
