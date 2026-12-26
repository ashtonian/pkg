package onepassword

import (
	"fmt"
	"slices"

	"github.com/ashtonian/pkg/process"
)

// NewRunner returns the process supervisor [New] builds for policy, for a
// caller that tunes the rest of it: its deadline is the longer of ListTimeout
// and ItemTimeout, and its capture limit per stream is MaxNativeBytes. Pass it
// to [WithRunner], and the same policy to [WithPolicy].
//
// options set what the policy does not, such as process.WithGrace; the
// policy's deadline and capture limit are applied after them. A supervisor from
// process.New keeps defaults of its own (30s, 1 MiB), which would cut List
// short of the default 3m unlock allowance and refuse a vault whose metadata
// exceeds 1 MiB.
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
		err = fmt.Errorf("onepassword: building the runner: %w", err)
		return nil, err
	}
	return runner, nil
}
