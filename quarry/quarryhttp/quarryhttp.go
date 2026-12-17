// Package quarryhttp is quarry's net/http binding: it mounts the routes
// quarry/exchange builds on a router (Mount), and reads one request into
// exchange's values and sends exchange's answer (Read, Send) for a handler
// an application writes itself. It owns the bytes: the encoding a client
// sends and accepts (WithCodec), what writes JSON (WithJSONEncoder), each
// answer encoded before anything is written and sent with its
// Content-Length.
package quarryhttp

import (
	"errors"
	"fmt"
	"mime"
	"net/http"
	"slices"
	"strings"

	"github.com/ashtonian/pkg/quarry/internal/httpjson"
)

// Codec encodes and decodes the documents of one media type, carrying the
// JSON data model: Encode writes what encoding/json writes for v, members,
// field masks and json:"-" alike, and Decode into a *json.RawMessage gives
// the JSON text of a document, a member named twice kept twice. It has
// httpx.Codec's shape, so httpx/codec/msgpack's Codec is one.
type Codec interface {
	ContentType() string
	Encode(v any) ([]byte, error)
	Decode(data []byte, v any) error
}

// JSONEncoder writes v as the JSON text encoding/json writes: the same
// members under the same names, json:"-", omitempty and field masks alike,
// each type's own MarshalJSON called, and every number's digits kept.
// White space, the order of a map's members and which characters are
// escaped are its own. It must be safe for concurrent use.
type JSONEncoder interface {
	Encode(v any) ([]byte, error)
}

// Router registers a handler for a pattern in http.ServeMux's syntax
// ("GET /api/devices/{id}"). *http.ServeMux is one.
type Router interface {
	Handle(pattern string, handler http.Handler)
}

// Option configures New.
type Option func(*config)

type config struct {
	queryDiscovery bool
	codecs         []Codec
	json           JSONEncoder
	onError        func(w http.ResponseWriter, r *http.Request, err error)
	report         func(r *http.Request, err error)
}

// WithQueryDiscovery lets Mount register OPTIONS on QUERY collections.
// Leave it off when the application handles OPTIONS.
func WithQueryDiscovery() Option {
	enable := func(cfg *config) { cfg.queryDiscovery = true }
	return enable
}

// WithCodec adds an encoding beside JSON: a request whose Content-Type is
// c's is read in it, and an answer is written in it when the request's
// Accept prefers it. A codec of type application/x carries the three JSON
// media types the routes read: application/x stands for application/json,
// application/merge-patch+x for application/merge-patch+json and
// application/json-patch+x for application/json-patch+json. An answer c
// refuses to encode is sent in another encoding, by its own Content-Type
// (Send). With any codec added, every answer carries Vary: Accept.
func WithCodec(c Codec) Option {
	withCodec := func(cfg *config) { cfg.codecs = append(cfg.codecs, c) }
	return withCodec
}

// WithJSONEncoder sets what writes the answers sent in JSON, resources,
// lists and problems alike: their bodies are the bytes it returns. Without
// it that is encoding/json. What is JSON text already (exchange.JSONText, a
// schema document) is sent as it is, and request bodies are read by the
// resource's decoder (core.WithJSONDecoder). A row's ETag names its state
// and not the answer's bytes, so changing the encoder changes none; a QUERY
// page's is a hash of its bytes, which enc must write alike for equal pages.
//
// No check at startup can tell that an encoder writes what encoding/json
// does for every type an application answers with: before deploying one,
// hold a binding built with it to recorded exchanges
// (exchangetest.Check).
func WithJSONEncoder(enc JSONEncoder) Option {
	withJSONEncoder := func(cfg *config) { cfg.json = enc }
	return withJSONEncoder
}

// WithErrorHandler answers what no route answers: the error a route
// returns for its application to answer, such as its scope function's (an
// unauthenticated request, 401), a failure no request is to blame for, and
// an answer that does not encode. fn writes the whole response. Without
// it such a request is answered 500 with no body.
func WithErrorHandler(fn func(w http.ResponseWriter, r *http.Request, err error)) Option {
	withErrorHandler := func(cfg *config) { cfg.onError = fn }
	return withErrorHandler
}

// WithReporter reports what an answer could not carry, with the request
// it answered:
//   - a problem's details that do not encode, left out of the answer, as
//     an error matching ErrUnencodableDetails (errors.Is) naming each;
//   - an answer the codec the request prefers refused, sent in another
//     encoding, or a QUERY's 406 when the request accepts no other, as an
//     error matching ErrCodecRefused naming the codec and its reason;
//   - a server failure a route answered without disclosing it (a schema
//     document that does not encode, 500 E2120; a view function that
//     failed, 500 E2121; a tenant on a resource that declares no tenancy,
//     500 E2122);
//   - a Write the ResponseWriter fails once the status is sent. net/http
//     buffers a small response and sends it after the handler returns, so
//     a client that disconnects in that window is not reported.
//
// fn runs on the request's goroutine, so it must be safe for concurrent
// use. Without it all of these are dropped; the answers are the same.
func WithReporter(fn func(r *http.Request, err error)) Option {
	withReporter := func(cfg *config) { cfg.report = fn }
	return withReporter
}

