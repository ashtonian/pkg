package httpx

import (
	"context"
	"errors"
	"io"

	"github.com/ashtonian/pkg/httpx/internal/cfgerr"
	"github.com/ashtonian/pkg/httpx/internal/httpbody"
)

// CleanupResult observes body cleanup independently of an HTTP or application
// outcome. DrainErr and CloseErr retain their original error identities; they
// are not automatically logged or combined into a delivery error.
type CleanupResult struct {
	BytesDrained int64
	// EOF is true only for a known empty body or a read returning io.EOF.
	// Reaching the byte budget without io.EOF leaves completion unknown.
	EOF      bool
	DrainErr error
	CloseErr error
}

// DrainAndClose reads at most maxDrainBytes from the body's current position,
// then closes the body exactly once. The caller transfers sole cleanup ownership
// for this call: do not retain another deferred Close or call it concurrently.
// It does not close a client/transport or change an accepted protocol outcome.
//
// Zero is close-only. A negative budget or nil context records ErrInvalidConfig
// in DrainErr without reading. Nil and typed-nil bodies are absent (EOF=true),
// and http.NoBody is known empty. Other bodies require an io.EOF read to prove
// completion; no extra byte is read to probe a spent budget. The budget counts
// bytes exposed by the supplied body, including any replayed/buffered prefix.
//
// Cancellation is checked before and between reads and still attempts Close.
// An arbitrary Read or Close cannot be interrupted by this context; retain the
// original request/client deadlines and a cooperative body. No goroutine is
// started, and no caller context is canceled. A body returning (0, nil)
// repeatedly stops with io.ErrNoProgress. Other read and close errors are
// reported separately, including bytes returned with a read error.
func DrainAndClose(ctx context.Context, body io.ReadCloser, maxDrainBytes int64) CleanupResult {
	observed := httpbody.DrainAndClose(ctx, body, maxDrainBytes)
	result := CleanupResult(observed)
	return result
}

// ErrResponseTooLarge is returned by the decoding helpers when a response
// body exceeds WithMaxResponseBytes.
var ErrResponseTooLarge = errors.New("httpx: response body too large to decode")

// ReadAtMost reads r to its end when it holds at most limit bytes. A larger
// input fails with ErrResponseTooLarge rather than returning a prefix, so a
// truncated representation is never mistaken for a whole one. limit must be
// at least 1.
func ReadAtMost(r io.Reader, limit int64) ([]byte, error) {
	if limit < 1 {
		err := cfgerr.Invalid("ReadAtMost: limit must be >= 1, got %d", limit)
		return nil, err
	}
	data, complete, err := httpbody.ReadUpTo(r, 0, limit)
	if err != nil {
		return nil, err
	}
	if !complete {
		err = tooLarge(limit)
		return nil, err
	}
	return data, nil
}
