// Package quarryhttp is quarry's net/http binding: it mounts the routes
// quarry/exchange builds on a router (Mount), and reads one request into
// exchange's values and sends exchange's answer (Read, Send) for a handler
// an application writes itself. It owns the bytes: the encoding a client
// sends and accepts (WithCodec), each answer encoded before anything is
// written and sent with its Content-Length.
package quarryhttp

import (
	"errors"
	"fmt"
	"mime"
	"net/http"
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

// Router registers a handler for a pattern in http.ServeMux's syntax
// ("GET /api/devices/{id}"). *http.ServeMux is one.
type Router interface {
	Handle(pattern string, handler http.Handler)
}

// Option configures New.
type Option func(*config)

type config struct {
	codecs  []Codec
	onError func(w http.ResponseWriter, r *http.Request, err error)
	report  func(r *http.Request, err error)
}

// WithCodec adds an encoding beside JSON: a request whose Content-Type is
// c's is read in it, and an answer is written in it when the request's
// Accept prefers it. A codec of type application/x carries the three JSON
// media types the routes read: application/x stands for application/json,
// application/merge-patch+x for application/merge-patch+json and
// application/json-patch+x for application/json-patch+json. With any codec
// added, every answer carries Vary: Accept.
func WithCodec(c Codec) Option {
	withCodec := func(cfg *config) { cfg.codecs = append(cfg.codecs, c) }
	return withCodec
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

// Binding reads requests into exchange's values and sends its answers,
// in the encodings it was built with. It is safe for concurrent use.
type Binding struct {
	codecs  []codec
	onError func(w http.ResponseWriter, r *http.Request, err error)
	report  func(r *http.Request, err error)
}

// codec is a Codec with the media types it carries: its own, as an answer
// names it, and the request media types it reads, each with the JSON
// media type a route reads it as.
type codec struct {
	Codec
	media string
	reads map[string]string
}

// New is the binding of the options given. A codec without a media type,
// one claiming JSON's, or two of one type are refused.
func New(opts ...Option) (*Binding, error) {
	var cfg config
	for _, opt := range opts {
		opt(&cfg)
	}
	b := &Binding{onError: cfg.onError, report: cfg.report}
	if b.onError == nil {
		b.onError = answerFailure
	}
	seen := map[string]bool{httpjson.MediaType: true}
	for _, c := range cfg.codecs {
		carried, err := newCodec(c)
		if err != nil {
			return nil, err
		}
		if seen[carried.media] {
			err = fmt.Errorf("quarryhttp: two codecs, or a codec and JSON, are both %s", carried.media)
			return nil, err
		}
		seen[carried.media] = true
		b.codecs = append(b.codecs, carried)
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
	reads := map[string]string{
		media:                            httpjson.MediaType,
		kind + "/merge-patch+" + subtype: mediaMergePatch,
		kind + "/json-patch+" + subtype:  mediaJSONPatch,
	}
	carried := codec{Codec: c, media: media, reads: reads}
	return carried, nil
}

// carrying is the media type c reads as jsonMedia, a type a route reads;
// false for one c carries nothing to.
func (c codec) carrying(jsonMedia string) (string, bool) {
	for media, carried := range c.reads {
		if carried == jsonMedia {
			return media, true
		}
	}
	return "", false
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
