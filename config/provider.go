package config

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"

	"github.com/ashtonian/pkg/config/internal/deepcopy"
	"github.com/ashtonian/pkg/config/internal/input"
)

// Provider reads one source, for [WithBaseProvider] and
// [WithOverrideProvider]. It is koanf's Provider, declared here so that this
// package needs none of koanf: every koanf provider is one.
type Provider interface {
	// ReadBytes returns the source's bytes, which the [Parser] given with the
	// provider reads. It is called only when there is one.
	ReadBytes() ([]byte, error)
	// Read returns the source as maps nested by key ({server: {port: 1}}, not
	// {server.port: 1}). It is called only when no parser is given.
	Read() (map[string]any, error)
}

// Parser reads one format, for [WithFileParser] and a provider that returns
// bytes. It is koanf's Parser, as [Provider] is koanf's: every koanf parser is
// one. A load calls Unmarshal alone.
type Parser interface {
	Unmarshal(data []byte) (map[string]any, error)
	Marshal(tree map[string]any) ([]byte, error)
}

// ContextProvider is a [Provider] whose reads take a context. A provider
// given to [WithBaseProvider] or [WithOverrideProvider] that implements it is
// read through ReadContext or ReadBytesContext with the load's context, so a
// remote read stops when the load is cancelled — by its caller, or by a
// reloader's Stop.
type ContextProvider interface {
	Provider
	ReadContext(ctx context.Context) (map[string]any, error)
	ReadBytesContext(ctx context.Context) ([]byte, error)
}

// boundProvider reads a ContextProvider with one load's context.
type boundProvider struct {
	ContextProvider
	ctx context.Context
}

func (b boundProvider) Read() (map[string]any, error) {
	bContext, err := b.ReadContext(b.ctx)
	return bContext, err
}

func (b boundProvider) ReadBytes() ([]byte, error) {
	bytesContext, err := b.ReadBytesContext(b.ctx)
	return bytesContext, err
}

// bind gives a ContextProvider the load's context.
func bind(ctx context.Context, p Provider) Provider {
	cp, ok := p.(ContextProvider)
	if ok {
		provider := boundProvider{ContextProvider: cp, ctx: ctx}
		return provider
	}
	return p
}

// NewMapProvider returns a provider over the configuration read returns,
// read afresh on every load — a database table, a key-value store, a
// cluster's replicated settings — for [WithBaseProvider] or
// [WithOverrideProvider] with a nil parser:
//
//	settings, err := config.NewMapProvider(func(ctx context.Context) (map[string]any, error) {
//	    return loadSettings(ctx, db) // e.g. SELECT key, value FROM settings
//	}, ".")
//	loader := config.NewLoader[AppConfig](config.WithBaseProvider(settings, nil))
//	reloader, err := reload.New(ctx, loader, reload.WithPollInterval(30*time.Second))
//
// read is called with the load's context, so a slow store stops when the
// load is cancelled; a nil map is an empty source, and an error or a panic
// fails the load with [ErrSource]. What read returns is copied, so the
// caller may keep and change it. With delimiter "." the keys are dotted paths
// (db.max_conns) and are unflattened into the key tree; a key with an empty
// segment, or one that is a prefix of another (db and db.host), is an error,
// since it would set a value and a section at once. With delimiter "" the map
// is already nested. Any other delimiter is an error. It is a source, not a
// watch: call the reloader's SourceChanged when the store says it changed, or
// use reload.WithPollInterval.
func NewMapProvider(read func(ctx context.Context) (map[string]any, error), delimiter string) (ContextProvider, error) {
	if read == nil {
		err := errors.New("config: NewMapProvider needs a read function")
		return nil, err
	}
	if delimiter != "" && delimiter != "." {
		err := fmt.Errorf("config: NewMapProvider delimiter %q: want \".\" or \"\"", delimiter)
		return nil, err
	}
	provider := mapProvider{read: read, dotted: delimiter == "."}
	return provider, nil
}

type mapProvider struct {
	read   func(ctx context.Context) (map[string]any, error)
	dotted bool
}

func (p mapProvider) ReadContext(ctx context.Context) (map[string]any, error) {
	m, err := p.read(ctx)
	if err != nil {
		return nil, err
	}
	m = deepCopyMap(m)
	if m == nil {
		return map[string]any{}, nil
	}
	if !p.dotted {
		return m, nil
	}
	dotted, err := unflattenDotted(m)
	return dotted, err
}

func (p mapProvider) Read() (map[string]any, error) {
	pContext, err := p.ReadContext(context.Background())
	return pContext, err
}

func (mapProvider) ReadBytes() ([]byte, error) {
	err := errors.New("config: a NewMapProvider source has no bytes; load it with a nil parser")
	return nil, err
}

func (p mapProvider) ReadBytesContext(context.Context) ([]byte, error) {
	bytesContext, err := p.ReadBytes()
	return bytesContext, err
}

// unflattenDotted nests a map keyed by dotted paths, refusing keys that
// cannot nest: an empty segment, or a key that is another's prefix.
func unflattenDotted(flat map[string]any) (map[string]any, error) {
	keys := make([]string, 0, len(flat))
	for k := range flat {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	for _, k := range keys {
		segs := strings.Split(k, ".")
		if slices.Contains(segs, "") {
			err := fmt.Errorf("key %q has an empty segment", k)
			return nil, err
		}
		for i := 1; i < len(segs); i++ {
			prefix := strings.Join(segs[:i], ".")
			if hasKey(flat, prefix) {
				err := fmt.Errorf("key %q is both a value and the section of %q", prefix, k)
				return nil, err
			}
		}
	}
	nested := input.NestDotted(flat)
	return nested, nil
}

func hasKey(m map[string]any, k string) bool {
	_, ok := m[k]
	return ok
}

// deepCopyMap copies m and everything it holds.
func deepCopyMap(m map[string]any) map[string]any {
	if m == nil {
		return nil
	}
	copyMap := deepcopy.Value(reflect.ValueOf(m)).Interface().(map[string]any)
	return copyMap
}
