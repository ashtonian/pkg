// Package onepassword reads 1Password vaults through the op CLI, read-only
// and within time and size bounds: List a vault's item metadata, Get selected
// items in batches, and Read secret references. [New] runs each op command
// through a process supervisor sized from its [Policy], or through the [Runner]
// it is given. Client is immutable after New and safe for concurrent use.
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
//   - signal the process group and reap the direct child before returning;
//   - cap each captured stream at no less than Policy.MaxNativeBytes, and
//     report an overflow with an error matching process.ErrOutputLimit;
//   - return an error for a failed command. The client discards any captured
//     streams returned with the error. To class the
//     failure, that error matches *exec.ExitError for a command that ran, and
//     exec.ErrNotFound, fs.ErrNotExist or fs.ErrPermission with a zero
//     Result.PID for one that could not be started.
//
// The *process.Supervisor that New builds, and that [NewRunner] returns, meets
// this contract on Linux and macOS.
type Runner interface {
	Run(context.Context, process.Command) (process.Result, error)
}

// Client reads vaults through op. It never writes to one.
type Client struct {
	runner      Runner
	environment []string
	account     string
	executable  string
	policy      Policy
}

// Option configures a Client.
type Option func(*Client)

// WithRunner replaces the process supervisor New builds: with a test's fixture,
// or a supervisor [NewRunner] returned with options of its own. The runner's
// bounds apply beside the policy's, and New cannot check them: allow at least
// the policy's timeouts and MaxNativeBytes. A nil runner keeps New's.
func WithRunner(runner Runner) Option {
	option := func(c *Client) { c.runner = runner }
	return option
}

// WithExecutable selects the op to run: a name looked up in PATH, or a path. The
// default is op.
func WithExecutable(value string) Option {
	option := func(c *Client) { c.executable = value }
	return option
}

// WithPolicy replaces [DefaultPolicy], which bounds each call.
func WithPolicy(policy Policy) Option {
	option := func(c *Client) { c.policy = policy }
	return option
}

// New returns a client that runs op with the bounds of its policy. It checks its
// options and runs nothing: whether op is installed and signed in shows on the
// first call.
func New(options ...Option) (*Client, error) {
	c := &Client{executable: "op", policy: DefaultPolicy()}
	for _, option := range options {
		option(c)
	}
	if c.executable == "" {
		err := errors.New("onepassword: executable must not be empty (WithExecutable)")
		return nil, err
	}
	if c.account != "" && !validLabel(c.account) {
		err := fmt.Errorf("onepassword: account %q is not a valid label (WithAccount)", c.account)
		return nil, err
	}
	err := c.policy.Validate()
	if err != nil {
		return nil, err
	}
	if c.runner == nil {
		runner, runnerErr := NewRunner(c.policy)
		if runnerErr != nil {
			return nil, runnerErr
		}
		c.runner = runner
	}
	return c, nil
}

// ItemMetadata identifies an item and the version of it that was listed.
type ItemMetadata struct {
	ID      string `json:"id"`
	Title   string `json:"title"`
	Version *int   `json:"version"`
	Vault   Vault  `json:"vault"`
}

// Item is one item as op returned it. Its fields' values are secrets, which
// printing, logging or JSON-encoding the item leaves out, as [Field] describes.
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

// call runs op with args and input, and returns what it wrote to stdout. Its
// error carries nothing op wrote and none of the runner's own text: both can
// hold secrets.
func (c *Client) call(ctx context.Context, timeout time.Duration, args []string, input []byte) ([]byte, error) {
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
		err = c.classify(work, result, err)
		return nil, err
	}
	if len(result.Stdout) > c.policy.MaxNativeBytes || len(result.Stderr) > c.policy.MaxNativeBytes {
		err = c.outputLimit()
		return nil, err
	}
	err = work.Err()
	if err != nil {
		return nil, err
	}
	return result.Stdout, nil
}

