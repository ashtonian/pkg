//go:build unit

package onepassword

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os/exec"
	"strings"
	"syscall"
	"testing"

	"github.com/ashtonian/pkg/process"
	"github.com/stretchr/testify/require"
)

type runnerFunc func(context.Context, process.Command) (process.Result, error)

func (r runnerFunc) Run(ctx context.Context, command process.Command) (process.Result, error) {
	result, err := r(ctx, command)
	return result, err
}

func TestExactSelectedBatchCoverageAndWireFormats(t *testing.T) {
	metadata := `[{"id":"a","title":"first","version":3,"vault":{"id":"v"}},{"id":"b","title":"second","version":2,"vault":{"id":"v"}}]`
	first := `{"id":"a","title":"first","version":3,"vault":{"id":"v"},"fields":[{"id":"password","label":"password","value":"credential-847192","reference":"op://v/a/password"}]}`
	second := `{"id":"b","title":"second","version":2,"vault":{"id":"v"},"fields":[]}`
	for _, tc := range []struct {
		name, response string
		invalid        bool
	}{
		{"array", "[" + first + "," + second + "]", false},
		{"stream", first + "\n" + second + "\n", false},
		{"missing", "[" + first + "]", true},
		{"repeated", "[" + first + "," + first + "]", true},
		{"unexpected", "[" + first + "," + strings.Replace(second, `"id":"b"`, `"id":"another"`, 1) + "]", true},
		{"changed version", "[" + strings.Replace(first, `"version":3`, `"version":4`, 1) + "," + second + "]", true},
		{"changed vault", "[" + strings.Replace(first, `"id":"v"`, `"id":"other"`, 1) + "," + second + "]", true},
		{"extra stream", first + second + "{}", true},
		{"truncated", "[" + first + "," + second, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			client, err := New(WithRunner(runnerFunc(func(_ context.Context, command process.Command) (process.Result, error) {
				calls++
				if command.Args[1] == "list" {
					r := process.Result{Stdout: []byte(metadata)}
					return r, nil
				}
				require.Equal(t, []string{"item", "get", "-", "--vault", "example", "--format", "json", "--reveal"}, command.Args)
				require.JSONEq(t, `[{"id":"a"},{"id":"b"}]`, string(command.Input))
				r := process.Result{Stdout: []byte(tc.response)}
				return r, nil
			})))
			require.NoError(t, err)
			selected, err := client.List(t.Context(), "example")
			require.NoError(t, err)
			items, err := client.Get(t.Context(), "example", selected)
			if tc.invalid {
				require.Error(t, err)
				require.Nil(t, items)
				return
			}
			require.NoError(t, err)
			require.Len(t, items, 2)
			require.Equal(t, "credential-847192", items["a"].Fields[0].Value)
			require.Equal(t, 2, calls)
		})
	}
}

func TestBatchLimitsAccountAndFrozenEnvironment(t *testing.T) {
	policy := DefaultPolicy()
	policy.BatchSize = 2
	environment := []string{"NATIVE_TOKEN=original"}
	calls := 0
	client, err := New(WithPolicy(policy), WithAccount("account"), WithEnvironment(environment), WithRunner(runnerFunc(func(_ context.Context, command process.Command) (process.Result, error) {
		calls++
		require.Equal(t, "--account", command.Args[0])
		require.Equal(t, "account", command.Args[1])
		require.Equal(t, []string{"NATIVE_TOKEN=original"}, command.Env)
		var requested []map[string]string
		require.NoError(t, json.Unmarshal(command.Input, &requested))
		require.LessOrEqual(t, len(requested), 2)
		rows := []Item{}
		for _, item := range requested {
			rows = append(rows, Item{ItemMetadata: ItemMetadata{ID: item["id"], Title: item["id"], Vault: Vault{ID: "v"}}})
		}
		data, err := json.Marshal(rows)
		require.NoError(t, err)
		r := process.Result{Stdout: data}
		return r, nil
	})))
	require.NoError(t, err)
	environment[0] = "NATIVE_TOKEN=changed"
	selected := []ItemMetadata{{ID: "a", Title: "a", Vault: Vault{ID: "v"}}, {ID: "b", Title: "b", Vault: Vault{ID: "v"}}, {ID: "c", Title: "c", Vault: Vault{ID: "v"}}}
	items, err := client.Get(t.Context(), "example", selected)
	require.NoError(t, err)
	require.Len(t, items, 3)
	require.Equal(t, 2, calls)
}

