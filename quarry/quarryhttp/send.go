package quarryhttp

import (
	"errors"
	"fmt"
	"io"
	"maps"
	"mime"
	"net/http"
	"reflect"
	"slices"
	"strconv"
	"strings"

	"github.com/ashtonian/pkg/gowalker"
	"github.com/ashtonian/pkg/quarry/client"
	"github.com/ashtonian/pkg/quarry/exchange"
	"github.com/ashtonian/pkg/quarry/internal/httpfield"
	"github.com/ashtonian/pkg/quarry/internal/httpjson"
)

// Send writes res, exchange's answer to r: its header fields, then its
// status, then its body encoded in the encoding r's Accept prefers among
// JSON and the binding's codecs, JSON when it accepts none of them except
// for QUERY (406), with its Content-Type and Content-Length. The body is encoded before anything
// is written, or, JSON text already (exchange.JSONText) answered in JSON,
// written as it is, its length known. Header fields add to what the
// application set before: Vary's values join its own, and a Cache-Control
// it set is kept, since it knows what an answer depends on and how long it
// holds. A 415's accepted media types (exchange.Accepted) are sent with
// each type a codec reads as one of them after the route's. A problem whose
// details do not encode is answered without them, reported as
// ErrUnencodableDetails; any other body that does not encode goes to the
// error handler, nothing written, as is an answer with no HTTP status (an
// empty Response).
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
	encoder, _ := b.negotiate(r)
	text, isText := res.Body.(exchange.JSONText)
	if isText && encoder.codec == nil {
		b.sendText(w, r, res.Status, text)
		return
	}
	body, err := b.encode(r, encoder, res.Body)
	if err != nil {
		b.onError(w, r, err)
		return
	}
	b.sendBytes(w, r, res.Status, encoder.mediaType(), body)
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

func (e encoder) mediaType() string {
	if e.codec == nil {
		return httpjson.MediaType
	}
	media := e.codec.ContentType()
	return media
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

func (b *Binding) queryEncoder(r *http.Request) func(any) (exchange.QueryResult, error) {
	selected, acceptable := b.negotiate(r)
	encode := func(page any) (exchange.QueryResult, error) {
		if !acceptable {
			return exchange.QueryResult{}, nil
		}
		body, err := selected.encode(page)
		result := exchange.QueryResult{Media: selected.mediaType(), Data: body}
		return result, err
	}
	return encode
}

// negotiate is the encoding r's Accept prefers (RFC 9110 §12.5.1): the
// highest quality among JSON and the codecs, JSON first and then the
// codecs in the order they were added among equals. No match returns
// JSON and false so older methods can keep their fallback.
func (b *Binding) negotiate(r *http.Request) (encoder, bool) {
	accept := r.Header.Values("Accept")
	inJSON := encoder{json: b.json}
	if len(accept) == 0 || len(b.codecs) == 0 && r.Method != "QUERY" {
		return inJSON, true
	}
	ranges := mediaRanges(accept)
	best := inJSON
	bestQuality := quality(ranges, httpjson.MediaType, nil)
	for i := range b.codecs {
		c := &b.codecs[i]
		q := quality(ranges, c.media, c.params)
		if q > bestQuality {
			best = encoder{json: b.json, codec: c}
			bestQuality = q
		}
	}
	acceptable := bestQuality > 0
	return best, acceptable
}

// mediaRange is one element of an Accept field: a media type, "type/*" or
// "*/*", and its quality, 0 to 1000.
type mediaRange struct {
	kind, subtype string
	params        map[string]string
	quality       int
}

// mediaRanges reads every element of values, Accept fields; an element
// that does not read is skipped.
func mediaRanges(values []string) []mediaRange {
	var ranges []mediaRange
	for _, value := range values {
		for _, element := range httpfield.Split(value, ',') {
			media, params, err := mime.ParseMediaType(strings.TrimSpace(element))
			if err != nil {
				continue
			}
			kind, subtype, _ := strings.Cut(media, "/")
			q := qualityValue(params["q"])
			delete(params, "q")
			ranges = append(ranges, mediaRange{kind: kind, subtype: subtype, params: params, quality: q})
		}
	}
	return ranges
}

// qualityValue is a qvalue's text in thousandths: 1000 for none, and 0 for
// text that is no qvalue.
func qualityValue(text string) int {
	if text == "" {
		return 1000
	}
	q, err := strconv.ParseFloat(text, 64)
	if err != nil || q < 0 || q > 1 {
		return 0
	}
	thousandths := int(q * 1000)
	return thousandths
}

// quality is the quality ranges give media: the most specific range's
// that matches it (RFC 9110 §12.5.1), 0 for none.
func quality(ranges []mediaRange, media string, params map[string]string) int {
	kind, subtype, _ := strings.Cut(media, "/")
	best, specificity, parameters := 0, -1, 0
	for _, mr := range ranges {
		matched := 0
		switch {
		case mr.kind == kind && mr.subtype == subtype:
			matched = 2
		case mr.kind == kind && mr.subtype == "*":
			matched = 1
		case mr.kind == "*" && mr.subtype == "*":
			matched = 0
		default:
			continue
		}
		if matched < specificity || matched == specificity && len(mr.params) <= parameters {
			continue
		}
		if mr.matchesParams(params) {
			best, specificity, parameters = mr.quality, matched, len(mr.params)
		}
	}
	return best
}

func (mr mediaRange) matchesParams(params map[string]string) bool {
	for name, want := range mr.params {
		got, ok := params[name]
		if !ok {
			return false
		}
		if name == "charset" && strings.EqualFold(want, got) {
			continue
		}
		if want != got {
			return false
		}
	}
	return true
}
