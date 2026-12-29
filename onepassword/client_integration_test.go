//go:build integration && (linux || darwin)

package onepassword

import (
	"context"
	"encoding/json"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/ashtonian/pkg/process"
	"github.com/stretchr/testify/require"
)

func TestNativeProcessObservesSelectedIDsAndPreservesBinaryReferences(t *testing.T) {
	root := t.TempDir()
	executable := filepath.Join(root, "op")
	script := `#!/bin/sh
case "$1/$2" in
item/list) printf '%s' '[{"id":"a","title":"example","version":2,"vault":{"id":"v"}}]' ;;
item/get) /bin/cat > "$FIXTURE_ROOT/selected.json"
printf '%s' '{"id":"a","title":"example","version":2,"vault":{"id":"v"},"fields":[{"label":"password","value":"credential-canary"}]}' ;;
read/--no-newline) [ "$3" = op://v/a/binary ] || { printf credential-canary >&2; exit 5; }
printf '\000\377\n' ;;
*) exit 64 ;;
esac
`
	require.NoError(t, os.WriteFile(executable, []byte(script), 0o700))
	supervisor, err := process.New(process.WithTimeout(5*time.Second), process.WithGrace(time.Second), process.WithMaxOutputBytes(1<<20))
	require.NoError(t, err)
	client, err := New(WithRunner(supervisor), WithExecutable(executable), WithEnvironment([]string{"FIXTURE_ROOT=" + root}))
	require.NoError(t, err)
	metadata, err := client.List(t.Context(), "example-vault")
	require.NoError(t, err)
	items, err := client.Get(t.Context(), "example-vault", metadata)
	require.NoError(t, err)
	require.Equal(t, "credential-canary", items["a"].Fields[0].Value)
	selected, err := os.ReadFile(filepath.Join(root, "selected.json"))
	require.NoError(t, err)
	var ids []map[string]string
	require.NoError(t, json.Unmarshal(selected, &ids))
	require.Equal(t, []map[string]string{{"id": "a"}}, ids)
	value, err := client.Read(t.Context(), "op://v/a/binary")
	require.NoError(t, err)
	require.Equal(t, []byte{0, 0xff, '\n'}, value)
	value, err = client.Read(t.Context(), "op://v/a/denied")
	require.Error(t, err)
	require.Nil(t, value)
	require.NotContains(t, err.Error(), "credential-canary")
}

// The real supervisor's failures reach the caller by class: a missing op is not
// an access failure, and op's exit code is the only thing its exit reveals.
func TestNativeProcessFailuresTellTheirCausesApart(t *testing.T) {
	root := t.TempDir()
	plain := filepath.Join(root, "plain")
	require.NoError(t, os.WriteFile(plain, []byte("#!/bin/sh\n"), 0o600))
	exits := filepath.Join(root, "exits")
	require.NoError(t, os.WriteFile(exits, []byte("#!/bin/sh\nprintf credential-canary >&2\nexit 6\n"), 0o700))
	killed := filepath.Join(root, "killed")
	require.NoError(t, os.WriteFile(killed, []byte("#!/bin/sh\nkill -KILL $$\n"), 0o700))
	runner, err := NewRunner(DefaultPolicy())
	require.NoError(t, err)

	for executable, cause := range map[string]error{
		"onepassword-test-no-such-op": exec.ErrNotFound,
		filepath.Join(root, "absent"): fs.ErrNotExist,
		plain:                         fs.ErrPermission,
	} {
		client, newErr := New(WithRunner(runner), WithExecutable(executable))
		require.NoError(t, newErr)
		_, listErr := client.List(t.Context(), "example-vault")
		require.ErrorIs(t, listErr, ErrNotRunnable)
		require.ErrorIs(t, listErr, cause)
		require.NotErrorIs(t, listErr, ErrExit)
		require.ErrorContains(t, listErr, executable)
	}
	for executable, code := range map[string]int{exits: 6, killed: -1} {
		client, newErr := New(WithRunner(runner), WithExecutable(executable))
		require.NoError(t, newErr)
		_, listErr := client.List(t.Context(), "example-vault")
		require.ErrorIs(t, listErr, ErrExit)
		require.NotErrorIs(t, listErr, ErrNotRunnable)
		var exit *ExitError
		require.ErrorAs(t, listErr, &exit)
		require.Equal(t, code, exit.ExitCode())
		require.NotContains(t, listErr.Error(), "credential-canary")
	}
}

