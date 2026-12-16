package quarryopenapi

import (
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/ashtonian/pkg/quarry"
	"github.com/ashtonian/pkg/quarry/client"
	"github.com/ashtonian/pkg/quarry/exchange"
)

// Part is what Build describes: one resource's routes (Resource), the
// schema routes (Schemas), each as the application mounts them, or the
// application's own refusals (Refusals).
type Part struct {
	kind partKind
	// path is where the routes are mounted: the prefix a binding's Mount
	// takes.
	path   string
	routes []exchange.Route
	// table is the resource's, "" for the schema routes.
	table string
	row   reflect.Type
	name  string
	// refusals are the application's own, for a Refusals part.
	refusals []Refusal
}

// partKind is what a Part describes.
type partKind int

const (
	partResource partKind = iota + 1
	partSchemas
	partRefusals
)

// Refusal is a refusal an application answers itself on every route it
// mounts, around quarry's: an unauthenticated request, a timeout, its own
// server failure. Its body is a Problem whose code is Code.
type Refusal struct {
	// Status is the refusal's HTTP status, 400 to 599.
	Status int
	// Code is the problem's code: an application's own, such as E4010.
	Code string
	// Message describes the refusal in the operation's documentation.
	Message string
	// Headers are the header fields the refusal sends beside its body,
	// such as WWW-Authenticate or Retry-After.
	Headers map[string]*Header
}

// Refusals is the application's own refusals, which every operation the
// document describes may answer beside quarry's: Build adds each to the
// operation's response of its status, its code among those that response
// names.
func Refusals(refusals ...Refusal) Part {
	p := Part{kind: partRefusals, refusals: refusals}
	return p
}

// ResourceOption configures a Resource.
type ResourceOption func(*Part)

// Named names the resource's components: name for its row, nameFilter
// for its filter, and so on. Without it they are named for the row type,
// or for the table when the row type has no name an identifier holds.
func Named(name string) ResourceOption {
	named := func(p *Part) { p.name = name }
	return named
}

// Resource is res's routes, the table exchange.Routes built for it, as
// the application mounts them at path: the routes, with the operations,
// preconditions and keys they serve, are what the document describes.
// The registry Build takes holds res's schema document.
func Resource[T any](path string, res *quarry.Resource[T], routes []exchange.Route, opts ...ResourceOption) Part {
	p := Part{kind: partResource, path: path, routes: routes, row: reflect.TypeFor[T]()}
	if res != nil {
		p.table = res.Table()
	}
	for _, opt := range opts {
		opt(&p)
	}
	return p
}

// Schemas is the schema routes, the table exchange.SchemaRoutes built, as
// the application mounts them at path.
func Schemas(path string, routes []exchange.Route) Part {
	p := Part{kind: partSchemas, path: path, routes: routes}
	return p
}

