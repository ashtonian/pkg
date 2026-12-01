package filter

import "strings"

// List request query parameters: the HTTP contract of a list endpoint built
// on this package. HTTP handlers read them, the TypeScript SDK sends them,
// and QueryParamParser skips them, so a flat
// query-param filter never mistakes one for a field.
const (
	ParamFilter         = "filter"          // JSON filter expression
	ParamSort           = "sort"            // "-price,name"
	ParamCursor         = "cursor"          // page_info cursor
	ParamPageSize       = "page_size"       // items per page
	ParamIncludeTotal   = "include_total"   // "exact" or "estimated": populate page_info.total_count
	ParamIncludeDeleted = "include_deleted" // "true": include soft-deleted rows
	ParamSearch         = "search"          // free-text search
	ParamFacets         = "facets"          // comma-separated facet fields
	ParamFields         = "fields"          // comma-separated response field mask
	ParamInclude        = "include"         // comma-separated relation fields to project as _relations
	ParamExpand         = "expand"          // comma-separated relation fields whose rows _expanded carries
)

// ExpandFieldsParam is the parameter that holds the field mask of an
// expanded relation's rows, fields[<relation>]: comma-separated in a query
// string, an array in a list body.
func ExpandFieldsParam(relation string) string {
	expandFieldsParam := ParamFields + "[" + relation + "]"
	return expandFieldsParam
}

// ExpandFieldsRelation is the relation an expanded relation's field mask
// parameter names (ExpandFieldsParam), and false for any other parameter.
// The relation may be empty (fields[]), which names none.
func ExpandFieldsRelation(param string) (string, bool) {
	rest, ok := strings.CutPrefix(param, ParamFields+"[")
	if !ok {
		return "", false
	}
	relation, ok := strings.CutSuffix(rest, "]")
	if !ok || strings.ContainsAny(relation, "[]") {
		return "", false
	}
	return relation, true
}
