package httpx

import (
	"bytes"
	"fmt"
	"io"
	"mime"
	"net/http"
	"slices"
	"strings"
)

// DefaultMaxResponseBytes bounds how much of a response body the decoding
// helpers read.
const DefaultMaxResponseBytes int64 = 10 << 20

// DecodeOption configures the typed request helpers ([Get], [Query], [Post],
// [Put], [Patch] and [Do]), [Delete], [DecodeResponse] and [DecodeProblem].
type DecodeOption func(*decodeConfig)

type decodeConfig struct {
	maxBytes          int64
	problemErrors     bool
	problemMediaTypes []string
	acceptedStatuses  []int
	selectsCodecs     bool
	responseCodecs    []Codec
	// selected is responseCodecs validated and keyed by media type.
	selected []selectedCodec
}

type selectedCodec struct {
	key   string
	codec Codec
}

// WithMaxResponseBytes caps the response body a helper reads before
// decoding. A larger body fails with ErrResponseTooLarge instead of being
// decoded from a prefix. Default DefaultMaxResponseBytes.
func WithMaxResponseBytes(n int64) DecodeOption {
	decodeOption := func(c *decodeConfig) { c.maxBytes = n }
	return decodeOption
}

func newDecodeConfig(opts []DecodeOption) (decodeConfig, error) {
	c := decodeConfig{maxBytes: DefaultMaxResponseBytes}
	for _, opt := range opts {
		opt(&c)
	}
	if c.maxBytes < 1 {
		err := invalidConfig("decode: WithMaxResponseBytes must be >= 1, got %d", c.maxBytes)
		return c, err
	}
	for i, value := range c.problemMediaTypes {
		mediaType, parameters, err := mime.ParseMediaType(value)
		_, subtype, hasSubtype := strings.Cut(mediaType, "/")
		if err != nil || !hasSubtype || subtype == "" || strings.Contains(mediaType, "*") || len(parameters) != 0 || (mediaType != ContentTypeJSON && !strings.HasSuffix(mediaType, "+json")) {
			err = invalidConfig("decode: problem media type must be a JSON media type without parameters")
			return c, err
		}
		c.problemMediaTypes[i] = mediaType
	}
	for _, code := range c.acceptedStatuses {
		if code < 300 || code > 999 {
			err := invalidConfig("decode: WithAcceptedStatus takes statuses from 300 up, got %d", code)
			return c, err
		}
	}
	if c.selectsCodecs {
		if len(c.responseCodecs) == 0 {
			err := invalidConfig("decode: WithResponseCodecs needs at least one codec")
			return c, err
		}
		c.selected = make([]selectedCodec, 0, len(c.responseCodecs))
		for _, codec := range c.responseCodecs {
			if codec == nil {
				err := invalidConfig("decode: WithResponseCodecs with a nil codec")
				return c, err
			}
			key, err := codecKey(codec)
			if err != nil {
				err = invalidConfig("decode: WithResponseCodecs: %v", err)
				return c, err
			}
			_, taken := c.exactCodec(key)
			if taken {
				err = invalidConfig("decode: WithResponseCodecs names %s twice", key)
				return c, err
			}
			c.selected = append(c.selected, selectedCodec{key: key, codec: codec})
		}
	}
	return c, nil
}

// WithResponseCodecs selects the codecs a typed request helper may decode a
// successful response with, in the order its automatic Accept lists them.
// The selection matches a response as [Do] describes, so JSON alone decodes a
// +json type too. A response it does not match returns ErrNoCodec, even when a
// built-in codec decodes its media type. Without this option the helpers
// decode JSON and XML. Repeated options add to the selection. A nil codec, a
// media type named twice in any spelling, or an empty selection is
// ErrInvalidConfig.
//
// The option is a value: to give every call of one client the same codecs,
// build it where the client is built and pass it to each call.
// An explicit Accept header on the request is sent unchanged; the selection
// still decides which responses decode. DecodeResponse and DecodeProblem,
// which are given their decoding policy, ignore it.
func WithResponseCodecs(selection ...Codec) DecodeOption {
	selection = slices.Clone(selection)
	decodeOption := func(c *decodeConfig) {
		c.selectsCodecs = true
		c.responseCodecs = append(c.responseCodecs, selection...)
	}
	return decodeOption
}

// codecFor returns the codec this call decodes a response of media type key
// with: the media type's own, or else the one for the format it is written in.
func (c *decodeConfig) codecFor(key string) (Codec, bool) {
	codec, ok := c.exactCodec(key)
	if ok {
		return codec, true
	}
	format, ok := formatKey(key)
	if !ok {
		return nil, false
	}
	codec, ok = c.exactCodec(format)
	return codec, ok
}

