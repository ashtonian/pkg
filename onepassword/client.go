// Package onepassword reads 1Password vaults through the op CLI, read-only
// and within time and size bounds: List a vault's item metadata, Get selected
// items in batches, and Read secret references. A [Runner], normally the
// process supervisor [NewRunner] returns, runs each op command. Client is
// immutable after New and safe for concurrent use.
package onepassword

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os/exec"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/ashtonian/pkg/process"
)

// Runner runs one op command for a Client. An implementation must:
//   - return soon after ctx is done, with an error matching ctx's error;
//   - stop and reap every process the command started before it returns;
//   - cap each captured stream at no less than Policy.MaxNativeBytes, and
//     report an overflow with an error matching process.ErrOutputLimit;
//   - return an error, never output, for a command that failed. To class the
//     failure, that error matches *exec.ExitError for a command that ran, and
//     exec.ErrNotFound, fs.ErrNotExist or fs.ErrPermission with a zero
//     Result.PID for one that could not be started.
//
// The *process.Supervisor [NewRunner] returns meets this contract on Linux
// and macOS.
type Runner interface {
	Run(context.Context, process.Command) (process.Result, error)
}

// Client owns read-only native metadata and exact selected-ID batch observations.
type Client struct {
	runner      Runner
	environment []string
	account     string
	executable  string
	policy      Policy
}

// Option configures a native observation dependency or bound.
type Option func(*Client)

// WithRunner supplies the bounded process owner.
func WithRunner(runner Runner) Option {
	option := func(c *Client) { c.runner = runner }
	return option
}

// WithExecutable selects the installed native 1Password CLI.
func WithExecutable(value string) Option {
	option := func(c *Client) { c.executable = value }
	return option
}

// WithPolicy selects the complete observation bounds.
func WithPolicy(policy Policy) Option {
	option := func(c *Client) { c.policy = policy }
	return option
}

// New validates dependencies before any vault access.
func New(options ...Option) (*Client, error) {
	c := &Client{executable: "op", policy: DefaultPolicy()}
	for _, option := range options {
		option(c)
	}
	if c.runner == nil || c.executable == "" || c.account != "" && !validLabel(c.account) {
		err := errors.New("native 1Password requires a bounded native runner and executable")
		return nil, err
	}
	err := c.policy.Validate()
	if err != nil {
		return nil, err
	}
	return c, nil
}

// ItemMetadata binds an item title/version to its native vault and item IDs.
type ItemMetadata struct {
	ID      string `json:"id"`
	Title   string `json:"title"`
	Version *int   `json:"version"`
	Vault   Vault  `json:"vault"`
}

// Field retains native field identity, location and value; callers must not log it.
type Field struct {
	ID        string   `json:"id"`
	Type      string   `json:"type"`
	Reference string   `json:"reference"`
	Section   *Section `json:"section,omitempty"`
	Label     string   `json:"label"`
	Value     string   `json:"value"`
}

// Item contains exact observed metadata and sensitive native field values.
type Item struct {
	ItemMetadata
	Fields   []Field   `json:"fields"`
	Files    []File    `json:"files"`
	Sections []Section `json:"sections"`
}

func completeJSON(decoder *json.Decoder) bool {
	ok := errors.Is(decoder.Decode(new(any)), io.EOF)
	return ok
}

