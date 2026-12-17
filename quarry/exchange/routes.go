package exchange

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/url"
	"reflect"
	"slices"
	"strings"

	"github.com/ashtonian/pkg/gowalker"
	"github.com/ashtonian/pkg/quarry"
	"github.com/ashtonian/pkg/quarry/client"
	"github.com/ashtonian/pkg/quarry/core"
	"github.com/ashtonian/pkg/quarry/filter"
	"github.com/ashtonian/pkg/quarry/internal/jsonmask"
)

// Route is one entry of the route table: what a binding registers in its
// router's syntax, and the function that serves it.
type Route struct {
	// Operation is the verb the route serves; "" for a schema route.
	Operation quarry.Operation
	// Method is the HTTP method the route takes.
	Method string
	// Path is the route's path below where it is mounted: "" for the
	// collection, and otherwise segments separated by "/", each a literal
	// ("query", "restore", "schemas") or a parameter in braces named for
	// what it holds ("{id}", "{warehouse_id}/{sku}", "{resource}").
	Path string
	// Params are the names of Path's parameters, in order: an item route's
	// key columns, a schema route's "resource". The binding passes their
	// values, unescaped, as Request.Params.
	Params []string
	// BodyLimit is the most bytes of body the route reads, 0 for a route
	// that reads none; a longer body is E2063. A binding that reads a body
	// whole before the route does, to transcode it, reads at most one byte
	// more, so the route still refuses it.
	BodyLimit int
	// PageSize is the rows a list route answers a request that names no page
	// size, under the bounds WithListOptions gives; 0 for any other route.
	PageSize int
	// Tagged reports that the route names a row's state with an entity-tag
	// (WithTagger): a one-row answer sends it as ETag, a get answers 304
	// to an If-None-Match naming it, and a one-row write holds If-Match and
	// If-None-Match to it. False for a schema route, whose document's
	// revision is its tag whatever the options.
	Tagged bool
	// RequiresPrecondition reports that the route refuses a one-row write
	// without If-Match, 428 E2095 (RequirePreconditions): set on the item
	// routes of replace, update and delete.
	RequiresPrecondition bool
	// Serve answers one request. A Response with no error is the answer,
	// or the problem a refusal is answered with. An error with no Response
	// is the application's to answer: its own error from the scope
	// function, or a failure no request is to blame for (a context that
	// ended, a database gone). A Response with an error is a server failure
	// Serve answered without disclosing it (a schema that did not encode):
	// send the Response, and report the error.
	Serve func(ctx context.Context, req Request) (Response, error)
}

// ScopeFunc is the application's authentication of a request: the scope
// its verbs run under, or an error the route returns as it is, for the
// application to answer (401, 403).
type ScopeFunc func(ctx context.Context, req Request) (quarry.Scope, error)

// PatchOptionsFunc gives the options a request's create, replace and
// patch bodies are parsed with: request-scoped validators and policies
// that close over the caller's identity (quarry.WithPatchConstraints,
// quarry.WithPatchValidators), and the constraints a patch breaks left to
// the update's judge (quarry.WithPatchFindings, with WithUpdateOptions).
type PatchOptionsFunc func(ctx context.Context, req Request) ([]quarry.PatchOption, error)

// UpdateOptionsFunc gives the options a request's update, replace or
// restore runs with, such as the application's own judgment of the rows it
// would leave (quarry.Judge). The request's method tells them apart: PATCH,
// PUT and POST.
type UpdateOptionsFunc func(ctx context.Context, req Request) ([]quarry.UpdateOption, error)

// Option configures Routes.
type Option func(*options)

type options struct {
	// tagger is the Tagger[T] WithTagger named, and views the ViewFunc[T]
	// WithViews named, each held to the resource's T when the routes are
	// built.
	tagger  any
	views   any
	require bool
	patch   PatchOptionsFunc
	update  UpdateOptionsFunc
	list    []quarry.ListParseOption
}

// WithTagger has the routes name each row's state with tagger: a one-row
// answer sends its ETag, a GET answers 304 for an If-None-Match that names
// it, and a one-row write holds If-Match and If-None-Match to it under the
// row's lock (Conditional). Without one no route sends an ETag, and a
// request whose If-Match names a tag is 412. Routes refuses a tagger of
// another row type.
func WithTagger[T any](tagger Tagger[T]) Option {
	withTagger := func(o *options) { o.tagger = tagger }
	return withTagger
}

// RequirePreconditions has a one-row patch, replace or delete without
// If-Match refused with 428 E2095, so no client writes a row without
// naming the state it read. Routes refuses it without a tagger.
func RequirePreconditions() Option {
	requirePreconditions := func(o *options) { o.require = true }
	return requirePreconditions
}

// WithPatchOptions has each create, replace and patch body parsed with
// the options fn gives for its request.
func WithPatchOptions(fn PatchOptionsFunc) Option {
	withPatchOptions := func(o *options) { o.patch = fn }
	return withPatchOptions
}

// WithUpdateOptions has each update, replace and restore run with the
// options fn gives for its request. An error a quarry.Judge among them
// returns is answered as the verb's own errors are: a quarry.Error as its
// problem, and any other returned to the application (Route.Serve).
func WithUpdateOptions(fn UpdateOptionsFunc) Option {
	withUpdateOptions := func(o *options) { o.update = fn }
	return withUpdateOptions
}

