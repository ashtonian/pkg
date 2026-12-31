//go:build !linux && !darwin

package process

import "context"

func (s *Supervisor) run(context.Context, Command) (Result, error) {
	notRun := Result{ExitCode: -1}
	return notRun, ErrUnsupportedPlatform
}

func platform() error { return ErrUnsupportedPlatform }
