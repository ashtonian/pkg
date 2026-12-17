package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"time"

	"github.com/ashtonian/pkg/httpx/codec/msgpack"

	"github.com/ashtonian/pkg/quarry"
	"github.com/ashtonian/pkg/quarry/client"
	"github.com/ashtonian/pkg/quarry/exchange"
	"github.com/ashtonian/pkg/quarry/exchange/rowtag"
	"github.com/ashtonian/pkg/quarry/patch"
	"github.com/ashtonian/pkg/quarry/quarryhttp"
	"github.com/ashtonian/pkg/quarry/quarryopenapi"
)

// The example's own error codes. Quarry's catalog (quarry.Codes) holds the
// codes its routes answer; whether a request is authenticated, or the
// server failed, is the application's to say.
const (
	codeBadRequest      = "E4001"
	codeUnauthenticated = "E4010" // no bearer token, or one that does not verify
	codeInternal        = "E5001"
	codeCommitUnknown   = "E5002" // the COMMIT's outcome is unknown, so it may have been applied
	codeNotReady        = "E5003" // the database does not answer
	codeTimeout         = "E5004" // the request timeout expired
	codeSerialization   = "E5005" // the database aborted the transaction; nothing was kept
)

// serializationRetryAfter is the Retry-After, in seconds, of a request the
// database aborted to keep transactions serializable: the conflict is with
// a concurrent transaction, which has usually ended by then.
const serializationRetryAfter = "1"

// database is what the server needs of the database it runs on, which
// quarryprovider.Database holds: the provider its resources are built on,
// and a ping for the readiness route.
type database interface {
	Provider() *quarry.Provider
	Ping(ctx context.Context) error
}

// server serves the products' routes quarry/exchange builds (lists by GET
// and by a list body on QUERY or POST /query, facets as a list for no rows;
// the get, replace, merge patch, delete and restore of one product, each
// answer naming its state in an ETag; the create of one product or of a
// batch; the merge patch and the delete of the products a batch's id[]
// keys name) and schema discovery of one resource or of all of them,
// mounted by quarryhttp in JSON and MessagePack. Each needs a bearer token, and
// serves the tenant it names alone. It also answers a readiness probe,
// which needs none.
type server struct {
	db     database
	tokens *tokens
	// policies are what each role may write; a role without one writes
	// every patchable path.
	policies       map[role]*patch.PatchPolicyConstraints
	log            *slog.Logger
	requestTimeout time.Duration
	// binding sends every answer, the example's own included.
	binding *quarryhttp.Binding
	// metrics count the database verdicts fail answers.
	metrics *metrics
}

// Schema discovery's routes, the OpenAPI document's and the readiness
// probe, logged at trace: clients and orchestrators poll them.
const (
	schemaRoute  = "GET /api/schemas/{resource}"
	schemasRoute = "GET /api/schemas"
	openAPIRoute = "GET /openapi.json"
	readyRoute   = "GET /readyz"
)

// apiVersion is the version of the API the OpenAPI document describes,
// which a change a client must adapt to increments.
const apiVersion = "1"

// bearerScheme names the bearer token in the OpenAPI document.
const bearerScheme = "bearer"

