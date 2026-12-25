package httpx

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"slices"
	"strings"

	"github.com/ashtonian/pkg/httpx/internal/cfgerr"
	"github.com/ashtonian/pkg/httpx/internal/semantics"
)

// ContentTypeProblemJSON is the RFC 9457 JSON problem-details media type.
const ContentTypeProblemJSON = "application/problem+json"

// ErrNotProblem is returned by DecodeProblem for a response that holds no
// accepted problem details.
var ErrNotProblem = errors.New("httpx: response is not problem details")

// ErrProblemExtensionNotFound means a problem has no extension by that name.
var ErrProblemExtensionNotFound = errors.New("httpx: problem extension not found")

// Problem is an RFC 9457 object. Status is advisory and never replaces the
// response's HTTP status. Extensions retain their JSON until explicitly decoded.
// All server-supplied text is untrusted, including the title returned by Error.
type Problem struct {
	Type       string                     `json:"type"`
	Title      string                     `json:"title,omitempty"`
	Status     int                        `json:"status,omitempty"`
	Detail     string                     `json:"detail,omitempty"`
	Instance   string                     `json:"instance,omitempty"`
	Extensions map[string]json.RawMessage `json:"-"`
}

// Error describes the problem without automatically including its detail,
// instance or extensions. Inspect those fields explicitly when appropriate.
func (p *Problem) Error() string {
	if p == nil {
		return "httpx: problem details"
	}
	title := p.Title
	if title == "" {
		title = http.StatusText(p.Status)
	}
	if title == "" {
		title = p.Type
	}
	if title == "" {
		title = "problem details"
	}
	if p.Status != 0 {
		msg := fmt.Sprintf("httpx: %s (status %d)", title, p.Status)
		return msg
	}
	msg := "httpx: " + title
	return msg
}

// Extension decodes one member into v using encoding/json. An absent member
// returns ErrProblemExtensionNotFound; an explicit null remains a JSON null.
func (p *Problem) Extension(name string, v any) error {
	if p != nil {
		raw, ok := p.Extensions[name]
		if ok {
			err := json.Unmarshal(raw, v)
			if err != nil {
				err = fmt.Errorf("problem extension %q: %w", name, err)
				return err
			}
			return nil
		}
	}
	err := fmt.Errorf("%w: %q", ErrProblemExtensionNotFound, name)
	return err
}

// UnmarshalJSON reads one object, defaulting a missing or empty type to
// about:blank. RFC 9457 requires standard members of the wrong JSON type to
// be ignored.
func (p *Problem) UnmarshalJSON(data []byte) error {
	var members map[string]json.RawMessage
	err := json.Unmarshal(data, &members)
	if err != nil {
		return err
	}
	if members == nil {
		err = errors.New("httpx: problem details must be an object")
		return err
	}
	result := Problem{Type: "about:blank"}
	for name, raw := range members {
		var target *string
		switch name {
		case "type":
			target = &result.Type
		case "title":
			target = &result.Title
		case "detail":
			target = &result.Detail
		case "instance":
			target = &result.Instance
		case "status":
			result.Status, _ = problemStatus(raw)
			delete(members, name)
			continue
		default:
			continue
		}
		// null is not a string; leave the default in place.
		if len(raw) > 0 && raw[0] == '"' {
			err = json.Unmarshal(raw, target)
			if err != nil {
				return err
			}
		}
		delete(members, name)
	}
	// An empty type names no problem type; resolved as a URI reference it
	// would become the request's own URL. Servers that marshal a zero-value
	// string mean the type is absent.
	if result.Type == "" {
		result.Type = "about:blank"
	}
	if len(members) != 0 {
		result.Extensions = members
	}
	*p = result
	return nil
}

// problemStatus is a status member that holds an HTTP status code. JSON
// permits integral numbers written with a fraction or exponent; only HTTP
// status codes have meaning in this member.
func problemStatus(raw json.RawMessage) (int, bool) {
	var status float64
	err := json.Unmarshal(raw, &status)
	matched := err == nil && status >= 100 && status <= 599 && math.Trunc(status) == status
	if !matched {
		return 0, false
	}
	code := int(status)
	return code, true
}

// isProblemDocument reports whether data, sent as application/json, is
// recognisably a problem: a JSON object whose type is an absolute URI, or
// whose title is a string beside an HTTP status. application/json names no
// format, and a lone status or a bare-word type is common in other error
// formats, so neither is enough. testdata/error_bodies.json holds the cases.
func isProblemDocument(data []byte) bool {
	var members map[string]json.RawMessage
	err := json.Unmarshal(data, &members)
	// null decodes to a nil map without an error.
	if err != nil || members == nil {
		return false
	}
	typ, typed := stringMember(members, "type")
	if typed && isAbsoluteURI(typ) {
		return true
	}
	_, titled := stringMember(members, "title")
	_, hasStatus := problemStatus(members["status"])
	recognised := titled && hasStatus
	return recognised
}

// stringMember is the member name of an object when it is a JSON string.
func stringMember(members map[string]json.RawMessage, name string) (string, bool) {
	raw := members[name]
	if len(raw) == 0 || raw[0] != '"' {
		return "", false
	}
	var value string
	err := json.Unmarshal(raw, &value)
	if err != nil {
		return "", false
	}
	return value, true
}