// classify returns the error a caller sees for a runner's failure: one of the
// classes that need no diagnostics from op, or advice for the usual causes.
func (c *Client) classify(work context.Context, result process.Result, failure error) error {
	// A runner that stops a command for its output may also report that stop as
	// cancellation. The cap decides.
	if errors.Is(failure, process.ErrOutputLimit) {
		err := c.outputLimit()
		return err
	}
	for _, ended := range []error{context.Canceled, context.DeadlineExceeded} {
		if errors.Is(failure, ended) {
			err := fmt.Errorf("op did not finish: %w", ended)
			return err
		}
	}
	if errors.Is(failure, process.ErrUnsupportedPlatform) {
		err := fmt.Errorf("op did not run: %w", process.ErrUnsupportedPlatform)
		return err
	}
	exit, exited := errors.AsType[*exec.ExitError](failure)
	if exited {
		err := fmt.Errorf("%w; %s", &ExitError{code: exit.ExitCode()}, accessAdvice)
		return err
	}
	cause := startFailure(result, failure)
	if cause != nil {
		err := fmt.Errorf("%w: %s: %w", ErrNotRunnable, c.executable, cause)
		return err
	}
	ended := work.Err()
	if ended != nil {
		err := fmt.Errorf("op did not finish: %w", ended)
		return err
	}
	err := errors.New("op failed; " + accessAdvice)
	return err
}

const accessAdvice = "verify op authentication and vault access"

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

// outputLimit reports a stream larger than the policy or the runner allows.
func (c *Client) outputLimit() error {
	err := fmt.Errorf("op wrote more than Policy.MaxNativeBytes (%d) or the runner's own cap allows; raise the lower: %w", c.policy.MaxNativeBytes, process.ErrOutputLimit)
	return err
}

// identities checks items one after another: each is complete, none repeats an
// earlier one, and all are in one vault.
type identities struct {
	seen    map[string]bool
	vaultID string
}

func (s *identities) add(item ItemMetadata) error {
	if !validID(item.ID) || !validTitle(item.Title) || !validID(item.Vault.ID) || item.Version != nil && *item.Version < 1 {
		err := errors.New("has no valid ID, title, vault ID or version")
		return err
	}
	if s.seen[item.ID] {
		err := errors.New("repeats an earlier item's ID")
		return err
	}
	if s.vaultID != "" && item.Vault.ID != s.vaultID {
		err := errors.New("is in another vault than the items before it")
		return err
	}
	if s.seen == nil {
		s.seen = map[string]bool{}
	}
	s.seen[item.ID], s.vaultID = true, item.Vault.ID
	return nil
}

var errVault = errors.New("the vault is not a valid name or ID: it is blank, longer than 1024 bytes or holds a control character")

// List returns the metadata of every item in vault, a name or an ID, or an
// error and no items. More than Policy.MaxItems items is an error.
func (c *Client) List(ctx context.Context, vault string) ([]ItemMetadata, error) {
	items, err := c.list(ctx, vault)
	if err != nil {
		err = fmt.Errorf("onepassword: list vault: %w", err)
		return nil, err
	}
	return items, nil
}

