//go:build integration

package main

// The OpenAPI documents quarryopenapi builds, checked by a validator of
// their own (libopenapi-validator) rather than by quarry's: the document
// is valid OpenAPI 3.1, every request a quarry server accepts validates
// against it, and every answer a quarry server gives does too.

import (
	"bytes"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"maps"
	"mime"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/pb33f/libopenapi"
	validator "github.com/pb33f/libopenapi-validator"
	"github.com/pb33f/libopenapi-validator/config"
	validationerrors "github.com/pb33f/libopenapi-validator/errors"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/quarry/exchange/exchangetest"
	"github.com/ashtonian/pkg/quarry/quarryopenapi"
)

var updateOpenAPI = flag.Bool("update", false, "rewrite openapi.json from the document the server serves") //nolint:gochecknoglobals // a test flag

// openAPIFile is the document the server serves, which the generated
// client (internal/productsapi) is generated from.
const openAPIFile = "openapi.json"

// openapi.json is the document the server serves.
func TestOpenAPI_TheDocumentIsRendered(t *testing.T) {
	srv := sqliteBackend().server(t)
	served := servedDocument(t, srv)
	data, err := json.MarshalIndent(served, "", "  ")
	require.NoError(t, err)
	data = append(data, '\n')
	if *updateOpenAPI {
		require.NoError(t, os.WriteFile(openAPIFile, data, 0o644))
		return
	}
	want, err := os.ReadFile(openAPIFile)
	require.NoError(t, err, "missing %s; regenerate with go test -tags integration -run TestOpenAPI_TheDocumentIsRendered -update", openAPIFile)
	require.JSONEq(t, string(want), string(data), "%s is stale; regenerate with go test -tags integration -run TestOpenAPI_TheDocumentIsRendered -update, then go generate ./internal/productsapi", openAPIFile)
}

// wireFixture is quarry's SDK wire fixture: the exchanges its SDKs are
// held to, recorded through quarry's routes.
type wireFixture struct {
	List      []exchangetest.Exchange          `json:"list"`
	Exchanges map[string]exchangetest.Exchange `json:"exchanges"`
}

// wireViewHeader names the view of the wire fixture's items a recorded
// request asks for: the application's header, not quarry's, which the
// document does not describe.
const wireViewHeader = "X-Wire-View"

// openAPIValidator validates requests and answers against the OpenAPI
// document data holds, after validating the document against OpenAPI's
// own schema. A query parameter or header the document does not declare is
// refused, as quarry refuses a parameter it does not read, and the filter
// parameter's JSON is validated against its schema. Bodies are held to
// their schemas alone: strict mode would also refuse every member of a map
// (a document member, the related rows by owner, the facets by field),
// which quarry's schemas type with additionalProperties.
func openAPIValidator(t *testing.T, data []byte, ignoredHeaders ...string) validator.Validator {
	t.Helper()
	doc, err := libopenapi.NewDocument(data)
	require.NoError(t, err)
	opts := []config.Option{config.WithStrictMode(), config.WithStrictIgnorePaths("$.body.**"), config.WithContentParameterValidation()}
	if len(ignoredHeaders) > 0 {
		opts = append(opts, config.WithStrictIgnoredHeadersExtra(ignoredHeaders...))
	}
	v, errs := validator.NewValidator(doc, opts...)
	require.Empty(t, errs)
	valid, invalid := v.ValidateDocument()
	require.True(t, valid, "the document is no valid OpenAPI: %s", describeValidation(invalid))
	return v
}

// describeValidation is invalid, each failure on a line of its own.
func describeValidation(invalid []*validationerrors.ValidationError) string {
	lines := make([]string, 0, len(invalid))
	for _, failure := range invalid {
		line := failure.Message + ": " + failure.Reason
		for _, schemaFailure := range failure.SchemaValidationErrors {
			line += fmt.Sprintf("\n\t%s: %s", schemaFailure.FieldPath, schemaFailure.Reason)
		}
		lines = append(lines, line)
	}
	described := strings.Join(lines, "\n")
	return described
}

// requestOf is the request rec records, as the server received it.
func requestOf(t *testing.T, rec exchangetest.Request) *http.Request {
	t.Helper()
	target := rec.Path
	if len(rec.Query) > 0 {
		target += "?" + url.Values(rec.Query).Encode()
	}
	var body io.Reader = http.NoBody
	if len(rec.Body) > 0 {
		body = bytes.NewReader(rec.Body)
	}
	req := httptest.NewRequestWithContext(t.Context(), rec.Method, target, body)
	if rec.ContentType != "" {
		req.Header.Set("Content-Type", rec.ContentType)
	}
	for name, value := range rec.Header {
		req.Header.Set(name, value)
	}
	return req
}

