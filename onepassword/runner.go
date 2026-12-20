package onepassword

import (
	"fmt"
	"slices"

	"github.com/ashtonian/pkg/process"
)

// NewRunner returns a process supervisor sized for policy: its deadline is
// the longer of ListTimeout and ItemTimeout, and its capture limit per stream
// is MaxNativeBytes. A runner's own deadline and capture limit bound every
// call, so a supervisor from process.New with its defaults (30s, 1 MiB) cuts
// List short of the default 3m unlock allowance and refuses vaults whose
// metadata exceeds 1 MiB.
//
// options tune the rest of the supervisor, such as process.WithGrace; the
// policy's deadline and capture limit are applied after them. Pass the same
// policy to [WithPolicy].
func NewRunner(policy Policy, options ...process.Option) (*process.Supervisor, error) {
	err := policy.Validate()
	if err != nil {
		return nil, err
	}
	timeout := max(policy.ListTimeout, policy.ItemTimeout)
	bounds := []process.Option{process.WithTimeout(timeout), process.WithMaxOutputBytes(policy.MaxNativeBytes)}
	sized := slices.Concat(options, bounds)
	runner, err := process.New(sized...)
	if err != nil {
		err = fmt.Errorf("native runner: %w", err)
		return nil, err
	}
	return runner, nil
}
