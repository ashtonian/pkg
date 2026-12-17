package quarryhttp

import (
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"reflect"
	"slices"
	"strconv"

	"github.com/ashtonian/pkg/gowalker"
	"github.com/ashtonian/pkg/quarry/client"
	"github.com/ashtonian/pkg/quarry/exchange"
	"github.com/ashtonian/pkg/quarry/internal/httpjson"
)

// Send writes res, exchange's answer to r: its header fields, then its
// status, then its body encoded in the encoding r's Accept prefers among
// JSON and the binding's codecs, JSON when it accepts none of them except
// for QUERY (406), with its Content-Type and Content-Length. A codec that
// refuses the body (an integer beyond MessagePack's 64 bits) is passed over
// for that answer, reported as ErrCodecRefused, and the encoding r prefers
// of the others, or JSON, carries it. The body is
// encoded before anything is written, or, JSON text already
// (exchange.JSONText) answered in JSON, written as it is, its length
// known. Header fields add to what the application set before: Vary's
// values join its own, and a Cache-Control it set is kept, since it knows
// what an answer depends on and how long it holds. A 415's accepted media
// types (exchange.Accepted) are sent with each type a codec reads as one
// of them after the route's. A problem whose details do not encode is
// answered without them, reported as ErrUnencodableDetails; any other body
// that does not encode in JSON either goes to the error handler, nothing
// written, as is an answer with no HTTP status (an empty Response).
func (b *Binding) Send(w http.ResponseWriter, r *http.Request, res exchange.Response) {
	if res.Status < 100 || res.Status > 999 {
		err := fmt.Errorf("quarryhttp: sending an answer of status %d, which HTTP has no code for", res.Status)
		b.onError(w, r, err)
		return
	}
	header := w.Header()
	if len(b.codecs) > 0 || r.Method == "QUERY" {
		header.Add("Vary", "Accept")
	}
	sent := res.Header
	sent.Accepted.Media = b.accepted(sent.Accepted.Media)
	sent.AcceptQuery = b.accepted(sent.AcceptQuery)
	for name, value := range sent.All() {
		switch name {
		case "Vary":
			header.Add(name, value)
		case "Cache-Control":
			own := header.Values(name)
			if len(own) == 0 {
				header.Set(name, value)
			}
		default:
			header.Set(name, value)
		}
	}
	if res.Body == nil {
		w.WriteHeader(res.Status)
		return
	}
	result, encoded := res.Body.(exchange.QueryResult)
	if encoded {
		b.sendBytes(w, r, res.Status, result.Media, result.Data)
		return
	}
	result, _, refused := b.inCodec(r, res.Body)
	if result.Media != "" {
		b.reportRefused(r, refused)
		b.sendBytes(w, r, res.Status, result.Media, result.Data)
		return
	}
	text, isText := res.Body.(exchange.JSONText)
	if isText {
		b.reportRefused(r, refused)
		b.sendText(w, r, res.Status, text)
		return
	}
	body, err := b.encode(r, encoder{json: b.json}, res.Body)
	if err != nil {
		b.onError(w, r, err)
		return
	}
	b.reportRefused(r, refused)
	b.sendBytes(w, r, res.Status, httpjson.MediaType, body)
}

func (b *Binding) sendBytes(w http.ResponseWriter, r *http.Request, status int, media string, body []byte) {
	header := w.Header()
	header.Set("Content-Type", media)
	header.Set("Content-Length", strconv.Itoa(len(body)))
	w.WriteHeader(status)
	_, err := w.Write(body)
	if err != nil {
		b.reportError(r, fmt.Errorf("quarryhttp: writing %d response: %w", status, err))
	}
}

// accepted is media, the types a route reads a body in, then each type a
// codec reads as one of them, codec by codec.
func (b *Binding) accepted(media []string) []string {
	if len(media) == 0 || len(b.codecs) == 0 {
		return media
	}
	all := slices.Clone(media)
	for _, c := range b.codecs {
		for _, jsonMedia := range media {
			carried, ok := c.carries[jsonMedia]
			if ok {
				all = append(all, carried)
			}
		}
	}
	return all
}

// sendText writes text, an answer in JSON already, as it is: nothing is
// encoded or copied before it is written.
func (b *Binding) sendText(w http.ResponseWriter, r *http.Request, status int, text exchange.JSONText) {
	header := w.Header()
	header.Set("Content-Type", httpjson.MediaType)
	// The newline json.Encoder ends a value with, as encoding/json's answers
	// end.
	header.Set("Content-Length", strconv.Itoa(text.Len()+1))
	w.WriteHeader(status)
	_, err := text.WriteTo(w)
	if err == nil {
		_, err = io.WriteString(w, "\n")
	}
	if err != nil {
		b.reportError(r, fmt.Errorf("quarryhttp: writing %d response: %w", status, err))
	}
}

// encoder is the encoding an answer is written in: JSON, by json, when
// codec is nil.
type encoder struct {
	json  JSONEncoder
	codec *codec
}

