//go:build unit

package client

import (
	"encoding/json"
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"maps"
	"net/http"
	"os"
	"slices"
	"strconv"
	"testing"
)

// The quarry core package's code declarations, beside this module in the
// repository.
const coreCodesPath = "../core/code.go"

// codeConstants are the constants of type Code that file declares, by name.
func codeConstants(t *testing.T, file string, src []byte) map[string]string {
	t.Helper()
	f, err := parser.ParseFile(token.NewFileSet(), file, src, parser.SkipObjectResolution)
	if err != nil {
		t.Fatalf("parsing %s: %v", file, err)
	}
	codes := map[string]string{}
	for _, decl := range f.Decls {
		gen, ok := decl.(*ast.GenDecl)
		if !ok || gen.Tok != token.CONST {
			continue
		}
		for _, spec := range gen.Specs {
			value := spec.(*ast.ValueSpec)
			typ, ok := value.Type.(*ast.Ident)
			if !ok || typ.Name != "Code" {
				continue
			}
			for i, name := range value.Names {
				lit, ok := value.Values[i].(*ast.BasicLit)
				if !ok || lit.Kind != token.STRING {
					t.Fatalf("%s: %s is no string literal", file, name.Name)
				}
				text, err := strconv.Unquote(lit.Value)
				if err != nil {
					t.Fatalf("%s: %s: %v", file, name.Name, err)
				}
				codes[name.Name] = text
			}
		}
	}
	return codes
}

// The codes are the server's catalog, under the names quarry's core package
// gives them.
func TestCodes_AreTheServersCatalog(t *testing.T) {
	var catalog []struct {
		Code string `json:"code"`
	}
	decodeCorpus(t, errorCodesPath, &catalog)
	served := make([]string, 0, len(catalog))
	for _, c := range catalog {
		served = append(served, c.Code)
	}
	src, err := os.ReadFile("error.go")
	must(t, err)
	ours := codeConstants(t, "error.go", src)
	checkDeep(t, slices.Sorted(slices.Values(served)), slices.Sorted(maps.Values(ours)), "the codes against", errorCodesPath)
	checkDeep(t, codeConstants(t, coreCodesPath, readCorpus(t, coreCodesPath)), ours, "the names against", coreCodesPath)
}

func TestDecodeError(t *testing.T) {
	zero := 0
	tests := []struct {
		name   string
		status int
		body   string
		want   *Error
		text   string
	}{
		{
			name: "a patch error", status: http.StatusUnprocessableEntity,
			body: `{"code":"E2077","message":"value does not match the field type","path":"/count","index":0,"details":{"field":"count"}}`,
			want: &Error{Status: 422, Code: CodePatchValueInvalid, Message: "value does not match the field type", Path: "/count", Index: &zero, Details: map[string]any{"field": "count"}},
			text: "client: E2077 (HTTP 422): value does not match the field type at /count in operation 0",
		},
		{
			name: "an application's code", status: http.StatusNotFound,
			body: `{"code":"E4004","message":"device d1 not found"}`,
			want: &Error{Status: 404, Code: "E4004", Message: "device d1 not found"},
			text: "client: E4004 (HTTP 404): device d1 not found",
		},
		{
			name: "a proxy's page", status: http.StatusBadGateway, body: `<html>bad gateway</html>`,
			want: &Error{Status: 502}, text: "client: HTTP 502",
		},
		{name: "no body", status: http.StatusServiceUnavailable, want: &Error{Status: 503}, text: "client: HTTP 503"},
		{
			name: "another JSON document", status: http.StatusBadRequest, body: `{"error":"bad request"}`,
			want: &Error{Status: 400}, text: "client: HTTP 400",
		},
		{
			name: "a code that is no string", status: http.StatusBadRequest, body: `{"code":2077,"message":"m"}`,
			want: &Error{Status: 400}, text: "client: HTTP 400",
		},
		{
			name: "a message that is null", status: http.StatusBadRequest, body: `{"code":"E2071","message":null}`,
			want: &Error{Status: 400}, text: "client: HTTP 400",
		},
		{
			name: "an index of another type keeps the code", status: http.StatusBadRequest,
			body: `{"code":"E2071","message":"m","index":"3","path":"/a"}`,
			want: &Error{Status: 400, Code: CodeUnknownField, Message: "m", Path: "/a"}, text: "client: E2071 (HTTP 400): m at /a",
		},
		{
			name: "details of another type keep the code", status: http.StatusBadRequest,
			body: `{"code":"E2071","message":"m","details":["x"],"index":1}`,
			want: &Error{Status: 400, Code: CodeUnknownField, Message: "m", Index: new(1)}, text: "client: E2071 (HTTP 400): m in operation 1",
		},
		{
			name: "a problem by its members", status: http.StatusConflict,
			body: `{"type":"https://example.com/probs/conflict","title":"Conflict","status":409,"detail":"a row with this key exists"}`,
			want: &Error{
				Status: 409, Code: "https://example.com/probs/conflict", Message: "a row with this key exists",
				Problem: &Problem{Type: "https://example.com/probs/conflict", Title: "Conflict", Status: 409, Detail: "a row with this key exists", Extensions: map[string]json.RawMessage{}},
			},
			text: "client: https://example.com/probs/conflict (HTTP 409): a row with this key exists",
		},
		{
			name: "a path of another type keeps the code", status: http.StatusBadRequest,
			body: `{"code":"E2071","message":"m","path":5,"index":null}`,
			want: &Error{Status: 400, Code: CodeUnknownField, Message: "m"}, text: "client: E2071 (HTTP 400): m",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := DecodeError(tt.status, []byte(tt.body))
			checkDeep(t, tt.want, got)
			check(t, tt.text, got.Error())
		})
	}
}

