package quarryopenapi

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"
)

const (
	version31 = "3.1"
	version32 = "3.2"
	// Version is the default OpenAPI version Build writes.
	Version = version31 + ".1"
)

// Document describes an OpenAPI 3.1 or 3.2 API.
// Build returns one describing quarry's routes; an application adds its
// own paths, components, servers and security to it before serving it.
type Document struct {
	OpenAPI    string                `json:"openapi"`
	Info       Info                  `json:"info"`
	Servers    []Server              `json:"servers,omitempty"`
	Paths      map[string]*PathItem  `json:"paths"`
	Components Components            `json:"components,omitzero"`
	Security   []SecurityRequirement `json:"security,omitempty"`
	Tags       []Tag                 `json:"tags,omitempty"`
}

// UseOpenAPI32 upgrades a document from Build to OpenAPI 3.2, where
// QUERY has a native Path Item field. Call it before serving the document.
func (d *Document) UseOpenAPI32() {
	d.OpenAPI = version32 + ".0"
	for _, item := range d.Paths {
		query := item.AdditionalOperations["QUERY"]
		if query != nil {
			item.Query = query
			delete(item.AdditionalOperations, "QUERY")
		}
	}
}

// Info is the document's metadata: the API's title and version, which
// the application names.
type Info struct {
	Title       string `json:"title"`
	Summary     string `json:"summary,omitempty"`
	Description string `json:"description,omitempty"`
	Version     string `json:"version"`
}

// Server is a URL the API is served at.
type Server struct {
	URL         string `json:"url"`
	Description string `json:"description,omitempty"`
}

// Tag groups operations: Build tags each resource's operations with its
// resource's name.
type Tag struct {
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
}

// SecurityRequirement names the security schemes an operation, or the
// whole API, requires, each with the scopes it needs.
type SecurityRequirement map[string][]string

// PathItem is the operations on one path, by method.
type PathItem struct {
	AdditionalOperations map[string]*Operation `json:"x-oai-additionalOperations,omitempty"`
	Query                *Operation            `json:"query,omitempty"`
	Summary              string                `json:"summary,omitempty"`
	Description          string                `json:"description,omitempty"`
	Get                  *Operation            `json:"get,omitempty"`
	Put                  *Operation            `json:"put,omitempty"`
	Post                 *Operation            `json:"post,omitempty"`
	Delete               *Operation            `json:"delete,omitempty"`
	Options              *Operation            `json:"options,omitempty"`
	Head                 *Operation            `json:"head,omitempty"`
	Patch                *Operation            `json:"patch,omitempty"`
	Trace                *Operation            `json:"trace,omitempty"`
	Parameters           []*Parameter          `json:"parameters,omitempty"`
}

// operation is the member of p that holds method's operation, nil for a
// method an OpenAPI path item has no member for.
func (p *PathItem) operation(method string) **Operation {
	var slot **Operation
	switch method {
	case "GET":
		slot = &p.Get
	case "PUT":
		slot = &p.Put
	case "POST":
		slot = &p.Post
	case "DELETE":
		slot = &p.Delete
	case "OPTIONS":
		slot = &p.Options
	case "HEAD":
		slot = &p.Head
	case "PATCH":
		slot = &p.Patch
	case "TRACE":
		slot = &p.Trace
	}
	return slot
}

// Operation is one method on one path.
type Operation struct {
	Tags        []string              `json:"tags,omitempty"`
	Summary     string                `json:"summary,omitempty"`
	Description string                `json:"description,omitempty"`
	OperationID string                `json:"operationId,omitempty"`
	Parameters  []*Parameter          `json:"parameters,omitempty"`
	RequestBody *RequestBody          `json:"requestBody,omitempty"`
	Responses   map[string]*Response  `json:"responses"`
	Deprecated  bool                  `json:"deprecated,omitempty"`
	Security    []SecurityRequirement `json:"security,omitempty"`
	// Extensions are the operation's specification extensions, each
	// named with its "x-" prefix.
	Extensions map[string]any `json:"-"`
}

