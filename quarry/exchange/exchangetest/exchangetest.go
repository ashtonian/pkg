// Package exchangetest holds a binding to quarry's HTTP contract: it sends
// recorded exchanges through a binding and compares each answer with the
// recorded one, so a binding for another router, or one that speaks
// another encoding, is held to what quarry/exchange answers.
//
// An exchange is a request as a client sends it and the answer it got, in
// the form quarry's testdata/sdk_wire.json records them. Record records
// one; Check replays a sequence of them through a Binding in one encoding.
// Router is a Binding over route tables with no HTTP stack, the contract
// alone, and Handler a net/http handler as one. quarry runs Check against
// Router, and against quarryhttp in JSON and in HexJSON.
package exchangetest

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"mime"
	"net/textproto"
	"net/url"
	"reflect"
	"slices"
	"strings"
)

// Exchange is one request and the answer a server gave it.
type Exchange struct {
	// Name names the exchange in a mismatch; the record does not carry it.
	Name     string   `json:"-"`
	Request  Request  `json:"request"`
	Response Response `json:"response"`
}

// Request is a request as a server receives it. Path is escaped as it
// travels, so a key segment holding "/" reads "%2F"; Query holds every
// value of each parameter; Header the fields the exchange is about beside
// Content-Type (a precondition, a preference, a view); Body is JSON text.
type Request struct {
	Method      string              `json:"method"`
	Path        string              `json:"path"`
	Query       map[string][]string `json:"query,omitempty"`
	Header      map[string]string   `json:"header,omitempty"`
	ContentType string              `json:"content_type,omitempty"`
	Body        json.RawMessage     `json:"body,omitempty"`
}

// Response is an answer as a client receives it. Header holds the contract's
// fields beside Content-Type (ContractHeaders), each field's values joined
// by ", ". Body is JSON text, absent for an answer with none (a 204 or a
// 304).
type Response struct {
	Status      int               `json:"status"`
	Header      map[string]string `json:"header,omitempty"`
	ContentType string            `json:"content_type,omitempty"`
	Body        json.RawMessage   `json:"body,omitempty"`
}

// ContractHeaders are the response header fields an exchange records and
// Check compares: the ones quarry/exchange sets and a client reads.
func ContractHeaders() []string {
	names := []string{"ETag", "Location", "Preference-Applied", "Vary"}
	return names
}

// Sent is a request as a binding receives it. Header holds its fields,
// Content-Type and Accept among them, under canonical names.
type Sent struct {
	Method string
	// Path is escaped as it travels.
	Path   string
	Query  url.Values
	Header textproto.MIMEHeader
	Body   []byte
}

// Received is an answer as a client receives it from a binding.
type Received struct {
	Status int
	Header textproto.MIMEHeader
	Body   []byte
}

// Binding is a server under test: it answers one request, as a client
// would receive the answer. An error is a request the binding could not
// answer at all, which fails the exchange.
type Binding interface {
	RoundTrip(ctx context.Context, req Sent) (Received, error)
}

// BindingFunc is a function as a Binding.
type BindingFunc func(ctx context.Context, req Sent) (Received, error)

// RoundTrip calls f.
func (f BindingFunc) RoundTrip(ctx context.Context, req Sent) (Received, error) {
	res, err := f(ctx, req)
	return res, err
}

// Codec is an encoding of the JSON data model a binding registers beside
// JSON, in quarryhttp.Codec's shape: Encode writes what encoding/json
// writes for v, and Decode into a *json.RawMessage gives a document's JSON
// text.
type Codec interface {
	ContentType() string
	Encode(v any) ([]byte, error)
	Decode(data []byte, v any) error
}

// JSON is the contract's own encoding, application/json: Check sends each
// request as it was recorded.
var JSON Codec = jsonCodec{} //nolint:gochecknoglobals // a stateless codec value, as httpx's codecs are

// HexJSON is a second encoding for a binding's tests, application/x-hexjson:
// the hex digits of a document's JSON text. A binding that handed a route
// the bytes it received, or answered without its codec, or carried a
// number through float64, fails Check in it; an encoder that reflects
// over Go structs cannot pass for it.
var HexJSON Codec = hexCodec{} //nolint:gochecknoglobals // a stateless codec value, as httpx's codecs are

const mediaJSON = "application/json"

type jsonCodec struct{}

func (jsonCodec) ContentType() string { return mediaJSON }

func (jsonCodec) Encode(v any) ([]byte, error) {
	data, err := json.Marshal(v)
	return data, err
}

func (jsonCodec) Decode(data []byte, v any) error {
	err := json.Unmarshal(data, v)
	return err
}

type hexCodec struct{}

func (hexCodec) ContentType() string { return "application/x-hexjson" }

func (hexCodec) Encode(v any) ([]byte, error) {
	text, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	data := hex.AppendEncode(nil, text)
	return data, nil
}

func (hexCodec) Decode(data []byte, v any) error {
	text, err := hex.AppendDecode(nil, data)
	if err != nil {
		return err
	}
	err = json.Unmarshal(text, v)
	return err
}

