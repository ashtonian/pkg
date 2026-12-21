//go:build unit

package httpx

import (
	"compress/gzip"
	"maps"
	"net/http"
	"slices"
	"testing"
)

type namedCodec string

func (c namedCodec) ContentType() string {
	contentType := string(c)
	return contentType
}
func (namedCodec) Encode(any) ([]byte, error)   { return nil, nil }
func (namedCodec) Decode(_ []byte, _ any) error { return nil }

// isolateCodecs restores the codec registry when the test ends.
func isolateCodecs(t *testing.T) {
	t.Helper()
	codecs.mu.Lock()
	saved, keys, accept := maps.Clone(codecs.m), codecs.keys, codecs.accept
	codecs.mu.Unlock()
	t.Cleanup(func() {
		codecs.mu.Lock()
		codecs.m, codecs.keys, codecs.accept = saved, keys, accept
		codecs.mu.Unlock()
	})
}

func TestRegisteredCodecsAreOrderedByContentType(t *testing.T) {
	isolateCodecs(t)
	RegisterCodec(namedCodec("application/zz-test"))
	RegisterCodec(namedCodec("application/aa-test"))

	var types []string
	for _, c := range RegisteredCodecs() {
		types = append(types, c.ContentType())
	}
	if !slices.IsSorted(types) || !slices.Contains(types, "application/aa-test") {
		t.Fatalf("content types = %v, want sorted and complete", types)
	}
	first := codecs.acceptValue()
	for range 20 {
		got := codecs.acceptValue()
		if got != first {
			t.Fatalf("Accept changed between requests: %q vs %q", first, got)
		}
	}
	registeredEncodings := RegisteredEncodings()
	if !slices.IsSorted(registeredEncodings) {
		t.Fatalf("encodings = %v, want sorted", RegisteredEncodings())
	}
}

func TestRegisterRejectsNil(t *testing.T) {
	for name, register := range map[string]func(){
		"codec":      func() { RegisterCodec(nil) },
		"compressor": func() { RegisterCompressor("x-test", nil) },
	} {
		t.Run(name, func(t *testing.T) {
			defer func() {
				r := recover()
				if r == nil {
					t.Fatal("a nil registration must panic at init time")
				}
			}()
			register()
		})
	}
}

// Content codings are case-insensitive (RFC 9110 §8.4.1): the registry
// matches a name in any case, as the compression transport does.
func TestCompressorRegistryIgnoresCase(t *testing.T) {
	isolateCompressors(t)
	RegisterCompressor(" X-Mixed ", func() Compressor {
		compressor := newGzipCompressor(gzip.DefaultCompression)
		return compressor
	})
	for _, name := range []string{"x-mixed", "X-MIXED", "X-Mixed"} {
		if !HasCompressor(name) {
			t.Errorf("HasCompressor(%q) = false after registering X-Mixed", name)
		}
		_, ok := GetCompressor(name)
		if !ok {
			t.Errorf("GetCompressor(%q) found nothing after registering X-Mixed", name)
		}
	}
	registered := RegisteredEncodings()
	if !slices.Contains(registered, "x-mixed") {
		t.Errorf("RegisteredEncodings() = %v, want x-mixed", registered)
	}
	_, err := NewCompressionTransport(http.DefaultTransport, WithEncodings("x-mixed"))
	if err != nil {
		t.Fatalf("advertising an encoding registered in another case: %v", err)
	}
}

func TestRegisterCompressorRejectsAnEmptyEncoding(t *testing.T) {
	defer func() {
		r := recover()
		if r == nil {
			t.Fatal("an empty encoding must panic at init time")
		}
	}()
	RegisterCompressor(" ", func() Compressor { return nil })
}