// newServer serves the routes on cat, resources of db's provider, to the
// requests whose bearer token tokens verifies, each request under
// requestTimeout and logged once; newRequestID mints the ID of a request
// that arrives without one, and m counts the database's verdicts.
func newServer(db database, cat catalog, tokens *tokens, log *slog.Logger, requestTimeout time.Duration, newRequestID func() string, m *metrics) (http.Handler, error) {
	if requestTimeout <= 0 {
		err := errors.New("request timeout must be positive")
		return nil, err
	}
	if m == nil {
		err := errors.New("metrics are required")
		return nil, err
	}
	// Suppliers are served for schema discovery alone: a client reads the
	// document of the relation's target to build its filters.
	reg := quarry.NewSchemaRegistry()
	err := quarry.RegisterResource(reg, cat.products)
	if err == nil {
		err = quarry.RegisterResource(reg, cat.suppliers)
	}
	if err != nil {
		err = fmt.Errorf("schema registry: %w", err)
		return nil, err
	}
	policies, err := writePolicies(cat.products)
	if err != nil {
		return nil, err
	}
	s := &server{db: db, tokens: tokens, policies: policies, log: log, requestTimeout: requestTimeout, metrics: m}
	// Answers are JSON, or MessagePack where Accept prefers it, and a body
	// may arrive in either: httpx's codec carries the JSON data model.
	s.binding, err = quarryhttp.New(
		quarryhttp.WithQueryDiscovery(),
		quarryhttp.WithCodec(msgpack.Codec),
		quarryhttp.WithErrorHandler(s.fail),
		quarryhttp.WithReporter(s.responseFailed),
	)
	if err != nil {
		err = fmt.Errorf("binding: %w", err)
		return nil, err
	}
	// A product's version names its state: a one-row answer sends it as
	// the ETag, and a write's If-Match is held to it under the row's lock.
	tagger, err := rowtag.Version(cat.products)
	if err != nil {
		err = fmt.Errorf("products tagger: %w", err)
		return nil, err
	}
	// The routes the products' Operations name, an item route a path
	// segment per key column, so a resource keyed by several columns
	// routes as products, keyed by id, do.
	products, err := exchange.Routes(cat.products, scopeOf, exchange.WithTagger(tagger), exchange.WithPatchOptions(s.patchOptions))
	if err != nil {
		err = fmt.Errorf("products routes: %w", err)
		return nil, err
	}
	schemas, err := exchange.SchemaRoutes(reg)
	if err != nil {
		err = fmt.Errorf("schema routes: %w", err)
		return nil, err
	}
	mux := http.NewServeMux()
	api := authenticatedRouter{mux: mux, s: s}
	err = s.binding.Mount(api, productsPath, products)
	if err != nil {
		err = fmt.Errorf("mounting the products routes: %w", err)
		return nil, err
	}
	err = s.binding.Mount(api, "/api", schemas)
	if err != nil {
		err = fmt.Errorf("mounting the schema routes: %w", err)
		return nil, err
	}
	doc, err := openAPIDocument(reg, cat, products, schemas)
	if err != nil {
		return nil, err
	}
	openAPI, err := quarryopenapi.Handler(doc)
	if err != nil {
		err = fmt.Errorf("serving the OpenAPI document: %w", err)
		return nil, err
	}
	// The document describes the API's shape, which every tenant shares, so
	// a client generator reads it without a token.
	mux.Handle(openAPIRoute, openAPI)
	mux.HandleFunc(readyRoute, s.ready)
	traceRoutes := map[string]bool{schemaRoute: true, schemasRoute: true, openAPIRoute: true, readyRoute: true}
	logged := requestLog{log: log, newID: newRequestID, routes: mux, traceRoutes: traceRoutes}
	handler := logged.wrap(s.withDeadline(mux))
	return handler, nil
}

// authenticatedRouter registers each route quarryhttp mounts behind the
// bearer token check, under its own pattern, so the request log names each
// route's template.
type authenticatedRouter struct {
	mux *http.ServeMux
	s   *server
}

func (a authenticatedRouter) Handle(pattern string, h http.Handler) {
	a.mux.Handle(pattern, a.s.authenticate(h))
}

// authenticate serves next to a request whose bearer token verifies, its
// principal on the request's context (principalOf) and noted on every entry
// logged under it. Any other request is 401 E4010 with a Bearer challenge
// (RFC 6750 §3): bare when the request carried no token,
// error="invalid_token" when its token did not verify.
func (s *server) authenticate(next http.Handler) http.Handler {
	handler := func(w http.ResponseWriter, r *http.Request) {
		p, err := s.tokens.verify(bearerToken(r.Header.Get("Authorization")))
		if err != nil {
			s.unauthenticated(w, r, err)
			return
		}
		noteAuthenticated(r.Context(), p)
		ctx := withPrincipal(r.Context(), p)
		next.ServeHTTP(w, r.WithContext(ctx))
	}
	authenticated := http.HandlerFunc(handler)
	return authenticated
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
	s.send(w, r, http.StatusUnauthorized, client.Error{Code: codeUnauthenticated, Message: message})
}

