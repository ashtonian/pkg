package httpx

import (
	"bytes"
	"io"
	"net/url"
	"reflect"
)

// Body is a request body that [Post], [Put] and [Patch] send unencoded, with
// its media type as Content-Type. Make one with [NewBody] or [NewFormBody].
type Body struct {
	contentType string
	reader      io.Reader
	// encoded is the content when reader is nil. Each request reads it afresh.
	encoded []byte
}

// NewBody returns a body that [Post], [Put] and [Patch] send as reader's
// bytes, with Content-Type set to contentType; an empty contentType sends
// none. A nil *Body sends no body. As with [http.NewRequest], a
// *bytes.Buffer, *bytes.Reader or *strings.Reader replays on a retry or a
// 307/308 redirect; a retry replays any other reader only up to the retry
// layer's [WithMaxReplayBytes].
//
//	result, resp, err := httpx.Post[Import](ctx, client, url, httpx.NewBody("text/csv", file))
func NewBody(contentType string, reader io.Reader) Body {
	body := Body{contentType: contentType, reader: reader}
	return body
}

// NewFormBody returns a body that [Post], [Put] and [Patch] send as an
// application/x-www-form-urlencoded form, its keys sorted. It encodes values
// now, so later changes to them do not reach it, and one Body can be sent any
// number of times. It replays on a retry or a 307/308 redirect.
//
//	token, resp, err := httpx.Post[Token](ctx, client, url, httpx.NewFormBody(form))
func NewFormBody(values url.Values) Body {
	form := values.Encode()
	body := Body{contentType: ContentTypeFormURL, encoded: []byte(form)}
	return body
}

// content returns the reader a request sends. It is one http.NewRequest can
// rewind unless it is the caller's own.
func (b Body) content() io.Reader {
	if b.reader != nil {
		return b.reader
	}
	content := bytes.NewReader(b.encoded)
	return content
}

// encodeBody returns what a typed helper sends for body, as [Post] documents.
// QUERY content is JSON unless its type says otherwise, so there a reader's
// bytes are taken as encoded JSON.
func encodeBody(method string, body any) (Body, error) {
	if isNilPointer(body) {
		return Body{}, nil
	}
	readerType := ""
	if method == MethodQuery {
		readerType = ContentTypeJSON
	}
	switch v := body.(type) {
	case nil:
		return Body{}, nil
	case Body:
		return v, nil
	case *Body:
		return *v, nil
	case url.Values:
		form := NewFormBody(v)
		return form, nil
	case []byte:
		// Nothing says what the bytes are, and JSON would send them as base64.
		err := invalidConfig("a []byte body has no media type: send it with NewBody(contentType, bytes.NewReader(b)), or encoded JSON as json.RawMessage")
		return Body{}, err
	case io.Reader:
		content := NewBody(readerType, v)
		return content, nil
	default:
		data, err := JSON.Encode(v)
		if err != nil {
			return Body{}, err
		}
		contentType := JSON.ContentType()
		content := Body{contentType: contentType, encoded: data}
		return content, nil
	}
}

// isNilPointer reports whether value is a nil pointer in a non-nil interface.
func isNilPointer(value any) bool {
	reflected := reflect.ValueOf(value)
	kind := reflected.Kind()
	nilPointer := kind == reflect.Pointer && reflected.IsNil()
	return nilPointer
}