// responseOf is the answer rec records, to req.
func responseOf(req *http.Request, rec exchangetest.Response) *http.Response {
	header := make(http.Header)
	if rec.ContentType != "" {
		header.Set("Content-Type", rec.ContentType)
	}
	for name, value := range rec.Header {
		header.Set(name, value)
	}
	res := &http.Response{
		StatusCode: rec.Status, Status: http.StatusText(rec.Status), Header: header, Request: req,
		Body: io.NopCloser(bytes.NewReader(rec.Body)), ContentLength: int64(len(rec.Body)),
	}
	return res
}

// wireValidator is a validator of the document of the routes quarry's SDK
// wire fixture was recorded through (testdata/sdk_wire_openapi.json, which
// quarryopenapi renders), and the fixture.
func wireValidator(t *testing.T) (validator.Validator, wireFixture) {
	t.Helper()
	document, err := os.ReadFile("../../testdata/sdk_wire_openapi.json")
	require.NoError(t, err)
	v := exchangeValidator(t, document, wireViewHeader)
	data, err := os.ReadFile("../../testdata/sdk_wire.json")
	require.NoError(t, err)
	var fixture wireFixture
	require.NoError(t, json.Unmarshal(data, &fixture))
	require.NotEmpty(t, fixture.Exchanges)
	require.NotEmpty(t, fixture.List)
	return v, fixture
}

// A recorded exchange changed so the document does not describe it fails:
// the replay below validates.
func TestOpenAPI_TamperedWireExchangesFail(t *testing.T) {
	v, fixture := wireValidator(t)
	get := fixture.Exchanges["get"]
	require.Equal(t, http.StatusOK, get.Response.Status)

	var row map[string]any
	require.NoError(t, json.Unmarshal(get.Response.Body, &row))
	require.IsType(t, "", row["id"])
	row["id"] = 7
	retyped := get
	body, err := json.Marshal(row)
	require.NoError(t, err)
	retyped.Response.Body = body
	req := requestOf(t, retyped.Request)
	retypedRes := responseOf(req, retyped.Response)
	defer func() { assert.NoError(t, retypedRes.Body.Close()) }()
	valid, _ := v.ValidateHttpResponse(req, retypedRes)
	assert.False(t, valid, "a key member of another type")

	undeclared := get
	undeclared.Response.Status = http.StatusTeapot
	undeclaredRes := responseOf(req, undeclared.Response)
	defer func() { assert.NoError(t, undeclaredRes.Body.Close()) }()
	valid, _ = v.ValidateHttpResponse(req, undeclaredRes)
	assert.False(t, valid, "a status the route does not answer")

	list := fixture.List[0]
	list.Request.Query = maps.Clone(list.Request.Query)
	list.Request.Query["bogus"] = []string{"1"}
	valid, _ = v.ValidateHttpRequestSync(requestOf(t, list.Request))
	assert.False(t, valid, "a parameter the route does not read")
}

// Every request quarry's SDK wire fixture records, and every answer it
// got, validates against the document of the routes it was recorded
// through.
func TestOpenAPI_TheRecordedWireExchangesValidate(t *testing.T) {
	v, fixture := wireValidator(t)

	exchanges := make(map[string]exchangetest.Exchange, len(fixture.Exchanges)+len(fixture.List))
	maps.Copy(exchanges, fixture.Exchanges)
	for i, ex := range fixture.List {
		exchanges[fmt.Sprintf("list_page_%d", i)] = ex
	}
	for _, name := range slices.Sorted(maps.Keys(exchanges)) {
		ex := exchanges[name]
		t.Run(name, func(t *testing.T) {
			req := requestOf(t, ex.Request)
			res := responseOf(req, ex.Response)
			defer func() { assert.NoError(t, res.Body.Close()) }()
			accepted := ex.Response.Status < http.StatusBadRequest
			if accepted {
				valid, invalid := v.ValidateHttpRequestSync(requestOf(t, ex.Request))
				assert.True(t, valid, "the server accepted %s %s: %s", ex.Request.Method, ex.Request.Path, describeValidation(invalid))
			}
			valid, invalid := v.ValidateHttpResponse(req, res)
			assert.True(t, valid, "the server answered %s %s %d: %s", ex.Request.Method, ex.Request.Path, ex.Response.Status, describeValidation(invalid))
		})
	}
}

