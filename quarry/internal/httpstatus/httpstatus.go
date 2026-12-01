// Package httpstatus holds the HTTP status of each error code quarry
// raises. quarryhttp answers it (quarryhttp.Status), and core's deprecated
// ErrorHTTPStatus methods read it until they go. It names each code by its
// text and imports neither core, which imports it, nor net/http, which no
// package below quarryhttp imports.
package httpstatus

// Invalid is the status of a code the table lacks: the request's input is
// invalid.
const Invalid = 422

// statuses is each code's status, by the code's text.
var statuses = map[string]int{ //nolint:gochecknoglobals // the status table, read-only after init
	"E2061": 422, // query too expensive
	"E2062": 422, // invalid array value
	"E2063": 422, // input too large
	"E2064": 422, // operation not allowed
	"E2065": 422, // sort value too large to page
	"E2066": 422, // too many operations
	"E2067": 422, // invalid list parameter
	"E2068": 422, // test op cannot compile to SQL
	"E2070": 422, // patch operation cannot compile to SQL
	"E2071": 422, // unknown field
	"E2072": 422, // invalid operator
	"E2073": 422, // value type mismatch
	"E2074": 422, // depth exceeded
	"E2075": 422, // invalid patch operation
	"E2076": 422, // patch field not found
	"E2077": 422, // patch value invalid
	"E2078": 404, // schema not found
	"E2079": 422, // sort field not allowed
	"E2081": 422, // sort field limit exceeded
	"E2082": 422, // invalid cursor
	"E2083": 422, // invalid relation
	"E2084": 422, // patch policy forbidden
	"E2085": 422, // patch policy value violation
	"E2086": 422, // invalid JSON
	"E2087": 422, // invalid enum value
	"E2088": 422, // array too large
	"E2089": 422, // max conditions exceeded
	"E2090": 422, // required member missing
	"E2091": 422, // member not writable
	"E2092": 409, // member differs from the stored value
	"E2096": 422, // too many rows in a create batch
	"E2097": 422, // rows of a batch share a key or unique value
	"E2112": 400, // invalid geo coordinates
	"E2113": 400, // invalid distance value
	"E2114": 400, // invalid geo polygon
	"E2115": 400, // geo operator not supported by dialect
	"E2116": 400, // invalid UUID
	"E2117": 422, // patch verb not allowed on relation field
	"E2118": 422, // relation patch value must be array
	"E2119": 422, // relation patch values exceed maximum
	"E2120": 500, // schema encoding failed
	"E2121": 500, // schema view failed
}

// Of is the status of code, the text of a core.Code: Invalid for a code
// the table lacks.
func Of(code string) int {
	status, ok := statuses[code]
	if !ok {
		return Invalid
	}
	return status
}

// Has reports whether the table holds a status of code.
func Has(code string) bool {
	_, ok := statuses[code]
	return ok
}

// Len is the number of codes the table holds a status of.
func Len() int {
	n := len(statuses)
	return n
}
