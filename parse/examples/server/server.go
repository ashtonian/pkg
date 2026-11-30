package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/ashtonian/pkg/parse"
	"github.com/ashtonian/pkg/parse/filter"
	"github.com/ashtonian/pkg/parse/parsehttp"
	"github.com/ashtonian/pkg/parse/patch"
)

// The example's own error codes. Parse's catalog (parse.Codes) holds request
// errors; whether a row exists, or the server failed, is the application's
// to say.
const (
	codeBadRequest      = "E4001"
	codeUnauthenticated = "E4010" // no bearer token, or one that does not verify
	codeNotFound        = "E4004"
	codeInternal        = "E5001"
	codeNotReady        = "E5003" // the database does not answer
	codeTimeout         = "E5004" // the request timeout expired
)

// database is what the server needs of the database it runs on, which
// parseprovider.Database holds: the provider its resources are built on,
// and a ping for the readiness route.
type database interface {
	Provider() *parse.Provider
	Ping(ctx context.Context) error
}

// server serves the routes the TypeScript SDK and parse/client call: lists
// over GET and, for a filter too large for a URL, as a POST body to the same
// path; OPTIONS facets; PATCH merge patches of one product or of the
// products a batch's id[] keys name; GET schema discovery of one resource or
// of all of them. Each needs a bearer token, and serves the tenant it names
// alone. It also answers a readiness probe, which needs none.
type server struct {
	db       database
	products *parse.Resource[Product]
	tokens   *tokens
	// policies are what each role may write; a role without one writes
	// every patchable path.
	policies       map[role]*patch.PatchPolicyConstraints
	log            *slog.Logger
	requestTimeout time.Duration
	// report is the parsehttp hook every response is written with.
	report parsehttp.Option
}

// Schema discovery's routes and the readiness probe, logged at trace:
// clients and orchestrators poll them.
const (
	schemaRoute  = "GET /api/{resource}/schema"
	schemasRoute = "GET /api/schemas"
	readyRoute   = "GET /readyz"
)

// newServer serves the routes on cat, resources of db's provider, to the
// requests whose bearer token tokens verifies, each request under
// requestTimeout and logged once; newRequestID mints the ID of a request
// that arrives without one.
func newServer(db database, cat catalog, tokens *tokens, log *slog.Logger, requestTimeout time.Duration, newRequestID func() string) (http.Handler, error) {
	if requestTimeout <= 0 {
		return nil, fmt.Errorf("request timeout must be positive")
	}
	// Suppliers are served for schema discovery alone: a client reads the
	// document of the relation's target to build its filters.
	reg := parse.NewSchemaRegistry()
	err := parse.RegisterResource(reg, cat.products)
	if err == nil {
		err = parse.RegisterResource(reg, cat.suppliers)
	}
	if err != nil {
		return nil, fmt.Errorf("schema registry: %w", err)
	}
	// A path segment per key column, so a resource keyed by several columns
	// routes as products, keyed by id, do.
	item, err := parsehttp.ItemPattern(cat.products)
	if err != nil {
		return nil, fmt.Errorf("products item route: %w", err)
	}
	policies, err := writePolicies(cat.products)
	if err != nil {
		return nil, err
	}
	s := &server{db: db, products: cat.products, tokens: tokens, policies: policies, log: log, requestTimeout: requestTimeout}
	s.report = parsehttp.WithErrorHandler(s.responseFailed)
	mux := http.NewServeMux()
	mux.Handle(schemaRoute, s.authenticate(anyPrincipal(parsehttp.SchemaHandler(reg, s.report))))
	mux.Handle(schemasRoute, s.authenticate(anyPrincipal(parsehttp.SchemaListHandler(reg, s.report))))
	mux.HandleFunc(readyRoute, s.ready)
	mux.Handle("GET "+productsPath, s.authenticate(s.list))
	mux.Handle("POST "+productsPath, s.authenticate(s.list))
	mux.Handle("OPTIONS "+productsPath, s.authenticate(s.facets))
	mux.Handle("PATCH "+productsPath, s.authenticate(s.patchMany))
	mux.Handle("PATCH "+productsPath+"/"+item, s.authenticate(s.patch))
	logged := requestLog{log: log, newID: newRequestID, routes: mux, traceRoutes: map[string]bool{schemaRoute: true, schemasRoute: true, readyRoute: true}}
	return logged.wrap(s.withDeadline(mux)), nil
}