func (c *Client) call(ctx context.Context, stage string, timeout time.Duration, args []string, input []byte) ([]byte, error) {
	if len(input) > c.policy.MaxNativeBytes {
		err := errors.New("native vault selected-ID input exceeds its byte bound")
		return nil, err
	}
	work, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	err := work.Err()
	if err != nil {
		return nil, err
	}
	if c.account != "" {
		args = append([]string{"--account", c.account}, args...)
	}
	result, err := c.runner.Run(work, process.Command{Name: c.executable, Args: args, Input: input, Env: c.environment})
	if err != nil {
		// A runner that stops a command for its output may also report that
		// stop as cancellation, as process v0.1.0 does: the cap decides.
		if errors.Is(err, process.ErrOutputLimit) {
			err = outputLimit(stage)
			return nil, err
		}
		// Native diagnostics can contain secret values; expose only bounded failure classes.
		failure := fmt.Errorf("native vault %s failed; verify op authentication and vault access", stage)
		if errors.Is(err, context.Canceled) {
			err = errors.Join(failure, context.Canceled)
			return nil, err
		}
		if errors.Is(err, context.DeadlineExceeded) {
			err = errors.Join(failure, context.DeadlineExceeded)
			return nil, err
		}
		if errors.Is(err, process.ErrUnsupportedPlatform) {
			err = errors.Join(failure, process.ErrUnsupportedPlatform)
			return nil, err
		}
		exit, exited := errors.AsType[*exec.ExitError](err)
		if exited {
			err = fmt.Errorf("%w: %w", failure, &ExitError{code: exit.ExitCode()})
			return nil, err
		}
		cause := startFailure(result, err)
		if cause != nil {
			err = fmt.Errorf("native vault %s: %w: %s: %w", stage, ErrNotRunnable, c.executable, cause)
			return nil, err
		}
		err = errors.Join(failure, work.Err())
		return nil, err
	}
	if len(result.Stdout) > c.policy.MaxNativeBytes || len(result.Stderr) > c.policy.MaxNativeBytes {
		err = outputLimit(stage)
		return nil, err
	}
	err = work.Err()
	if err != nil {
		return nil, err
	}
	return result.Stdout, nil
}

// startFailure returns the standard error that says why the runner started no
// process, or nil when it started one or gave no reason op's caller can act on.
// A process that did start can carry a permission error too, from a signal its
// group refused, so the PID decides first.
func startFailure(result process.Result, err error) error {
	if result.PID != 0 {
		return nil
	}
	for _, cause := range []error{exec.ErrNotFound, fs.ErrNotExist, fs.ErrPermission} {
		if errors.Is(err, cause) {
			return cause
		}
	}
	return nil
}

// outputLimit reports a native stream larger than the runner's capture limit
// or Policy.MaxNativeBytes; the stream itself can hold secrets.
func outputLimit(stage string) error {
	err := fmt.Errorf("native vault %s output exceeds its byte bound; raise Policy.MaxNativeBytes and the runner's capture limit: %w", stage, process.ErrOutputLimit)
	return err
}