// Record sends req through b in JSON and returns the answer as an exchange
// records it: its status, its Content-Type, the contract's header fields,
// and its body, which must be JSON when it has one.
func Record(ctx context.Context, b Binding, req Request) (Response, error) {
	sent, err := sending(req, JSON)
	if err != nil {
		return Response{}, err
	}
	got, err := b.RoundTrip(ctx, sent)
	if err != nil {
		err = fmt.Errorf("%s %s: %w", req.Method, req.Path, err)
		return Response{}, err
	}
	body := bytes.TrimSpace(got.Body)
	if len(body) > 0 && !json.Valid(body) {
		err = fmt.Errorf("%s %s: answered %d with a body that is not JSON: %q", req.Method, req.Path, got.Status, body)
		return Response{}, err
	}
	res := Response{Status: got.Status, ContentType: got.Header.Get("Content-Type"), Body: body}
	for _, name := range ContractHeaders() {
		values := got.Header.Values(name)
		if len(values) == 0 {
			continue
		}
		if res.Header == nil {
			res.Header = map[string]string{}
		}
		res.Header[name] = strings.Join(values, ", ")
	}
	return res, nil
}

// Check sends exchanges through b, in order, in encoding, and holds each
// answer to the recorded one. Each request's body is carried to encoding,
// its JSON media type with it (application/json to the codec's type,
// application/merge-patch+json to application/merge-patch+<subtype>, and
// so for JSON Patch), and the codec's type is accepted; in JSON each is
// sent as it was recorded. An answer must have the recorded status, the
// recorded ETag, Location and Preference-Applied, Vary's recorded members
// (and Accept in an encoding beside JSON, which a binding of several
// encodings varies by), and a body exactly when the record has one: in
// encoding's media type, decoding to the recorded document, numbers equal
// digit for digit. A QUERY's ETag is of the page's encoded bytes, which
// another encoder writes otherwise, so there an answer has a tag exactly when
// the record does, whichever tag it is.
//
// Exchanges run on state like the recording's, so the binding must start
// from the data the recording started from: a write in the sequence
// changes what the exchanges after it read. Check returns every mismatch,
// joined.
func Check(ctx context.Context, b Binding, exchanges []Exchange, encoding Codec) error {
	var mismatches []error
	for i, ex := range exchanges {
		name := ex.Name
		if name == "" {
			name = fmt.Sprintf("exchange %d", i)
		}
		err := checkOne(ctx, b, ex, encoding)
		if err != nil {
			err = fmt.Errorf("%s (%s %s) in %s: %w", name, ex.Request.Method, ex.Request.Path, encoding.ContentType(), err)
			mismatches = append(mismatches, err)
		}
	}
	joined := errors.Join(mismatches...)
	return joined
}

func checkOne(ctx context.Context, b Binding, ex Exchange, encoding Codec) error {
	sent, err := sending(ex.Request, encoding)
	if err != nil {
		return err
	}
	got, err := b.RoundTrip(ctx, sent)
	if err != nil {
		return err
	}
	want := ex.Response
	if got.Status != want.Status {
		err = fmt.Errorf("status %d, recorded %d: %s", got.Status, want.Status, got.Body)
		return err
	}
	var mismatches []error
	for _, name := range []string{"ETag", "Location", "Preference-Applied"} {
		gotValue := strings.Join(got.Header.Values(name), ", ")
		wantValue := want.Header[name]
		same := gotValue == wantValue
		if name == "ETag" && ex.Request.Method == "QUERY" {
			same = (gotValue == "") == (wantValue == "")
		}
		if !same {
			mismatches = append(mismatches, fmt.Errorf("%s %q, recorded %q", name, gotValue, wantValue))
		}
	}
	vary := varyMembers(got.Header.Values("Vary"))
	recordedVary := varyMembers([]string{want.Header["Vary"]})
	if !isJSON(encoding) && !slices.Contains(vary, "Accept") {
		mismatches = append(mismatches, fmt.Errorf("the Vary field %q names no Accept", vary))
	}
	vary = slices.DeleteFunc(vary, isAccept)
	recordedVary = slices.DeleteFunc(recordedVary, isAccept)
	if !slices.Equal(vary, recordedVary) {
		mismatches = append(mismatches, fmt.Errorf("the Vary field %q, recorded %q", vary, recordedVary))
	}
	err = sameDocument(got, want, encoding)
	if err != nil {
		mismatches = append(mismatches, err)
	}
	joined := errors.Join(mismatches...)
	return joined
}

// sending is req as a client sends it in encoding.
func sending(req Request, encoding Codec) (Sent, error) {
	header := textproto.MIMEHeader{}
	for name, value := range req.Header {
		header.Set(name, value)
	}
	sent := Sent{Method: req.Method, Path: req.Path, Query: url.Values(req.Query), Header: header}
	if isJSON(encoding) {
		if req.ContentType != "" {
			header.Set("Content-Type", req.ContentType)
		}
		sent.Body = slices.Clone([]byte(req.Body))
		return sent, nil
	}
	header.Set("Accept", encoding.ContentType())
	if len(req.Body) == 0 {
		if req.ContentType != "" {
			header.Set("Content-Type", req.ContentType)
		}
		return sent, nil
	}
	contentType, err := carriedType(req.ContentType, encoding)
	if err != nil {
		return Sent{}, err
	}
	body, err := encoding.Encode(req.Body)
	if err != nil {
		err = fmt.Errorf("encoding the request body in %s: %w", encoding.ContentType(), err)
		return Sent{}, err
	}
	header.Set("Content-Type", contentType)
	sent.Body = body
	return sent, nil
}