// componentStem is what a resource's component name may be: an
// identifier, which the components named for it extend with a suffix and
// a filter's element components with dotted paths, so no two collide.
var componentStem = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_]*$`) //nolint:gochecknoglobals // read-only

// ErrBuild is what Build returns for parts it cannot describe: wrap-matched
// with errors.Is.
var ErrBuild = errors.New("quarryopenapi: building the document")

// Build is the OpenAPI 3.1 document of parts: each resource's operations,
// its row, filter, bodies and answers as components, and the schema
// routes'. reg holds the schema document of every resource a part names
// and of every relation's target, which a relation's filter refers to.
// The document is the application's to extend with its own paths,
// servers and security before serving it (Handler).
func Build(info Info, reg *quarry.SchemaRegistry, parts ...Part) (*Document, error) {
	if info.Title == "" || info.Version == "" {
		err := fmt.Errorf("%w: Info needs a title and a version", ErrBuild)
		return nil, err
	}
	if reg == nil {
		err := fmt.Errorf("%w: a registry holds the resources' schema documents", ErrBuild)
		return nil, err
	}
	b := newBuilder(info, reg)
	err := b.addShared()
	if err != nil {
		err = fmt.Errorf("%w: %w", ErrBuild, err)
		return nil, err
	}
	for _, p := range parts {
		err = b.declare(p)
		if err != nil {
			err = fmt.Errorf("%w: %w", ErrBuild, err)
			return nil, err
		}
	}
	for _, p := range parts {
		err = b.describe(p)
		if err != nil {
			err = fmt.Errorf("%w: %w", ErrBuild, err)
			return nil, err
		}
	}
	return b.doc, nil
}

// builder holds a document as Build writes it.
type builder struct {
	doc *Document
	reg *quarry.SchemaRegistry
	// resources are the documents' resources by table: the parts' and the
	// relations' targets.
	resources map[string]*resource
	// claimed are the component names in use, each by the table whose
	// it is, "" for the components every document holds.
	claimed      map[string]string
	operationIDs map[string]string
	shapes       *shapes
	filters      *filterSchemas
	// schemasPath is where the schema routes are mounted, "" for none.
	schemasPath string
	// schemaRoutes reports that the schema routes are described.
	schemaRoutes bool
	// applicationRefusals are the refusals every operation answers beside
	// quarry's (Refusals).
	applicationRefusals []Refusal
}

// problemCodes is what a Problem's code is.
var problemCodes = regexp.MustCompile(`^E[0-9]{4}$`) //nolint:gochecknoglobals // read-only

// resource is one resource the document describes.
type resource struct {
	table string
	name  string
	doc   client.Schema
	// row is the row's Go type, nil for a relation's target no part
	// mounts, whose rows the document types as objects.
	row reflect.Type
}

// keepsDeletedRows reports a resource whose document says it keeps
// soft-deleted rows (list.deleted_rows), whose lists take include_deleted.
func (r *resource) keepsDeletedRows() bool {
	list := r.doc.List
	kept := list != nil && list.DeletedRows != nil && *list.DeletedRows
	return kept
}

func newBuilder(info Info, reg *quarry.SchemaRegistry) *builder {
	doc := &Document{
		OpenAPI: Version, Info: info, Paths: make(map[string]*PathItem),
		Components: Components{Schemas: make(map[string]*Schema)},
	}
	b := &builder{
		doc: doc, reg: reg, resources: make(map[string]*resource), shapes: newShapes(),
		claimed: make(map[string]string), operationIDs: make(map[string]string),
	}
	for _, name := range sharedComponents {
		b.claimed[name] = ""
	}
	open := make(map[string]bool)
	for _, name := range reg.ResourceNames() {
		open[name] = reg.HasViews(name)
	}
	b.filters = newFilterSchemas(doc.Components.Schemas, b.filterName, open)
	return b
}

// declare registers p's resource, so every part's name is known before
// any relation refers to one, and the application's refusals, which every
// operation answers.
func (b *builder) declare(p Part) error {
	switch p.kind {
	case partRefusals:
		for _, refusal := range p.refusals {
			problemCode := problemCodes.MatchString(refusal.Code)
			if refusal.Status < 400 || refusal.Status > 599 || !problemCode {
				err := fmt.Errorf("refusal %q answered %d: a refusal is a problem code (E and four digits) answered 400 to 599", refusal.Code, refusal.Status)
				return err
			}
		}
		b.applicationRefusals = append(b.applicationRefusals, p.refusals...)
		return nil
	case partSchemas:
		if b.schemaRoutes {
			err := errors.New("the schema routes are mounted twice")
			return err
		}
		b.schemaRoutes = true
		b.schemasPath = p.path
		return nil
	case partResource:
		if p.table == "" {
			err := errors.New("a Resource of a nil resource")
			return err
		}
	default:
		err := errors.New("a Part not made by Resource, Schemas or Refusals")
		return err
	}
	_, declared := b.resources[p.table]
	if declared {
		err := fmt.Errorf("%s is mounted twice", p.table)
		return err
	}
	name := p.name
	if name == "" {
		name = rowName(p.row, p.table)
	}
	_, err := b.addResource(p.table, name, p.row)
	return err
}

// addResource is the resource of table, read from the registry, its
// components named name.
func (b *builder) addResource(table, name string, row reflect.Type) (*resource, error) {
	if !componentStem.MatchString(name) {
		err := fmt.Errorf("%s: %q is no identifier to name its components", table, name)
		return nil, err
	}
	for _, suffix := range resourceSuffixes {
		component := name + suffix
		other, taken := b.claimed[component]
		if !taken {
			continue
		}
		owner := "every document"
		if other != "" {
			owner = other
		}
		err := fmt.Errorf("%s's component %s is %s's too: name the resource with Named", table, component, owner)
		return nil, err
	}
	served := b.reg.SchemaFor(table)
	if served == nil {
		err := fmt.Errorf("the registry holds no schema document of %s", table)
		return nil, err
	}
	doc, err := clientSchema(served)
	if err != nil {
		err = fmt.Errorf("%s: %w", table, err)
		return nil, err
	}
	r := &resource{table: table, name: name, doc: doc, row: row}
	b.resources[table] = r
	for _, suffix := range resourceSuffixes {
		b.claimed[name+suffix] = table
	}
	return r, nil
}

// clientSchema is doc as a client reads it: the document's JSON, decoded.
func clientSchema(doc *quarry.SchemaResponse) (client.Schema, error) {
	data, err := json.Marshal(doc)
	if err != nil {
		err = fmt.Errorf("encoding the schema document: %w", err)
		return client.Schema{}, err
	}
	var schema client.Schema
	err = json.Unmarshal(data, &schema)
	if err != nil {
		err = fmt.Errorf("decoding the schema document: %w", err)
		return client.Schema{}, err
	}
	return schema, nil
}

// filterName is the component of table's filter, its resource added
// first when no part mounts it, as a relation's target.
func (b *builder) filterName(table string) (string, error) {
	r, err := b.resource(table)
	if err != nil {
		return "", err
	}
	err = b.filters.add(&r.doc, r.name+"Filter")
	if err != nil {
		return "", err
	}
	name := r.name + "Filter"
	return name, nil
}

// resource is the resource of table: a part's, or a relation's target,
// added on first use.
func (b *builder) resource(table string) (*resource, error) {
	r, ok := b.resources[table]
	if ok {
		return r, nil
	}
	r, err := b.addResource(table, rowName(nil, table), nil)
	return r, err
}

// rowName is a resource's component stem: its row type's name, or its
// table in Pascal case when the type has none an identifier holds (a
// generic instance, an unnamed struct).
func rowName(row reflect.Type, table string) string {
	if row != nil {
		for row.Kind() == reflect.Pointer {
			row = row.Elem()
		}
		name := exported(row.Name())
		if componentStem.MatchString(name) {
			return name
		}
	}
	var b strings.Builder
	upper := true
	for _, r := range table {
		alphanumeric := unicode.IsLetter(r) || unicode.IsDigit(r)
		if !alphanumeric {
			upper = true
			continue
		}
		if upper {
			r = unicode.ToUpper(r)
			upper = false
		}
		b.WriteRune(r)
	}
	pascal := b.String()
	return pascal
}

// exported is name with its first letter upper case, as the types a
// generator writes for the document's components are named.
func exported(name string) string {
	first, size := utf8.DecodeRuneInString(name)
	if size == 0 {
		return name
	}
	upper := string(unicode.ToUpper(first)) + name[size:]
	return upper
}

// describe adds p's operations and the components they refer to.
func (b *builder) describe(p Part) error {
	switch p.kind {
	case partRefusals:
		return nil
	case partSchemas:
		err := b.describeSchemas(p)
		return err
	}
	r := b.resources[p.table]
	err := b.describeResource(p, r)
	if err != nil {
		err = fmt.Errorf("%s: %w", p.table, err)
		return err
	}
	return nil
}

// joinPath is the OpenAPI path of a route whose path below its mount is
// path, mounted at mount: the mount's prefix and the route's own path, its
// parameters in braces, as a binding's Mount routes it.
func joinPath(mount, path string) string {
	prefix := strings.TrimSuffix(mount, "/")
	if path == "" {
		if prefix == "" {
			return "/"
		}
		return prefix
	}
	joined := prefix + "/" + path
	return joined
}

// add adds op as method's on at, refusing a method two parts route.
func (b *builder) add(at, method string, op *Operation) error {
	item := b.doc.Paths[at]
	if item == nil {
		item = &PathItem{}
		b.doc.Paths[at] = item
	}
	route := method + " " + at
	previous, taken := b.operationIDs[op.OperationID]
	if taken && previous != route {
		err := fmt.Errorf("%s and %s share operationId %q: name the resource with Named", previous, route, op.OperationID)
		return err
	}
	b.operationIDs[op.OperationID] = route
	if method == "QUERY" {
		if item.AdditionalOperations[method] != nil {
			err := fmt.Errorf("%s %s is routed twice", method, at)
			return err
		}
		item.AdditionalOperations = map[string]*Operation{method: op}
		return nil
	}
	slot := item.operation(method)
	if slot == nil {
		err := fmt.Errorf("%s %s: OpenAPI has no %s operation", method, at, method)
		return err
	}
	if *slot != nil {
		err := fmt.Errorf("%s %s is routed twice", method, at)
		return err
	}
	*slot = op
	return nil
}

// component adds schema as the component name, refusing a name two
// schemas take.
func (b *builder) component(name string, schema *Schema) (*Schema, error) {
	_, taken := b.doc.Components.Schemas[name]
	if taken {
		err := fmt.Errorf("component %s is named twice", name)
		return nil, err
	}
	b.doc.Components.Schemas[name] = schema
	ref := RefTo(name)
	return ref, nil
}