// ErrUnencodableDetails reports details of a problem that do not encode;
// the problem is answered with the details that do.
var ErrUnencodableDetails = errors.New("problem details cannot be encoded")

// ErrCodecRefused reports an answer a codec did not encode, as when its
// encoding holds no number as wide as one in the answer. The answer is sent
// without that codec (Binding.Send).
var ErrCodecRefused = errors.New("codec refused the answer")

// Binding reads requests into exchange's values and sends its answers,
// in the encodings it was built with. It is safe for concurrent use.
type Binding struct {
	queryDiscovery bool
	readers        map[string]decoder
	codecs         []codec
	// offers are the media types an answer may be in, JSON's and then each
	// codec's, as exchange.Negotiate reads them.
	offers  []string
	json    JSONEncoder
	onError func(w http.ResponseWriter, r *http.Request, err error)
	report  func(r *http.Request, err error)
}

// codec is a Codec with the media types it carries: its own, as an answer
// names it, and the request media types it reads, each with the JSON
// media type a route reads it as.
type codec struct {
	Codec
	media   string
	carries map[string]string
}

// stdlibJSON is the default JSONEncoder: a value as json.Encoder writes it,
// newline included.
type stdlibJSON struct{}

func (stdlibJSON) Encode(v any) ([]byte, error) {
	body, err := httpjson.Encode(v)
	return body, err
}

type decoder struct {
	codec     codec
	jsonMedia string
}

// New is the binding of the options given. It refuses a nil JSON encoder, and
// ambiguous media types, including derived patch types.
func New(opts ...Option) (*Binding, error) {
	cfg := config{json: stdlibJSON{}}
	for _, opt := range opts {
		opt(&cfg)
	}
	if cfg.json == nil {
		err := errors.New("quarryhttp: WithJSONEncoder(nil)")
		return nil, err
	}
	b := &Binding{
		queryDiscovery: cfg.queryDiscovery,
		readers:        make(map[string]decoder),
		offers:         []string{httpjson.MediaType},
		json:           cfg.json,
		onError:        cfg.onError,
		report:         cfg.report,
	}
	if b.onError == nil {
		b.onError = answerFailure
	}
	jsonTypes := [...]string{httpjson.MediaType, mediaMergePatch, mediaJSONPatch}
	for _, c := range cfg.codecs {
		carried, err := newCodec(c)
		if err != nil {
			return nil, err
		}
		for _, jsonMedia := range jsonTypes {
			media := carried.carries[jsonMedia]
			_, taken := b.readers[media]
			if taken || slices.Contains(jsonTypes[:], media) {
				err = fmt.Errorf("quarryhttp: two codecs, or a codec and JSON, are both %s", media)
				return nil, err
			}
			b.readers[media] = decoder{codec: carried, jsonMedia: jsonMedia}
		}
		b.codecs = append(b.codecs, carried)
		b.offers = append(b.offers, c.ContentType())
	}
	return b, nil
}

// newCodec is c with the media types it carries.
func newCodec(c Codec) (codec, error) {
	if c == nil {
		err := errors.New("quarryhttp: WithCodec(nil)")
		return codec{}, err
	}
	media, _, err := mime.ParseMediaType(c.ContentType())
	if err != nil {
		err = fmt.Errorf("quarryhttp: codec content type %q: %w", c.ContentType(), err)
		return codec{}, err
	}
	kind, subtype, found := strings.Cut(media, "/")
	if !found || strings.Contains(media, "*") {
		err = fmt.Errorf("quarryhttp: codec needs a concrete media type, got %q", media)
		return codec{}, err
	}
	carries := map[string]string{
		httpjson.MediaType: media,
		mediaMergePatch:    kind + "/merge-patch+" + subtype,
		mediaJSONPatch:     kind + "/json-patch+" + subtype,
	}
	carried := codec{Codec: c, media: media, carries: carries}
	return carried, nil
}

// The patch media types the routes read beside application/json.
const (
	mediaMergePatch = "application/merge-patch+json"
	mediaJSONPatch  = "application/json-patch+json"
)

// answerFailure is the answer to an error no route answered when the
// application names no error handler: 500, with no body, since the error
// may name what a client should not learn.
func answerFailure(w http.ResponseWriter, _ *http.Request, _ error) {
	w.WriteHeader(http.StatusInternalServerError)
}

// reportError hands err to the reporter, when there is one.
func (b *Binding) reportError(r *http.Request, err error) {
	if b.report != nil {
		b.report(r, err)
	}
}