// WithListOptions has every list parsed with opts, whichever form its
// request takes: quarry.PageBounds gives these routes a default page size of
// their own, above or below the resource's, and may lower its maximum, while
// lists the server reads for itself keep the resource's sizes. Routes refuses
// them for a resource that serves no list, and bounds that are none.
func WithListOptions(opts ...quarry.ListParseOption) Option {
	withListOptions := func(o *options) { o.list = append(o.list, opts...) }
	return withListOptions
}

// ViewFunc picks the view of a resource a request sees: the resource
// itself, or one of its views (quarry.Resource.WithPaths), such as its
// tenant's declared fields. It is the function quarry.RegisterResourceViews
// takes.
type ViewFunc[T any] func(ctx context.Context) (*quarry.Resource[T], error)

// WithViews has each request parsed and run with the view of the resource
// view picks for its context, after its scope: pass the function the
// resource was registered with (quarry.RegisterResourceViews), so a
// request names what its schema document advertises. view runs on every
// request, concurrently. A parse error from it is answered as its problem;
// any other error, and a resource that is neither the routes' nor a view
// of it, is returned for the application to answer. Routes refuses a
// function of another row type.
func WithViews[T any](view ViewFunc[T]) Option {
	withViews := func(o *options) { o.views = view }
	return withViews
}

// routes serves one resource's route table.
type routes[T any] struct {
	// res is the resource a request is served by: the one the routes
	// were built for, or the view of it the request sees (inView).
	res     *quarry.Resource[T]
	views   ViewFunc[T]
	scopeOf ScopeFunc
	tagger  Tagger[T]
	require bool
	patch   PatchOptionsFunc
	update  UpdateOptionsFunc
	// listOptions are what each list is parsed with, and pageSize the rows
	// one that names no page size reads under them.
	listOptions []quarry.ListParseOption
	pageSize    int
	// serves are the operations the resource serves.
	serves map[quarry.Operation]bool
	// keyColumns are the key's columns, an item path's parameters.
	keyColumns []string
}

// Routes is res's route table: the routes of the verbs its Operations
// names, each served under the scope scopeOf gives the request.
//
//   - list: GET {collection}, or a list body on QUERY {collection}
//     or POST {collection}/query. page_size=0 asks for the facets and the total alone,
//     a total alone counted by quarry.Resource.Count; the facets
//     parameter needs the facets operation.
//   - get: GET {item}, one path segment per key column.
//   - create: POST {collection}, an object or an array.
//   - replace: PUT {item}.
//   - update: PATCH {item}, and PATCH {collection}?id[]=… for a batch.
//   - delete: DELETE {item}, and DELETE {collection}?id[]=… for a batch.
//   - restore: POST {item}/restore.
//
// A batch route names its rows by id[], one key column's text each, so it
// is served only for a key of one column. A key column whose name is no
// identifier, a resource that serves no operation or facets but not list,
// a tagger or a view function of another row type and RequirePreconditions
// without a tagger are refused.
func Routes[T any](res *quarry.Resource[T], scopeOf ScopeFunc, opts ...Option) ([]Route, error) {
	if res == nil || scopeOf == nil {
		err := errors.New("exchange: routes need a resource and a scope function")
		return nil, err
	}
	var o options
	for _, opt := range opts {
		opt(&o)
	}
	r := &routes[T]{res: res, scopeOf: scopeOf, require: o.require, patch: o.patch, update: o.update, listOptions: o.list, keyColumns: res.PrimaryKeyColumns()}
	if o.tagger != nil {
		tagger, ok := o.tagger.(Tagger[T])
		if !ok {
			err := fmt.Errorf("exchange: %s: WithTagger: %s names rows of another type", res.Table(), gowalker.TypeText(reflect.TypeOf(o.tagger)))
			return nil, err
		}
		r.tagger = tagger
	}
	if o.views != nil {
		views, ok := o.views.(ViewFunc[T])
		if !ok || views == nil {
			err := fmt.Errorf("exchange: %s: WithViews: %s picks views of another type", res.Table(), gowalker.TypeText(reflect.TypeOf(o.views)))
			return nil, err
		}
		r.views = views
	}
	if r.require && r.tagger == nil {
		err := fmt.Errorf("exchange: %s: RequirePreconditions needs a tagger (WithTagger)", res.Table())
		return nil, err
	}
	operations := res.Operations()
	if len(operations) == 0 {
		err := fmt.Errorf("exchange: %s: the resource serves no operation (quarry.Operations names none)", res.Table())
		return nil, err
	}
	r.serves = make(map[quarry.Operation]bool)
	for _, op := range operations {
		r.serves[op] = true
	}
	if r.serves[quarry.OperationFacets] && !r.serves[quarry.OperationList] {
		err := fmt.Errorf("exchange: %s: facets are served on the list route, and the resource serves no list", res.Table())
		return nil, err
	}
	if len(o.list) > 0 && !r.serves[quarry.OperationList] {
		err := fmt.Errorf("exchange: %s: WithListOptions: the resource serves no list", res.Table())
		return nil, err
	}
	if r.serves[quarry.OperationList] {
		// A list that names nothing shows what the options make of one.
		plain, err := res.ParseList(nil, o.list...)
		if err != nil {
			err = fmt.Errorf("exchange: a list of %s: %w", res.Table(), err)
			return nil, err
		}
		r.pageSize = plain.PageSize()
	}
	item, err := itemPath(res.Table(), r.keyColumns)
	if err != nil {
		return nil, err
	}
	table := r.table(item)
	return table, nil
}