func (c *Client) list(ctx context.Context, vault string) ([]ItemMetadata, error) {
	if !validLabel(vault) {
		return nil, errVault
	}
	data, err := c.call(ctx, c.policy.ListTimeout, []string{"item", "list", "--vault", vault, "--format", "json"}, nil)
	if err != nil {
		return nil, err
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	token, err := decoder.Token()
	if err != nil || token != json.Delim('[') {
		err = errors.New("the response is not a JSON array of items")
		return nil, err
	}
	items := []ItemMetadata{}
	var listed identities
	for decoder.More() {
		err = ctx.Err()
		if err != nil {
			return nil, err
		}
		if len(items) >= c.policy.MaxItems {
			err = fmt.Errorf("the vault has more items than Policy.MaxItems (%d)", c.policy.MaxItems)
			return nil, err
		}
		var item ItemMetadata
		err = decoder.Decode(&item)
		if err != nil {
			err = fmt.Errorf("item %d of the response is not complete JSON of the expected shape", len(items)+1)
			return nil, err
		}
		err = listed.add(item)
		if err != nil {
			err = fmt.Errorf("item %d of the response %w", len(items)+1, err)
			return nil, err
		}
		items = append(items, item)
	}
	token, err = decoder.Token()
	if err != nil || token != json.Delim(']') || !completeJSON(decoder) {
		err = errors.New("the response is incomplete or has trailing data")
		return nil, err
	}
	err = ctx.Err()
	if err != nil {
		return nil, err
	}
	return items, nil
}

// decodeRows decodes one of an item's arrays, which name names.
func decodeRows[T any](ctx context.Context, name string, raw json.RawMessage, maximum int) ([]T, error) {
	result := []T{}
	matched := len(raw) == 0 || bytes.Equal(bytes.TrimSpace(raw), []byte("null"))
	if matched {
		return result, nil
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	token, err := decoder.Token()
	if err != nil || token != json.Delim('[') {
		err = fmt.Errorf("an item's %s are not a JSON array", name)
		return nil, err
	}
	for decoder.More() {
		err = ctx.Err()
		if err != nil {
			return nil, err
		}
		if len(result) >= maximum {
			err = fmt.Errorf("an item has more %s than Policy.MaxFields (%d)", name, maximum)
			return nil, err
		}
		var row T
		err = decoder.Decode(&row)
		if err != nil {
			err = fmt.Errorf("one of an item's %s has an unexpected shape", name)
			return nil, err
		}
		result = append(result, row)
	}
	token, err = decoder.Token()
	if err != nil || token != json.Delim(']') || !completeJSON(decoder) {
		err = fmt.Errorf("an item's %s are incomplete", name)
		return nil, err
	}
	return result, nil
}

func (c *Client) decodeItem(ctx context.Context, decoder *json.Decoder) (Item, error) {
	var raw struct {
		ItemMetadata
		Fields   json.RawMessage `json:"fields"`
		Files    json.RawMessage `json:"files"`
		Sections json.RawMessage `json:"sections"`
	}
	err := decoder.Decode(&raw)
	if err != nil {
		err = errors.New("an item in the response is not complete JSON of the expected shape")
		return Item{}, err
	}
	fields, err := decodeRows[Field](ctx, "fields", raw.Fields, c.policy.MaxFields)
	if err != nil {
		return Item{}, err
	}
	files, err := decodeRows[File](ctx, "files", raw.Files, c.policy.MaxFields)
	if err != nil {
		return Item{}, err
	}
	sections, err := decodeRows[Section](ctx, "sections", raw.Sections, c.policy.MaxFields)
	if err != nil {
		return Item{}, err
	}
	item := Item{ItemMetadata: raw.ItemMetadata, Fields: fields, Files: files, Sections: sections}
	return item, nil
}

// Get returns the selected items of vault by ID, with their secret values. It
// asks op for Policy.BatchSize at a time, and fails, returning none, unless
// every selected item matches the listed ID, title, vault and, when supplied
// by the listing, version. An empty selection runs nothing.
func (c *Client) Get(ctx context.Context, vault string, selected []ItemMetadata) (map[string]Item, error) {
	items, err := c.get(ctx, vault, selected)
	if err != nil {
		err = fmt.Errorf("onepassword: get items: %w", err)
		return nil, err
	}
	return items, nil
}

func (c *Client) get(ctx context.Context, vault string, selected []ItemMetadata) (map[string]Item, error) {
	if !validLabel(vault) {
		return nil, errVault
	}
	if len(selected) > c.policy.MaxItems {
		err := fmt.Errorf("%d items are selected, more than Policy.MaxItems (%d)", len(selected), c.policy.MaxItems)
		return nil, err
	}
	var checked identities
	for i, item := range selected {
		err := checked.add(item)
		if err != nil {
			err = fmt.Errorf("selected item %d %w", i+1, err)
			return nil, err
		}
	}
	result := map[string]Item{}
	remaining := c.policy.MaxNativeBytes
	for batch := range slices.Chunk(selected, c.policy.BatchSize) {
		size, err := c.getBatch(ctx, vault, batch, remaining, result)
		if err != nil {
			return nil, err
		}
		remaining -= size
	}
	err := ctx.Err()
	if err != nil {
		return nil, err
	}
	return result, nil
}

// getBatch adds the batch's items to result and returns the size of op's
// response, which may be at most remaining.
func (c *Client) getBatch(ctx context.Context, vault string, batch []ItemMetadata, remaining int, result map[string]Item) (int, error) {
	input := make([]map[string]string, len(batch))
	expected := map[string]ItemMetadata{}
	for i, item := range batch {
		input[i] = map[string]string{"id": item.ID}
		expected[item.ID] = item
	}
	payload, err := json.Marshal(input)
	if err != nil {
		return 0, err
	}
	if len(payload) > c.policy.MaxNativeBytes {
		err = fmt.Errorf("the IDs of a batch of %d items take more than Policy.MaxNativeBytes (%d); lower Policy.BatchSize", len(batch), c.policy.MaxNativeBytes)
		return 0, err
	}
	data, err := c.call(ctx, c.policy.ItemTimeout, []string{"item", "get", "-", "--vault", vault, "--format", "json", "--reveal"}, payload)
	if err != nil {
		return 0, err
	}
	size := len(data)
	if size > remaining {
		err = fmt.Errorf("the responses take more than Policy.MaxNativeBytes (%d) in total; raise it or select fewer items", c.policy.MaxNativeBytes)
		return 0, err
	}
	err = c.decodeBatch(ctx, data, expected, result)
	if err != nil {
		return 0, err
	}
	return size, nil
}

// decodeBatch adds the items in data, a JSON array or a stream of objects, to
// result. They must be the expected ones, each once and unchanged.
func (c *Client) decodeBatch(ctx context.Context, data []byte, expected map[string]ItemMetadata, result map[string]Item) error {
	data = bytes.TrimSpace(data)
	decoder := json.NewDecoder(bytes.NewReader(data))
	array := bytes.HasPrefix(data, []byte("["))
	if array {
		_, err := decoder.Token()
		if err != nil {
			err = errors.New("the response is not valid JSON")
			return err
		}
	}
	count := 0
	for count < len(expected) && decoder.More() {
		item, err := c.decodeItem(ctx, decoder)
		if err != nil {
			return err
		}
		listed, selected := expected[item.ID]
		if !selected {
			err = errors.New("the response has an item that was not selected")
			return err
		}
		if item.Title != listed.Title || item.Vault.ID != listed.Vault.ID || item.Version != nil && *item.Version < 1 || listed.Version != nil && (item.Version == nil || *item.Version != *listed.Version) {
			err = errors.New("an item's title, vault or version is not the one it was listed with; list the vault again")
			return err
		}
		_, repeated := result[item.ID]
		if repeated {
			err = errors.New("the response repeats an item")
			return err
		}
		result[item.ID] = item
		count++
	}
	if count < len(expected) {
		err := fmt.Errorf("the response is missing %d of the %d selected items in its batch", len(expected)-count, len(expected))
		return err
	}
	if array {
		token, err := decoder.Token()
		if err != nil || token != json.Delim(']') {
			err = errors.New("the response is incomplete or has more items than were selected")
			return err
		}
	}
	if !completeJSON(decoder) {
		err := errors.New("the response has data after the selected items")
		return err
	}
	return nil
}

// Section is a group of an item's fields.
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

// WithEnvironment sets op's whole environment, copied here. Nil, the default,
// inherits the caller's, and an empty slice passes none.
func WithEnvironment(value []string) Option {
	option := func(c *Client) { c.environment = slices.Clone(value) }
	return option
}

// WithAccount passes op --account, a name or an ID. Empty, the default, leaves
// the choice to op.
func WithAccount(value string) Option {
	option := func(c *Client) { c.account = value }
	return option
}

// Read returns the exact bytes an op:// secret reference resolves to, binary
// included and with no newline added. They are the secret itself. To read
// several fields of an item, or several items, use Get, which asks op once.
func (c *Client) Read(ctx context.Context, reference string) ([]byte, error) {
	data, err := c.read(ctx, reference)
	if err != nil {
		err = fmt.Errorf("onepassword: read reference: %w", err)
		return nil, err
	}
	return data, nil
}

func (c *Client) read(ctx context.Context, reference string) ([]byte, error) {
	if !strings.HasPrefix(reference, "op://") || len(reference) <= len("op://") || strings.ContainsFunc(reference, unicode.IsControl) {
		err := errors.New("the reference must start with op://, name a field and hold no control characters")
		return nil, err
	}
	if len(reference) > c.policy.MaxNativeBytes {
		err := fmt.Errorf("the reference is longer than Policy.MaxNativeBytes (%d)", c.policy.MaxNativeBytes)
		return nil, err
	}
	data, err := c.call(ctx, c.policy.ItemTimeout, []string{"read", "--no-newline", reference}, nil)
	return data, err
}

// Vault identifies the vault an item is in.
type Vault struct {
	ID   string `json:"id"`
	Name string `json:"name,omitempty"`
}

// File describes a file attached to an item. Pass Reference to Read for its
// content.
type File struct {
	ID        string   `json:"id"`
	Name      string   `json:"name"`
	Size      int64    `json:"size,omitempty"`
	Reference string   `json:"reference,omitempty"`
	Section   *Section `json:"section,omitempty"`
}