// MarshalJSON writes o with its extensions.
func (o *Operation) MarshalJSON() ([]byte, error) {
	type plain Operation
	data, err := withExtensions((*plain)(o), o.Extensions)
	return data, err
}

// UnmarshalJSON reads o with its extensions.
func (o *Operation) UnmarshalJSON(data []byte) error {
	type plain Operation
	var read plain
	err := json.Unmarshal(data, &read)
	if err != nil {
		return err
	}
	read.Extensions, err = extensionsOf(data)
	if err != nil {
		return err
	}
	*o = Operation(read)
	return nil
}

// Parameter is one parameter of an operation: in the query, the path or
// the header. A parameter is described by Schema, or, when its value is a
// document of a media type such as a JSON filter, by Content.
type Parameter struct {
	Name          string                `json:"name"`
	In            string                `json:"in"`
	Description   string                `json:"description,omitempty"`
	Required      bool                  `json:"required,omitempty"`
	Deprecated    bool                  `json:"deprecated,omitempty"`
	Style         string                `json:"style,omitempty"`
	Explode       *bool                 `json:"explode,omitempty"`
	AllowReserved bool                  `json:"allowReserved,omitempty"`
	Schema        *Schema               `json:"schema,omitempty"`
	Content       map[string]*MediaType `json:"content,omitempty"`
}

// RequestBody is an operation's body, by media type.
type RequestBody struct {
	Description string                `json:"description,omitempty"`
	Content     map[string]*MediaType `json:"content"`
	Required    bool                  `json:"required,omitempty"`
}

// MediaType is a body or parameter's value in one media type.
type MediaType struct {
	Schema *Schema `json:"schema,omitempty"`
}

// Response is one answer of an operation: its header fields and its body
// by media type, none for an answer without a body. A Response whose Ref
// is set refers to a component response, and is written as the reference
// alone.
type Response struct {
	Ref         string                `json:"-"`
	Description string                `json:"description"`
	Headers     map[string]*Header    `json:"headers,omitempty"`
	Content     map[string]*MediaType `json:"content,omitempty"`
}

// MarshalJSON writes r, or its reference.
func (r *Response) MarshalJSON() ([]byte, error) {
	if r.Ref != "" {
		reference := struct {
			Ref string `json:"$ref"`
		}{Ref: r.Ref}
		data, err := json.Marshal(reference)
		return data, err
	}
	type plain Response
	data, err := json.Marshal((*plain)(r))
	return data, err
}

// UnmarshalJSON reads r, or its reference.
func (r *Response) UnmarshalJSON(data []byte) error {
	var reference struct {
		Ref string `json:"$ref"`
	}
	err := json.Unmarshal(data, &reference)
	if err != nil {
		return err
	}
	if reference.Ref != "" {
		*r = Response{Ref: reference.Ref}
		return nil
	}
	type plain Response
	var read plain
	err = json.Unmarshal(data, &read)
	if err != nil {
		return err
	}
	*r = Response(read)
	return nil
}

// Header is a header field an answer sends.
type Header struct {
	Description string  `json:"description,omitempty"`
	Required    bool    `json:"required,omitempty"`
	Schema      *Schema `json:"schema,omitempty"`
}

// Components are the document's reusable objects, each referenced by
// "#/components/<kind>/<name>".
type Components struct {
	Schemas         map[string]*Schema         `json:"schemas,omitempty"`
	Responses       map[string]*Response       `json:"responses,omitempty"`
	Parameters      map[string]*Parameter      `json:"parameters,omitempty"`
	RequestBodies   map[string]*RequestBody    `json:"requestBodies,omitempty"`
	Headers         map[string]*Header         `json:"headers,omitempty"`
	SecuritySchemes map[string]*SecurityScheme `json:"securitySchemes,omitempty"`
}

