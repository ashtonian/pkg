package httpx

import (
	"bytes"
	"encoding/json"
	"encoding/xml"
	"io"
	"net/http"
)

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
// still reads the whole body; the caller must close it.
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
	return err
}
