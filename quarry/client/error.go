package client

import (
	"encoding/json"
	"encoding/json/jsontext"
	"fmt"
	"strings"
)

// Code is a parse error code, the code member of the error body a quarry
// server answers a refused request with. A Code is an errors.Is target for
// *Error: errors.Is(err, client.CodeUnknownField).
type Code string

// Error makes a Code an errors.Is target.
func (c Code) Error() string {
	msg := string(c)
	return msg
}

// The codes quarry answers (quarry.Codes), named as quarry's core package names
// them. This module's tests hold the list equal to the server's catalog
// (quarry's testdata/error_codes.json). An application may answer codes of
// its own beside these.
const (
	CodeQueryTooExpensive      Code = "E2061"
	CodeInvalidArray           Code = "E2062"
	CodeInputTooLarge          Code = "E2063"
	CodeOpNotAllowed           Code = "E2064"
	CodeCursorTooLarge         Code = "E2065"
	CodeTooManyOps             Code = "E2066"
	CodeInvalidListParam       Code = "E2067"
	CodeTestOpSQL              Code = "E2068"
	CodeOpNotSQLCompilable     Code = "E2070"
	CodeUnknownField           Code = "E2071"
	CodeInvalidOperator        Code = "E2072"
	CodeValueTypeMismatch      Code = "E2073"
	CodeDepthExceeded          Code = "E2074"
	CodeInvalidPatchOp         Code = "E2075"
	CodePatchFieldNotFound     Code = "E2076"
	CodePatchValueInvalid      Code = "E2077"
	CodeSchemaNotFound         Code = "E2078"
	CodeSortFieldNotAllowed    Code = "E2079"
	CodeSortFieldLimit         Code = "E2081"
	CodeInvalidCursor          Code = "E2082"
	CodeInvalidRelation        Code = "E2083"
	CodePatchPolicyForbidden   Code = "E2084"
	CodePatchPolicyValue       Code = "E2085"
	CodeInvalidJSON            Code = "E2086"
	CodeInvalidEnumValue       Code = "E2087"
	CodeArrayTooLarge          Code = "E2088"
	CodeMaxConditions          Code = "E2089"
	CodeRequiredMember         Code = "E2090"
	CodeMemberNotWritable      Code = "E2091"
	CodeStoredValueDiffers     Code = "E2092"
	CodeConflict               Code = "E2093"
	CodePreconditionFailed     Code = "E2094"
	CodePreconditionRequired   Code = "E2095"
	CodeTooManyCreateRows      Code = "E2096"
	CodeDuplicateBatchRows     Code = "E2097"
	CodeTooManyRows            Code = "E2098"
	CodeReferenceViolated      Code = "E2099"
	CodeCheckViolated          Code = "E2100"
	CodeNotFound               Code = "E2101"
	CodePreferenceRefused      Code = "E2102"
	CodeConflictTargetUnscoped Code = "E2103"
	CodeConflictTargetFilled   Code = "E2104"
	CodeInvalidGeoCoords       Code = "E2112"
	CodeInvalidDistance        Code = "E2113"
	CodeInvalidGeoPolygon      Code = "E2114"
	CodeGeoNotSupported        Code = "E2115"
	CodeInvalidUUID            Code = "E2116"
	CodeRelationVerbNotAllowed Code = "E2117"
	CodeRelationValueInvalid   Code = "E2118"
	CodeRelationPatchTooLarge  Code = "E2119"
	CodeSchemaEncodingFailed   Code = "E2120"
	CodeSchemaViewFailed       Code = "E2121"
	CodeTenantUnbound          Code = "E2122"
	CodeUnsupportedMediaType   Code = "E2123"
)

// Error is a refused request: the HTTP status and the error body a quarry
// server answers with (quarryhttp's), or the RFC 9457 problem document a
// server whose envelope is one answers with. Match it with errors.As, and
// its code with errors.Is.
type Error struct {
	// Status is the answer's HTTP status; the body does not carry it.
	Status  int    `json:"-"`
	Code    Code   `json:"code"`
	Message string `json:"message"`
	// Path is the JSON Pointer of the patch member a patch error is about.
	Path string `json:"path,omitempty"`
	// Index is the position of the JSON Patch operation a patch error is
	// about; a pointer, so operation 0 is told from none.
	Index   *int           `json:"index,omitempty"`
	Details map[string]any `json:"details,omitempty"`
	// Problem is the problem document the answer was, when it was one;
	// nil otherwise.
	Problem *Problem `json:"-"`
	// FieldErrors are the entries of the problem's errors extension.
	FieldErrors []FieldError `json:"-"`
}