// The real supervisor's capture limit reaches the caller as the output-limit
// class, not as cancellation or an access failure.
func TestNativeProcessOutputLimitKeepsItsClass(t *testing.T) {
	executable := filepath.Join(t.TempDir(), "op")
	script := "#!/bin/sh\nprintf '%s' '[{\"id\":\"a\",\"title\":\"example\",\"vault\":{\"id\":\"v\"}}]'\n"
	require.NoError(t, os.WriteFile(executable, []byte(script), 0o700))
	supervisor, err := process.New(process.WithTimeout(5*time.Second), process.WithGrace(time.Second), process.WithMaxOutputBytes(8))
	require.NoError(t, err)
	client, err := New(WithRunner(supervisor), WithExecutable(executable))
	require.NoError(t, err)
	_, err = client.List(t.Context(), "example-vault")
	require.ErrorIs(t, err, process.ErrOutputLimit)
	require.NotErrorIs(t, err, context.Canceled)
	require.NotContains(t, err.Error(), "authentication")
}

// Metadata larger than process.New's default 1 MiB capture limit, within the
// default policy's 16 MiB: the runner NewRunner or New sizes from the policy reads
// it, whatever capture limit the caller's options set, where a default
// supervisor refuses it.
func TestNewRunnerAppliesThePolicyBounds(t *testing.T) {
	executable := filepath.Join(t.TempDir(), "op")
	script := `#!/bin/sh
awk 'BEGIN { t = sprintf("%1000s", ""); gsub(/ /, "x", t); printf "["; for (i = 0; i < 1500; i++) { if (i) printf ","; printf "{\"id\":\"i%d\",\"title\":\"%s\",\"vault\":{\"id\":\"v\"}}", i, t }; printf "]" }'
`
	require.NoError(t, os.WriteFile(executable, []byte(script), 0o700))
	policy := DefaultPolicy()

	defaults, err := process.New()
	require.NoError(t, err)
	client, err := New(WithRunner(defaults), WithExecutable(executable), WithPolicy(policy))
	require.NoError(t, err)
	_, err = client.List(t.Context(), "example-vault")
	require.ErrorIs(t, err, process.ErrOutputLimit)

	sized, err := NewRunner(policy, process.WithMaxOutputBytes(8), process.WithGrace(time.Second))
	require.NoError(t, err)
	for name, options := range map[string][]Option{
		"runner sized by NewRunner": {WithRunner(sized), WithPolicy(policy)},
		"runner New builds":         {WithPolicy(policy)},
		"nil runner":                {WithRunner(nil)},
	} {
		client, err = New(append(options, WithExecutable(executable))...)
		require.NoError(t, err, name)
		items, listErr := client.List(t.Context(), "example-vault")
		require.NoError(t, listErr, name)
		require.Len(t, items, 1500, name)
	}

	policy.MaxNativeBytes = 1 << 20
	client, err = New(WithExecutable(executable), WithPolicy(policy))
	require.NoError(t, err)
	_, err = client.List(t.Context(), "example-vault")
	require.ErrorIs(t, err, process.ErrOutputLimit)
}

func TestRunnerDistinguishesOutputLimitFromCancellation(t *testing.T) {
	policy := DefaultPolicy()
	policy.MaxNativeBytes = 8
	runner, err := NewRunner(policy)
	require.NoError(t, err)
	command := process.Command{Name: "/bin/sh", Args: []string{"-c", "printf 123456789"}}
	result, err := runner.Run(t.Context(), command)
	require.ErrorIs(t, err, process.ErrOutputLimit)
	require.NotErrorIs(t, err, context.Canceled)
	require.Len(t, result.Stdout, policy.MaxNativeBytes)
}
