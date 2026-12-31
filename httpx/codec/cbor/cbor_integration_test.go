//go:build integration

package cbor_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/ashtonian/pkg/httpx"
	"github.com/ashtonian/pkg/httpx/codec/cbor"
	wire "github.com/fxamacker/cbor/v2"
	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The server knows only the CBOR library, so both directions are checked
// against another implementation of the format.
func TestCBORHTTPInteroperability(t *testing.T) {
	type message struct {
		ID   uuid.UUID `json:"id"`
		At   time.Time `json:"at"`
		Raw  []byte    `json:"raw"`
		N    int64     `json:"n"`
		Data any       `json:"data"`
	}
	want := message{
		ID:   uuid.MustParse("0198a3c2-7a1e-7c00-8000-000000000001"),
		At:   time.Date(2026, 12, 31, 9, 30, 0, 123456000, time.UTC),
		Raw:  []byte{1, 2, 3},
		N:    1<<62 + 1,
		Data: map[string]any{"name": "Ada"},
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, cbor.ContentType, r.Header.Get("Content-Type"))
		assert.Equal(t, cbor.ContentType, r.Header.Get("Accept"))
		var fields map[string]wire.RawMessage
		err := wire.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&fields)
		assert.NoError(t, err)
		id := wire.Tag{Number: 37, Content: want.ID[:]}
		wantID, err := wire.Marshal(id)
		assert.NoError(t, err)
		assert.Equal(t, wantID, []byte(fields["id"]))
		var at time.Time
		err = wire.Unmarshal(fields["at"], &at)
		assert.NoError(t, err)
		assert.WithinDuration(t, want.At, at, time.Microsecond)

		w.Header().Set("Content-Type", cbor.ContentType)
		err = wire.NewEncoder(w).Encode(fields)
		assert.NoError(t, err)
	}))
	defer srv.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	codec, err := cbor.New()
	require.NoError(t, err)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, srv.URL, nil)
	require.NoError(t, err)
	err = httpx.EncodeRequest(req, codec, want)
	require.NoError(t, err)
	got, resp, err := httpx.Do[message](srv.Client(), req, httpx.WithResponseCodecs(codec))
	require.NoError(t, err)
	assert.Equal(t, http.StatusOK, resp.StatusCode)
	assert.Equal(t, want, got)
}
