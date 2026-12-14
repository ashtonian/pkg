package client

import (
	"encoding/json"
	"math"
	"net/url"
	"strings"
)

// ProblemMediaType is the RFC 9457 JSON problem details media type.
const ProblemMediaType = "application/problem+json"

// Problem is an RFC 9457 problem details document a refused request was
// answered with (Error.Problem). A standard member of the wrong JSON type
// is dropped, as the RFC requires; every other member is kept, as sent, in
// Extensions. All of it is server-supplied, untrusted text.
type Problem struct {
	// Type is the problem type URI, resolved against the answer's URL
	// without its credentials, query and fragment; "about:blank" when
	// absent or empty.
	Type  string
	Title string
	// Status is the status the document states, 0 for none. It is
	// advisory: Error.Status is the answer's.
	Status int
	Detail string
	// Instance is the URI of this occurrence, resolved as Type is.
	Instance string
	// Extensions are the members beside the five the RFC defines, by name.
	Extensions map[string]json.RawMessage
}

// FieldError is one entry of a problem's errors extension (RFC 9457 §3),
// with the members it names, each one the entry sends as a string.
type FieldError struct {
	// Pointer is the JSON Pointer to the request member at fault, as sent
	// ("#/age" or "/age").
	Pointer string
	Detail  string
	// Code is the entry's own error code, such as a parse E-code.
	Code Code
}

// aboutBlank is the problem type of a document that names none: it states
// nothing beyond the HTTP status.
const aboutBlank = "about:blank"

// isProblemStandardMember reports whether name is a member RFC 9457
// defines; every other one is an extension.
func isProblemStandardMember(name string) bool {
	switch name {
	case "type", "title", "status", "detail", "instance":
		return true
	}
	return false
}

// isProblem reports whether an answer is an RFC 9457 problem document: sent
// as application/problem+json, or a JSON object that is unmistakably one,
// its type an absolute URI or its title a string beside an HTTP status. A
// lone status or a bare-word type is common in other error envelopes, so
// neither is enough. The TypeScript SDK (sdk/ts/src/core/problem.ts) and
// httpx's DecodeProblem, for application/json, hold the same rule, and all
// three replay testdata/error_bodies.json.
func isProblem(contentType string, members map[string]json.RawMessage) bool {
	if isProblemMediaType(contentType) {
		return true
	}
	var typ string
	if decodeMember(members, "type", &typ) && isAbsoluteURI(typ) {
		return true
	}
	var title string
	_, hasStatus := httpStatus(members)
	titled := decodeMember(members, "title", &title) && hasStatus
	return titled
}

// isProblemMediaType reports whether a Content-Type field names the problem
// media type, in any case and with any parameters.
func isProblemMediaType(contentType string) bool {
	mediaType, _, _ := strings.Cut(contentType, ";")
	trimmed := strings.TrimSpace(mediaType)
	ok := strings.EqualFold(trimmed, ProblemMediaType)
	return ok
}

// isAbsoluteURI reports whether ref starts with an RFC 3986 scheme and its
// colon.
func isAbsoluteURI(ref string) bool {
	scheme, _, found := strings.Cut(ref, ":")
	if !found || scheme == "" {
		return false
	}
	for i, c := range scheme {
		switch {
		case isASCIILetter(c):
		case i > 0 && (isASCIIDigit(c) || c == '+' || c == '.' || c == '-'):
		default:
			return false
		}
	}
	return true
}

func isASCIILetter(c rune) bool {
	ok := ('a' <= c && c <= 'z') || ('A' <= c && c <= 'Z')
	return ok
}

func isASCIIDigit(c rune) bool {
	ok := '0' <= c && c <= '9'
	return ok
}

// httpStatus is a document's status member when it is an HTTP status code:
// an integral JSON number from 100 to 599, which JSON may write with a
// fraction or an exponent (404.0, 4.04e2).
func httpStatus(members map[string]json.RawMessage) (int, bool) {
	var status float64
	if !decodeMember(members, "status", &status) {
		return 0, false
	}
	whole := math.Trunc(status) == status
	if status < 100 || status > 599 || !whole {
		return 0, false
	}
	code := int(status)
	return code, true
}

// readProblem is the problem document members hold. Relative type and
// instance URIs resolve against base (resolveReference), which empty
// leaves them as sent.
func readProblem(members map[string]json.RawMessage, base string) *Problem {
	problem := &Problem{Type: aboutBlank, Extensions: map[string]json.RawMessage{}}
	for name, raw := range members {
		if !isProblemStandardMember(name) {
			problem.Extensions[name] = raw
		}
	}
	var typ string
	decodeMember(members, "type", &typ)
	// An empty type would resolve to the answer's URL.
	if typ != "" {
		problem.Type = resolveReference(typ, base)
	}
	decodeMember(members, "title", &problem.Title)
	problem.Status, _ = httpStatus(members)
	decodeMember(members, "detail", &problem.Detail)
	var instance string
	decodeMember(members, "instance", &instance)
	if instance != "" {
		problem.Instance = resolveReference(instance, base)
	}
	return problem
}

// resolveReference is ref resolved against base without its credentials,
// query and fragment, or ref as sent when base is empty or either does not
// parse. A fragment-only reference resolved against the whole URL keeps its
// query, which holds a list's filter and search text, and that URI becomes
// the Code.
func resolveReference(ref, base string) string {
	if base == "" {
		return ref
	}
	baseURL, err := url.Parse(base)
	if err != nil {
		return ref
	}
	baseURL.User = nil
	baseURL.RawQuery, baseURL.ForceQuery = "", false
	baseURL.Fragment, baseURL.RawFragment = "", ""
	refURL, err := url.Parse(ref)
	if err != nil {
		return ref
	}
	resolved := baseURL.ResolveReference(refURL)
	text := resolved.String()
	return text
}

// problemFieldErrors are the object entries of a problem's errors
// extension, with the members FieldError names; the rest stays in
// Extensions.
func problemFieldErrors(problem *Problem) []FieldError {
	var entries []json.RawMessage
	if !decodeMember(problem.Extensions, "errors", &entries) {
		return nil
	}
	var fieldErrors []FieldError
	for _, raw := range entries {
		var entry map[string]json.RawMessage
		err := json.Unmarshal(raw, &entry)
		// null decodes to a nil map without an error.
		if err != nil || entry == nil {
			continue
		}
		var fieldError FieldError
		decodeMember(entry, "pointer", &fieldError.Pointer)
		decodeMember(entry, "detail", &fieldError.Detail)
		decodeMember(entry, "code", &fieldError.Code)
		fieldErrors = append(fieldErrors, fieldError)
	}
	return fieldErrors
}

// problemCode is a problem's code: its code extension, else its type.
// about:blank states nothing beyond the HTTP status, so it is no code.
func problemCode(problem *Problem) Code {
	var code Code
	decodeMember(problem.Extensions, "code", &code)
	if code != "" {
		return code
	}
	if problem.Type == aboutBlank {
		return ""
	}
	typeCode := Code(problem.Type)
	return typeCode
}

// problemMessage is a problem's detail, else its title.
func problemMessage(problem *Problem) string {
	if problem.Detail != "" {
		return problem.Detail
	}
	return problem.Title
}
