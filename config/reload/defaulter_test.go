package reload

import (
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/config"
	"github.com/ashtonian/pkg/config/internal/configtest"
)

type queueSection struct {
	Channel string `config:"channel" default:"default"`
	Topic   string `config:"topic"`
}

type workerConfig struct {
	Queue queueSection `config:"queue"`
}

func (w *workerConfig) SetDefaults() { w.Queue.Channel, w.Queue.Topic = "worker", "events" }

// A reload keeps the code defaults; they are beneath every source, so a
// file that sets one shadows nothing.
func TestSetDefaults_Reload(t *testing.T) {
	file := filepath.Join(t.TempDir(), "config.yaml")
	configtest.WriteFile(t, file, "queue:\n  channel: from-file\n")
	loader := config.NewLoader[workerConfig](config.WithFile(file))
	r, err := New(t.Context(), loader, configtest.DiscardLogger())
	require.NoError(t, err)
	assert.Empty(t, r.Snapshot().Shadowed)
	configtest.WriteFile(t, file, "queue:\n  topic: edited\n")
	res, err := r.Reload(t.Context())
	require.NoError(t, err)
	assert.Equal(t, "worker", r.Config().Queue.Channel, "the file's key gone, the code default returns")
	assert.Equal(t, "edited", r.Config().Queue.Topic)
	assert.Empty(t, res.Shadowed)
	assert.Equal(t, []string{"queue.channel", "queue.topic"}, changeKeys(res.Changes))
}