// itemPath is an item route's path: a parameter per key column, in key
// order, so each key value is a path segment of its own and may hold "/"
// (as %2F).
func itemPath(table string, columns []string) (string, error) {
	if len(columns) == 0 {
		err := fmt.Errorf("exchange: %s has no key column", table)
		return "", err
	}
	params := make([]string, len(columns))
	for i, column := range columns {
		if !core.IsIdentifier(column) {
			err := fmt.Errorf("exchange: %s: key column %q is no path parameter name", table, column)
			return "", err
		}
		params[i] = "{" + column + "}"
	}
	path := strings.Join(params, "/")
	return path, nil
}

// table is the route table of the operations r serves, item being an item
// route's path.
func (r *routes[T]) table(item string) []Route {
	var table []Route
	batch := len(r.keyColumns) == 1
	listBody := r.res.ListBodyLimit()
	writeBody := r.res.WriteBodyLimit()
	add := func(op quarry.Operation, method, path string, params []string, body int, write bool, serve handler[T]) {
		if !r.serves[op] {
			return
		}
		// A one-row write but a restore names the state it read (required).
		requires := r.require && write && params != nil && op != quarry.OperationRestore
		route := Route{
			Operation: op, Method: method, Path: path, Params: params, BodyLimit: body,
			Tagged: r.tagger != nil, RequiresPrecondition: requires, Serve: r.serve(write, serve),
		}
		if op == quarry.OperationList {
			route.PageSize = r.pageSize
		}
		table = append(table, route)
	}
	add(quarry.OperationList, "GET", "", nil, 0, false, (*routes[T]).list)
	add(quarry.OperationList, "QUERY", "", nil, listBody, false, (*routes[T]).list)
	add(quarry.OperationList, "POST", "query", nil, listBody, false, (*routes[T]).list)
	add(quarry.OperationGet, "GET", item, r.keyColumns, 0, false, (*routes[T]).get)
	add(quarry.OperationCreate, "POST", "", nil, writeBody, true, (*routes[T]).create)
	add(quarry.OperationReplace, "PUT", item, r.keyColumns, writeBody, true, (*routes[T]).replace)
	add(quarry.OperationUpdate, "PATCH", item, r.keyColumns, writeBody, true, (*routes[T]).updateOne)
	if batch {
		add(quarry.OperationUpdate, "PATCH", "", nil, writeBody, true, (*routes[T]).updateMany)
	}
	add(quarry.OperationDelete, "DELETE", item, r.keyColumns, 0, true, (*routes[T]).deleteOne)
	if batch {
		add(quarry.OperationDelete, "DELETE", "", nil, 0, true, (*routes[T]).deleteMany)
	}
	add(quarry.OperationRestore, "POST", item+"/restore", r.keyColumns, 0, true, (*routes[T]).restore)
	return table
}

// handler serves one route's request under its scope, by in, the routes
// in the view the request sees.
type handler[T any] func(in *routes[T], ctx context.Context, req Request, scope quarry.Scope) (Response, error)

// serve is a route's Serve: the request's scope (scopeOf), then its
// answer (answer), or the problem quarry codes for answer's error. A
// problem is sent with what the preferences set on every response; h's
// answers set it themselves (Found, answerCreate…).
func (r *routes[T]) serve(write bool, h handler[T]) func(ctx context.Context, req Request) (Response, error) {
	serve := func(ctx context.Context, req Request) (Response, error) {
		scope, err := r.scopeOf(ctx, req)
		if err != nil {
			return Response{}, err
		}
		p := readPreferences(req, write)
		res, err := r.answer(ctx, req, scope, p, h)
		if err == nil {
			return res, nil
		}
		problem, unanswered := Problem(err)
		if problem.Status == 0 {
			return Response{}, unanswered
		}
		if len(problem.Header.Accepted.Media) > 0 {
			problem.Header.Accepted.Method = req.Method
		}
		p.minimal, p.representation = false, false
		p.apply(&problem.Header)
		return problem, unanswered
	}
	return serve
}

// answer is h's answer to req: its preferences held to handling=strict
// before anything runs, then h in the request's view.
func (r *routes[T]) answer(ctx context.Context, req Request, scope quarry.Scope, p preferences, h handler[T]) (Response, error) {
	err := p.check()
	if err != nil {
		return Response{}, err
	}
	in, err := r.inView(ctx)
	if err != nil {
		return Response{}, err
	}
	res, err := h(in, ctx, req, scope)
	return res, err
}

// inView is r serving the view of its resource the request sees
// (WithViews), or r itself without views.
func (r *routes[T]) inView(ctx context.Context) (*routes[T], error) {
	if r.views == nil {
		return r, nil
	}
	view, err := r.views(ctx)
	if err != nil {
		err = fmt.Errorf("exchange: %s: picking the request's view: %w", r.res.Table(), err)
		return nil, err
	}
	if !view.IsViewOf(r.res) {
		err = fmt.Errorf("exchange: %s: the view function returned a resource that is neither %s nor a view of it", r.res.Table(), r.res.Table())
		return nil, err
	}
	in := *r
	in.res = view
	viewed := &in
	return viewed, nil
}

