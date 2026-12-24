package reload

import (
	"context"
	"testing"

	"github.com/ashtonian/pkg/config"
	"github.com/ashtonian/pkg/config/internal/configtest"
)

// WithDefaults copies the map, nested values included, when it is called, so
// a Reloader built from it reads the same defaults on every reload.
func TestWithDefaults_SnapshotsTheCallersMap(t *testing.T) {
	type cfg struct {
		Port int      `config:"port"`
		Tags []string `config:"tags"`
	}
	tags := []any{"a"}
	defaults := map[string]any{"port": 1, "tags": tags}
	loader := config.NewLoader[cfg](config.WithDefaults(defaults), config.WithSkipValidation())
	r, err := New(t.Context(), loader, configtest.DiscardLogger())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = r.Stop(context.Background()) }()
	defaults["port"] = 2
	tags[0] = "b"
	res, err := r.Reload(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	got := res.Snapshot.Config
	if got.Port != 1 || len(got.Tags) != 1 || got.Tags[0] != "a" {
		t.Fatalf("reload read %+v: the caller's later changes reached the defaults", got)
	}
}
