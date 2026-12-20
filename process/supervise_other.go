//go:build !linux && !darwin

package process

import "context"

func (s *Supervisor) run(context.Context, Command) (Result, error) {
	return Result{}, ErrUnsupportedPlatform
}