// errorBodyCase is one answer of testdata/error_bodies.json and what it
// reads as. A body is JSON, or text when it is none; neither is an empty
// body. A want message of "" is a body that states none, which the
// TypeScript SDK reads as the status text.
type errorBodyCase struct {
	Name        string          `json:"name"`
	Status      int             `json:"status"`
	ContentType string          `json:"content_type"`
	URL         string          `json:"url"`
	Body        json.RawMessage `json:"body"`
	Text        *string         `json:"text"`
	Want        struct {
		Code        Code            `json:"code"`
		Message     string          `json:"message"`
		Path        string          `json:"path"`
		Index       *int            `json:"index"`
		Details     map[string]any  `json:"details"`
		Problem     json.RawMessage `json:"problem"`
		FieldErrors json.RawMessage `json:"field_errors"`
	} `json:"want"`
}

// problemJSON is p as testdata/error_bodies.json writes a problem: its
// members that are set, and its extensions.
func problemJSON(t *testing.T, p *Problem) string {
	t.Helper()
	members := map[string]any{"type": p.Type, "extensions": p.Extensions}
	if p.Title != "" {
		members["title"] = p.Title
	}
	if p.Status != 0 {
		members["status"] = p.Status
	}
	if p.Detail != "" {
		members["detail"] = p.Detail
	}
	if p.Instance != "" {
		members["instance"] = p.Instance
	}
	text := encode(t, members)
	return text
}

// fieldErrorsJSON is errs as testdata/error_bodies.json writes them: each
// entry's members that are set.
func fieldErrorsJSON(t *testing.T, errs []FieldError) string {
	t.Helper()
	entries := []map[string]string{}
	for _, e := range errs {
		entry := map[string]string{}
		if e.Pointer != "" {
			entry["pointer"] = e.Pointer
		}
		if e.Detail != "" {
			entry["detail"] = e.Detail
		}
		if e.Code != "" {
			entry["code"] = string(e.Code)
		}
		entries = append(entries, entry)
	}
	text := encode(t, entries)
	return text
}

// Every answer of testdata/error_bodies.json reads as the corpus says: its
// code, message, quarry members, problem document and field errors. The
// TypeScript SDK replays the same answers, so both clients read one
// server's errors alike.
func TestDecodeErrorResponse_ReadsTheErrorBodies(t *testing.T) {
	var corpus struct {
		Cases []errorBodyCase `json:"cases"`
	}
	decodeCorpus(t, errorBodiesPath, &corpus)
	for _, c := range corpus.Cases {
		t.Run(c.Name, func(t *testing.T) {
			body := []byte(c.Body)
			if c.Text != nil {
				body = []byte(*c.Text)
			}
			got := DecodeErrorResponse(ErrorResponse{Status: c.Status, ContentType: c.ContentType, URL: c.URL, Body: body})
			check(t, c.Status, got.Status, "status")
			check(t, c.Want.Code, got.Code, "code")
			check(t, c.Want.Message, got.Message, "message")
			check(t, c.Want.Path, got.Path, "path")
			checkDeep(t, c.Want.Index, got.Index, "index")
			checkDeep(t, c.Want.Details, got.Details, "details")
			wantFieldErrors := string(c.Want.FieldErrors)
			if wantFieldErrors == "" {
				wantFieldErrors = "[]"
			}
			checkJSON(t, wantFieldErrors, fieldErrorsJSON(t, got.FieldErrors), "field errors")
			if c.Want.Problem == nil {
				if got.Problem != nil {
					t.Errorf("read a problem %s from a body that is none", problemJSON(t, got.Problem))
				}
				return
			}
			if got.Problem == nil {
				t.Fatalf("read no problem, want %s", c.Want.Problem)
			}
			checkJSON(t, string(c.Want.Problem), problemJSON(t, got.Problem), "problem")
		})
	}
}

func TestError_IsMatchesItsCodeOnly(t *testing.T) {
	err := error(&Error{Status: 422, Code: CodeUnknownField})
	checkErrorIs(t, err, CodeUnknownField)
	if errors.Is(err, CodeInvalidOperator) {
		t.Error("an E2071 matches E2072")
	}
	if errors.Is(&Error{Status: 502}, Code("")) {
		t.Error("an answer with no code matches the empty code")
	}
	check(t, "E2071", CodeUnknownField.Error())
}
