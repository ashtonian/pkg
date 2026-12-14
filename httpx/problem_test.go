//go:build unit

package httpx

import (
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

type problemBody struct {
	io.Reader
	closed int
}

func (b *problemBody) Close() error { b.closed++; return nil }

func problemResponse(body, mediaType string) (*http.Response, *problemBody) {
	r := &problemBody{Reader: strings.NewReader(body)}
	response := &http.Response{StatusCode: 422, Header: http.Header{"Content-Type": {mediaType}}, Body: r}
	return response, r
}

func TestDecodeProblem(t *testing.T) {
	const document = `{"type":"/problems/invalid","title":"Invalid input","status":400,"detail":"Fix the name","instance":"requests/7","code":"E2001","errors":[ {"pointer":"/name","detail":"required"} ],"large":9007199254740993}`
	resp, body := problemResponse(document, "Application/Problem+JSON; charset=utf-8")
	resp.Request, _ = http.NewRequestWithContext(t.Context(), http.MethodGet, "https://api.example.test/v1/items", nil)
	p, err := DecodeProblem(resp)
	if err != nil {
		t.Fatal(err)
	}
	if p.Type != "https://api.example.test/problems/invalid" || p.Title != "Invalid input" || p.Status != 400 || resp.StatusCode != 422 || p.Detail != "Fix the name" || p.Instance != "https://api.example.test/v1/requests/7" {
		t.Fatalf("problem=%+v response status=%d", p, resp.StatusCode)
	}
	if string(p.Extensions["errors"]) != `[ {"pointer":"/name","detail":"required"} ]` || string(p.Extensions["large"]) != "9007199254740993" {
		t.Fatalf("extensions changed: %#v", p.Extensions)
	}
	var code string
	err = p.Extension("code", &code)
	if err != nil || code != "E2001" {
		t.Fatalf("code=%q err=%v", code, err)
	}
	err = p.Extension("missing", &code)
	if !errors.Is(err, ErrProblemExtensionNotFound) {
		t.Fatalf("missing: %v", err)
	}
	var number int
	err = p.Extension("code", &number)
	if err == nil {
		t.Fatal("accepted wrong extension type")
	}
	p.Extensions["status"] = json.RawMessage(`999`)
	data, err := json.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	var again Problem
	err = json.Unmarshal(data, &again)
	if err != nil {
		t.Fatal(err)
	}
	if again.Status != 400 || string(again.Extensions["large"]) != "9007199254740993" {
		t.Fatalf("round trip: %+v", again)
	}
	unexpected := strings.Contains(p.Error(), p.Detail) || strings.Contains(p.Error(), p.Instance)
	if unexpected {
		t.Fatal("error automatically included occurrence details")
	}
	retained, err := io.ReadAll(resp.Body)
	if err != nil || string(retained) != document || body.closed != 1 {
		t.Fatalf("retained=%s closed=%d err=%v", retained, body.closed, err)
	}
}

func TestProblemMemberTypes(t *testing.T) {
	for _, tt := range []struct {
		name, document, wantType string
		wantStatus               int
		invalid                  bool
	}{
		{"defaults", `{}`, "about:blank", 0, false},
		{"wrong types ignored", `{"type":12,"title":false,"status":"400","detail":[],"instance":{},"extra":null}`, "about:blank", 0, false},
		{"null members", `{"type":null,"status":null}`, "about:blank", 0, false},
		{"case-sensitive names", `{"Type":"custom","Status":400}`, "about:blank", 0, false},
		{"empty type", `{"type":"","status":409}`, "about:blank", 409, false},
		{"integral decimal status", `{"status":422.0}`, "about:blank", 422, false},
		{"exponent status", `{"status":4.22e2}`, "about:blank", 422, false},
		{"fractional status ignored", `{"status":422.5}`, "about:blank", 0, false},
		{"invalid status ignored", `{"status":999}`, "about:blank", 0, false},
		{"array", `[]`, "", 0, true},
		{"null object", `null`, "", 0, true},
		{"trailing document", `{} {}`, "", 0, true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var p Problem
			err := json.Unmarshal([]byte(tt.document), &p)
			if (err != nil) != tt.invalid {
				t.Fatalf("error=%v", err)
			}
			if !tt.invalid && (p.Type != tt.wantType || p.Status != tt.wantStatus) {
				t.Fatalf("problem=%+v", p)
			}
		})
	}
}

