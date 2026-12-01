package core

import (
	"maps"
	"slices"

	"github.com/ashtonian/pkg/quarry/internal/httpstatus"
)

// Code identifies a parse error independently of an application error catalog.
// A Code is also an errors.Is target for ParseError.
type Code string

// String returns the wire code.
func (c Code) String() string {
	s := string(c)
	return s
}

// Error describes the code's category, without occurrence-specific context.
func (c Code) Error() string {
	msg := "[" + string(c) + "] " + c.ErrorMessage()
	return msg
}

// ErrorCode returns the wire code for error introspection.
func (c Code) ErrorCode() string {
	errorCode := string(c)
	return errorCode
}

// The codes, each defined once: filter, patch and quarry name the ones
// their grammars raise, and a limit both grammars enforce has one code.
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
	CodeTooManyCreateRows      Code = "E2096"
	CodeDuplicateBatchRows     Code = "E2097"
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
)

// codeMessages is each code's default message: the catalog of codes.
var codeMessages = map[Code]string{ //nolint:gochecknoglobals // the catalog, read-only after init
	CodeQueryTooExpensive:      "query too expensive",
	CodeInvalidArray:           "invalid array value",
	CodeInputTooLarge:          "input too large",
	CodeOpNotAllowed:           "operation not allowed",
	CodeCursorTooLarge:         "sort value too large to page",
	CodeTooManyOps:             "too many operations",
	CodeInvalidListParam:       "invalid list parameter",
	CodeTestOpSQL:              "test op cannot compile to SQL",
	CodeOpNotSQLCompilable:     "patch operation cannot compile to SQL",
	CodeUnknownField:           "unknown field",
	CodeInvalidOperator:        "invalid operator",
	CodeValueTypeMismatch:      "value type mismatch",
	CodeDepthExceeded:          "depth exceeded",
	CodeInvalidPatchOp:         "invalid patch operation",
	CodePatchFieldNotFound:     "patch field not found",
	CodePatchValueInvalid:      "patch value invalid",
	CodeSchemaNotFound:         "schema not found",
	CodeSortFieldNotAllowed:    "sort field not allowed",
	CodeSortFieldLimit:         "sort field limit exceeded",
	CodeInvalidCursor:          "invalid cursor",
	CodeInvalidRelation:        "invalid relation",
	CodePatchPolicyForbidden:   "patch policy forbidden",
	CodePatchPolicyValue:       "patch policy value violation",
	CodeInvalidJSON:            "invalid JSON",
	CodeInvalidEnumValue:       "invalid enum value",
	CodeArrayTooLarge:          "array too large",
	CodeMaxConditions:          "max conditions exceeded",
	CodeRequiredMember:         "required member missing",
	CodeMemberNotWritable:      "member not writable",
	CodeStoredValueDiffers:     "member differs from the stored value",
	CodeTooManyCreateRows:      "too many rows in a create batch",
	CodeDuplicateBatchRows:     "rows of a batch share a key or unique value",
	CodeInvalidGeoCoords:       "invalid geo coordinates",
	CodeInvalidDistance:        "invalid distance value",
	CodeInvalidGeoPolygon:      "invalid geo polygon",
	CodeGeoNotSupported:        "geo operator not supported by dialect",
	CodeInvalidUUID:            "invalid UUID",
	CodeRelationVerbNotAllowed: "patch verb not allowed on relation field",
	CodeRelationValueInvalid:   "relation patch value must be array",
	CodeRelationPatchTooLarge:  "relation patch values exceed maximum",
	CodeSchemaEncodingFailed:   "schema encoding failed",
	CodeSchemaViewFailed:       "schema view failed",
}

// Codes returns every code in order. The table is the catalog: a code
// exists when it has a message; its HTTP status is quarryhttp's
// (quarryhttp.Status).
func Codes() []Code {
	codes := slices.Sorted(maps.Keys(codeMessages))
	return codes
}

// ErrorHTTPStatus returns the code's HTTP status; unknown codes are invalid
// input (422).
//
// Deprecated: a status is the transport's: use quarryhttp.Status.
func (c Code) ErrorHTTPStatus() int {
	status := httpstatus.Of(string(c))
	return status
}

// ErrorMessage returns the code's default message, or empty for an unknown code.
func (c Code) ErrorMessage() string {
	errorMessage := codeMessages[c]
	return errorMessage
}

// IsErrorUserFacing reports whether the category's message is safe to disclose.
func (c Code) IsErrorUserFacing() bool {
	isErrorUserFacing := c.ErrorMessage() != ""
	return isErrorUserFacing
}
