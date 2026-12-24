package reload

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/config"
	"github.com/ashtonian/pkg/config/internal/configtest"
)

func TestSnapshot_UnknownInputFollowsPublication(t *testing.T) {
	type cfg struct {
		Port int `config:"port"`
	}
	data := map[string]any{"port": 1, "first": true}
	p, err := config.NewMapProvider(func(context.Context) (map[string]any, error) { return data, nil }, "")
	require.NoError(t, err)
	abandon, reject := false, false
	var cancelAttempt context.CancelFunc
	opts := []config.Option{config.WithBaseProvider(p, nil), config.WithUnknownKeys(func(_ context.Context, u *config.UnknownKeysError) error {
		if reject {
			return u
		}
		return nil
	}), config.WithPostLoad(func(ctx context.Context, _ *cfg) error {
		if abandon {
			cancelAttempt()
			ctxErr := ctx.Err()
			return ctxErr
		}
		return nil
	})}
	loader := config.NewLoader[cfg](opts...)
	r, err := New(t.Context(), loader, configtest.DiscardLogger())
	require.NoError(t, err)
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		require.NoError(t, r.Stop(ctx))
	})
	keys := func(s any) []config.UnknownKey {
		b, marshalErr := json.Marshal(s)
		require.NoError(t, marshalErr)
		var v struct {
			UnknownKeys *struct {
				Keys []config.UnknownKey `json:"keys"`
			} `json:"unknown_keys"`
		}
		require.NoError(t, json.Unmarshal(b, &v))
		if v.UnknownKeys == nil {
			return nil
		}
		return v.UnknownKeys.Keys
	}
	assert.Equal(t, []config.UnknownKey{{Key: "first"}}, keys(r.Snapshot()))
	s, err := config.LoadSnapshot[cfg](t.Context(), opts...)
	require.NoError(t, err)
	assert.Equal(t, []config.UnknownKey{{Key: "first"}}, keys(s))
	data = map[string]any{"port": 2, "rejected": true}
	reject = true
	_, err = r.Reload(t.Context())
	require.Error(t, err)
	assert.Equal(t, []config.UnknownKey{{Key: "first"}}, keys(r.Snapshot()))
	reject, abandon = false, true
	attempt, cancel := context.WithCancel(t.Context())
	defer cancel()
	cancelAttempt = cancel
	_, err = r.Reload(attempt)
	require.ErrorIs(t, err, context.Canceled)
	assert.Equal(t, []config.UnknownKey{{Key: "first"}}, keys(r.Snapshot()))
	abandon = false
	data = map[string]any{"port": 3}
	res, err := r.Reload(t.Context())
	require.NoError(t, err)
	assert.Nil(t, keys(res.Snapshot))
	assert.Nil(t, keys(r.Snapshot()))
}

func TestSnapshot_UnknownInputCopiesAndApplyFailure(t *testing.T) {
	type cfg struct {
		Port int `config:"port"`
	}
	value := 1
	var handled *config.UnknownKeysError
	p, err := config.NewMapProvider(func(context.Context) (map[string]any, error) {
		entries := map[string]any{"port": value, "extra": true}
		return entries, nil
	}, "")
	require.NoError(t, err)
	loader := config.NewLoader[cfg](config.WithBaseProvider(p, nil), config.WithUnknownKeys(func(_ context.Context, u *config.UnknownKeysError) error { handled = u; return nil }))
	r, err := New(t.Context(), loader, configtest.DiscardLogger(), WithApplier(Applier[cfg]{Name: "port", Prefixes: []string{"port"}, Apply: func(context.Context, ApplyEvent[cfg]) (ApplyResult, error) {
		applyErr := errors.New("apply failed")
		return ApplyResult{}, applyErr
	}}), WithOnSuccess(func(_ context.Context, ev Event[cfg]) { ev.Result.Snapshot.UnknownKeys.Keys[0].Key = "callback" }))
	require.NoError(t, err)
	stopReloader(t, r)
	handled.Keys[0].Key = "handler"
	snapshot := r.Snapshot()
	require.NotNil(t, snapshot.UnknownKeys)
	assert.Equal(t, "extra", snapshot.UnknownKeys.Keys[0].Key)
	snapshot.UnknownKeys.Keys[0].Key = "reader"
	assert.Equal(t, "extra", r.Snapshot().UnknownKeys.Keys[0].Key)
	value++
	result, err := r.Reload(t.Context())
	require.ErrorIs(t, err, ErrApply)
	assert.Equal(t, uint64(2), result.Snapshot.Generation)
	assert.Equal(t, "extra", result.Snapshot.UnknownKeys.Keys[0].Key)
	result.Snapshot.UnknownKeys.Keys[0].Key = "result"
	assert.Equal(t, "extra", r.Snapshot().UnknownKeys.Keys[0].Key)
}
