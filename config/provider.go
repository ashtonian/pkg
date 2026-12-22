package config

import "context"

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
// Reloader's Stop.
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
