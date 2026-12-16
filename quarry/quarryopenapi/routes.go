package quarryopenapi

import (
	"fmt"
	"slices"
	"strings"

	"github.com/ashtonian/pkg/quarry"
	"github.com/ashtonian/pkg/quarry/core"
	"github.com/ashtonian/pkg/quarry/exchange"
	"github.com/ashtonian/pkg/quarry/filter"
	"github.com/ashtonian/pkg/quarry/patch"
)

// routeKind is what a route of exchange's table serves: its operation,
// and whether it names one row, a batch or the collection.
type routeKind int

const (
	kindList routeKind = iota + 1
	kindQuery
	kindHTTPQuery
	kindGet
	kindCreate
	kindReplace
	kindUpdateOne
	kindUpdateMany
	kindDeleteOne
	kindDeleteMany
	kindRestore
	kindSchema
	kindSchemas
)

// The routes' paths below their mount, as exchange routes them.
const (
	pathQuery   = "query"
	pathRestore = "/restore"
	pathSchema  = "schemas/{resource}"
	pathSchemas = "schemas"
)

// resourceKind is the kind of route, one of exchange.Routes' table.
func resourceKind(route exchange.Route) (routeKind, error) {
	item := len(route.Params) > 0
	switch {
	case route.Operation == quarry.OperationList && route.Method == "GET" && route.Path == "":
		return kindList, nil
	case route.Operation == quarry.OperationList && route.Method == "QUERY" && route.Path == "":
		return kindHTTPQuery, nil
	case route.Operation == quarry.OperationList && route.Method == "POST" && route.Path == pathQuery:
		return kindQuery, nil
	case route.Operation == quarry.OperationGet && route.Method == "GET" && item:
		return kindGet, nil
	case route.Operation == quarry.OperationCreate && route.Method == "POST" && route.Path == "":
		return kindCreate, nil
	case route.Operation == quarry.OperationReplace && route.Method == "PUT" && item:
		return kindReplace, nil
	case route.Operation == quarry.OperationUpdate && route.Method == "PATCH" && item:
		return kindUpdateOne, nil
	case route.Operation == quarry.OperationUpdate && route.Method == "PATCH" && route.Path == "":
		return kindUpdateMany, nil
	case route.Operation == quarry.OperationDelete && route.Method == "DELETE" && item:
		return kindDeleteOne, nil
	case route.Operation == quarry.OperationDelete && route.Method == "DELETE" && route.Path == "":
		return kindDeleteMany, nil
	case route.Operation == quarry.OperationRestore && route.Method == "POST" && item && strings.HasSuffix(route.Path, pathRestore):
		return kindRestore, nil
	}
	err := fmt.Errorf("%s %q (%s) is no route of exchange.Routes' table", route.Method, route.Path, route.Operation)
	return 0, err
}

// schemaKind is the kind of route, one of exchange.SchemaRoutes'.
func schemaKind(route exchange.Route) (routeKind, error) {
	switch {
	case route.Method == "GET" && route.Path == pathSchema:
		return kindSchema, nil
	case route.Method == "GET" && route.Path == pathSchemas:
		return kindSchemas, nil
	}
	err := fmt.Errorf("%s %q is no route of exchange.SchemaRoutes", route.Method, route.Path)
	return 0, err
}

// verb names what a route of kind does, as its operation's ID begins.
func (k routeKind) verb() string {
	verbs := map[routeKind]string{
		kindList: "list", kindQuery: "query", kindHTTPQuery: "listByQuery", kindGet: "get", kindCreate: "create", kindReplace: "replace",
		kindUpdateOne: "update", kindUpdateMany: "updateMany", kindDeleteOne: "delete", kindDeleteMany: "deleteMany",
		kindRestore: "restore", kindSchema: "getSchema", kindSchemas: "listSchemas",
	}
	verb := verbs[k]
	return verb
}

// operationID names an operation of kind on the resource whose components
// are named name: listProduct, updateManyProduct.
func (k routeKind) operationID(name string) string {
	id := k.verb() + name
	return id
}

// writes reports whether a route of kind writes, so applies Prefer's
// return preference.
func (k routeKind) writes() bool {
	switch k {
	case kindCreate, kindReplace, kindUpdateOne, kindUpdateMany, kindDeleteOne, kindDeleteMany, kindRestore:
		return true
	}
	return false
}

// readsBody reports whether a route of kind reads a request body, so
// refuses one in a media type it does not read.
func (k routeKind) readsBody() bool {
	switch k {
	case kindQuery, kindHTTPQuery, kindCreate, kindReplace, kindUpdateOne, kindUpdateMany:
		return true
	}
	return false
}