// key is the key of the row an item route names: its path parameters,
// each its column's text (quarry.Resource.ParseKey). Text no key column
// holds names no row: E2101.
func (r *routes[T]) key(req Request) (quarry.Key, error) {
	key, err := r.res.ParseKey(req.Params...)
	return key, err
}

// patchOptions are the options req's bodies are parsed with.
func (r *routes[T]) patchOptions(ctx context.Context, req Request) ([]quarry.PatchOption, error) {
	if r.patch == nil {
		return nil, nil
	}
	opts, err := r.patch(ctx, req)
	return opts, err
}

// updateOptions are the options req's update, replace or restore runs with.
func (r *routes[T]) updateOptions(ctx context.Context, req Request) ([]quarry.UpdateOption, error) {
	if r.update == nil {
		return nil, nil
	}
	opts, err := r.update(ctx, req)
	return opts, err
}

func (r *routes[T]) list(ctx context.Context, req Request, scope quarry.Scope) (Response, error) {
	var (
		lr  *quarry.ListRequest
		err error
	)
	if req.Method == "POST" || req.Method == "QUERY" {
		lr, err = r.res.ParseListRequest(req.Query, req.Media, req.Body, r.listOptions...)
	} else {
		lr, err = r.res.ParseList(req.Query, r.listOptions...)
	}
	if err != nil {
		return Response{}, err
	}
	facets := lr.Facets()
	if len(facets) > 0 && !r.serves[quarry.OperationFacets] {
		err = core.NewError(filter.ECodeInvalidListParam, r.res.Table()+" serves no facets", core.WithParameter(filter.ParamFacets))
		return Response{}, err
	}
	page, err := r.page(ctx, lr, scope)
	if err != nil {
		return Response{}, err
	}
	listed, err := answerList(req, scope.Tenant, page)
	return listed, err
}

// page is the page a list answers: read under the request's field mask,
// its columns alone, when it has one. A request for no rows that asks for
// its total alone is counted (counted); one that asks for facets reads
// them and its total together, as a list for no rows does.
func (r *routes[T]) page(ctx context.Context, lr *quarry.ListRequest, scope quarry.Scope) (any, error) {
	facets := lr.Facets()
	if lr.NoRows() && len(facets) == 0 {
		counted, err := r.counted(ctx, lr, scope)
		return counted, err
	}
	fields := lr.Fields()
	if len(fields) > 0 {
		partial, err := r.res.ListPartial(ctx, lr, scope)
		return partial, err
	}
	page, err := r.res.List(ctx, lr, scope)
	return page, err
}

// counted is the page of no rows a request for its total alone answers:
// its total as quarry.Resource.Count counts it, as a list's would.
func (r *routes[T]) counted(ctx context.Context, lr *quarry.ListRequest, scope quarry.Scope) (*filter.Page[T], error) {
	count, err := r.res.Count(ctx, lr, scope)
	if err != nil {
		return nil, err
	}
	page := &filter.Page[T]{
		Items:    []T{},
		PageInfo: filter.PageInfo{TotalCount: &count.N, TotalCountEstimated: count.Estimated, TotalCountAtLeast: count.AtLeast},
	}
	return page, nil
}

func (r *routes[T]) get(ctx context.Context, req Request, scope quarry.Scope) (Response, error) {
	key, err := r.key(req)
	if err != nil {
		return Response{}, err
	}
	gr, err := r.res.ParseGet(req.Query)
	if err != nil {
		return Response{}, err
	}
	if r.tagger == nil {
		var body any
		body, err = r.untagged(ctx, gr, key, scope)
		if err != nil {
			return Response{}, err
		}
		found := Found(req, body, "")
		return found, nil
	}
	reads := r.tagger.Reads()
	var opts []quarry.GetOption
	if len(reads) > 0 {
		opts = append(opts, quarry.OneSnapshot())
		opts = append(opts, reads...)
	}
	row, err := r.res.Get(ctx, gr, key, scope, opts...)
	if err != nil {
		return Response{}, err
	}
	etag, err := named(r.tagger, row)
	if errors.Is(err, ErrNoTag) {
		etag, err = "", nil
	}
	if err != nil {
		return Response{}, err
	}
	shown := requestedRow(row, gr)
	fields := gr.Fields()
	if len(fields) == 0 {
		found := Found(req, shown, etag)
		return found, nil
	}
	masked, err := maskRow(shown, gr.FieldMembers())
	if err != nil {
		return Response{}, err
	}
	found := Found(req, masked, etag)
	return found, nil
}

// untagged is the row a get without a tagger answers: read under the
// request's field mask, its columns alone when it has one.
func (r *routes[T]) untagged(ctx context.Context, gr *quarry.GetRequest, key quarry.Key, scope quarry.Scope) (any, error) {
	fields := gr.Fields()
	if len(fields) > 0 {
		partial, err := r.res.GetPartial(ctx, gr, key, scope)
		return partial, err
	}
	row, err := r.res.Get(ctx, gr, key, scope)
	return row, err
}

