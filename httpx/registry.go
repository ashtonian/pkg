package httpx

import (
	"fmt"
	"maps"
	"mime"
	"slices"
	"strings"
	"sync"
)

// registry is the name-keyed store behind the register-on-import seam:
// optional modules register from init(), requests read concurrently.
type registry[V any] struct {
	mu sync.RWMutex
	m  map[string]V
}

func (r *registry[V]) store(name string, v V) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.m == nil {
		r.m = make(map[string]V)
	}
	r.m[name] = v
}

func (r *registry[V]) load(name string) (V, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	v, ok := r.m[name]
	return v, ok
}

// names returns the registered names in sorted order.
func (r *registry[V]) names() []string {
	r.mu.RLock()
	defer r.mu.RUnlock()
	names := slices.Sorted(maps.Keys(r.m))
	return names
}

// compressorFactories holds a factory per encoding, so every transport gets
// its own compressor instance.
var compressorFactories registry[func() Compressor]

// RegisterCompressor registers a compressor factory for an encoding,
// replacing any earlier registration. Encoding names are content codings,
// which compare case-insensitively: the registry keeps the lowercase name.
// Call it from init() in optional modules (e.g. compress/brotli). It panics
// on a nil factory or an empty encoding.
func RegisterCompressor(encoding string, factory func() Compressor) {
	coding := contentCoding(encoding)
	if coding == "" {
		panic("httpx: RegisterCompressor with an empty encoding")
	}
	if factory == nil {
		panic("httpx: RegisterCompressor with a nil factory for " + coding)
	}
	compressorFactories.store(coding, factory)
}

// GetCompressor returns a new compressor instance for the encoding, in any
// case, if registered.
func GetCompressor(encoding string) (Compressor, bool) {
	coding := contentCoding(encoding)
	factory, ok := compressorFactories.load(coding)
	if !ok {
		return nil, false
	}
	compressor := factory()
	return compressor, true
}

// RegisteredEncodings returns the registered encoding names, lowercase and
// sorted.
func RegisteredEncodings() []string {
	registeredEncodings := compressorFactories.names()
	return registeredEncodings
}

// HasCompressor reports whether a compressor is registered for the
// encoding, in any case.
func HasCompressor(encoding string) bool {
	coding := contentCoding(encoding)
	_, ok := compressorFactories.load(coding)
	return ok
}

// codecs holds a codec per media type.
var codecs codecRegistry

// codecRegistry keys codecs by mediaTypeKey, so equivalent spellings of one
// media type share an entry. accept is the Accept value built from its keys,
// rebuilt on registration so requests read it without allocating.
type codecRegistry struct {
	mu     sync.RWMutex
	m      map[string]Codec
	keys   []string // sorted; replaced, never modified, on registration
	accept string
}

func (r *codecRegistry) store(key string, c Codec) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.m == nil {
		r.m = make(map[string]Codec)
	}
	r.m[key] = c
	r.keys = slices.Sorted(maps.Keys(r.m))
	r.accept = strings.Join(r.keys, ", ")
}

// keyList returns a copy of the registered media types, sorted.
func (r *codecRegistry) keyList() []string {
	r.mu.RLock()
	defer r.mu.RUnlock()
	keyList := slices.Clone(r.keys)
	return keyList
}

func (r *codecRegistry) load(key string) (Codec, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	c, ok := r.m[key]
	return c, ok
}

func (r *codecRegistry) values() []Codec {
	r.mu.RLock()
	defer r.mu.RUnlock()
	out := make([]Codec, 0, len(r.keys))
	for _, key := range r.keys {
		out = append(out, r.m[key])
	}
	return out
}

func (r *codecRegistry) acceptValue() string {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.accept
}

// RegisterCodec registers a codec for the media type its ContentType names,
// replacing any earlier registration of that media type in any spelling:
// type and subtype match case-insensitively and parameters are ignored. Call
// it from init() in optional modules (e.g. codec/msgpack). It panics on a nil
// codec and on a ContentType that is not a concrete type/subtype.
func RegisterCodec(c Codec) {
	if c == nil {
		panic("httpx: RegisterCodec with a nil codec")
	}
	key, err := codecKey(c)
	if err != nil {
		panic("httpx: RegisterCodec: " + err.Error())
	}
	codecs.store(key, c)
}

// GetCodec returns the codec registered for exactly this media type, if any:
// case-insensitive and parameters ignored, as RegisterCodec keys it, but
// without the +json and +xml fallback [Do] decodes with. A malformed value
// names no codec.
func GetCodec(contentType string) (Codec, bool) {
	key, err := mediaTypeKey(contentType)
	if err != nil {
		return nil, false
	}
	codec, ok := codecs.load(key)
	return codec, ok
}

// RegisteredCodecs returns the registered codecs sorted by media type, so
// the Accept header built from them is the same on every request.
func RegisteredCodecs() []Codec {
	registeredCodecs := codecs.values()
	return registeredCodecs
}

// HasCodec reports whether a codec is registered for exactly this media type,
// as [GetCodec] looks it up.
func HasCodec(contentType string) bool {
	_, ok := GetCodec(contentType)
	return ok
}

// mediaTypeKey returns a media type's type/subtype, lowercase and without
// parameters, the form HTTP compares case-insensitively (RFC 9110 §8.3.1).
// A value mime.ParseMediaType rejects, malformed parameters included, or
// one without a subtype has no key: a header two parsers could read
// differently never selects a decoder.
func mediaTypeKey(value string) (string, error) {
	mediaType, _, err := mime.ParseMediaType(value)
	if err != nil {
		return "", err
	}
	_, subtype, ok := strings.Cut(mediaType, "/")
	if !ok || subtype == "" {
		err = fmt.Errorf("media type %q has no subtype", value)
		return "", err
	}
	return mediaType, nil
}

// formatKey returns the key of the general format a media type's documents are
// written in, which any parser of that format can read: JSON for a +json
// structured syntax suffix (RFC 6838 §4.2.8) and for text/json, XML for +xml
// and text/xml.
func formatKey(key string) (string, bool) {
	switch {
	case key == "text/json", strings.HasSuffix(key, "+json"):
		return ContentTypeJSON, true
	case key == "text/xml", strings.HasSuffix(key, "+xml"):
		return ContentTypeXML, true
	default:
		return "", false
	}
}

// codecKey returns the media type a codec decodes: a concrete type/subtype,
// so it can be named in Accept and matched against a response Content-Type.
func codecKey(c Codec) (string, error) {
	contentType := c.ContentType()
	key, err := mediaTypeKey(contentType)
	switch {
	case err != nil:
		err = fmt.Errorf("codec content type %q: %w", contentType, err)
		return "", err
	case strings.Contains(key, "*"):
		err = fmt.Errorf("codec content type %q is a media range, not a media type", contentType)
		return "", err
	}
	return key, nil
}