// authenticated is the handler of a route that needs a credential: it is
// served only with the principal the request's bearer token names, so no
// handler can run without a tenant to scope its work to.
type authenticated func(w http.ResponseWriter, r *http.Request, p principal)

// anyPrincipal serves h to every authenticated request: schema discovery
// is the same document for every tenant.
func anyPrincipal(h http.HandlerFunc) authenticated {
	return func(w http.ResponseWriter, r *http.Request, _ principal) { h(w, r) }
}

// authenticate serves next to a request whose bearer token verifies, its
// principal noted on every entry logged under it. Any other request is 401
// E4010 with a Bearer challenge (RFC 6750 §3): bare when the request
// carried no token, error="invalid_token" when its token did not verify.
func (s *server) authenticate(next authenticated) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p, err := s.tokens.verify(bearerToken(r.Header.Get("Authorization")))
		if err != nil {
			s.unauthenticated(w, r, err)
			return
		}
		noteAuthenticated(r.Context(), p)
		next(w, r, p)
	})
}

func (s *server) unauthenticated(w http.ResponseWriter, r *http.Request, err error) {
	s.log.DebugContext(r.Context(), "request not authenticated", slog.Any("error", err))
	challenge := `Bearer realm="` + serviceName + `"`
	message := "the bearer token is not valid"
	switch {
	case errors.Is(err, errNoCredential):
		message = "a bearer token is required"
	case errors.Is(err, errExpiredCredential):
		challenge += `, error="invalid_token", error_description="the token has expired"`
		message = "the bearer token has expired"
	default:
		challenge += `, error="invalid_token"`
	}
	w.Header().Set("WWW-Authenticate", challenge)
	s.writeJSON(w, r, http.StatusUnauthorized, parsehttp.Body{Code: codeUnauthenticated, Message: message})
}

// scope holds a request's work to its principal's tenant: the tenant floor
// of every resource the request reaches, its relations' included.
func scope(p principal) parse.Scope {
	sc := parse.Scope{Tenant: p.Tenant}
	return sc
}