// openAPIDocument is the OpenAPI document of the routes newServer mounts:
// the products' and schema discovery's, each answering the example's own
// refusals beside quarry's, and needing a bearer token.
func openAPIDocument(reg *quarry.SchemaRegistry, cat catalog, products, schemas []exchange.Route) (*quarryopenapi.Document, error) {
	info := quarryopenapi.Info{
		Title:       "quarry server example",
		Description: "A tenant's products, served by quarry/exchange through quarryhttp. Every request but this document's and the readiness probe's carries a bearer token naming its tenant.",
		Version:     apiVersion,
	}
	doc, err := quarryopenapi.Build(info, reg,
		quarryopenapi.Resource(productsPath, cat.products, products),
		quarryopenapi.Schemas("/api", schemas),
		quarryopenapi.Refusals(apiRefusals()...),
	)
	if err != nil {
		err = fmt.Errorf("OpenAPI document: %w", err)
		return nil, err
	}
	collection := doc.Paths[productsPath]
	collection.Options = &quarryopenapi.Operation{
		OperationID: "optionsProduct",
		Summary:     "Discover collection methods and query formats",
		Responses: map[string]*quarryopenapi.Response{
			"204": {Description: "Collection capabilities.", Headers: map[string]*quarryopenapi.Header{
				"Allow":        {Required: true, Schema: &quarryopenapi.Schema{Type: quarryopenapi.Types{"string"}}},
				"Accept-Query": {Required: true, Schema: &quarryopenapi.Schema{Type: quarryopenapi.Types{"string"}}},
			}},
			"401": collection.Get.Responses["401"],
		},
	}
	doc.Components.SecuritySchemes = map[string]*quarryopenapi.SecurityScheme{
		bearerScheme: {Type: "http", Scheme: "bearer", Description: "A token the server signs, naming its holder's tenant and role."},
	}
	doc.Security = []quarryopenapi.SecurityRequirement{{bearerScheme: {}}}
	return doc, nil
}

// apiRefusals are the refusals the example answers on every API route
// beside quarry's: authenticate's, and fail's.
func apiRefusals() []quarryopenapi.Refusal {
	text := &quarryopenapi.Schema{Type: quarryopenapi.Types{"string"}}
	refusals := []quarryopenapi.Refusal{
		{
			Status: http.StatusUnauthorized, Code: codeUnauthenticated, Message: "the request carries no bearer token, or one that does not verify",
			Headers: map[string]*quarryopenapi.Header{"WWW-Authenticate": {Required: true, Schema: text}},
		},
		{Status: http.StatusBadRequest, Code: codeBadRequest, Message: "the request body could not be read"},
		{Status: http.StatusInternalServerError, Code: codeInternal, Message: "internal error"},
		{Status: http.StatusInternalServerError, Code: codeCommitUnknown, Message: "the commit's outcome is unknown, so it may have been applied"},
		{
			Status: http.StatusServiceUnavailable, Code: codeSerialization, Message: "the database aborted the request to keep transactions serializable; nothing was kept",
			Headers: map[string]*quarryopenapi.Header{"Retry-After": {Schema: text}},
		},
		{Status: http.StatusGatewayTimeout, Code: codeTimeout, Message: "the request did not finish within its deadline"},
	}
	return refusals
}

// errNoPrincipal is a route served to a request authenticate did not
// verify: the server's wiring, never the request's.
var errNoPrincipal = errors.New("a route served with no authenticated principal")

// scopeOf holds a request's work to its principal's tenant: the tenant
// floor of every resource the request reaches, its relations' included. A
// request without a principal has no scope, so no route runs without a
// tenant to scope its work to.
func scopeOf(ctx context.Context, _ exchange.Request) (quarry.Scope, error) {
	p, ok := principalOf(ctx)
	if !ok {
		return quarry.Scope{}, errNoPrincipal
	}
	sc := quarry.Scope{Tenant: p.Tenant}
	return sc, nil
}

// patchOptions hold a request's patch to its principal's role: a path the
// role may not write is E2084, refused before any statement runs.
func (s *server) patchOptions(ctx context.Context, _ exchange.Request) ([]quarry.PatchOption, error) {
	p, ok := principalOf(ctx)
	if !ok {
		return nil, errNoPrincipal
	}
	policy := s.policies[p.Role]
	if policy == nil {
		return nil, nil
	}
	opts := []quarry.PatchOption{quarry.WithPatchConstraints(policy)}
	return opts, nil
}

// withDeadline serves each request under the request timeout. The deadline
// is on the request's context, so every query runs under it and fail can
// tell a request that ran out of time, or whose client left, from a server
// fault, whatever words the driver reports the interruption in.
func (s *server) withDeadline(next http.Handler) http.Handler {
	handler := func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithTimeout(r.Context(), s.requestTimeout)
		defer cancel()
		next.ServeHTTP(w, r.WithContext(ctx))
	}
	bounded := http.HandlerFunc(handler)
	return bounded
}