func TestReadPreservesBinaryBytesAndSanitizesNativeFailure(t *testing.T) {
	for _, fail := range []bool{false, true} {
		client, err := New(WithRunner(runnerFunc(func(_ context.Context, command process.Command) (process.Result, error) {
			require.Equal(t, []string{"read", "--no-newline", "op://v/item/field"}, command.Args)
			if fail {
				r := process.Result{Stderr: []byte("credential-847192")}
				err := errors.New("native credential-847192")
				return r, err
			}
			r := process.Result{Stdout: []byte{0, 0xff, '\n'}}
			return r, nil
		})))
		require.NoError(t, err)
		value, err := client.Read(t.Context(), "op://v/item/field")
		if fail {
			require.Error(t, err)
			require.NotContains(t, err.Error(), "credential-847192")
			require.Nil(t, value)
		} else {
			require.NoError(t, err)
			require.Equal(t, []byte{0, 0xff, '\n'}, value)
		}
	}
	client, err := New(WithRunner(runnerFunc(func(context.Context, process.Command) (process.Result, error) {
		t.Fatal("cancelled observation must not invoke the native runner")
		return process.Result{}, nil
	})))
	require.NoError(t, err)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	_, err = client.Read(ctx, "op://v/item/field")
	require.ErrorIs(t, err, context.Canceled)
}

func TestSelectedBatchesShareTheCompleteObservationByteBudget(t *testing.T) {
	policy := DefaultPolicy()
	policy.BatchSize = 1
	policy.MaxNativeBytes = 128
	calls := 0
	client, err := New(WithPolicy(policy), WithRunner(runnerFunc(func(_ context.Context, command process.Command) (process.Result, error) {
		var input []map[string]string
		require.NoError(t, json.Unmarshal(command.Input, &input))
		calls++
		item := Item{ItemMetadata: ItemMetadata{ID: input[0]["id"], Title: input[0]["id"], Vault: Vault{ID: "v"}}}
		data, err := json.Marshal(item)
		require.NoError(t, err)
		require.Less(t, len(data), policy.MaxNativeBytes)
		r := process.Result{Stdout: data}
		return r, nil
	})))
	require.NoError(t, err)
	selected := []ItemMetadata{{ID: "a", Title: "a", Vault: Vault{ID: "v"}}, {ID: "b", Title: "b", Vault: Vault{ID: "v"}}}
	items, err := client.Get(t.Context(), "example-vault", selected)
	require.ErrorContains(t, err, "aggregate observation byte bound")
	require.Nil(t, items)
	require.Equal(t, 2, calls)
}

// An output-limit failure keeps its class whether the runner reports it or
// the policy's bound catches it, even when the runner also reports its own
// stop as cancellation, as process v0.1.0 does.
func TestOutputLimitFailuresKeepTheirClass(t *testing.T) {
	policy := DefaultPolicy()
	policy.MaxNativeBytes = 8
	tests := []struct {
		name   string
		result process.Result
		err    error
	}{
		{"runner cap reported with its stop", process.Result{}, errors.Join(process.ErrOutputLimit, context.Canceled)},
		{"policy bound", process.Result{Stdout: []byte(`[{"id":"item"}]`)}, nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			runner := runnerFunc(func(context.Context, process.Command) (process.Result, error) {
				return tt.result, tt.err
			})
			client, err := New(WithRunner(runner), WithPolicy(policy))
			require.NoError(t, err)
			_, err = client.List(t.Context(), "example-vault")
			require.ErrorIs(t, err, process.ErrOutputLimit)
			require.NotErrorIs(t, err, context.Canceled)
			require.Contains(t, err.Error(), "native vault metadata observation output exceeds its byte bound")
		})
	}
}

