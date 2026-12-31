// Package shutdown waits for work to stop within a context.
package shutdown

import (
	"context"
	"fmt"
)

// Wait returns nil once stopped is closed, or an error that names what and
// wraps ctx's when ctx ends first. Work that has stopped is no error, however
// late it is asked about.
func Wait(ctx context.Context, stopped <-chan struct{}, what string) error {
	select {
	case <-stopped:
		return nil
	default:
	}
	select {
	case <-stopped:
		return nil
	case <-ctx.Done():
		err := fmt.Errorf("httpx: stopping %s: %w", what, ctx.Err())
		return err
	}
}