// carriedType is contentType, a JSON media type, as encoding carries it.
func carriedType(contentType string, encoding Codec) (string, error) {
	media, _, err := mime.ParseMediaType(contentType)
	if err != nil {
		err = fmt.Errorf("the recorded content type %q: %w", contentType, err)
		return "", err
	}
	codecMedia, _, err := mime.ParseMediaType(encoding.ContentType())
	if err != nil {
		err = fmt.Errorf("the codec's content type %q: %w", encoding.ContentType(), err)
		return "", err
	}
	kind, subtype, _ := strings.Cut(codecMedia, "/")
	switch media {
	case mediaJSON:
		return codecMedia, nil
	case "application/merge-patch+json":
		carried := kind + "/merge-patch+" + subtype
		return carried, nil
	case "application/json-patch+json":
		carried := kind + "/json-patch+" + subtype
		return carried, nil
	}
	err = fmt.Errorf("the recorded content type %q is no JSON media type a codec carries", contentType)
	return "", err
}

func isJSON(encoding Codec) bool {
	media, _, err := mime.ParseMediaType(encoding.ContentType())
	inJSON := err == nil && media == mediaJSON
	return inJSON
}

// isAccept reports whether a Vary member names Accept, which a binding of
// several encodings adds beside what the contract varies by.
func isAccept(member string) bool {
	accept := member == "Accept"
	return accept
}

// varyMembers are the field names Vary's values list, canonical and
// sorted.
func varyMembers(values []string) []string {
	var members []string
	for _, value := range values {
		for member := range strings.SplitSeq(value, ",") {
			member = strings.TrimSpace(member)
			if member != "" {
				members = append(members, textproto.CanonicalMIMEHeaderKey(member))
			}
		}
	}
	slices.Sort(members)
	return members
}

// sameDocument holds got's body to want's: none when want has none, and
// otherwise one in encoding's media type that decodes to want's document.
func sameDocument(got Received, want Response, encoding Codec) error {
	if len(want.Body) == 0 {
		sent := bytes.TrimSpace(got.Body)
		if len(sent) > 0 {
			err := fmt.Errorf("a body %q, recorded none", got.Body)
			return err
		}
		return nil
	}
	contentType := got.Header.Get("Content-Type")
	media, _, err := mime.ParseMediaType(contentType)
	if err != nil {
		err = fmt.Errorf("Content-Type %q: %w", contentType, err)
		return err
	}
	codecMedia, _, err := mime.ParseMediaType(encoding.ContentType())
	if err != nil {
		return err
	}
	if media != codecMedia {
		err = fmt.Errorf("Content-Type %q, accepted %s", contentType, codecMedia)
		return err
	}
	var text json.RawMessage
	err = encoding.Decode(got.Body, &text)
	if err != nil {
		err = fmt.Errorf("decoding the answer: %w", err)
		return err
	}
	gotDoc, err := exactDocument(text)
	if err != nil {
		err = fmt.Errorf("the answer's document: %w", err)
		return err
	}
	wantDoc, err := exactDocument(want.Body)
	if err != nil {
		err = fmt.Errorf("the recorded document: %w", err)
		return err
	}
	if !reflect.DeepEqual(gotDoc, wantDoc) {
		err = fmt.Errorf("the document\n  %s\nrecorded\n  %s", text, want.Body)
		return err
	}
	return nil
}

// exactDocument is text's JSON value with each number its exactNumber, so
// two documents compare equal only when every number has the same value,
// whatever its spelling.
func exactDocument(text []byte) (any, error) {
	dec := json.NewDecoder(bytes.NewReader(text))
	dec.UseNumber()
	var doc any
	err := dec.Decode(&doc)
	if err != nil {
		return nil, err
	}
	exact, err := exactNumbers(doc)
	return exact, err
}

// exactNumber is a JSON number's value, as the lowest terms of the
// fraction it spells: 55, 55.0 and 5.5e1 are one value, 9007199254740993
// and 9007199254740992 two.
type exactNumber string

func exactNumbers(v any) (any, error) {
	switch v := v.(type) {
	case json.Number:
		r, ok := new(big.Rat).SetString(string(v))
		if !ok {
			err := fmt.Errorf("the number %s", v)
			return nil, err
		}
		exact := exactNumber(r.RatString())
		return exact, nil
	case []any:
		for i, elem := range v {
			exact, err := exactNumbers(elem)
			if err != nil {
				return nil, err
			}
			v[i] = exact
		}
		return v, nil
	case map[string]any:
		for key, elem := range v {
			exact, err := exactNumbers(elem)
			if err != nil {
				return nil, err
			}
			v[key] = exact
		}
		return v, nil
	}
	return v, nil
}