// codes are the codes a route of kind answers besides success, each
// answered with its status (exchange.Status). requires is the route's
// RequiresPrecondition.
func (k routeKind) codes(requires bool) []core.Code {
	// Every route reads Prefer, refusing what handling=strict names and it
	// cannot apply.
	codes := []core.Code{exchange.ECodePreferenceRefused}
	if k == kindSchemas {
		codes = append(codes, quarry.ECodeSchemaEncodingFailed, quarry.ECodeSchemaViewFailed)
		sorted := sortedCodes(codes)
		return sorted
	}
	// Every other refuses a malformed precondition, and a resource's a
	// parameter it does not read.
	codes = append(codes, filter.ECodeInvalidListParam, exchange.ECodePreconditionFailed)
	if k == kindSchema {
		codes = append(codes, quarry.ECodeSchemaNotFound, quarry.ECodeSchemaEncodingFailed, quarry.ECodeSchemaViewFailed)
		sorted := sortedCodes(codes)
		return sorted
	}
	// A resource's route reaches its rows through the request's scope,
	// and a tenant on a resource that holds none is the server's failure.
	codes = append(codes, quarry.ECodeTenantUnbound)
	// The database refuses a write that a unique value, a reference or a
	// check constraint refuses.
	written := []core.Code{quarry.ECodeConflict, quarry.ECodeReferenceViolated, quarry.ECodeCheckViolated}
	switch k {
	case kindList, kindQuery, kindHTTPQuery:
		codes = append(codes, filter.Codes()...)
	case kindGet:
		codes = append(codes, quarry.ECodeNotFound, filter.ECodeUnknownField, filter.ECodeInvalidRelation)
	case kindCreate:
		// A create's document nests no deeper than a merge patch may.
		codes = append(codes, documentCodes()...)
		codes = append(codes, written...)
		codes = append(codes, patch.ECodePathTooDeep, quarry.ECodeRequiredMember, quarry.ECodeMemberNotWritable, quarry.ECodeTooManyCreateRows,
			quarry.ECodeDuplicateBatchRows, quarry.ECodeConflictTargetUnscoped, quarry.ECodeConflictTargetFilled)
	case kindReplace:
		// A null member that would clear a stored value its operations
		// allow no remove of is E2064.
		codes = append(codes, documentCodes()...)
		codes = append(codes, written...)
		codes = append(codes, patch.ECodeOpNotAllowed, quarry.ECodeNotFound, quarry.ECodeRequiredMember, quarry.ECodeMemberNotWritable, quarry.ECodeStoredValueDiffers)
	case kindUpdateOne:
		codes = append(codes, patch.Codes()...)
		codes = append(codes, written...)
		codes = append(codes, quarry.ECodeNotFound)
	case kindUpdateMany:
		codes = append(codes, patch.Codes()...)
		codes = append(codes, written...)
		codes = append(codes, quarry.ECodeTooManyRows)
	case kindDeleteOne:
		codes = append(codes, quarry.ECodeNotFound, quarry.ECodeReferenceViolated)
	case kindDeleteMany:
		codes = append(codes, quarry.ECodeTooManyRows, quarry.ECodeReferenceViolated)
	case kindRestore:
		codes = append(codes, quarry.ECodeNotFound, quarry.ECodeConflict, quarry.ECodeCheckViolated)
	}
	if k.readsBody() {
		codes = append(codes, quarry.ECodeUnsupportedMediaType)
	}
	if requires {
		codes = append(codes, exchange.ECodePreconditionRequired)
	}
	sorted := sortedCodes(codes)
	return sorted
}

// documentCodes are what a document written whole raises, a create's or a
// replace's: each member is written by replace, so neither a JSON Patch's
// own refusals (an operation it does not know, a test or a move no SQL
// expresses, a verb no relation takes) nor the bound on a patch's
// operations applies.
func documentCodes() []core.Code {
	codes := []core.Code{
		patch.ECodeInputTooLarge, patch.ECodeInvalidJSON, patch.ECodePatchFieldNotFound, patch.ECodePatchValueInvalid,
		patch.ECodePatchPolicyForbidden, patch.ECodePatchPolicyValue, patch.ECodeRelationValueInvalid, patch.ECodeRelationPatchTooLarge,
	}
	return codes
}

// sortedCodes are codes in order, each once.
func sortedCodes(codes []core.Code) []core.Code {
	slices.Sort(codes)
	unique := slices.Compact(codes)
	return unique
}