// validatorCache holds validators of the documents the example's servers
// serve, by the document's ETag: every server a test starts serves the
// same document, which is parsed once.
type validatorCache struct {
	mu     sync.Mutex
	byETag map[string]validator.Validator
}

var openAPIValidators = &validatorCache{byETag: make(map[string]validator.Validator)} //nolint:gochecknoglobals // parsed documents, shared by the tests

// servedValidator is a validator of the document srv serves.
func servedValidator(t *testing.T, srv *httptest.Server) validator.Validator {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, srv.URL+"/openapi.json", nil)
	require.NoError(t, err)
	res, err := srv.Client().Do(req)
	require.NoError(t, err)
	defer func() { assert.NoError(t, res.Body.Close()) }()
	require.Equal(t, http.StatusOK, res.StatusCode)
	data, err := io.ReadAll(res.Body)
	require.NoError(t, err)
	etag := res.Header.Get("ETag")
	openAPIValidators.mu.Lock()
	defer openAPIValidators.mu.Unlock()
	cached, found := openAPIValidators.byETag[etag]
	if found {
		return cached
	}
	v := exchangeValidator(t, data)
	openAPIValidators.byETag[etag] = v
	return v
}

// exchangeValidator is a validator of the exchanges data, an OpenAPI 3.1
// document, describes, QUERY among them: it validates data, then routes by
// the document's 3.2 form, where data's QUERY extension is an operation.
func exchangeValidator(t *testing.T, data []byte, ignoredHeaders ...string) validator.Validator {
	t.Helper()
	openAPIValidator(t, data, ignoredHeaders...)
	var doc quarryopenapi.Document
	require.NoError(t, json.Unmarshal(data, &doc))
	doc.UseOpenAPI32()
	native, err := json.Marshal(&doc)
	require.NoError(t, err)
	v := openAPIValidator(t, native, ignoredHeaders...)
	return v
}

// validatingTransport holds every request a test sends to the API through
// it, and every answer, to the OpenAPI document the server serves: an
// answer always, a request when the server accepted it. A request the
// server refuses may be one the document refuses too. It validates what
// travels as JSON alone: the document describes no other encoding.
type validatingTransport struct {
	v    validator.Validator
	next http.RoundTripper
	// failures are the mismatches seen, which the test that started the
	// server reports once every request has been sent.
	failures *validationFailures
}

// validationFailures are the mismatches a validatingTransport saw.
type validationFailures struct {
	mu    sync.Mutex
	found []string
}

func (f *validationFailures) add(failure string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.found = append(f.found, failure)
}

func (f *validationFailures) all() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	found := slices.Clone(f.found)
	return found
}

// validateExchanges holds every request srv's client sends to the API,
// and every answer, to the OpenAPI document srv serves, failing t once
// t's test and its subtests end if any does not validate.
func validateExchanges(t *testing.T, srv *httptest.Server) {
	t.Helper()
	failures := &validationFailures{}
	c := srv.Client()
	c.Transport = validatingTransport{v: servedValidator(t, srv), next: c.Transport, failures: failures}
	t.Cleanup(func() {
		for _, failure := range failures.all() {
			t.Errorf("an exchange does not match the OpenAPI document: %s", failure)
		}
	})
}

func (rt validatingTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if !strings.HasPrefix(req.URL.Path, "/api/") {
		res, err := rt.next.RoundTrip(req)
		return res, err
	}
	var body []byte
	if req.Body != nil {
		var err error
		body, err = io.ReadAll(req.Body)
		closeErr := req.Body.Close()
		if err != nil {
			return nil, err
		}
		if closeErr != nil {
			return nil, closeErr
		}
	}
	sent := withBody(req, body)
	res, err := rt.next.RoundTrip(sent)
	if err != nil {
		return nil, err
	}
	answer, err := io.ReadAll(res.Body)
	closeErr := res.Body.Close()
	if err != nil {
		return nil, err
	}
	if closeErr != nil {
		return nil, closeErr
	}
	res.Body = io.NopCloser(bytes.NewReader(answer))
	rt.check(withBody(req, body), res, answer)
	return res, nil
}

// withBody is a copy of req sending body.
func withBody(req *http.Request, body []byte) *http.Request {
	sent := req.Clone(req.Context())
	sent.Body = io.NopCloser(bytes.NewReader(body))
	sent.GetBody = func() (io.ReadCloser, error) {
		reader := io.NopCloser(bytes.NewReader(body))
		return reader, nil
	}
	sent.ContentLength = int64(len(body))
	return sent
}