// encode is v in e: as the binding's JSON encoder or the codec writes it.
// A problem whose details do not encode is encoded without the ones that do
// not, and reported.
func (b *Binding) encode(r *http.Request, e encoder, v any) ([]byte, error) {
	body, err := e.encode(v)
	if err == nil {
		return body, nil
	}
	problem, ok := v.(client.Error)
	if !ok || len(problem.Details) == 0 {
		err = fmt.Errorf("quarryhttp: encoding %s: %w", gowalker.TypeText(reflect.TypeOf(v)), err)
		return nil, err
	}
	// Code, Message, Path and Index always encode, so only Details failed.
	kept, dropped := encodableDetails(e, problem.Details)
	problem.Details = kept
	body, keptErr := e.encode(problem)
	if keptErr != nil {
		// Each entry encoded alone but not together: a MarshalJSON that
		// fails only sometimes. Answer without any.
		dropped = errors.Join(dropped, fmt.Errorf("every other entry: %w", keptErr))
		problem.Details = nil
		body, keptErr = e.encode(problem)
	}
	if keptErr != nil {
		err = fmt.Errorf("quarryhttp: encoding a problem without details: %w", keptErr)
		return nil, err
	}
	if dropped == nil {
		// Every entry encoded on the second try; the first failure is the
		// cause.
		dropped = err
	}
	b.reportError(r, fmt.Errorf("quarryhttp: answering %s: %w: %w", string(problem.Code), ErrUnencodableDetails, dropped))
	return body, nil
}

func (e encoder) encode(v any) ([]byte, error) {
	if e.codec != nil {
		body, err := e.codec.Encode(v)
		return body, err
	}
	body, err := e.json.Encode(v)
	return body, err
}

// encodableDetails returns the entries of details e encodes, and an error
// naming each one it does not.
func encodableDetails(e encoder, details map[string]any) (map[string]any, error) {
	kept := make(map[string]any, len(details))
	var dropped []error
	for _, key := range slices.Sorted(maps.Keys(details)) {
		_, err := e.encode(details[key])
		if err != nil {
			dropped = append(dropped, fmt.Errorf("details[%q]: %w", key, err))
			continue
		}
		kept[key] = details[key]
	}
	err := errors.Join(dropped...)
	return kept, err
}

// queryEncoder encodes a QUERY's page for r, as Send does an answer's body,
// but that a page r accepts in no encoding that carries it is a zero
// QueryResult, which exchange answers 406.
func (b *Binding) queryEncoder(r *http.Request) func(any) (exchange.QueryResult, error) {
	encode := func(page any) (exchange.QueryResult, error) {
		result, acceptable, refused := b.inCodec(r, page)
		if result.Media != "" {
			b.reportRefused(r, refused)
			return result, nil
		}
		if !acceptable && len(refused) == 0 {
			return exchange.QueryResult{}, nil
		}
		// Encoded even where r does not accept JSON: a page that does not
		// encode at all is the server's failure and no 406.
		body, err := b.encode(r, encoder{json: b.json}, page)
		if err != nil {
			return exchange.QueryResult{}, err
		}
		b.reportRefused(r, refused)
		if !acceptable {
			return exchange.QueryResult{}, nil
		}
		result = exchange.QueryResult{Media: httpjson.MediaType, Data: body}
		return result, nil
	}
	return encode
}

// inCodec is v in the codec r's Accept prefers of those that carry v, and a
// zero result when the answer is JSON's, with whether r accepts JSON. A
// codec's encoding may hold fewer values than JSON, and one that refuses v
// is no encoding this answer is available in: r is negotiated again without
// it, and its error is in refused.
func (b *Binding) inCodec(r *http.Request, v any) (result exchange.QueryResult, acceptable bool, refused []error) {
	codecs, offers := b.codecs, b.offers
	chosen, acceptable := negotiate(r, offers)
	for chosen > 0 {
		selected := codecs[chosen-1]
		body, err := b.encode(r, encoder{json: b.json, codec: &selected}, v)
		if err == nil {
			result = exchange.QueryResult{Media: selected.ContentType(), Data: body}
			return result, acceptable, refused
		}
		refused = append(refused, fmt.Errorf("%w: %s: %w", ErrCodecRefused, selected.media, err))
		codecs = slices.Concat(codecs[:chosen-1], codecs[chosen:])
		offers = slices.Concat(offers[:chosen], offers[chosen+1:])
		chosen, acceptable = negotiate(r, offers)
	}
	return exchange.QueryResult{}, acceptable, refused
}

// reportRefused hands the reporter each codec's refusal of an answer that
// was then encoded without it.
func (b *Binding) reportRefused(r *http.Request, refused []error) {
	for _, err := range refused {
		b.reportError(r, err)
	}
}

// negotiate is the index of the encoding of offers, JSON's media type and
// then the codecs' in the order they were added, that r's Accept prefers
// (exchange.Negotiate). When none is acceptable it is JSON's, 0, and false:
// a QUERY refuses, and any other method falls back.
func negotiate(r *http.Request, offers []string) (int, bool) {
	if len(offers) == 1 && r.Method != "QUERY" {
		return 0, true
	}
	i, acceptable := exchange.Negotiate(r.Header.Values("Accept"), offers)
	return i, acceptable
}