func TestDecodeProblemBodyOwnership(t *testing.T) {
	for _, mediaType := range []string{"application/json", "application/problem+xml", "application/vendor+json", "", "application/problem+json; invalid"} {
		t.Run(mediaType, func(t *testing.T) {
			resp, body := problemResponse(`{"title":"failure"}`, mediaType)
			_, err := DecodeProblem(resp)
			if !errors.Is(err, ErrNotProblem) || body.closed != 0 {
				t.Fatalf("err=%v closed=%d", err, body.closed)
			}
			data, err := io.ReadAll(resp.Body)
			if err != nil || string(data) != `{"title":"failure"}` {
				t.Fatalf("body=%q err=%v", data, err)
			}
			err = resp.Body.Close()
			if err != nil {
				t.Fatal(err)
			}
		})
	}
	t.Run("oversized is retained", func(t *testing.T) {
		resp, body := problemResponse(`{"title":"failure"}`, ContentTypeProblemJSON)
		_, err := DecodeProblem(resp, WithMaxResponseBytes(4))
		if !errors.Is(err, ErrResponseTooLarge) || body.closed != 0 {
			t.Fatalf("err=%v closed=%d", err, body.closed)
		}
		data, err := io.ReadAll(resp.Body)
		if err != nil || string(data) != `{"title":"failure"}` {
			t.Fatalf("body=%q err=%v", data, err)
		}
		err = resp.Body.Close()
		if err != nil {
			t.Fatal(err)
		}
		if body.closed != 1 {
			t.Fatalf("closed=%d", body.closed)
		}
	})
	t.Run("explicit media type", func(t *testing.T) {
		resp, _ := problemResponse(`{}`, "application/vnd.example+json; version=1")
		_, err := DecodeProblem(resp, WithProblemMediaTypes("application/vnd.example+json"))
		if err != nil {
			t.Fatal(err)
		}
	})
	t.Run("empty type is about:blank", func(t *testing.T) {
		resp, _ := problemResponse(`{"type":""}`, ContentTypeProblemJSON)
		resp.Request, _ = http.NewRequestWithContext(t.Context(), http.MethodGet, "https://example.test/items", nil)
		p, err := DecodeProblem(resp)
		if err != nil || p.Type != "about:blank" || p.Instance != "" {
			t.Fatalf("problem=%+v err=%v", p, err)
		}
	})
	t.Run("application/json in another format is replayed", func(t *testing.T) {
		const document = `{"code":"E2071","message":"not filterable"}`
		resp, _ := problemResponse(document, "application/json; charset=utf-8")
		_, err := DecodeProblem(resp, WithProblemMediaTypes(ContentTypeJSON))
		if !errors.Is(err, ErrNotProblem) {
			t.Fatalf("err=%v, want ErrNotProblem", err)
		}
		data, err := io.ReadAll(resp.Body)
		if err != nil || string(data) != document {
			t.Fatalf("body=%q err=%v", data, err)
		}
		err = resp.Body.Close()
		if err != nil {
			t.Fatal(err)
		}
	})
	t.Run("invalid options preserve body", func(t *testing.T) {
		for _, option := range []DecodeOption{WithMaxResponseBytes(0), WithProblemMediaTypes("text/plain"), WithProblemMediaTypes("application/json; charset=utf-8")} {
			resp, body := problemResponse(`{}`, ContentTypeProblemJSON)
			_, err := DecodeProblem(resp, option)
			if !errors.Is(err, ErrInvalidConfig) || body.closed != 0 {
				t.Fatalf("err=%v closed=%d", err, body.closed)
			}
			err = resp.Body.Close()
			if err != nil {
				t.Fatal(err)
			}
		}
	})
	_, err := DecodeProblem(nil)
	if !errors.Is(err, ErrInvalidConfig) {
		t.Fatalf("nil response: %v", err)
	}
	_, err = DecodeProblem(&http.Response{Header: http.Header{"Content-Type": {ContentTypeProblemJSON}}})
	if !errors.Is(err, io.EOF) {
		t.Fatalf("nil body: %v", err)
	}
}

