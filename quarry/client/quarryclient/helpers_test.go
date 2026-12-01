//go:build unit

package quarryclient

// The tests use the standard library alone, as quarry/client's and httpx's
// do: a test dependency would be listed in every consumer's module graph.

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

// sdkWirePath is quarry's record of its handlers' exchanges, in the
// repository beside this module; the module's archive does not carry it.
const sdkWirePath = "../../testdata/sdk_wire.json"

// readCorpus reads one of quarry's corpora. Outside the repository, where a
// downloaded module has no quarry testdata beside it, the test skips; in it,
// a missing corpus fails.
func readCorpus(t *testing.T, path string) []byte {
	t.Helper()
	_, err := os.Stat(filepath.Dir(path))
	if errors.Is(err, fs.ErrNotExist) {
		t.Skipf("%s is quarry's testdata, in the repository beside this module; a module archive does not carry it", path)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("reading %s: %v", path, err)
	}
	return data
}

// newAPI is an API on srv with cfg's settings and srv's base URL.
func newAPI(t *testing.T, srv *httptest.Server, cfg Config) *API {
	t.Helper()
	cfg.BaseURL = srv.URL + cfg.BaseURL
	httpClient := srv.Client()
	httpClient.Timeout = 10 * time.Second
	api, err := NewAPI(cfg, httpClient)
	must(t, err)
	return api
}

// newClient is the collection at path of api.
func newClient[T, C, P any](t *testing.T, api *API, path string, opts ...ClientOption) *Client[T, C, P] {
	t.Helper()
	c, err := NewClient[T, C, P](api, path, opts...)
	must(t, err)
	return c
}

// answer is a handler that answers every request with status, contentType
// and body.
func answer(status int, contentType, body string) http.HandlerFunc {
	handlerFunc := func(w http.ResponseWriter, _ *http.Request) {
		if contentType != "" {
			w.Header().Set("Content-Type", contentType)
		}
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	}
	return handlerFunc
}

func encode(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("encoding %T: %v", v, err)
	}
	s := string(b)
	return s
}

// jsonValue is data's JSON value, its numbers kept as their text.
func jsonValue(data []byte) (any, error) {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	var v any
	err := dec.Decode(&v)
	return v, err
}

// sameJSON reports whether a and b are the same JSON value: the same members
// in any order, the same elements in order, numbers spelt alike.
func sameJSON(a, b []byte) bool {
	av, err := jsonValue(a)
	if err != nil {
		return false
	}
	bv, err := jsonValue(b)
	ok := err == nil && reflect.DeepEqual(av, bv)
	return ok
}

// checkJSON fails unless got and want are the same JSON value.
func checkJSON(t *testing.T, want, got string, context ...any) {
	t.Helper()
	if !sameJSON([]byte(want), []byte(got)) {
		t.Errorf("%sgot JSON\n\t%s\nwant\n\t%s", prefix(context), got, want)
	}
}

// check fails unless got equals want.
func check[T comparable](t *testing.T, want, got T, context ...any) {
	t.Helper()
	if got != want {
		t.Errorf("%sgot %#v, want %#v", prefix(context), got, want)
	}
}

// checkDeep fails unless got and want are deeply equal.
func checkDeep(t *testing.T, want, got any, context ...any) {
	t.Helper()
	if !reflect.DeepEqual(got, want) {
		t.Errorf("%sgot %#v, want %#v", prefix(context), got, want)
	}
}

// checkErrorIs fails unless err matches target.
func checkErrorIs(t *testing.T, err, target error, context ...any) {
	t.Helper()
	if !errors.Is(err, target) {
		t.Errorf("%sgot error %v, want one matching %v", prefix(context), err, target)
	}
}

// checkErrorHas fails unless err is non-nil and its text holds each part.
func checkErrorHas(t *testing.T, err error, parts ...string) {
	t.Helper()
	if err == nil {
		t.Fatalf("got no error, want one holding %q", parts)
	}
	for _, part := range parts {
		msg := err.Error()
		if !strings.Contains(msg, part) {
			t.Errorf("error %q does not hold %q", err, part)
		}
	}
}

// errorAs is err's *E, failing the test when err holds none.
func errorAs[E error](t *testing.T, err error) E {
	t.Helper()
	target, ok := errors.AsType[E](err)
	if !ok {
		var zero E
		t.Fatalf("error %v (%T) holds no %T", err, err, zero)
	}
	return target
}

// must fails the test on err.
func must(t *testing.T, err error, context ...any) {
	t.Helper()
	if err != nil {
		t.Fatalf("%s%v", prefix(context), err)
	}
}

func prefix(context []any) string {
	if len(context) == 0 {
		return ""
	}
	s := strings.TrimSpace(fmt.Sprintln(context...)) + ": "
	return s
}
