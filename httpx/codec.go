package httpx

import (
	"bytes"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"

	"github.com/ashtonian/pkg/httpx/internal/semantics"
)

// ErrNoCodec is returned when the call has no codec for the response
// content type, or when a response has a body and names no usable type.
var ErrNoCodec = errors.New("httpx: no codec for content type")

// Built-in codec singletons (stdlib only).
var (
	JSON Codec = jsonCodec{}
	XML  Codec = xmlCodec{}
)

// builtinAccept is the Accept value of the codecs builtinCodec returns.
const builtinAccept = ContentTypeJSON + ", " + ContentTypeXML

// builtinCodec returns the codec a typed helper decodes media type key with
// when the call selects none. It returns the codec types' own values, so
// assigning to JSON or XML changes no call.
func builtinCodec(key string) (Codec, bool) {
	switch key {
	case ContentTypeJSON:
		return jsonCodec{}, true
	case ContentTypeXML:
		return xmlCodec{}, true
	default:
		return nil, false
	}
}

// jsonCodec is the default JSON codec.
type jsonCodec struct{}

func (jsonCodec) ContentType() string { return ContentTypeJSON }

func (jsonCodec) Encode(v any) ([]byte, error) {
	data, err := json.Marshal(v)
	return data, err
}

func (jsonCodec) Decode(data []byte, v any) error {
	err := json.Unmarshal(data, v)
	return err
}

// xmlCodec is the default XML codec.
type xmlCodec struct{}

func (xmlCodec) ContentType() string { return ContentTypeXML }

func (xmlCodec) Encode(v any) ([]byte, error) {
	data, err := xml.Marshal(v)
	return data, err
}

func (xmlCodec) Decode(data []byte, v any) error {
	err := xml.Unmarshal(data, v)
	return err
}

// EncodeRequest encodes v into req's body, replacing any body req had: it
// closes the old one and sets Body, GetBody and ContentLength together, so a
// retry or a 307/308 redirect replays the new payload.
func EncodeRequest(req *http.Request, codec Codec, v any) error {
	data, err := codec.Encode(v)
	if err != nil {
		return err
	}
	if req.Body != nil {
		// The replaced body is discarded unread; its close error says
		// nothing about the request being built.
		_ = req.Body.Close()
	}
	req.ContentLength = int64(len(data))
	req.GetBody = func() (io.ReadCloser, error) {
		if len(data) == 0 {
			return http.NoBody, nil
		}
		nopCloser := io.NopCloser(bytes.NewReader(data))
		return nopCloser, nil
	}
	req.Body, _ = req.GetBody()
	req.Header.Set("Content-Type", codec.ContentType())
	return nil
}

// DecodeResponse reads resp.Body up to WithMaxResponseBytes (default
// DefaultMaxResponseBytes) and decodes it into v. Afterwards resp.Body holds
// the bytes read. A larger body fails with ErrResponseTooLarge and resp.Body
// still reads the whole body; the caller must close it. A body codec cannot
// decode is a [*DecodeError].
// Unlike the typed request helpers, DecodeResponse does not check the status,
// request method or Content-Type; the caller selects the body and codec.
func DecodeResponse(resp *http.Response, codec Codec, v any, opts ...DecodeOption) error {
	cfg, err := newDecodeConfig(opts)
	if err != nil {
		return err
	}
	data, err := readBody(resp, cfg.maxBytes)
	if err != nil {
		return err
	}
	err = codec.Decode(data, v)
	if err != nil {
		err = newDecodeError(resp.StatusCode, responseMediaType(resp), err)
		return err
	}
	return nil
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
	key, err := semantics.MediaTypeKey(contentType)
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

// ContentType constants for codecs.
const (
	ContentTypeJSON        = "application/json"
	ContentTypeXML         = "application/xml"
	ContentTypeMsgpack     = "application/msgpack"
	ContentTypeProtobuf    = "application/protobuf"
	ContentTypeFormURL     = "application/x-www-form-urlencoded"
	ContentTypeOctetStream = "application/octet-stream"
)

// Codec handles encoding/decoding for a content type.
type Codec interface {
	ContentType() string
	Encode(v any) ([]byte, error)
	Decode(data []byte, v any) error
}