// List observes complete metadata for one explicit vault.
func (c *Client) List(ctx context.Context, vault string) ([]ItemMetadata, error) {
	if !validLabel(vault) {
		err := errors.New("native metadata requires an exact vault name or ID")
		return nil, err
	}
	data, err := c.call(ctx, "metadata observation", c.policy.ListTimeout, []string{"item", "list", "--vault", vault, "--format", "json"}, nil)
	if err != nil {
		return nil, err
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	token, err := decoder.Token()
	if err != nil || token != json.Delim('[') {
		err = errors.New("native vault metadata is not a complete item array")
		return nil, err
	}
	items := []ItemMetadata{}
	seen := map[string]bool{}
	vaultID := ""
	for decoder.More() {
		err = ctx.Err()
		if err != nil {
			return nil, err
		}
		if len(items) >= c.policy.MaxItems {
			err = errors.New("native vault metadata exceeds the complete item bound")
			return nil, err
		}
		var item ItemMetadata
		err = decoder.Decode(&item)
		if err != nil || !validID(item.ID) || !validTitle(item.Title) || !validID(item.Vault.ID) || seen[item.ID] || vaultID != "" && item.Vault.ID != vaultID || item.Version != nil && *item.Version < 1 {
			err = errors.New("native vault metadata has malformed, duplicate or conflicting identities")
			return nil, err
		}
		seen[item.ID], vaultID = true, item.Vault.ID
		items = append(items, item)
	}
	token, err = decoder.Token()
	if err != nil || token != json.Delim(']') || !completeJSON(decoder) {
		err = errors.New("native vault metadata is incomplete or has trailing data")
		return nil, err
	}
	err = ctx.Err()
	if err != nil {
		return nil, err
	}
	return items, nil
}

func decodeRows[T any](ctx context.Context, raw json.RawMessage, maximum int) ([]T, error) {
	result := []T{}
	matched := len(raw) == 0 || bytes.Equal(bytes.TrimSpace(raw), []byte("null"))
	if matched {
		return result, nil
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	token, err := decoder.Token()
	if err != nil || token != json.Delim('[') {
		err = errors.New("native item rows are not an array")
		return nil, err
	}
	for decoder.More() {
		err = ctx.Err()
		if err != nil {
			return nil, err
		}
		if len(result) >= maximum {
			err = errors.New("native item exceeds the complete field bound")
			return nil, err
		}
		var row T
		err = decoder.Decode(&row)
		if err != nil {
			err = errors.New("native item row is not supported JSON")
			return nil, err
		}
		result = append(result, row)
	}
	token, err = decoder.Token()
	if err != nil || token != json.Delim(']') || !completeJSON(decoder) {
		err = errors.New("native item row array is incomplete")
		return nil, err
	}
	return result, nil
}

func decodeNativeItem(ctx context.Context, decoder *json.Decoder, maximum int) (Item, error) {
	var raw struct {
		ItemMetadata
		Fields   json.RawMessage `json:"fields"`
		Files    json.RawMessage `json:"files"`
		Sections json.RawMessage `json:"sections"`
	}
	err := decoder.Decode(&raw)
	if err != nil {
		err = errors.New("native item is not complete supported JSON")
		return Item{}, err
	}
	fields, err := decodeRows[Field](ctx, raw.Fields, maximum)
	if err != nil {
		return Item{}, err
	}
	files, err := decodeRows[File](ctx, raw.Files, maximum)
	if err != nil {
		return Item{}, err
	}
	sections, err := decodeRows[Section](ctx, raw.Sections, maximum)
	if err != nil {
		return Item{}, err
	}
	nativeItem := Item{ItemMetadata: raw.ItemMetadata, Fields: fields, Files: files, Sections: sections}
	return nativeItem, nil
}

// Get reads exact selected metadata identities in bounded native batches.
func (c *Client) Get(ctx context.Context, vault string, selected []ItemMetadata) (map[string]Item, error) {
	if !validLabel(vault) || len(selected) > c.policy.MaxItems {
		err := errors.New("native item selection lacks exact bounded vault scope")
		return nil, err
	}
	seen := map[string]bool{}
	vaultID := ""
	for _, item := range selected {
		if !validID(item.ID) || !validID(item.Vault.ID) || !validTitle(item.Title) || seen[item.ID] || vaultID != "" && vaultID != item.Vault.ID || item.Version != nil && *item.Version < 1 {
			err := errors.New("native item selection has invalid or repeated identities")
			return nil, err
		}
		seen[item.ID] = true
		vaultID = item.Vault.ID
	}
	result := map[string]Item{}
	remaining := c.policy.MaxNativeBytes
	for batch := range slices.Chunk(selected, c.policy.BatchSize) {
		input := make([]map[string]string, len(batch))
		expected := map[string]ItemMetadata{}
		for i, item := range batch {
			input[i] = map[string]string{"id": item.ID}
			expected[item.ID] = item
		}
		payload, err := json.Marshal(input)
		if err != nil {
			return nil, err
		}
		data, err := c.call(ctx, "selected item observation", c.policy.ItemTimeout, []string{"item", "get", "-", "--vault", vault, "--format", "json", "--reveal"}, payload)
		if err != nil {
			return nil, err
		}
		if len(data) > remaining {
			err = errors.New("native item batches exceed the complete aggregate observation byte bound")
			return nil, err
		}
		remaining -= len(data)
		data = bytes.TrimSpace(data)
		if len(data) == 0 {
			err = errors.New("native vault item batch is empty")
			return nil, err
		}
		decoder := json.NewDecoder(bytes.NewReader(data))
		array := data[0] == '['
		if array {
			_, err = decoder.Token()
			if err != nil {
				err = errors.New("native vault item batch is malformed")
				return nil, err
			}
		}
		count := 0
		for count < len(batch) {
			if array && !decoder.More() {
				break
			}
			item, err := decodeNativeItem(ctx, decoder, c.policy.MaxFields)
			if err != nil {
				return nil, err
			}
			before, exists := expected[item.ID]
			if !exists || item.Title != before.Title || item.Vault.ID != before.Vault.ID || item.Version != nil && *item.Version < 1 || before.Version != nil && (item.Version == nil || *item.Version != *before.Version) {
				err = errors.New("native vault item identity changed or is outside the selected batch")
				return nil, err
			}
			_, exists = result[item.ID]
			if exists {
				err = errors.New("native vault item batch repeats an observed identity")
				return nil, err
			}
			result[item.ID] = item
			count++
		}
		if array {
			token, tokenErr := decoder.Token()
			if tokenErr != nil || token != json.Delim(']') {
				coverageErr := errors.New("native vault item batch is incomplete")
				return nil, coverageErr
			}
		}
		if count != len(batch) || !completeJSON(decoder) {
			coverageErr := errors.New("native vault item batch lacks complete exact selected-ID coverage")
			return nil, coverageErr
		}
	}
	err := ctx.Err()
	if err != nil {
		return nil, err
	}
	return result, nil
}

// Section identifies a native item's optional field section.
type Section struct {
	ID    string `json:"id"`
	Label string `json:"label"`
}

// validTitle accepts any title op reports. A title never reaches op's
// arguments; Get only compares it with the item op returns.
func validTitle(value string) bool {
	ok := value != ""
	return ok
}

func validLabel(value string) bool {
	ok := strings.TrimSpace(value) != "" && len(value) <= 1024 && !strings.ContainsFunc(value, unicode.IsControl)
	return ok
}
func validID(value string) bool {
	if value == "" || len(value) > 1024 {
		return false
	}
	for _, r := range value {
		if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-' || r == '_' {
			continue
		}
		return false
	}
	return true
}

// WithEnvironment supplies a complete native child environment; nil inherits the caller's environment.
func WithEnvironment(value []string) Option {
	option := func(c *Client) { c.environment = slices.Clone(value) }
	return option
}

// WithAccount selects a native account name or ID; empty retains native account selection.
func WithAccount(value string) Option {
	option := func(c *Client) { c.account = value }
	return option
}

// Read resolves one operator-approved native reference without trimming or interpreting its bytes.
// Field-level reads preserve native binary/format/query semantics; callers should batch ordinary item observations with Get.
func (c *Client) Read(ctx context.Context, reference string) ([]byte, error) {
	if !strings.HasPrefix(reference, "op://") || len(reference) <= len("op://") || len(reference) > c.policy.MaxNativeBytes || strings.ContainsFunc(reference, unicode.IsControl) {
		err := errors.New("native read requires a bounded explicit op reference")
		return nil, err
	}
	data, err := c.call(ctx, "reference observation", c.policy.ItemTimeout, []string{"read", "--no-newline", reference}, nil)
	return data, err
}

// Vault identifies the native vault selected by a complete observation.
type Vault struct {
	ID   string `json:"id"`
	Name string `json:"name,omitempty"`
}

// File retains attachment metadata; content is resolved only by an explicit Read.
type File struct {
	ID        string   `json:"id"`
	Name      string   `json:"name"`
	Size      int64    `json:"size,omitempty"`
	Reference string   `json:"reference,omitempty"`
	Section   *Section `json:"section,omitempty"`
}
