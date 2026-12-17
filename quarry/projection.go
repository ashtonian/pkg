package quarry

import (
	"context"
	"encoding/json"
	"fmt"
	"reflect"

	"github.com/ashtonian/pkg/gowalker"

	"github.com/ashtonian/pkg/quarry/core"
	"github.com/ashtonian/pkg/quarry/filter"
	"github.com/ashtonian/pkg/quarry/internal/exactjson"
)

// Projection reads a query's page into U under the field mask derived from U.
type Projection[T, U any] struct {
	query Query[T]
	err   error
}

// Into selects the response members of U. The resource resolves their JSON names
// to its own field vocabulary before its list parser validates the mask.
func (q Query[T]) Into[U any]() Projection[T, U] {
	project := Projection[T, U]{query: q}
	if q.resource == nil {
		project.err = fmt.Errorf("quarry: projection needs a resource")
		return project
	}
	names, err := q.resource.core.projectedFields(reflect.TypeFor[U]())
	if err != nil {
		project.err = err
		return project
	}
	project.query.params.Fields = append(project.query.params.Fields, names...)
	return project
}

// projectedFields are the field mask's names of typ's JSON members (Into).
func (r *resourceCore) projectedFields(typ reflect.Type) ([]string, error) {
	fields, err := core.JSONFieldsOf(typ)
	if err != nil {
		return nil, err
	}
	byMember := make(map[string]string, len(r.maskable))
	for name, field := range r.maskable {
		byMember[field.member] = name
	}
	var names []string
	for f := range fields.Fields() {
		name, ok := byMember[f.External()]
		if !ok {
			err = fmt.Errorf("quarry: %s has no selectable JSON member %q", r.table, f.External())
			return nil, err
		}
		names = append(names, name)
	}
	if len(names) == 0 {
		err = fmt.Errorf("quarry: %s projects no response members", gowalker.TypeText(typ))
		return nil, err
	}
	return names, nil
}

// Page selects the projected columns and preserves every page envelope member.
func (p Projection[T, U]) Page(ctx context.Context, scope Scope, opts ...ListOption) (*filter.Page[U], error) {
	if p.err != nil {
		return nil, p.err
	}
	req, err := p.query.Request()
	if err != nil {
		return nil, err
	}
	page, err := p.query.resource.ListPartial(ctx, req, scope, opts...)
	if err != nil {
		return nil, err
	}
	projected := make([]U, len(page.Items))
	out := withItems(page, projected)
	decoder := exactjson.For(reflect.TypeFor[U]())
	for i := range page.Items {
		data, encodeErr := json.Marshal(&page.Items[i])
		if encodeErr != nil {
			return nil, encodeErr
		}
		err = decoder.Unmarshal(data, &out.Items[i])
		if err != nil {
			typ := reflect.TypeFor[U]()
			name := gowalker.TypeText(typ)
			err = fmt.Errorf("quarry: projecting item %d into %s: %w", i, name, err)
			return nil, err
		}
	}
	return out, nil
}
