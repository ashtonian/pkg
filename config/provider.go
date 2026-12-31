package config

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"reflect"
	"slices"
	"strings"

	"github.com/ashtonian/pkg/config/internal/cfgerr"
	"github.com/ashtonian/pkg/config/internal/deepcopy"
	"github.com/ashtonian/pkg/config/internal/input"
)

// Provider reads one source, for [WithBaseProvider] and
// [WithOverrideProvider]. It is koanf's Provider, declared here so that this
// package needs none of koanf: every koanf provider is one.
//
// Its reads take no context, so a load whose context ends stops waiting for
// one and leaves it running: what it returns is dropped, and a panic it
// raises is logged. Until that read returns, a load through the same option
// fails at once, with an error matching context.DeadlineExceeded, and does
// not call the provider again, so a provider is in one read at a time. A
// [ContextProvider]'s read ends with the load instead.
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
// remote read stops when the load is cancelled: by its caller, by a
// reloader's Stop, or at a reload's deadline.
type ContextProvider interface {
	Provider
	ReadContext(ctx context.Context) (map[string]any, error)
	ReadBytesContext(ctx context.Context) ([]byte, error)
}

// readTree reads p's tree, with the load's context when p's reads take one.
func readTree(ctx context.Context, p Provider) (map[string]any, error) {
	cp, takesContext := p.(ContextProvider)
	if takesContext {
		tree, err := cp.ReadContext(ctx)
		return tree, err
	}
	tree, err := p.Read()
	return tree, err
}

// readBytes is readTree for the bytes a parser reads.
func readBytes(ctx context.Context, p Provider) ([]byte, error) {
	cp, takesContext := p.(ContextProvider)
	if takesContext {
		data, err := cp.ReadBytesContext(ctx)
		return data, err
	}
	data, err := p.ReadBytes()
	return data, err
}

// plainReads keeps a provider whose reads take no context to one read at a
// time, across the loads of every Loader given the option that holds it: a
// load whose context ends stops waiting for such a read and leaves it
// running.
type plainReads struct {
	// out holds a token while a read is out.
	out chan struct{}
}

func newPlainReads() *plainReads {
	reads := &plainReads{out: make(chan struct{}, 1)}
	return reads
}

// readResult is what a provider's read returned.
type readResult[V any] struct {
	value V
	err   error
}

// callRead calls read, readTree or readBytes, on p's provider, the one called
// name. A read that fails or panics is ErrSource with its error.
//
// A read that takes no context runs on a goroutine, and the load stops
// waiting for it when ctx ends: nothing else can end the call. The read goes
// on alone, the one goroutine a load leaves behind, and its result is
// dropped. Until it returns, a load fails here at once as a timeout and does
// not call the provider, so a provider is in one read at a time and leaves
// at most one goroutine behind.
func callRead[V any](ctx context.Context, logger *slog.Logger, name string, p providerSource, read func(context.Context, Provider) (V, error)) (V, error) {
	_, takesContext := p.provider.(ContextProvider)
	if takesContext {
		value, err := recoverRead(ctx, logger, name, p.provider, read)
		return value, err
	}
	var none V
	select {
	case p.reads.out <- struct{}{}:
	default:
		err := fmt.Errorf("loading %s: %w: its read for an earlier load has not returned", name, cfgerr.ErrTimeout)
		return none, err
	}
	done := make(chan readResult[V], 1)
	go func() {
		// What a read that ends its goroutine leaves: a test double that
		// calls t.FailNow does, and the load must not wait for it for ever.
		result := readResult[V]{err: fmt.Errorf("loading %s: %w: its read ended without returning", name, ErrSource)}
		defer func() {
			<-p.reads.out
			done <- result
		}()
		value, err := recoverRead(ctx, logger, name, p.provider, read)
		result = readResult[V]{value: value, err: err}
	}()
	select {
	case result := <-done:
		return result.value, result.err
	case <-ctx.Done():
		err := fmt.Errorf("loading %s: its read has not returned: %w", name, cfgerr.Ended(ctx))
		return none, err
	}
}

// recoverRead calls read on p and returns what it read, or its error or panic
// as ErrSource.
func recoverRead[V any](ctx context.Context, logger *slog.Logger, name string, p Provider, read func(context.Context, Provider) (V, error)) (V, error) {
	var value V
	err := cfgerr.Recover(ctx, logger, name, func() error {
		var readErr error
		value, readErr = read(ctx, p)
		return readErr
	})
	if err != nil {
		err = fmt.Errorf("loading %s: %w: %w", name, ErrSource, err)
	}
	return value, err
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