// Every call classes the runner's failure by what it says about the process,
// never by its text, which can hold what op was given or wrote.
func TestFailuresTellTheirCausesApart(t *testing.T) {
	const canary = "credential-847192"
	classes := []error{ErrNotRunnable, ErrExit, exec.ErrNotFound, fs.ErrNotExist, fs.ErrPermission, process.ErrOutputLimit, process.ErrUnsupportedPlatform, context.Canceled, context.DeadlineExceeded}
	const access = "failed; verify op authentication and vault access"
	exited := &exec.ExitError{Stderr: []byte(canary)}
	tests := []struct {
		name    string
		pid     int
		err     error
		matches []error
		message string
	}{
		{"name not in PATH", 0, exec.ErrNotFound, []error{ErrNotRunnable, exec.ErrNotFound}, "op could not be started: /opt/op: " + exec.ErrNotFound.Error()},
		{"no such file", 0, syscall.ENOENT, []error{ErrNotRunnable, fs.ErrNotExist}, "op could not be started: /opt/op: file does not exist"},
		{"not executable", 0, syscall.EACCES, []error{ErrNotRunnable, fs.ErrPermission}, "op could not be started: /opt/op: permission denied"},
		{"exit", 7, exited, []error{ErrExit}, access + ": op was ended by a signal"},
		{"exit and a refused group signal", 7, errors.Join(exited, syscall.EPERM), []error{ErrExit}, access},
		{"refused group signal", 7, syscall.EPERM, nil, access},
		{"start failure of another kind", 0, syscall.ENOEXEC, nil, access},
		{"output limit", 7, errors.Join(exited, process.ErrOutputLimit), []error{process.ErrOutputLimit}, "output exceeds its byte bound"},
		{"cancelled", 7, errors.Join(exited, context.Canceled), []error{context.Canceled}, access},
		{"deadline", 7, errors.Join(exited, context.DeadlineExceeded), []error{context.DeadlineExceeded}, access},
		{"unsupported platform", 0, process.ErrUnsupportedPlatform, []error{process.ErrUnsupportedPlatform}, access},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			client, err := New(WithExecutable("/opt/op"), WithRunner(runnerFunc(func(context.Context, process.Command) (process.Result, error) {
				result := process.Result{PID: tt.pid, Stdout: []byte(canary), Stderr: []byte(canary)}
				failure := fmt.Errorf("execute op %s: %w", canary, tt.err)
				return result, failure
			})))
			require.NoError(t, err)
			listed, listErr := client.List(t.Context(), "example")
			require.Nil(t, listed)
			items, getErr := client.Get(t.Context(), "example", []ItemMetadata{{ID: "a", Title: "a", Vault: Vault{ID: "v"}}})
			require.Nil(t, items)
			value, readErr := client.Read(t.Context(), "op://v/a/password")
			require.Nil(t, value)
			for _, callErr := range []error{listErr, getErr, readErr} {
				require.ErrorContains(t, callErr, tt.message)
				require.NotContains(t, callErr.Error(), canary)
				var matched []error
				for _, class := range classes {
					if errors.Is(callErr, class) {
						matched = append(matched, class)
					}
				}
				require.ElementsMatch(t, tt.matches, matched)
				_, leaked := errors.AsType[*exec.ExitError](callErr)
				require.False(t, leaked, "the runner's exit error can hold stderr")
			}
		})
	}
}

func TestNewRunnerRefusesAnInvalidPolicy(t *testing.T) {
	policy := DefaultPolicy()
	policy.MaxNativeBytes = 0
	_, err := NewRunner(policy)
	require.Error(t, err)
}

// Get accepts every item List returns: a title is compared, never passed to
// op, so a title with a line break or over 1024 bytes is still an item.
func TestGetAcceptsEveryTitleListReturns(t *testing.T) {
	titles := []string{"two\nlines", strings.Repeat("x", 2000)}
	runner := runnerFunc(func(_ context.Context, command process.Command) (process.Result, error) {
		var rows []Item
		for i, title := range titles {
			id := string(rune('a' + i))
			rows = append(rows, Item{ItemMetadata: ItemMetadata{ID: id, Title: title, Vault: Vault{ID: "v"}}})
		}
		if command.Args[1] == "get" {
			var input []map[string]string
			err := json.Unmarshal(command.Input, &input)
			if err != nil {
				return process.Result{}, err
			}
			rows = rows[:0]
			for _, selected := range input {
				i := int(selected["id"][0] - 'a')
				rows = append(rows, Item{ItemMetadata: ItemMetadata{ID: selected["id"], Title: titles[i], Vault: Vault{ID: "v"}}})
			}
		}
		output, err := json.Marshal(rows)
		result := process.Result{Stdout: output}
		return result, err
	})
	client, err := New(WithRunner(runner))
	require.NoError(t, err)
	metadata, err := client.List(t.Context(), "example-vault")
	require.NoError(t, err)
	items, err := client.Get(t.Context(), "example-vault", metadata)
	require.NoError(t, err)
	require.Len(t, items, len(titles))
	require.Equal(t, titles[0], items["a"].Title)
}