// UnmarshalJSONFrom decodes quarry's error body, a number in Details as the
// digits sent (Unmarshal).
func (e *Error) UnmarshalJSONFrom(dec *jsontext.Decoder) error {
	type refused Error
	err := unmarshalAnswer(dec, (*refused)(e))
	return err
}

// ErrorResponse is the answer to a refused request, as DecodeErrorResponse
// reads it.
type ErrorResponse struct {
	Status int
	// ContentType is the answer's Content-Type field: application/problem+json
	// makes its body a problem document whatever its members.
	ContentType string
	// URL is the URL that answered, which a problem's relative type and
	// instance resolve against without its credentials, query and
	// fragment; empty leaves them as sent.
	URL  string
	Body []byte
}

// DecodeError reads the answer to a refused request from its HTTP status
// and body alone: DecodeErrorResponse of an answer whose Content-Type and
// URL are unknown, so a problem document is recognized by its members and
// its URIs stay as sent.
func DecodeError(status int, body []byte) *Error {
	refused := DecodeErrorResponse(ErrorResponse{Status: status, Body: body})
	return refused
}

// DecodeErrorResponse reads the answer to a refused request. A body in
// quarry's shape, a JSON object whose code and message are strings, fills
// the Error's Code, Message, Path, Index and Details. An RFC 9457 problem
// document is kept as Problem, with the object entries of its errors
// extension as FieldErrors: a body sent as application/problem+json, or a
// JSON object whose type is an absolute URI or whose title is a string
// beside an integer HTTP status. A problem not also in quarry's shape takes
// its Code from its code extension, else its type (none for about:blank),
// and its Message from its detail, else its title. Any other body (a
// proxy's HTML page, an empty one, another JSON document) leaves the Error
// the status alone, with no Code. The optional members are read one by
// one, so a path, index or details of another JSON type is left out rather
// than losing the code. The TypeScript SDK reads the same bodies alike:
// both replay quarry's testdata/error_bodies.json.
func DecodeErrorResponse(r ErrorResponse) *Error {
	refused := &Error{Status: r.Status}
	var members map[string]json.RawMessage
	err := json.Unmarshal(r.Body, &members)
	// null decodes to a nil map without an error.
	if err != nil || members == nil {
		return refused
	}
	if isProblem(r.ContentType, members) {
		refused.Problem = readProblem(members, r.URL)
		refused.FieldErrors = problemFieldErrors(refused.Problem)
	}
	var code, message string
	if decodeMember(members, "code", &code) && decodeMember(members, "message", &message) {
		refused.Code, refused.Message = Code(code), message
		decodeMember(members, "path", &refused.Path)
		decodeMember(members, "details", &refused.Details)
		var index int
		if decodeMember(members, "index", &index) {
			refused.Index = &index
		}
		return refused
	}
	if refused.Problem != nil {
		refused.Code = problemCode(refused.Problem)
		refused.Message = problemMessage(refused.Problem)
	}
	return refused
}

// decodeMember decodes the member name of an object into v, reporting
// whether it is there, not null and of v's type; v is unchanged otherwise.
func decodeMember[T any](members map[string]json.RawMessage, name string, v *T) bool {
	raw, ok := members[name]
	if !ok || string(raw) == "null" {
		return false
	}
	var decoded T
	err := Unmarshal(raw, &decoded)
	if err != nil {
		return false
	}
	*v = decoded
	return true
}

// Error names the code, the status, the message and the patch member or
// operation the error is about.
func (e *Error) Error() string {
	var b strings.Builder
	b.WriteString("client: ")
	switch {
	case e.Code != "" && e.Status != 0:
		fmt.Fprintf(&b, "%s (HTTP %d)", e.Code, e.Status)
	case e.Code != "":
		b.WriteString(string(e.Code))
	default:
		fmt.Fprintf(&b, "HTTP %d", e.Status)
	}
	if e.Message != "" {
		b.WriteString(": ")
		b.WriteString(e.Message)
	}
	if e.Path != "" {
		fmt.Fprintf(&b, " at %s", e.Path)
	}
	if e.Index != nil {
		fmt.Fprintf(&b, " in operation %d", *e.Index)
	}
	msg := b.String()
	return msg
}

// Is reports whether target is e's Code.
func (e *Error) Is(target error) bool {
	code, ok := target.(Code)
	matched := ok && code != "" && code == e.Code
	return matched
}
