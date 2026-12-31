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
		message        string
	}{
		{"array", "[" + first + "," + second + "]", ""},
		{"stream", first + "\n" + second + "\n", ""},
		{"empty", "", "the response is missing 2 of the 2 selected items in its batch"},
		{"missing", "[" + first + "]", "the response is missing 1 of the 2 selected items in its batch"},
		{"missing from a stream", first + "\n", "the response is missing 1 of the 2 selected items in its batch"},
		{"repeated", "[" + first + "," + first + "]", "the response repeats an item"},
		{"unexpected", "[" + first + "," + strings.Replace(second, `"id":"b"`, `"id":"another"`, 1) + "]", "the response has an item that was not selected"},
		{"changed title", "[" + strings.Replace(first, `"title":"first"`, `"title":"renamed"`, 1) + "," + second + "]", "an item's title, vault or version is not the one it was listed with; list the vault again"},
		{"changed version", "[" + strings.Replace(first, `"version":3`, `"version":4`, 1) + "," + second + "]", "an item's title, vault or version is not the one it was listed with; list the vault again"},
		{"changed vault", "[" + strings.Replace(first, `"id":"v"`, `"id":"other"`, 1) + "," + second + "]", "an item's title, vault or version is not the one it was listed with; list the vault again"},
		{"extra item", "[" + first + "," + second + "," + second + "]", "the response is incomplete or has more items than were selected"},
		{"extra stream", first + second + "{}", "the response has data after the selected items"},
		{"truncated", "[" + first + "," + second, "the response is incomplete or has more items than were selected"},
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
			if tc.message != "" {
				require.EqualError(t, err, "onepassword: get items: "+tc.message)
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
	policy.MaxGetBytes = 128
	calls := 0
	client, err := New(WithPolicy(policy), WithRunner(runnerFunc(func(_ context.Context, command process.Command) (process.Result, error) {
		var input []map[string]string
		require.NoError(t, json.Unmarshal(command.Input, &input))
		calls++
		item := Item{ItemMetadata: ItemMetadata{ID: input[0]["id"], Title: input[0]["id"], Vault: Vault{ID: "v"}}}
		data, err := json.Marshal(item)
		require.NoError(t, err)
		require.Less(t, len(data), policy.MaxGetBytes)
		r := process.Result{Stdout: data}
		return r, nil
	})))
	require.NoError(t, err)
	selected := []ItemMetadata{{ID: "a", Title: "a", Vault: Vault{ID: "v"}}, {ID: "b", Title: "b", Vault: Vault{ID: "v"}}}
	items, err := client.Get(t.Context(), "example-vault", selected)
	require.EqualError(t, err, "onepassword: get items: the responses take more than Policy.MaxGetBytes (128) in total; raise it or select fewer items")
	require.Nil(t, items)
	require.Equal(t, 2, calls)
}

// A call's total may pass what one process may write, and the other way round.
func TestTheTotalAndTheStreamBoundAreApart(t *testing.T) {
	policy := DefaultPolicy()
	policy.BatchSize = 1
	policy.MaxNativeBytes = 128
	policy.MaxGetBytes = 1024
	client, err := New(WithPolicy(policy), WithRunner(runnerFunc(func(_ context.Context, command process.Command) (process.Result, error) {
		var input []map[string]string
		require.NoError(t, json.Unmarshal(command.Input, &input))
		data, err := json.Marshal(Item{ItemMetadata: ItemMetadata{ID: input[0]["id"], Title: "title", Vault: Vault{ID: "v"}}})
		require.NoError(t, err)
		require.Greater(t, 3*len(data), policy.MaxNativeBytes)
		r := process.Result{Stdout: data}
		return r, nil
	})))
	require.NoError(t, err)
	var selected []ItemMetadata
	for _, id := range []string{"a", "b", "c"} {
		selected = append(selected, ItemMetadata{ID: id, Title: "title", Vault: Vault{ID: "v"}})
	}
	items, err := client.Get(t.Context(), "example-vault", selected)
	require.NoError(t, err)
	require.Len(t, items, 3)
}

func TestReadBoundsItsReference(t *testing.T) {
	runs := 0
	client, err := New(WithRunner(runnerFunc(func(context.Context, process.Command) (process.Result, error) {
		runs++
		return process.Result{}, nil
	})))
	require.NoError(t, err)
	longest := "op://" + strings.Repeat("a", 8<<10-len("op://"))
	_, err = client.Read(t.Context(), longest)
	require.NoError(t, err)
	_, err = client.Read(t.Context(), longest+"a")
	require.EqualError(t, err, "onepassword: read reference: the reference is 8193 bytes long, more than 8192")
	require.Equal(t, 1, runs)
}

// An output-limit failure keeps its class whether the runner reports it or
// the policy's bound catches it, even when the runner also reports its own
// stop as cancellation.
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
			require.ErrorContains(t, err, "onepassword: list vault: op wrote more than Policy.MaxNativeBytes (8) or the runner's own cap allows")
		})
	}
}