// requestedRow is row as the request asked for it: the relations it
// includes or expands alone, an include cut at the include's cap, as a
// read of the request alone would answer it, whatever more the tagger
// read.
func requestedRow[T any](row quarry.Row[T], gr *quarry.GetRequest) quarry.Row[T] {
	included := gr.Include()
	expanded := gr.Expand()
	shown := quarry.Row[T]{Item: row.Item, Expanded: row.Expanded}
	for _, name := range slices.Sorted(maps.Keys(row.Relations)) {
		keys := row.Relations[name]
		asked := slices.Contains(included, name) || slices.Contains(expanded, name)
		if !asked {
			continue
		}
		cut := !slices.Contains(expanded, name) && len(keys) > filter.DefaultMaxIncludePerRelation
		if cut {
			keys = keys[:filter.DefaultMaxIncludePerRelation]
		}
		if shown.Relations == nil {
			shown.Relations = make(map[string][]string)
		}
		shown.Relations[name] = keys
		truncated := cut || slices.Contains(row.Truncated, name)
		if truncated {
			shown.Truncated = append(shown.Truncated, name)
		}
	}
	return shown
}

// rowMembers are the members a row's JSON carries beside its item's.
var rowMembers = []string{"_relations", "_truncated", "_expanded"} //nolint:gochecknoglobals // read-only

// maskRow is row's JSON under a field mask: the item's members the mask
// names, and the row's own members.
func maskRow[T any](row quarry.Row[T], members []string) (json.RawMessage, error) {
	mask := jsonmask.New(slices.Concat(members, rowMembers))
	masked, err := mask.Append(nil, &row, json.DefaultOptionsV1())
	if err != nil {
		err = fmt.Errorf("exchange: masking a row: %w", err)
		return nil, err
	}
	return masked, nil
}

func (r *routes[T]) create(ctx context.Context, req Request, scope quarry.Scope) (Response, error) {
	err := collectionPrecondition(req)
	if err != nil {
		return Response{}, err
	}
	createOpts, err := r.createOptions(req)
	if err != nil {
		return Response{}, err
	}
	opts, err := r.patchOptions(ctx, req)
	if err != nil {
		return Response{}, err
	}
	rows, err := r.res.ParseCreateRequest(req.Media, req.Body, opts...)
	if err != nil {
		return Response{}, err
	}
	made, err := tagging(ctx, r.res, r.tagger, r.creating(rows, scope, createOpts))
	if errors.Is(err, quarry.ErrConflictTarget) {
		err = core.NewError(filter.ECodeInvalidListParam, fmt.Sprintf("%s declares no unique constraint %q", r.res.Table(), req.Query.Get(ParamOnConflict)),
			core.WithParameter(ParamOnConflict), core.WithCause(err))
	}
	if err != nil {
		return Response{}, err
	}
	location, err := r.location(req, made.result.Created)
	if err != nil {
		return Response{}, err
	}
	created := answerCreate(req, made.result, location, made.etag)
	return created, nil
}

// The parameters a create reads: ParamOnConflict names the conflict
// target, a declared unique constraint or quarry.KeyConflict for the key,
// and ParamResolution what the create does with a row that conflicts on
// it, ResolutionMerge or ResolutionSkip.
const (
	ParamOnConflict = "on_conflict"
	ParamResolution = "resolution"
	ResolutionMerge = "merge"
	ResolutionSkip  = "skip"
)

// createOptions are the options a create's parameters name: OnConflict of
// on_conflict's target, resolved as resolution says, merge or skip, each
// named once and together. A merge writes the existing row as a patch
// does, so it needs the update operation. Any other parameter, value or
// combination is E2067, before anything runs.
func (r *routes[T]) createOptions(req Request) ([]quarry.CreateOption, error) {
	for _, name := range slices.Sorted(maps.Keys(req.Query)) {
		if name != ParamOnConflict && name != ParamResolution {
			err := core.NewError(filter.ECodeInvalidListParam, fmt.Sprintf("%s %s reads no %q parameter, only %s and %s", req.Method, collectionTarget, name, ParamOnConflict, ParamResolution),
				core.WithParameter(name))
			return nil, err
		}
	}
	targets := req.Query[ParamOnConflict]
	resolutions := req.Query[ParamResolution]
	if len(targets) == 0 && len(resolutions) == 0 {
		return nil, nil
	}
	if len(targets) != 1 || targets[0] == "" {
		err := core.NewError(filter.ECodeInvalidListParam, fmt.Sprintf("%s names one conflict target: a unique constraint's name, or %s for the key", ParamOnConflict, quarry.KeyConflict),
			core.WithParameter(ParamOnConflict))
		return nil, err
	}
	if len(resolutions) != 1 {
		err := core.NewError(filter.ECodeInvalidListParam, fmt.Sprintf("%s names one resolution, %s or %s, beside %s", ParamResolution, ResolutionMerge, ResolutionSkip, ParamOnConflict),
			core.WithParameter(ParamResolution))
		return nil, err
	}
	var resolution quarry.ConflictResolution
	switch resolutions[0] {
	case ResolutionSkip:
		resolution = quarry.SkipExisting()
	case ResolutionMerge:
		if !r.serves[quarry.OperationUpdate] {
			err := core.NewError(filter.ECodeInvalidListParam, fmt.Sprintf("%s serves no update, which a merge into an existing row is", r.res.Table()),
				core.WithParameter(ParamResolution))
			return nil, err
		}
		resolution = quarry.MergeExisting()
	default:
		err := core.NewError(filter.ECodeInvalidListParam, fmt.Sprintf("%s is %s or %s, not %q", ParamResolution, ResolutionMerge, ResolutionSkip, resolutions[0]),
			core.WithParameter(ParamResolution))
		return nil, err
	}
	onConflict := quarry.OnConflict(targets[0], resolution)
	opts := []quarry.CreateOption{onConflict}
	return opts, nil
}

