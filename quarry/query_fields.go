package quarry

import (
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"slices"

	"github.com/ashtonian/pkg/quarry/client"
)

// Include adds relations whose target keys the page carries.
func (q Query[T]) Include(fields ...interface{ IncludeField() client.IncludeField[T] }) Query[T] {
	names := slices.Clone(q.params.Include)
	for _, f := range fields {
		name := string(f.IncludeField())
		names = append(names, name)
	}
	q.params.Include = names
	return q
}

// Expand adds relations whose target rows the page carries.
func (q Query[T]) Expand(fields ...interface{ ExpandField() client.ExpandField[T] }) Query[T] {
	names := slices.Clone(q.params.Expand)
	for _, f := range fields {
		name := string(f.ExpandField())
		names = append(names, name)
	}
	q.params.Expand = names
	return q
}

// Bucket is the count of rows grouped under a typed facet key.
type Bucket[V any] struct {
	Key   V
	Count int64
}

// Facet counts the scoped matching population by field. Range buckets use
// their declared string labels. Terms buckets use the field's key type.
func (q Query[T]) Facet[V any](ctx context.Context, scope Scope, field interface {
	FacetField() client.FacetField[T, V]
}, opts ...ListOption) ([]Bucket[V], error) {
	name := string(field.FacetField())
	req, err := q.populationRequest(ctx, scope, "", []string{name})
	if err != nil {
		return nil, err
	}
	page, err := q.resource.List(ctx, req, scope, opts...)
	if err != nil {
		return nil, err
	}
	result := page.Facets[name]
	buckets := make([]Bucket[V], 0, len(result))
	for _, raw := range result {
		var key V
		value := reflect.ValueOf(&key).Elem()
		kind := value.Kind()
		if kind == reflect.String {
			value.SetString(raw.Key)
		} else {
			err = json.Unmarshal([]byte(raw.Key), &key)
			if err != nil {
				err = fmt.Errorf("quarry: decoding facet %s key %q: %w", name, raw.Key, err)
				return nil, err
			}
		}
		buckets = append(buckets, Bucket[V]{Key: key, Count: raw.Count})
	}
	return buckets, nil
}