// Every call classes the runner's failure by what it says about the process,
// never by its text, which can hold what op was given or wrote.
func TestFailuresTellTheirCausesApart(t *testing.T) {
	const canary = "credential-847192"
	classes := []error{ErrNotRunnable, ErrExit, exec.ErrNotFound, fs.ErrNotExist, fs.ErrPermission, process.ErrOutputLimit, process.ErrUnsupportedPlatform, context.Canceled, context.DeadlineExceeded}
	const access = "; verify op authentication and vault access"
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
		{"exit", 7, exited, []error{ErrExit}, "op was ended by a signal" + access},
		{"exit and a refused group signal", 7, errors.Join(exited, syscall.EPERM), []error{ErrExit}, "op was ended by a signal" + access},
		{"refused group signal", 7, syscall.EPERM, nil, "op failed" + access},
		{"start failure of another kind", 0, syscall.ENOEXEC, nil, "op failed" + access},
		{"output limit", 7, errors.Join(exited, process.ErrOutputLimit), []error{process.ErrOutputLimit}, "op wrote more than Policy.MaxNativeBytes (16777216) or the runner's own cap allows"},
		{"cancelled", 7, errors.Join(exited, context.Canceled), []error{context.Canceled}, "op did not finish: context canceled"},
		{"deadline", 7, errors.Join(exited, context.DeadlineExceeded), []error{context.DeadlineExceeded}, "op did not finish: context deadline exceeded"},
		{"unsupported platform", 0, process.ErrUnsupportedPlatform, []error{process.ErrUnsupportedPlatform}, "op did not run: " + process.ErrUnsupportedPlatform.Error()},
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
			require.ErrorContains(t, listErr, "onepassword: list vault: "+tt.message)
			require.ErrorContains(t, getErr, "onepassword: get items: "+tt.message)
			require.ErrorContains(t, readErr, "onepassword: read reference: "+tt.message)
			for _, callErr := range []error{listErr, getErr, readErr} {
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

// Each mistake has a message of its own that names what to change.
func TestConstructorsNameTheMistake(t *testing.T) {
	with := func(change func(*Policy)) Policy {
		policy := DefaultPolicy()
		change(&policy)
		return policy
	}
	for name, tc := range map[string]struct {
		option  Option
		message string
	}{
		"executable":       {WithExecutable(""), "onepassword: executable must not be empty (WithExecutable)"},
		"account":          {WithAccount(" "), `onepassword: account " " is not a valid label (WithAccount)`},
		"list timeout":     {WithPolicy(with(func(p *Policy) { p.ListTimeout = 0 })), "onepassword: Policy.ListTimeout must be positive, got 0s"},
		"item timeout":     {WithPolicy(with(func(p *Policy) { p.ItemTimeout = -1 })), "onepassword: Policy.ItemTimeout must be positive, got -1ns"},
		"max items":        {WithPolicy(with(func(p *Policy) { p.MaxItems = 100001 })), "onepassword: Policy.MaxItems must be between 1 and 100000, got 100001"},
		"max fields":       {WithPolicy(with(func(p *Policy) { p.MaxFields = 10001 })), "onepassword: Policy.MaxFields must be between 1 and 10000, got 10001"},
		"batch size":       {WithPolicy(with(func(p *Policy) { p.BatchSize = 129 })), "onepassword: Policy.BatchSize must be between 1 and 128, got 129"},
		"max native bytes": {WithPolicy(with(func(p *Policy) { p.MaxNativeBytes = 64<<20 + 1 })), "onepassword: Policy.MaxNativeBytes must be between 1 and 67108864, got 67108865"},
	} {
		t.Run(name, func(t *testing.T) {
			client, err := New(tc.option)
			require.EqualError(t, err, tc.message)
			require.Nil(t, client)
		})
	}
	_, err := NewRunner(with(func(p *Policy) { p.MaxNativeBytes = 0 }))
	require.EqualError(t, err, "onepassword: Policy.MaxNativeBytes must be between 1 and 67108864, got 0")
}

// A refused call says what was wrong with its arguments or op's response, by
// position and count: titles, IDs and references can be private.
func TestRefusalsSayWhatWasWrong(t *testing.T) {
	policy := DefaultPolicy()
	policy.MaxItems = 2
	policy.MaxFields = 1
	const private = "private-847192"
	item := func(id, vault string) ItemMetadata {
		metadata := ItemMetadata{ID: id, Title: private, Vault: Vault{ID: vault}}
		return metadata
	}
	list := func(c *Client) error {
		_, err := c.List(t.Context(), private)
		return err
	}
	get := func(selected ...ItemMetadata) func(*Client) error {
		call := func(c *Client) error {
			_, err := c.Get(t.Context(), private, selected)
			return err
		}
		return call
	}
	read := func(reference string) func(*Client) error {
		call := func(c *Client) error {
			_, err := c.Read(t.Context(), reference)
			return err
		}
		return call
	}
	const row = `{"id":"a","title":"private-847192","vault":{"id":"v"}`
	for name, tc := range map[string]struct {
		response string
		call     func(*Client) error
		message  string
	}{
		"list a blank vault": {"", func(c *Client) error {
			_, err := c.List(t.Context(), " ")
			return err
		}, "list vault: " + errVault.Error()},
		"get from a blank vault": {"", func(c *Client) error {
			_, err := c.Get(t.Context(), "", nil)
			return err
		}, "get items: " + errVault.Error()},
		"listed not an array":       {`{}`, list, "list vault: the response is not a JSON array of items"},
		"listed another shape":      {`[1]`, list, "list vault: item 1 of the response is not complete JSON of the expected shape"},
		"listed without a title":    {`[{"id":"a","vault":{"id":"v"}}]`, list, "list vault: item 1 of the response has no valid ID, title, vault ID or version"},
		"listed twice":              {"[" + row + "}," + row + "}]", list, "list vault: item 2 of the response repeats an earlier item's ID"},
		"listed from two vaults":    {"[" + row + `},{"id":"b","title":"b","vault":{"id":"w"}}]`, list, "list vault: item 2 of the response is in another vault than the items before it"},
		"listed over the bound":     {"[" + row + `},{"id":"b","title":"b","vault":{"id":"v"}},{}]`, list, "list vault: the vault has more items than Policy.MaxItems (2)"},
		"listed incomplete":         {"[" + row, list, "list vault: item 1 of the response is not complete JSON of the expected shape"},
		"listed with trailing data": {"[" + row + "}]{}", list, "list vault: the response is incomplete or has trailing data"},
		"selected over the bound":   {"", get(item("a", "v"), item("b", "v"), item("c", "v")), "get items: 3 items are selected, more than Policy.MaxItems (2)"},
		"selected without an ID":    {"", get(item("a", "v"), item("", "v")), "get items: selected item 2 has no valid ID, title, vault ID or version"},
		"selected twice":            {"", get(item("a", "v"), item("a", "v")), "get items: selected item 2 repeats an earlier item's ID"},
		"selected from two vaults":  {"", get(item("a", "v"), item("b", "w")), "get items: selected item 2 is in another vault than the items before it"},
		"got another shape":         {`[1]`, get(item("a", "v")), "get items: an item in the response is not complete JSON of the expected shape"},
		"got fields over the bound": {row + `,"fields":[{},{}]}`, get(item("a", "v")), "get items: an item has more fields than Policy.MaxFields (1)"},
		"got files of another type": {row + `,"files":{}}`, get(item("a", "v")), "get items: an item's files are not a JSON array"},
		"got a section of another":  {row + `,"sections":[1]}`, get(item("a", "v")), "get items: one of an item's sections has an unexpected shape"},
		"read a bare name":          {"", read(private), "read reference: the reference must start with op://, name a field and hold no control characters"},
		"read an empty reference":   {"", read("op://"), "read reference: the reference must start with op://, name a field and hold no control characters"},
	} {
		t.Run(name, func(t *testing.T) {
			runner := runnerFunc(func(context.Context, process.Command) (process.Result, error) {
				result := process.Result{Stdout: []byte(tc.response)}
				return result, nil
			})
			client, err := New(WithRunner(runner), WithPolicy(policy))
			require.NoError(t, err)
			callErr := tc.call(client)
			require.EqualError(t, callErr, "onepassword: "+tc.message)
			require.NotContains(t, callErr.Error(), private)
		})
	}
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