// creating is the write a create runs: rows created under scope with
// opts, with the ETag of the one row a write of one leaves, created,
// merged into or left as it stood.
func (r *routes[T]) creating(rows []*quarry.CreateRequest, scope quarry.Scope, opts []quarry.CreateOption) func(ctx context.Context, in *quarry.Resource[T]) (tagged[quarry.CreateResult[T]], error) {
	write := func(ctx context.Context, in *quarry.Resource[T]) (tagged[quarry.CreateResult[T]], error) {
		made, err := in.Create(ctx, rows, scope, opts...)
		written := slices.Concat(made.Created, made.Updated, made.Existing)
		if err != nil || len(written) != 1 {
			result := tagged[quarry.CreateResult[T]]{result: made}
			return result, err
		}
		etag, err := Tag(ctx, in, scope, r.tagger, written[0])
		result := tagged[quarry.CreateResult[T]]{result: made, etag: etag}
		return result, err
	}
	return write
}

// tagged is a write's result with the ETag of the one row it left, "" for
// none.
type tagged[R any] struct {
	result R
	etag   string
}

// location is the Location of rows, a create's rows: the collection's
// path and the one row's key texts, each escaped as a path segment; "" for
// any other number of rows.
func (r *routes[T]) location(req Request, rows []T) (string, error) {
	if len(rows) != 1 {
		return "", nil
	}
	key, err := r.res.Key(rows[0])
	if err != nil {
		return "", err
	}
	texts, err := r.res.KeyTexts(key)
	if err != nil {
		return "", err
	}
	segments := make([]string, len(texts))
	for i, text := range texts {
		segments[i] = url.PathEscape(text)
	}
	location := strings.TrimSuffix(req.Collection, "/") + "/" + strings.Join(segments, "/")
	return location, nil
}

// required refuses a one-row write without If-Match on routes that
// require one.
func (r *routes[T]) required(req Request) error {
	ifMatch := req.header("If-Match")
	if !r.require || len(ifMatch) > 0 {
		return nil
	}
	err := preconditionRequired()
	return err
}

func (r *routes[T]) replace(ctx context.Context, req Request, scope quarry.Scope) (Response, error) {
	key, err := r.key(req)
	if err != nil {
		return Response{}, err
	}
	err = r.required(req)
	if err != nil {
		return Response{}, err
	}
	err = noParameters(req, itemTarget)
	if err != nil {
		return Response{}, err
	}
	opts, err := r.patchOptions(ctx, req)
	if err != nil {
		return Response{}, err
	}
	put, err := r.res.ParseReplaceRequest(req.Media, req.Body, opts...)
	if err != nil {
		return Response{}, err
	}
	writing, err := r.updateOptions(ctx, req)
	if err != nil {
		return Response{}, err
	}
	replacing := func(ctx context.Context, in *quarry.Resource[T]) (quarry.UpdateResult[T], error) {
		res, replaceErr := in.Replace(ctx, put, key, scope, writing...)
		return res, replaceErr
	}
	written, err := Conditional(ctx, r.res, key, scope, req, r.tagger, r.taggedUpdates(scope, replacing))
	if err != nil {
		return Response{}, err
	}
	updated := answerUpdate(req, written.result, nil, written.etag)
	return updated, nil
}

// taggedUpdates is write, a one-row write, with the ETag of the row it
// left beside its result (taggedUpdate).
func (r *routes[T]) taggedUpdates(scope quarry.Scope, write func(ctx context.Context, in *quarry.Resource[T]) (quarry.UpdateResult[T], error)) func(ctx context.Context, in *quarry.Resource[T]) (tagged[quarry.UpdateResult[T]], error) {
	taggedWrite := func(ctx context.Context, in *quarry.Resource[T]) (tagged[quarry.UpdateResult[T]], error) {
		res, err := write(ctx, in)
		if err != nil {
			return tagged[quarry.UpdateResult[T]]{}, err
		}
		result, err := r.taggedUpdate(ctx, in, scope, res)
		return result, err
	}
	return taggedWrite
}

// taggedUpdate is res, a one-row write's result, with the ETag of its row;
// quarry.ErrNotFound when it matched none.
func (r *routes[T]) taggedUpdate(ctx context.Context, in *quarry.Resource[T], scope quarry.Scope, res quarry.UpdateResult[T]) (tagged[quarry.UpdateResult[T]], error) {
	rows := slices.Concat(res.Changed, res.Unchanged)
	if len(rows) == 0 {
		err := fmt.Errorf("exchange: %s: %w", r.res.Table(), quarry.ErrNotFound)
		return tagged[quarry.UpdateResult[T]]{}, err
	}
	etag, err := Tag(ctx, in, scope, r.tagger, rows[0])
	result := tagged[quarry.UpdateResult[T]]{result: res, etag: etag}
	return result, err
}

