//go:build unit

package auth

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"
	"time"

	"github.com/ashtonian/pkg/httpx/internal/httpxtest"
)

func TestTokenSourceShutdownEndsWithItsContext(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		release := make(chan struct{})
		var cause error
		source := httpxtest.Must(NewTokenSource("", time.Time{}, func(ctx context.Context) (string, time.Time, error) {
			<-ctx.Done()
			cause = ctx.Err()
			<-release // a callback that is slow to notice
			expiry := time.Now().Add(time.Hour)
			return "late", expiry, nil
		}))
		waiting := make(chan error, 1)
		go func() {
			_, _, err := source.Token(t.Context())
			waiting <- err
		}()
		synctest.Wait()

		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		err := source.Shutdown(ctx)
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("Shutdown = %v, want the end of its context", err)
		}
		synctest.Wait()
		if !errors.Is(cause, context.Canceled) {
			t.Fatalf("the refresh was not cancelled: %v", cause)
		}
		close(release)
		err = source.Close()
		if err != nil {
			t.Fatal(err)
		}
		err = <-waiting
		if err == nil {
			t.Error("a token that came after Shutdown was used")
		}
	})
}