// withDeadline serves each request under the request timeout. The deadline
// is on the request's context, so every query runs under it and fail can
// tell a request that ran out of time, or whose client left, from a server
// fault, whatever words the driver reports the interruption in.
func (s *server) withDeadline(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithTimeout(r.Context(), s.requestTimeout)
		defer cancel()
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

func (s *server) list(w http.ResponseWriter, r *http.Request, p principal) {
	req, err := parsehttp.ParseList(r, s.products)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	// The list selects the columns the request's field mask names and the
	// ones its page needs; each item carries the masked members alone.
	page, err := s.products.ListPartial(r.Context(), req, scope(p))
	if err != nil {
		s.fail(w, r, err)
		return
	}
	err = parsehttp.WriteJSON(w, r, http.StatusOK, page, s.report)
	if err != nil {
		s.encodingFailed(w, r, err)
	}
}

func (s *server) facets(w http.ResponseWriter, r *http.Request, p principal) {
	req, err := parsehttp.ParseFacets(r, s.products)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	counts, err := s.products.Facets(r.Context(), req, scope(p))
	if err != nil {
		s.fail(w, r, err)
		return
	}
	// A request that names no facet, or whose facets match no row, has no
	// buckets: the answer is an empty object, never null.
	if counts == nil {
		counts = map[string][]filter.FacetBucket{}
	}
	s.writeJSON(w, r, http.StatusOK, parsehttp.FacetsAnswer{Facets: counts})
}

// ready answers 200 while the database answers a ping within the request
// timeout, and 503 otherwise, so an orchestrator routes no traffic to a
// process that cannot reach its database.
func (s *server) ready(w http.ResponseWriter, r *http.Request) {
	err := s.db.Ping(r.Context())
	if err != nil {
		s.log.WarnContext(r.Context(), "database not ready", slog.Any("error", err))
		s.writeJSON(w, r, http.StatusServiceUnavailable, parsehttp.Body{Code: codeNotReady, Message: "the database does not answer"})
		return
	}
	s.writeJSON(w, r, http.StatusOK, readyAnswer{Status: "ready"})
}

// readyAnswer is the readiness probe's answer.
type readyAnswer struct {
	Status string `json:"status"`
}

// patch applies a merge patch to the product its item route's key names, a
// path segment per key column. Another tenant's product is one the tenant
// floor does not reach: 404, as a product that does not exist.
func (s *server) patch(w http.ResponseWriter, r *http.Request, p principal) {
	_, ok := s.patchQuery(w, r)
	if !ok {
		return
	}
	// The key as the path spells it, each segment still escaped, so a key
	// of several columns reads back unambiguously.
	item := strings.TrimPrefix(r.URL.EscapedPath(), productsPath+"/")
	notFound := parsehttp.Body{Code: codeNotFound, Message: "product " + item + " not found"}
	key, err := parsehttp.ItemKey(r, s.products)
	if errors.Is(err, parse.ErrNoSuchKey) {
		// No product has a key its columns cannot hold.
		s.writeJSON(w, r, http.StatusNotFound, notFound)
		return
	}
	if err != nil {
		s.fail(w, r, err)
		return
	}
	items, err := s.update(r, p, parse.ByKey(key))
	if err != nil {
		s.fail(w, r, err)
		return
	}
	if len(items) == 0 {
		s.writeJSON(w, r, http.StatusNotFound, notFound)
		return
	}
	s.writeJSON(w, r, http.StatusOK, parsehttp.PatchAnswer[Product]{Updated: items})
}

// patchMany applies one merge patch to the products its id[] keys name. A
// key with no product is a failed item, not a failed request, and so is a
// text the key column cannot hold, which names no product.
func (s *server) patchMany(w http.ResponseWriter, r *http.Request, p principal) {
	q, ok := s.patchQuery(w, r, "id[]")
	if !ok {
		return
	}
	ids := q["id[]"]
	if len(ids) == 0 || len(ids) > maxPatchIDs {
		s.writeJSON(w, r, http.StatusBadRequest, parsehttp.Body{
			Code:    codeBadRequest,
			Message: fmt.Sprintf("a batch patch names 1 to %d id[] keys, got %d", maxPatchIDs, len(ids)),
		})
		return
	}
	// Each id is read as its column's text, as the item route reads its
	// segment: request text reaches the plan only through ParseKey.
	keys := make([]parse.Key, 0, len(ids))
	for _, id := range ids {
		key, err := s.products.ParseKey(id)
		if errors.Is(err, parse.ErrNoSuchKey) {
			continue // no product has it: a failed item below
		}
		if err != nil {
			s.fail(w, r, err)
			return
		}
		keys = append(keys, key)
	}
	var items []Product
	if len(keys) > 0 {
		var err error
		items, err = s.update(r, p, parse.ByKeys(keys...))
		if err != nil {
			s.fail(w, r, err)
			return
		}
	}
	res := parsehttp.PatchAnswer[Product]{Updated: items}
	updated := make(map[string]bool, len(items))
	for _, item := range items {
		updated[item.ID] = true
	}
	for _, id := range ids {
		if !updated[id] {
			updated[id] = true // a key named twice fails once
			res.Failed = append(res.Failed, parsehttp.PatchFailure{ID: id, Code: codeNotFound, Error: "product " + id + " not found"})
		}
	}
	s.writeJSON(w, r, http.StatusOK, res)
}

// patchQuery decodes a patch route's query string, which names only the
// accepted parameters, and reports whether the request may proceed; it has
// answered the request when it may not. A query string that does not decode
// is refused whole, and so is a parameter the route does not read: a patch
// that ignored one, a filter meant to narrow it, would write rows the client
// did not mean to.
func (s *server) patchQuery(w http.ResponseWriter, r *http.Request, accepted ...string) (url.Values, bool) {
	q, err := parsehttp.Query(r)
	if err != nil {
		s.fail(w, r, err)
		return nil, false
	}
	names := slices.Sorted(maps.Keys(q))
	i := slices.IndexFunc(names, func(name string) bool { return !slices.Contains(accepted, name) })
	if i < 0 {
		return q, true
	}
	s.writeJSON(w, r, http.StatusBadRequest, parsehttp.Body{
		Code:    codeBadRequest,
		Message: fmt.Sprintf("%s %s reads no %q parameter", r.Method, r.URL.Path, names[i]),
	})
	return nil, false
}

// update applies the request's merge patch to target's products of p's
// tenant and returns the rows the target matched, as the update left them:
// those it wrote, and those a patch of what they already hold or an empty
// patch left. A patch writing a path p's role may not is E2084, refused
// before any statement runs.
func (s *server) update(r *http.Request, p principal, target parse.Target) ([]Product, error) {
	var opts []parse.PatchOption
	policy := s.policies[p.Role]
	if policy != nil {
		opts = append(opts, parse.WithPatchPolicy(policy, nil))
	}
	parsed, err := parsehttp.ParsePatch(r, s.products, opts...)
	if err != nil {
		return nil, err
	}
	res, err := s.products.Update(r.Context(), parsed, target, scope(p))
	if err != nil {
		return nil, err
	}
	return slices.Concat(res.Changed, res.Unchanged), nil
}

// fail answers a parse error with its E-code and the status the code
// carries. Otherwise the request's context says why the work stopped: a
// request that ran out of time is 504, and one whose client left gets no
// answer, since no one reads it; neither is a server fault. A body the
// client did not finish sending is a bad request. Anything else is logged
// and answered as a 500 without internals.
func (s *server) fail(w http.ResponseWriter, r *http.Request, err error) {
	if parsehttp.WriteError(w, r, err, s.report) {
		return
	}
	ctx := r.Context()
	attrs := []any{slog.String("method", r.Method), slog.String("path", r.URL.Path), slog.Any("error", err)}
	switch {
	case errors.Is(ctx.Err(), context.Canceled):
		s.log.DebugContext(ctx, "request cancelled", attrs...)
	case errors.Is(ctx.Err(), context.DeadlineExceeded):
		s.log.WarnContext(ctx, "request deadline exceeded", attrs...)
		s.writeJSON(w, r, http.StatusGatewayTimeout, parsehttp.Body{Code: codeTimeout, Message: "the request did not finish within its deadline"})
	case isBodyReadError(err):
		s.log.WarnContext(ctx, "reading request body", attrs...)
		s.writeJSON(w, r, http.StatusBadRequest, parsehttp.Body{Code: codeBadRequest, Message: "the request body could not be read"})
	default:
		s.log.ErrorContext(ctx, "request failed", attrs...)
		s.writeJSON(w, r, http.StatusInternalServerError, parsehttp.Body{Code: codeInternal, Message: "internal error"})
	}
}

func isBodyReadError(err error) bool {
	_, ok := errors.AsType[*parse.BodyReadError](err)
	return ok
}

// responseFailed logs what a response could not carry: a schema document
// or error details that would not encode are defects; a response that could
// not be written was dropped.
func (s *server) responseFailed(r *http.Request, err error) {
	level := slog.LevelWarn
	if errors.Is(err, parse.ECodeSchemaEncodingFailed) || errors.Is(err, parsehttp.ErrUnencodableDetails) {
		level = slog.LevelError
	}
	s.log.Log(r.Context(), level, "writing response", slog.String("method", r.Method), slog.String("path", r.URL.Path), slog.Any("error", err))
}

// writeJSON answers v, or 500 when v cannot be encoded.
func (s *server) writeJSON(w http.ResponseWriter, r *http.Request, status int, v any) {
	err := parsehttp.WriteJSON(w, r, status, v, s.report)
	if err != nil {
		s.encodingFailed(w, r, err)
	}
}

// encodingFailed answers 500 for a response that could not be encoded:
// parsehttp writes nothing until the whole body is encoded.
func (s *server) encodingFailed(w http.ResponseWriter, r *http.Request, err error) {
	s.log.ErrorContext(r.Context(), "encoding response", slog.String("method", r.Method), slog.String("path", r.URL.Path), slog.Any("error", err))
	// A Body without details always encodes.
	_ = parsehttp.WriteJSON(w, r, http.StatusInternalServerError, parsehttp.Body{Code: codeInternal, Message: "internal error"}, s.report)
}