// ready answers 200 while the database answers a ping within the request
// timeout, and 503 otherwise, so an orchestrator routes no traffic to a
// process that cannot reach its database.
func (s *server) ready(w http.ResponseWriter, r *http.Request) {
	err := s.db.Ping(r.Context())
	if err != nil {
		s.log.WarnContext(r.Context(), "database not ready", slog.Any("error", err))
		s.send(w, r, http.StatusServiceUnavailable, client.Error{Code: codeNotReady, Message: "the database does not answer"})
		return
	}
	s.send(w, r, http.StatusOK, readyAnswer{Status: "ready"})
}

// readyAnswer is the readiness probe's answer.
type readyAnswer struct {
	Status string `json:"status"`
}

// fail answers what a route left to the application: the routes answer
// every error quarry codes, so err is the database's verdict on the
// request's transaction, the request's context ending, a body the client
// did not finish sending, or a server fault.
//
// The database's verdict comes first, whatever the context says: a COMMIT
// settles past the request's deadline and its client's leaving, so one
// whose outcome is unknown is reported as such even then. A COMMIT whose
// outcome is unknown may have been applied, so the client reads before it
// sends the request again: a 500 of its own code, logged at ERROR. A
// transaction the database aborted to keep transactions serializable kept
// nothing and may succeed if sent again: 503 with Retry-After, logged at
// WARN. Either is logged and counted whether or not the client is still
// there to answer.
//
// Then the context: a request that ran out of time is 504, and one whose
// client left gets no answer, since no one reads it; neither is a server
// fault. A body the client did not finish sending is a bad request.
// Anything else is logged and answered as a 500 without internals.
func (s *server) fail(w http.ResponseWriter, r *http.Request, err error) {
	ctx := r.Context()
	attrs := []any{slog.String("method", r.Method), slog.String("path", r.URL.Path), slog.Any("error", err)}
	clientLeft := errors.Is(ctx.Err(), context.Canceled)
	if clientLeft {
		attrs = append(attrs, slog.Bool("client_left", true))
	}
	switch {
	case errors.Is(err, quarry.ErrCommitUnknown):
		s.metrics.verdict(verdictCommitUnknown)
		s.log.ErrorContext(ctx, "commit outcome unknown", attrs...)
		if clientLeft {
			return
		}
		s.send(w, r, http.StatusInternalServerError, client.Error{Code: codeCommitUnknown, Message: "the commit's outcome is unknown, so it may have been applied; read before sending the request again"})
	case errors.Is(err, quarry.ErrSerialization):
		s.metrics.verdict(verdictSerialization)
		s.log.WarnContext(ctx, "transaction aborted to keep transactions serializable", attrs...)
		if clientLeft {
			return
		}
		w.Header().Set("Retry-After", serializationRetryAfter)
		s.send(w, r, http.StatusServiceUnavailable, client.Error{Code: codeSerialization, Message: "the database aborted the request to keep transactions serializable; nothing was kept, so it may be sent again"})
	case clientLeft:
		s.log.DebugContext(ctx, "request cancelled", attrs...)
	case errors.Is(ctx.Err(), context.DeadlineExceeded):
		s.log.WarnContext(ctx, "request deadline exceeded", attrs...)
		s.send(w, r, http.StatusGatewayTimeout, client.Error{Code: codeTimeout, Message: "the request did not finish within its deadline"})
	case isBodyReadError(err):
		s.log.WarnContext(ctx, "reading request body", attrs...)
		s.send(w, r, http.StatusBadRequest, client.Error{Code: codeBadRequest, Message: "the request body could not be read"})
	default:
		s.log.ErrorContext(ctx, "request failed", attrs...)
		s.send(w, r, http.StatusInternalServerError, client.Error{Code: codeInternal, Message: "internal error"})
	}
}

func isBodyReadError(err error) bool {
	_, ok := errors.AsType[*quarry.BodyReadError](err)
	return ok
}

// responseFailed logs what a response could not carry: a schema document
// or error details that would not encode are defects; an answer MessagePack
// does not hold was sent in JSON, and one that could not be written was
// dropped.
func (s *server) responseFailed(r *http.Request, err error) {
	level := slog.LevelWarn
	if errors.Is(err, quarry.ECodeSchemaEncodingFailed) || errors.Is(err, quarryhttp.ErrUnencodableDetails) {
		level = slog.LevelError
	}
	s.log.Log(r.Context(), level, "writing response", slog.String("method", r.Method), slog.String("path", r.URL.Path), slog.Any("error", err))
}

// send answers v with status through the binding, which hands an answer
// that cannot be encoded to fail, nothing written.
func (s *server) send(w http.ResponseWriter, r *http.Request, status int, v any) {
	res := exchange.Response{Status: status, Body: v}
	s.binding.Send(w, r, res)
}