func (r *routes[T]) updateOne(ctx context.Context, req Request, scope quarry.Scope) (Response, error) {
	key, err := r.key(req)
	if err != nil {
		return Response{}, err
	}
	err = r.required(req)
	if err != nil {
		return Response{}, err
	}
	err = noParameters(req, itemTarget)
	if err != nil {
		return Response{}, err
	}
	opts, err := r.patchOptions(ctx, req)
	if err != nil {
		return Response{}, err
	}
	parsed, err := r.res.ParsePatchRequest(req.Media, req.Body, opts...)
	if err != nil {
		return Response{}, err
	}
	writing, err := r.updateOptions(ctx, req)
	if err != nil {
		return Response{}, err
	}
	updating := func(ctx context.Context, in *quarry.Resource[T]) (quarry.UpdateResult[T], error) {
		res, updateErr := in.Update(ctx, parsed, quarry.ByKey(key), scope, writing...)
		return res, updateErr
	}
	written, err := Conditional(ctx, r.res, key, scope, req, r.tagger, r.taggedUpdates(scope, updating))
	if err != nil {
		return Response{}, err
	}
	updated := answerUpdate(req, written.result, nil, written.etag)
	return updated, nil
}

func (r *routes[T]) updateMany(ctx context.Context, req Request, scope quarry.Scope) (Response, error) {
	targets, err := r.batch(req)
	if err != nil {
		return Response{}, err
	}
	opts, err := r.patchOptions(ctx, req)
	if err != nil {
		return Response{}, err
	}
	parsed, err := r.res.ParsePatchRequest(req.Media, req.Body, opts...)
	if err != nil {
		return Response{}, err
	}
	writing, err := r.updateOptions(ctx, req)
	if err != nil {
		return Response{}, err
	}
	var res quarry.UpdateResult[T]
	if len(targets.keys) > 0 {
		res, err = r.res.Update(ctx, parsed, quarry.ByKeys(targets.keys...), scope, writing...)
		if err != nil {
			return Response{}, err
		}
	}
	failed, err := r.failures(targets, slices.Concat(res.Changed, res.Unchanged))
	if err != nil {
		return Response{}, err
	}
	updated := answerUpdate(req, res, failed, "")
	return updated, nil
}

func (r *routes[T]) deleteOne(ctx context.Context, req Request, scope quarry.Scope) (Response, error) {
	key, err := r.key(req)
	if err != nil {
		return Response{}, err
	}
	err = r.required(req)
	if err != nil {
		return Response{}, err
	}
	err = noParameters(req, itemTarget)
	if err != nil {
		return Response{}, err
	}
	deleting := func(ctx context.Context, in *quarry.Resource[T]) (quarry.DeleteResult[T], error) {
		res, deleteErr := in.Delete(ctx, quarry.ByKey(key), scope, quarry.RequireAll())
		return res, deleteErr
	}
	res, err := Conditional(ctx, r.res, key, scope, req, r.tagger, deleting)
	if err != nil {
		return Response{}, err
	}
	deleted := answerDelete(req, res, nil)
	return deleted, nil
}

func (r *routes[T]) deleteMany(ctx context.Context, req Request, scope quarry.Scope) (Response, error) {
	targets, err := r.batch(req)
	if err != nil {
		return Response{}, err
	}
	var res quarry.DeleteResult[T]
	if len(targets.keys) > 0 {
		res, err = r.res.Delete(ctx, quarry.ByKeys(targets.keys...), scope)
		if err != nil {
			return Response{}, err
		}
	}
	failed, err := r.failures(targets, res.Deleted)
	if err != nil {
		return Response{}, err
	}
	deleted := answerDelete(req, res, failed)
	return deleted, nil
}

func (r *routes[T]) restore(ctx context.Context, req Request, scope quarry.Scope) (Response, error) {
	key, err := r.key(req)
	if err != nil {
		return Response{}, err
	}
	err = noParameters(req, itemTarget)
	if err != nil {
		return Response{}, err
	}
	// A deleted row is outside every read, so none of its tags is one a
	// client read: only If-Match: * passes.
	refused := collectionPrecondition(req)
	if refused != nil {
		err = r.unrestorable(ctx, key, scope, refused)
		return Response{}, err
	}
	writing, err := r.updateOptions(ctx, req)
	if err != nil {
		return Response{}, err
	}
	restoring := func(ctx context.Context, in *quarry.Resource[T]) (quarry.UpdateResult[T], error) {
		res, restoreErr := in.Restore(ctx, quarry.ByKey(key), scope, writing...)
		return res, restoreErr
	}
	written, err := tagging(ctx, r.res, r.tagger, r.taggedUpdates(scope, restoring))
	if err != nil {
		return Response{}, err
	}
	updated := answerUpdate(req, written.result, nil, written.etag)
	return updated, nil
}