// check validates req and res, whose body is answer, recording each
// mismatch.
func (rt validatingTransport) check(req *http.Request, res *http.Response, answer []byte) {
	exchange := fmt.Sprintf("%s %s answered %d", req.Method, req.URL.RequestURI(), res.StatusCode)
	accepted := res.StatusCode < http.StatusBadRequest
	requestJSON := isJSONOrNone(req.Header.Get("Content-Type"), req.ContentLength)
	if accepted && requestJSON {
		valid, invalid := rt.v.ValidateHttpRequestSync(req)
		if !valid {
			rt.failures.add(exchange + ": the request: " + describeValidation(invalid))
		}
	}
	answerJSON := isJSONOrNone(res.Header.Get("Content-Type"), int64(len(answer)))
	if !answerJSON {
		return
	}
	checked := *res
	checked.Body = io.NopCloser(bytes.NewReader(answer))
	valid, invalid := rt.v.ValidateHttpResponse(req, &checked)
	if !valid {
		rt.failures.add(exchange + ": the answer: " + describeValidation(invalid))
	}
}

// isJSONOrNone reports whether a body of contentType and length is JSON,
// or absent.
func isJSONOrNone(contentType string, length int64) bool {
	if length == 0 {
		return true
	}
	media, _, err := mime.ParseMediaType(contentType)
	if err != nil {
		return false
	}
	isJSON := media == "application/json" || strings.HasSuffix(media, "+json")
	return isJSON
}

// servedDocument is the OpenAPI document srv serves, decoded.
func servedDocument(t *testing.T, srv *apiServer) map[string]any {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, srv.URL+"/openapi.json", nil)
	require.NoError(t, err)
	res, err := srv.Client().Do(req)
	require.NoError(t, err)
	defer func() { assert.NoError(t, res.Body.Close()) }()
	require.Equal(t, http.StatusOK, res.StatusCode)
	var doc map[string]any
	require.NoError(t, json.NewDecoder(res.Body).Decode(&doc))
	return doc
}

// member is the member of doc at path, each a member name or an array
// index, failing t when there is none.
func member(t *testing.T, doc any, path ...any) any {
	t.Helper()
	at := doc
	for _, step := range path {
		switch key := step.(type) {
		case string:
			object, ok := at.(map[string]any)
			require.True(t, ok, "%v is no object at %q", path, key)
			at = object[key]
		case int:
			array, ok := at.([]any)
			require.True(t, ok, "%v is no array at %d", path, key)
			at = array[key]
		}
		require.NotNil(t, at, "%v", path)
	}
	return at
}

// The validation every test's exchanges pass through refuses what its
// document does not describe: the same exchanges fail against a document
// that types an answer's member otherwise, or that leaves out a parameter
// the server reads.
func TestOpenAPI_ValidationRefusesWhatTheDocumentDoesNot(t *testing.T) {
	tests := []struct {
		name   string
		mutate func(t *testing.T, doc map[string]any)
		want   string
	}{
		{
			name: "a member typed otherwise",
			mutate: func(t *testing.T, doc map[string]any) {
				price := member(t, doc, "components", "schemas", "Product", "properties", "price").(map[string]any)
				price["type"] = "string"
			},
			want: "the answer",
		},
		{
			name: "an undeclared parameter",
			mutate: func(t *testing.T, doc map[string]any) {
				list := member(t, doc, "paths", "/api/products", "get").(map[string]any)
				params := list["parameters"].([]any)
				list["parameters"] = slices.DeleteFunc(slices.Clone(params), func(p any) bool {
					named := p.(map[string]any)["name"] == "page_size"
					return named
				})
			},
			want: "the request",
		},
	}
	srv := sqliteBackend().server(t)
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			doc := servedDocument(t, srv)
			tt.mutate(t, doc)
			mutated, err := json.Marshal(doc)
			require.NoError(t, err)
			failures := &validationFailures{}
			c := *srv.Client()
			validating := validatingTransport{v: openAPIValidator(t, mutated), next: c.Transport, failures: failures}
			c.Transport = bearer{token: srv.token, next: validating}
			req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, srv.URL+productsPath+"?page_size=2", nil)
			require.NoError(t, err)
			res, err := c.Do(req)
			require.NoError(t, err)
			require.NoError(t, res.Body.Close())
			require.Equal(t, http.StatusOK, res.StatusCode)
			found := failures.all()
			require.Len(t, found, 1)
			assert.Contains(t, found[0], tt.want)
		})
	}
}