// exactCodec returns the codec whose own media type is key: the selected one,
// or without a selection the built-in one.
func (c *decodeConfig) exactCodec(key string) (Codec, bool) {
	if !c.selectsCodecs {
		codec, ok := builtinCodec(key)
		return codec, ok
	}
	for _, s := range c.selected {
		if s.key == key {
			return s.codec, true
		}
	}
	return nil, false
}

// accept returns the Accept value a typed helper sends on a request that
// names none: the media types it can decode, then, with problem errors on,
// the problem media types it accepts, each listed once.
func (c *decodeConfig) accept() string {
	if !c.selectsCodecs && !c.problemErrors {
		return builtinAccept
	}
	var types []string
	if c.selectsCodecs {
		for _, s := range c.selected {
			types = append(types, s.key)
		}
	} else {
		types = []string{ContentTypeJSON, ContentTypeXML}
	}
	if c.problemErrors {
		for _, problem := range append([]string{ContentTypeProblemJSON}, c.problemMediaTypes...) {
			if !slices.Contains(types, problem) {
				types = append(types, problem)
			}
		}
	}
	accept := strings.Join(types, ", ")
	return accept
}

// ReadAtMost reads r to its end when it holds at most limit bytes. A larger
// input fails with ErrResponseTooLarge rather than returning a prefix, so a
// truncated representation is never mistaken for a whole one. limit must be
// at least 1.
func ReadAtMost(r io.Reader, limit int64) ([]byte, error) {
	if limit < 1 {
		err := invalidConfig("ReadAtMost: limit must be >= 1, got %d", limit)
		return nil, err
	}
	data, complete, err := readUpTo(r, limit)
	if err != nil {
		return nil, err
	}
	if !complete {
		err = tooLarge(limit)
		return nil, err
	}
	return data, nil
}

// readBody reads resp.Body up to limit bytes for a caller that made the
// request itself and owns the response. It finishes a body it read, or one
// whose read failed. A larger body it leaves to the caller: it returns
// ErrResponseTooLarge, and resp.Body still reads the whole body from the
// start and must be closed.
func readBody(resp *http.Response, limit int64) ([]byte, error) {
	data, complete, err := readUpTo(resp.Body, limit)
	if err == nil && !complete {
		resp.Body = prefixedBody{Reader: io.MultiReader(bytes.NewReader(data), resp.Body), Closer: resp.Body}
		err = tooLarge(limit)
		return nil, err
	}
	finishBody(resp, data, err)
	if err != nil {
		return nil, err
	}
	return data, nil
}

// receivedBody is what arrived of a response body: all of it, or the bytes
// before err ended the read.
type receivedBody struct {
	data []byte
	err  error
}

// receiveBody reads resp.Body up to limit bytes and finishes it whatever the
// outcome, so a caller that drops the response holds no connection. A larger
// body is ErrResponseTooLarge.
func receiveBody(resp *http.Response, limit int64) receivedBody {
	if resp.Body == http.NoBody {
		return receivedBody{}
	}
	if resp.StatusCode == http.StatusSwitchingProtocols {
		// The body is the connection itself. It ends only when the peer hangs
		// up, not with the request's context.
		finishBody(resp, nil, nil)
		return receivedBody{}
	}
	data, complete, err := readUpTo(resp.Body, limit)
	if err == nil && !complete {
		data = data[:limit]
		err = tooLarge(limit)
	}
	finishBody(resp, data, err)
	body := receivedBody{data: data, err: err}
	return body
}

// finishBody closes resp.Body, releasing its connection, and leaves it
// replaying data. After a read that ended in err the replay ends in it too, so
// a prefix cannot pass for the whole body.
func finishBody(resp *http.Response, data []byte, err error) {
	_ = resp.Body.Close() // a close error cannot change what was received
	if err != nil {
		resp.Body = io.NopCloser(io.MultiReader(bytes.NewReader(data), errReader{err}))
		return
	}
	resp.Body = io.NopCloser(bytes.NewReader(data))
}

func tooLarge(limit int64) error {
	err := fmt.Errorf("%w: more than %d bytes", ErrResponseTooLarge, limit)
	return err
}

// decodeInto decodes data into a new T through a pointer to it, as
// DecodeResponse(resp, codec, &v) does, so the codec decides what a pointer T
// holds: JSON null leaves it nil, and the protobuf codec allocates the
// message.
func decodeInto[T any](codec Codec, data []byte) (T, error) {
	var result T
	err := codec.Decode(data, &result)
	if err != nil {
		var zero T
		return zero, err
	}
	return result, nil
}
