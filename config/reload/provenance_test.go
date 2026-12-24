package reload

import (
	"context"
	"errors"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/config"
	"github.com/ashtonian/pkg/config/internal/configtest"
)

func origin(kind config.SourceKind, name string) config.Origin {
	o := config.Origin{Input: config.Source{Kind: kind, Name: name}, Exact: true}
	return o
}

// originProvider annotates its keys, and counts its reads.
type originProvider struct {
	data        map[string]any
	annotations map[string]config.Source
	reads       int
}

func (o *originProvider) Read() (map[string]any, error) {
	o.reads++
	return o.data, nil
}

func (o *originProvider) ReadBytes() ([]byte, error) {
	err := errors.New("map only")
	return nil, err
}

func (o *originProvider) ReadWithOrigins(context.Context) (map[string]any, map[string]config.Source, error) {
	o.reads++
	return o.data, o.annotations, nil
}

// A reloader whose loader has WithProvenance publishes the origins of each config with it,
// and a refused reload keeps the previous ones.
func TestProvenance_Reloader(t *testing.T) {
	file := filepath.Join(t.TempDir(), "config.yaml")
	configtest.WriteFile(t, file, "region: eu\n")
	loader := config.NewLoader[configtest.ProvenanceConfig](config.WithFile(file), config.WithSkipValidation(), config.WithProvenance())
	r, err := New(t.Context(), loader, configtest.DiscardLogger())
	require.NoError(t, err)
	t.Cleanup(func() { _ = r.Stop(t.Context()) })
	assert.Equal(t, origin(config.SourceFile, file), r.Snapshot().Provenance["region"])

	configtest.WriteFile(t, file, "replicas: 2\n")
	_, err = r.Reload(t.Context())
	require.NoError(t, err)
	assert.Equal(t, origin(config.SourceZero, ""), r.Snapshot().Provenance["region"])
	assert.Equal(t, origin(config.SourceFile, file), r.Snapshot().Provenance["replicas"])

	configtest.WriteFile(t, file, "replicas: [\n")
	_, err = r.Reload(t.Context())
	require.ErrorIs(t, err, ErrFailed)
	assert.Equal(t, origin(config.SourceFile, file), r.Snapshot().Provenance["replicas"])

	loader = config.NewLoader[configtest.ProvenanceConfig](config.WithFile(file+".absent"), config.WithSkipValidation())
	plain, err := New(t.Context(), loader, configtest.DiscardLogger())
	require.NoError(t, err)
	assert.Nil(t, plain.Snapshot().Provenance, "recorded only on request")
}