// isAbsoluteURI reports whether ref starts with an RFC 3986 scheme and its
// colon.
func isAbsoluteURI(ref string) bool {
	scheme, _, found := strings.Cut(ref, ":")
	if !found || scheme == "" {
		return false
	}
	for i, c := range scheme {
		letter := ('a' <= c && c <= 'z') || ('A' <= c && c <= 'Z')
		trailing := ('0' <= c && c <= '9') || c == '+' || c == '.' || c == '-'
		valid := letter || (i > 0 && trailing)
		if !valid {
			return false
		}
	}
	return true
}

// resolutionBase is the URL a problem's relative URIs resolve against: the
// URL that answered, without its credentials, query and fragment. A
// fragment-only reference resolved against the whole URL keeps its query,
// and either would carry secrets into the problem's type and Error.
func resolutionBase(answered *url.URL) *url.URL {
	stripped := *answered
	stripped.User = nil
	stripped.RawQuery, stripped.ForceQuery = "", false
	stripped.Fragment, stripped.RawFragment = "", ""
	base := &stripped
	return base
}

// MarshalJSON writes extension members alongside standard members. Extensions
// cannot override any of the five reserved standard names.
func (p Problem) MarshalJSON() ([]byte, error) {
	type standard Problem
	data, err := json.Marshal(standard(p))
	if err != nil {
		return nil, err
	}
	var members map[string]json.RawMessage
	err = json.Unmarshal(data, &members)
	if err != nil {
		return nil, err
	}
	for name, raw := range p.Extensions {
		switch name {
		case "type", "title", "status", "detail", "instance":
			continue
		}
		members[name] = raw
	}
	buf, err := json.Marshal(members)
	return buf, err
}

// WithProblemErrors makes the [*StatusError] a typed request helper or
// [Delete] returns wrap the *Problem its response holds, for errors.As to
// reach, and adds the problem media types to the automatic Accept. For a
// malformed problem it wraps the decoding error. A response in another media
// type, or to a HEAD, holds no problem.
func WithProblemErrors() DecodeOption {
	decodeOption := func(c *decodeConfig) { c.problemErrors = true }
	return decodeOption
}

// WithProblemMediaTypes accepts additional exact JSON media types as problem
// documents. Values must be application/json or end in +json, without parameters.
// A +json type is taken as a problem type: every document sent as it is one.
// application/json names no format, so a document sent as it is a problem only
// when it is recognisably one: its type an absolute URI, or its title a string
// beside an HTTP status. Any other application/json document returns
// ErrNotProblem, its body read and replayable.
func WithProblemMediaTypes(mediaTypes ...string) DecodeOption {
	values := slices.Clone(mediaTypes)
	decodeOption := func(c *decodeConfig) { c.problemMediaTypes = append(c.problemMediaTypes, values...) }
	return decodeOption
}

// DecodeProblem decodes an accepted problem media type, regardless of status.
// The default is application/problem+json, with optional media-type parameters.
// Other media types return ErrNotProblem without reading or closing the body;
// an accepted application/json document that is not recognisably a problem
// (WithProblemMediaTypes) returns ErrNotProblem after reading, its body
// replaying the bytes read. WithMaxResponseBytes and body retention/closure
// follow DecodeResponse: a fully read body is closed and replayed; an
// oversized body remains readable in full and must be closed by the caller.
// Relative Type/Instance URIs are resolved against resp.Request.URL, without
// its credentials, query and fragment, when available, without fetching them.
func DecodeProblem(resp *http.Response, opts ...DecodeOption) (*Problem, error) {
	cfg, err := newDecodeConfig(opts)
	if err != nil {
		return nil, err
	}
	problem, err := decodeProblem(resp, cfg)
	return problem, err
}

func decodeProblem(resp *http.Response, cfg decodeConfig) (*Problem, error) {
	if resp == nil {
		err := cfgerr.Invalid("DecodeProblem: response is nil")
		return nil, err
	}
	mediaType, err := cfg.problemMediaType(resp.Header)
	if err != nil {
		return nil, err
	}
	if resp.Body == nil {
		return nil, io.EOF
	}
	data, err := readBody(resp, cfg.maxBytes)
	if err != nil {
		return nil, err
	}
	problem, err := parseProblem(data, mediaType, resp.Request)
	return problem, err
}

// problemMediaType returns a response's media type when this call accepts it
// as problem details, and ErrNotProblem when it does not.
func (c *decodeConfig) problemMediaType(header http.Header) (string, error) {
	mediaType, err := semantics.MediaTypeKey(header.Get("Content-Type"))
	if err != nil {
		return "", ErrNotProblem
	}
	accepted := mediaType == ContentTypeProblemJSON || slices.Contains(c.problemMediaTypes, mediaType)
	if !accepted {
		return "", ErrNotProblem
	}
	return mediaType, nil
}

// parseProblem decodes a document of an accepted media type, resolving its
// URIs against the URL of the request it answers, if known.
func parseProblem(data []byte, mediaType string, req *http.Request) (*Problem, error) {
	if mediaType == ContentTypeJSON && !isProblemDocument(data) {
		return nil, ErrNotProblem
	}
	var problem Problem
	err := json.Unmarshal(data, &problem)
	if err != nil {
		err = fmt.Errorf("decode problem details: %w", err)
		return nil, err
	}
	if req != nil && req.URL != nil {
		base := resolutionBase(req.URL)
		for _, field := range []*string{&problem.Type, &problem.Instance} {
			if *field == "" {
				continue
			}
			ref, parseErr := url.Parse(*field)
			if parseErr == nil {
				*field = base.ResolveReference(ref).String()
			}
		}
	}
	p := &problem
	return p, nil
}