// unrestorable is the answer to a restore of key whose preconditions
// refused it: quarry.ErrNotFound, as the restore would answer without them,
// when the scope reaches no row of key, deleted or live, since that answer
// takes precedence over a precondition's (RFC 9110 §13.2.1); refused
// otherwise. A malformed If-Match (E2067) is refused before any read.
func (r *routes[T]) unrestorable(ctx context.Context, key quarry.Key, scope quarry.Scope, refused error) error {
	if !errors.Is(refused, ErrPrecondition) {
		return refused
	}
	// Restore reaches the key's row deleted or not, under the tenant and
	// policy alone.
	reaching := scope
	reaching.IncludeDeleted = true
	exists, err := r.res.Exists(ctx, key, reaching, quarry.Primary())
	if err != nil {
		return err
	}
	if exists {
		return refused
	}
	err = fmt.Errorf("exchange: %s: %w", r.res.Table(), quarry.ErrNotFound)
	return err
}

// batchKeys are the keys a batch route's id[] names: each text and its
// key, the texts no key column holds kept apart.
type batchKeys struct {
	ids  []string
	keys []quarry.Key
	// texts are the canonical texts (quarry.Resource.KeyTexts) of each id
	// a key column holds, by id.
	texts map[string]string
}

// batch reads the keys a batch route's id[] names, refusing a query that
// names another parameter (a filter meant to narrow it, which a batch that
// ignored it would widen), names no id, or a request with If-Match tags:
// a batch has no one row's state to compare.
func (r *routes[T]) batch(req Request) (batchKeys, error) {
	for _, name := range slices.Sorted(maps.Keys(req.Query)) {
		if name != ParamIDs {
			err := core.NewError(filter.ECodeInvalidListParam, fmt.Sprintf("%s %s reads no %q parameter, only %s", req.Method, collectionTarget, name, ParamIDs),
				core.WithParameter(name))
			return batchKeys{}, err
		}
	}
	ids := req.Query[ParamIDs]
	if len(ids) == 0 {
		err := core.NewError(filter.ECodeInvalidListParam, fmt.Sprintf("%s %s names its rows by %s", req.Method, collectionTarget, ParamIDs),
			core.WithParameter(ParamIDs))
		return batchKeys{}, err
	}
	refused := collectionPrecondition(req)
	if refused != nil {
		return batchKeys{}, refused
	}
	targets := batchKeys{ids: ids, texts: make(map[string]string, len(ids))}
	for _, id := range ids {
		key, err := r.res.ParseKey(id)
		if errors.Is(err, quarry.ErrNoSuchKey) {
			continue
		}
		if err != nil {
			return batchKeys{}, err
		}
		text, err := r.keyText(key)
		if err != nil {
			return batchKeys{}, err
		}
		targets.keys = append(targets.keys, key)
		targets.texts[id] = text
	}
	return targets, nil
}

// ParamIDs is the parameter a batch route names its rows by, one key's
// text per value.
const ParamIDs = "id[]"

// keyText is key's canonical text, by which two spellings of one key are
// told one.
func (r *routes[T]) keyText(key quarry.Key) (string, error) {
	texts, err := r.res.KeyTexts(key)
	if err != nil {
		return "", err
	}
	text := strings.Join(texts, "/")
	return text, nil
}

// failures are the ids of targets that name none of rows, each once, as
// E2101.
func (r *routes[T]) failures(targets batchKeys, rows []T) ([]client.Failure, error) {
	matched := make(map[string]bool, len(rows))
	for _, row := range rows {
		key, err := r.res.Key(row)
		if err != nil {
			return nil, err
		}
		text, err := r.keyText(key)
		if err != nil {
			return nil, err
		}
		matched[text] = true
	}
	var failed []client.Failure
	reported := make(map[string]bool, len(targets.ids))
	for _, id := range targets.ids {
		text, held := targets.texts[id]
		if held && matched[text] || reported[id] {
			continue
		}
		reported[id] = true
		failure := client.Failure{ID: id, Code: quarry.ECodeNotFound.String(), Error: "the scope reaches no row with key " + id}
		failed = append(failed, failure)
	}
	return failed, nil
}

// The targets a write route's refusal names: the collection a create
// writes to, and the row a one-row write writes.
const (
	collectionTarget = "{collection}"
	itemTarget       = "{item}"
)

// noParameters refuses a query string on a write that reads none, a
// create or a one-row write of target: a parameter meant to narrow it
// would be ignored.
func noParameters(req Request, target string) error {
	if len(req.Query) == 0 {
		return nil
	}
	names := slices.Sorted(maps.Keys(req.Query))
	err := core.NewError(filter.ECodeInvalidListParam, fmt.Sprintf("%s %s reads no %q parameter", req.Method, target, names[0]),
		core.WithParameter(names[0]))
	return err
}

// collectionPrecondition holds a write that no one row's tag guards, a
// create, a batch or a restore, to its If-Match and If-None-Match: the
// target exists and has no tag a client read, so If-Match holds only as
// "*" and If-None-Match fails only as "*" (E2094). A malformed If-Match is
// E2067.
func collectionPrecondition(req Request) error {
	p, err := readPreconditions(req)
	if err != nil {
		return err
	}
	verdict := p.evaluate(req.Method, "")
	if verdict != proceed {
		err = preconditionFailed()
		return err
	}
	return nil
}