// SecurityScheme is a way the API authenticates requests, such as a bearer
// token (Type "http", Scheme "bearer").
type SecurityScheme struct {
	Type             string `json:"type"`
	Description      string `json:"description,omitempty"`
	Name             string `json:"name,omitempty"`
	In               string `json:"in,omitempty"`
	Scheme           string `json:"scheme,omitempty"`
	BearerFormat     string `json:"bearerFormat,omitempty"`
	OpenIDConnectURL string `json:"openIdConnectUrl,omitempty"`
}

// Schema is a JSON Schema (draft 2020-12), the dialect of OpenAPI 3.1's
// Schema Object, limited to the keywords quarry's contract needs. A
// boolean schema, true or false, is Boolean's.
type Schema struct {
	Ref         string `json:"$ref,omitempty"`
	Title       string `json:"title,omitempty"`
	Description string `json:"description,omitempty"`
	// Type is the JSON types the value may have: one is written as a
	// string, several as an array (["string", "null"]).
	Type       Types           `json:"type,omitempty"`
	Format     string          `json:"format,omitempty"`
	Enum       []any           `json:"enum,omitempty"`
	Default    json.RawMessage `json:"default,omitempty"`
	ReadOnly   bool            `json:"readOnly,omitempty"`
	WriteOnly  bool            `json:"writeOnly,omitempty"`
	Deprecated bool            `json:"deprecated,omitempty"`

	Pattern   string `json:"pattern,omitempty"`
	MinLength *int   `json:"minLength,omitempty"`
	MaxLength *int   `json:"maxLength,omitempty"`
	// ContentEncoding is how a string encodes bytes: base64 for a []byte.
	ContentEncoding string `json:"contentEncoding,omitempty"`

	Minimum *json.Number `json:"minimum,omitempty"`
	Maximum *json.Number `json:"maximum,omitempty"`

	// PrefixItems are a tuple's elements, each by its position: a
	// composite key's columns.
	PrefixItems []*Schema `json:"prefixItems,omitempty"`
	Items       *Schema   `json:"items,omitempty"`
	MinItems    *int      `json:"minItems,omitempty"`
	MaxItems    *int      `json:"maxItems,omitempty"`
	UniqueItems bool      `json:"uniqueItems,omitempty"`

	Properties           map[string]*Schema `json:"properties,omitempty"`
	AdditionalProperties *Schema            `json:"additionalProperties,omitempty"`
	PropertyNames        *Schema            `json:"propertyNames,omitempty"`
	Required             []string           `json:"required,omitempty"`
	MinProperties        *int               `json:"minProperties,omitempty"`
	MaxProperties        *int               `json:"maxProperties,omitempty"`

	AllOf []*Schema `json:"allOf,omitempty"`
	AnyOf []*Schema `json:"anyOf,omitempty"`
	OneOf []*Schema `json:"oneOf,omitempty"`
	Not   *Schema   `json:"not,omitempty"`

	// Extensions are the schema's specification extensions, each named
	// with its "x-" prefix.
	Extensions map[string]any `json:"-"`

	// boolean is a boolean schema's value, nil for a schema object.
	boolean *bool
}

// Boolean is the boolean schema b: true admits every value, false none,
// as "additionalProperties": false admits no member the properties do not
// name.
func Boolean(b bool) *Schema {
	schema := &Schema{boolean: &b}
	return schema
}

// RefTo is a schema referring to the component schema name.
func RefTo(name string) *Schema {
	ref := &Schema{Ref: componentRef(name)}
	return ref
}

// componentRef is the reference to the component schema name.
func componentRef(name string) string {
	ref := "#/components/schemas/" + name
	return ref
}

// MarshalJSON writes s: a boolean schema as true or false, a schema
// object with its extensions.
func (s *Schema) MarshalJSON() ([]byte, error) {
	if s.boolean != nil {
		data, err := json.Marshal(*s.boolean)
		return data, err
	}
	type plain Schema
	data, err := withExtensions((*plain)(s), s.Extensions)
	return data, err
}