func TestTypedProblemErrors(t *testing.T) {
	for _, tt := range []struct {
		name, method, mediaType, document string
		status                            int
		opts                              []DecodeOption
		wantProblem, wantError            bool
		// wantRead is a body inspected for a problem and found none: read in
		// full, closed and replayed rather than left unread.
		wantRead bool
	}{
		{"default", "GET", ContentTypeProblemJSON, `{"title":"refused"}`, 400, nil, false, false, false},
		{"opt in", "GET", ContentTypeProblemJSON, `{"title":"refused"}`, 400, []DecodeOption{WithProblemErrors()}, true, true, false},
		{"ordinary JSON", "GET", ContentTypeJSON, `{"title":"refused"}`, 400, []DecodeOption{WithProblemErrors()}, false, false, false},
		{"custom JSON", "GET", ContentTypeJSON, `{"title":"refused","status":400}`, 400, []DecodeOption{WithProblemErrors(), WithProblemMediaTypes(ContentTypeJSON)}, true, true, false},
		{"custom JSON that is no problem", "GET", ContentTypeJSON, `{"title":"refused"}`, 400, []DecodeOption{WithProblemErrors(), WithProblemMediaTypes(ContentTypeJSON)}, false, false, true},
		{"malformed", "GET", ContentTypeProblemJSON, `{"title":`, 400, []DecodeOption{WithProblemErrors()}, false, true, false},
		{"oversized", "GET", ContentTypeProblemJSON, `{"title":"refused"}`, 400, []DecodeOption{WithProblemErrors(), WithMaxResponseBytes(4)}, false, true, false},
		{"HEAD", "HEAD", ContentTypeProblemJSON, "", 400, []DecodeOption{WithProblemErrors()}, false, false, false},
		{"success", "GET", ContentTypeJSON, `{"name":"ok"}`, 200, []DecodeOption{WithProblemErrors()}, false, false, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var sent *http.Response
			var body *problemBody
			client := &http.Client{Transport: stubRoundTripper(func(r *http.Request) (*http.Response, error) {
				resp, b := problemResponse(tt.document, tt.mediaType)
				resp.StatusCode = tt.status
				resp.Request = r
				sent, body = resp, b
				return resp, nil
			}), Timeout: time.Second}
			req, _ := http.NewRequestWithContext(t.Context(), tt.method, "https://example.test/items", nil)
			_, got, err := Do[map[string]any](client, req, tt.opts...)
			var p *Problem
			if errors.As(err, &p) != tt.wantProblem || (err != nil) != tt.wantError || got != sent {
				t.Fatalf("response=%p err=%v", got, err)
			}
			unexpected := tt.wantProblem && !strings.Contains(got.Request.Header.Get("Accept"), ContentTypeProblemJSON)
			if unexpected {
				t.Fatalf("Accept=%q", got.Request.Header.Get("Accept"))
			}
			if tt.status != 200 && !tt.wantError {
				read := body.closed != 0
				if read != tt.wantRead {
					t.Fatalf("body read and closed = %v, want %v", read, tt.wantRead)
				}
				data, readErr := io.ReadAll(got.Body)
				if readErr != nil || string(data) != tt.document {
					t.Fatalf("body=%q err=%v", data, readErr)
				}
			}
			err = got.Body.Close()
			if err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestDecodeProblemKeepsTheRequestsSecretsOutOfItsURIs(t *testing.T) {
	resp, _ := problemResponse(`{"type":"#out-of-credit","instance":"accounts/12345"}`, ContentTypeProblemJSON)
	resp.Request, _ = http.NewRequestWithContext(t.Context(), http.MethodGet, "https://user:secret@api.example.test/v1/items?token=t0k3n#top", nil)
	p, err := DecodeProblem(resp)
	if err != nil {
		t.Fatal(err)
	}
	err = resp.Body.Close()
	if err != nil {
		t.Fatal(err)
	}
	if p.Type != "https://api.example.test/v1/items#out-of-credit" || p.Instance != "https://api.example.test/v1/accounts/12345" {
		t.Fatalf("problem=%+v", p)
	}
	leaked := strings.Contains(p.Error(), "secret") || strings.Contains(p.Error(), "t0k3n")
	if leaked {
		t.Fatalf("Error() = %q carries the request's credentials or query", p.Error())
	}
}

// errorBodiesPath is quarry's corpus of error answers, in the repository
// beside this module; a module archive does not carry it.
const errorBodiesPath = "../quarry/testdata/error_bodies.json"

// errorBodyCase is one answer of quarry's corpus: a body is JSON, or text
// when it is none, and its want problem is absent for a body that is none.
type errorBodyCase struct {
	Name        string          `json:"name"`
	ContentType string          `json:"content_type"`
	URL         string          `json:"url"`
	Body        json.RawMessage `json:"body"`
	Text        *string         `json:"text"`
	Want        struct {
		Problem json.RawMessage `json:"problem"`
	} `json:"want"`
}

// problemMembers is p as quarry's corpus writes a problem: its members that
// are set, and its extensions.
func problemMembers(p *Problem) map[string]any {
	extensions := map[string]any{}
	for name, raw := range p.Extensions {
		var value any
		_ = json.Unmarshal(raw, &value)
		extensions[name] = value
	}
	members := map[string]any{"type": p.Type, "extensions": extensions}
	if p.Title != "" {
		members["title"] = p.Title
	}
	if p.Status != 0 {
		members["status"] = float64(p.Status)
	}
	if p.Detail != "" {
		members["detail"] = p.Detail
	}
	if p.Instance != "" {
		members["instance"] = p.Instance
	}
	return members
}

// With application/json accepted, DecodeProblem recognises the problems in
// quarry's corpus of error answers that quarry's Go and TypeScript clients
// do, and reads each alike; every other body is ErrNotProblem and replays as
// sent, or, sent as application/problem+json, fails to decode.
func TestDecodeProblemReadsQuarrysErrorBodies(t *testing.T) {
	_, err := os.Stat(filepath.Dir(errorBodiesPath))
	if errors.Is(err, fs.ErrNotExist) {
		t.Skipf("%s is quarry's testdata, in the repository beside this module; a module archive does not carry it", errorBodiesPath)
	}
	data, err := os.ReadFile(errorBodiesPath)
	if err != nil {
		t.Fatal(err)
	}
	var corpus struct {
		Cases []errorBodyCase `json:"cases"`
	}
	err = json.Unmarshal(data, &corpus)
	if err != nil {
		t.Fatal(err)
	}
	if len(corpus.Cases) == 0 {
		t.Fatal("the corpus holds no cases")
	}
	for _, c := range corpus.Cases {
		t.Run(c.Name, func(t *testing.T) {
			body := string(c.Body)
			if c.Text != nil {
				body = *c.Text
			}
			resp, _ := problemResponse(body, c.ContentType)
			// resp.Body is the replay once DecodeProblem has read it.
			defer func() { _ = resp.Body.Close() }()
			if c.URL != "" {
				resp.Request, _ = http.NewRequestWithContext(t.Context(), http.MethodGet, c.URL, nil)
			}
			p, err := DecodeProblem(resp, WithProblemMediaTypes(ContentTypeJSON))
			if c.Want.Problem == nil {
				if p != nil {
					t.Fatalf("read a problem %+v from a body that is none", p)
				}
				mediaType, _ := mediaTypeKey(c.ContentType)
				if mediaType == ContentTypeProblemJSON {
					if err == nil || errors.Is(err, ErrNotProblem) {
						t.Fatalf("err=%v, want a decoding error", err)
					}
					return
				}
				if !errors.Is(err, ErrNotProblem) {
					t.Fatalf("err=%v, want ErrNotProblem", err)
				}
				replayed, readErr := io.ReadAll(resp.Body)
				if readErr != nil || string(replayed) != body {
					t.Fatalf("body=%q err=%v, want it as sent", replayed, readErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("read no problem: %v", err)
			}
			var want any
			err = json.Unmarshal(c.Want.Problem, &want)
			if err != nil {
				t.Fatal(err)
			}
			got := problemMembers(p)
			if !reflect.DeepEqual(want, any(got)) {
				t.Fatalf("problem = %v, want %v", got, want)
			}
		})
	}
}