// UnmarshalJSON reads s: true or false as a boolean schema, a schema
// object with its extensions.
func (s *Schema) UnmarshalJSON(data []byte) error {
	if isNull(data) {
		return nil
	}
	var boolean bool
	err := json.Unmarshal(data, &boolean)
	if err == nil {
		*s = Schema{boolean: &boolean}
		return nil
	}
	type plain Schema
	var read plain
	err = json.Unmarshal(data, &read)
	if err != nil {
		return err
	}
	read.Extensions, err = extensionsOf(data)
	if err != nil {
		return err
	}
	*s = Schema(read)
	return nil
}

// Types is a schema's "type": the JSON types a value may have.
type Types []string

// MarshalJSON writes one type as a string, several as an array.
func (t Types) MarshalJSON() ([]byte, error) {
	if len(t) == 1 {
		data, err := json.Marshal(t[0])
		return data, err
	}
	data, err := json.Marshal([]string(t))
	return data, err
}

// UnmarshalJSON reads one type written as a string, or several as an
// array.
func (t *Types) UnmarshalJSON(data []byte) error {
	if isNull(data) {
		return nil
	}
	var one string
	err := json.Unmarshal(data, &one)
	if err == nil {
		*t = Types{one}
		return nil
	}
	var several []string
	err = json.Unmarshal(data, &several)
	if err != nil {
		err = fmt.Errorf("quarryopenapi: a schema's type is a string or an array of strings: %w", err)
		return err
	}
	*t = several
	return nil
}

// isNull reports whether data is JSON's null, which an UnmarshalJSON
// leaves its value unchanged for, as encoding/json does.
func isNull(data []byte) bool {
	null := string(bytes.TrimSpace(data)) == "null"
	return null
}

// extensionsOf are the "x-" members of data, a JSON object, each decoded
// as encoding/json decodes into any, its numbers kept as written; nil for
// none.
func extensionsOf(data []byte) (map[string]any, error) {
	var members map[string]json.RawMessage
	err := json.Unmarshal(data, &members)
	if err != nil {
		return nil, err
	}
	var ext map[string]any
	for name, raw := range members {
		if !strings.HasPrefix(name, "x-") {
			continue
		}
		decoder := json.NewDecoder(bytes.NewReader(raw))
		decoder.UseNumber()
		var value any
		err = decoder.Decode(&value)
		if err != nil {
			err = fmt.Errorf("quarryopenapi: extension %s: %w", name, err)
			return nil, err
		}
		if ext == nil {
			ext = make(map[string]any)
		}
		ext[name] = value
	}
	return ext, nil
}

// withExtensions is v's JSON object with ext's members after its own, in
// name order. Every extension is named with the "x-" prefix OpenAPI
// reserves for them.
func withExtensions(v any, ext map[string]any) ([]byte, error) {
	data, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	if len(ext) == 0 {
		return data, nil
	}
	var b bytes.Buffer
	b.Write(data[:len(data)-1])
	first := len(data) == 2
	for _, name := range slices.Sorted(maps.Keys(ext)) {
		if !strings.HasPrefix(name, "x-") {
			err = fmt.Errorf("quarryopenapi: extension %q is not named x-…", name)
			return nil, err
		}
		var member, key []byte
		member, err = json.Marshal(ext[name])
		if err != nil {
			err = fmt.Errorf("quarryopenapi: extension %s: %w", name, err)
			return nil, err
		}
		key, err = json.Marshal(name)
		if err != nil {
			return nil, err
		}
		if !first {
			b.WriteByte(',')
		}
		first = false
		b.Write(key)
		b.WriteByte(':')
		b.Write(member)
	}
	b.WriteByte('}')
	extended := b.Bytes()
	return extended, nil
}
