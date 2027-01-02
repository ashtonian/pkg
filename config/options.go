package config

import (
	"context"
	"fmt"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"

	"github.com/ashtonian/pkg/config/internal/decode"
	"github.com/ashtonian/pkg/config/internal/input"
	"github.com/ashtonian/pkg/config/internal/jsontext"
	"github.com/ashtonian/pkg/config/internal/keypath"
	"github.com/ashtonian/pkg/config/internal/schema"
	"github.com/ashtonian/pkg/gowalker"
)

// Option configures [Load] and the pipeline a [Loader] runs again.
type Option func(*options)

// SecretPopulator fills `secret`-tagged fields on the target struct, a
// pointer to the freshly decoded config. It is a function, not an interface,
// so a caller wires any secret backend without this package importing it.
type SecretPopulator func(ctx context.Context, target any) error

// Validator validates the decoded config. A go-playground *validator.Validate
// satisfies it, as does any wrapper with a Struct method. A validator that
// also has StructCtx(ctx, v) error is called through that instead, with the
// load's ctx.
type Validator interface {
	Struct(v any) error
}

type options struct {
	knownVariables map[string]bool
	variableFilter func(string) bool
	variableClaims []variableClaim
	keyClaims      keyClaims
	envPrefixes    []string // an schema.EnvPrefixList; empty: the environment is not read
	environ        func() []string
	files          []fileSource
	maxFileBytes   int64             // the most a load reads of one config file
	fileParsers    map[string]Parser // by lower-case name suffix; nil removes one
	defaults       map[string]any
	base           []providerSource
	overrides      []providerSource
	decodeHooks    []decode.Hook
	unknownKeys    func(context.Context, *UnknownKeysError) error // nil: any fails the load
	shadowedInputs func(context.Context, *ShadowedInputsError) error
	secrets        SecretPopulator
	postLoad       []postLoadHook
	skipValid      bool
	validator      Validator
	logger         *slog.Logger
	provenance     bool // record origins: LoadSnapshot, or WithProvenance
	// inputDigests is a Loader's HMAC key: the load records every source's
	// inputs, digested, for the next load to compare with.
	inputDigests []byte
}

// findsShadowed reports a load that finds shadowed inputs: one whose
// snapshot lists them, a Loader's, or one a handler judges them for.
func (o *options) findsShadowed() bool {
	findsShadowed := o.provenance || o.inputDigests != nil || o.shadowedInputs != nil
	return findsShadowed
}

// claimsUnknown reports a load with a source under WithUnknownEntries,
// whose claims need the defaults the sources merge over.
func (o *options) claimsUnknown() bool {
	claims := func(p providerSource) bool { return p.claimsUnknown }
	claimsUnknown := slices.ContainsFunc(o.base, claims) || slices.ContainsFunc(o.overrides, claims)
	return claimsUnknown
}

type fileSource struct {
	path     string
	required bool
	// pipe keeps path, when it is not a regular file, to one read at a time
	// across loads.
	pipe *pipeReads
	// held is what path, a pipe, held for the load a reload follows; nil in
	// any other load.
	held pipedFile
}

func newFileSource(path string, required bool) fileSource {
	source := fileSource{path: path, required: required, pipe: &pipeReads{}}
	return source
}

// providerSource is one base or override source: a provider read
// through parser, or, when entries is set, stored entries in the key
// grammar (WithBaseEntries).
type providerSource struct {
	withhold bool
	rejected func(context.Context, []KeyError) error
	// claimsUnknown is set by WithUnknownEntries, whose report receives the
	// keys the source sets that no field reads.
	claimsUnknown bool
	unknown       func(context.Context, []UnknownKey) error
	provider      Provider
	parser        Parser
	// reads keeps provider, when its reads take no context, to one read at
	// a time across loads. An entry source has none: its read takes one.
	reads   *plainReads
	entries func(context.Context) (map[string]any, error)
}

// postLoadHook is a [WithPostLoad] callback with its config type erased, so
// Option stays non-generic; target is the *T it was written for, checked
// before a load reads anything.
type postLoadHook struct {
	target reflect.Type
	run    func(ctx context.Context, cfg any) error
}

func buildOptions(opts []Option) *options {
	o := &options{maxFileBytes: DefaultMaxFileBytes}
	for _, opt := range opts {
		opt(o)
	}
	if o.environ == nil {
		o.environ = os.Environ
	}
	builtin := builtinFileParsers()
	if o.fileParsers == nil {
		o.fileParsers = make(map[string]Parser, len(builtin))
	}
	for suffix, p := range builtin {
		_, set := o.fileParsers[suffix]
		if !set {
			o.fileParsers[suffix] = p
		}
	}
	return o
}

// builtinFileParsers are the parsers files take unless [WithFileParser]
// replaces them. None is for "": a file no suffix matches is YAML (see
// fileParser).
func builtinFileParsers() map[string]Parser {
	parsers := map[string]Parser{
		".yaml": yamlParser{},
		".yml":  yamlParser{},
		".json": jsontext.Parser{},
	}
	return parsers
}

// fileParser is the parser for the file at path: the one registered for the
// longest suffix of its name. registered is false when none is, and the
// parser is then YAML's.
func (o *options) fileParser(path string) (p Parser, registered bool) {
	name := strings.ToLower(filepath.Base(path))
	var best Parser
	bestLen := -1
	for suffix, p := range o.fileParsers {
		if p != nil && len(suffix) > bestLen && strings.HasSuffix(name, suffix) {
			best, bestLen = p, len(suffix)
		}
	}
	if best == nil {
		return yamlParser{}, false
	}
	return best, true
}

// followFiles makes the load one that follows the load that read loaded. A
// file that loaded once cannot silently drop out of a reload: it is required,
// and a pipe that has nothing more to say still holds what it held.
func (o *options) followFiles(loaded loadedFiles) {
	for i := range o.files {
		file, ok := loaded[o.files[i].path]
		if ok {
			o.files[i].required = true
			o.files[i].held = file.piped
		}
	}
}

func (o *options) filePaths() []string {
	paths := make([]string, 0, len(o.files))
	for _, f := range o.files {
		paths = append(paths, f.path)
	}
	return paths
}

// WithFile adds an optional config file. A missing file is skipped; one that
// exists but cannot be read fails the load with [ErrFileRead], and one the
// file parser rejects fails it with [ErrFileParse]. Files merge in the order
// added, a later file winning on a shared key.
//
// Under a reloader, a file that loaded once is required from then on: a
// reload that finds it gone fails and keeps the previous config rather than
// quietly reverting its keys to lower-precedence values.
//
// A load reads at most [WithMaxFileBytes] of a file and fails with
// [ErrFileRead] on one that holds more.
//
// The path may be other than a regular file, a pipe say. A load waits for
// what writes it; one whose context ends first fails as any load its context
// stops does, not with [ErrFileRead]. Its read goes on, a goroutine and a
// descriptor once the pipe is open, and the next load through the same option
// takes it over, with whatever it has read: nothing a writer sends is lost,
// and one read at most is out. Loads through separate options each read the
// pipe, and share its bytes when they overlap. Such a path yields its bytes
// once: a load keeps no digest of it ([Loaded.FileDigest]) and a reloader
// does not watch it.
//
// A pipe that yields nothing fails the load with [ErrFileRead]: what writes
// it failed, or an earlier load read it, and loading it as an empty file
// would leave its keys at their defaults. A reload instead keeps what the
// pipe held for the load it follows, so a file given as --config <(cmd) stays
// as it was at startup while the other sources reload.
func WithFile(path string) Option {
	source := newFileSource(path, false)
	option := func(o *options) {
		o.files = append(o.files, source)
	}
	return option
}

// WithFiles adds several optional config files, merged in order. Each
// follows the [WithFile] rules. The paths are copied when WithFiles is
// called, so reusing the caller's slice changes neither what a load reads
// nor what a [Loader] built from the option reads and a reloader watches.
func WithFiles(paths ...string) Option {
	option := withFiles(paths, false)
	return option
}

// WithRequiredFile adds a config file that must exist: a missing or
// unreadable file fails the load with [ErrFileRead], one the file parser
// rejects with [ErrFileParse].
func WithRequiredFile(path string) Option {
	source := newFileSource(path, true)
	option := func(o *options) {
		o.files = append(o.files, source)
	}
	return option
}

// WithRequiredFiles adds several required config files, merged in order,
// copying the paths as [WithFiles] does.
func WithRequiredFiles(paths ...string) Option {
	option := withFiles(paths, true)
	return option
}

// withFiles owns its files from the call on: a Loader replays the option
// on every reload, and the watch reads its paths once.
func withFiles(paths []string, required bool) Option {
	files := make([]fileSource, 0, len(paths))
	for _, p := range paths {
		source := newFileSource(p, required)
		files = append(files, source)
	}
	option := func(o *options) {
		o.files = append(o.files, files...)
	}
	return option
}

// WithFileParser parses the config files whose names end in suffix with p,
// any koanf parser: WithFileParser(".toml", toml.Parser()). Each file takes
// the parser of the longest suffix its name ends in, ignoring case, so files
// of different formats load together. Built in, .yaml and .yml parse as YAML,
// .json as JSON, and any other file as YAML; the suffix "" names every file
// no longer suffix matches, so WithFileParser("", p) changes that default. A
// suffix without its leading dot gets one. A nil p removes suffix's parser,
// leaving its files to a shorter suffix.
//
// [YAMLParser] is the built-in YAML parser, for another suffix. The JSON parser
// reads one object. Integers decode as integers, a key set
// twice in one object fails the load, and a parse error names its line. The
// YAML parser reads one document and refuses a file holding more, and a key
// with nothing after it sets nothing, where a written null clears. The error
// for a file read as YAML only because its suffix has no parser says so.
func WithFileParser(suffix string, p Parser) Option {
	suffix = strings.ToLower(suffix)
	if suffix != "" && !strings.HasPrefix(suffix, ".") {
		suffix = "." + suffix
	}
	option := func(o *options) {
		if o.fileParsers == nil {
			o.fileParsers = map[string]Parser{}
		}
		o.fileParsers[suffix] = p
	}
	return option
}

// WithEnvPrefix enables environment variables named PREFIX_<KEY>, the key
// path upper-cased with "." → "_" (APP_DB_MAX_CONNS sets db.max_conns). An
// empty variable is not set: the key keeps its default or a lower source's
// value. The environment is not read without a prefix. WithEnvPrefix(p) is
// WithEnvPrefixes(p).
func WithEnvPrefix(prefix string) Option {
	option := WithEnvPrefixes(prefix)
	return option
}

// WithEnvPrefixes enables environment variables under each prefix, most
// specific first: for every key, the first prefix whose variable is set wins,
// then the names the field's env tag lists. A binary that runs several
// services reads a shared layer beneath each service's own:
//
//	config.WithEnvPrefixes("APP_WORKER", "APP") // APP_WORKER_DB_HOST, then APP_DB_HOST
//
// The environment stays one source, between the config files and the
// override providers. A prefix's trailing "_" is optional; empty and repeated
// prefixes are left out, and with none left the environment is not read. The
// last call wins.
//
// A variable two keys could read, under one prefix or across two
// (APP_WORKER_DB_HOST is db.host under APP_WORKER and worker.db.host under
// APP), fails the load naming every reading. So does setting a whole map or
// format:"json" section and a key beneath it, under one prefix or two. A
// variable under a prefix that no key reads under any prefix is unknown (see
// [WithUnknownKeys]); claim the shared prefix's variables only other services
// read with [WithVariablesOf], [WithVariableFilter] or [WithKnownVariables].
func WithEnvPrefixes(prefixes ...string) Option {
	list := schema.EnvPrefixList(prefixes)
	option := func(o *options) {
		o.envPrefixes = list
	}
	return option
}

// WithEnviron sets where environment variables are read from: a function
// returning "NAME=value" entries, as [os.Environ] does, called on every load
// and reload. The default is os.Environ. Tests and examples pass a fixed list;
// a deployment adapter can pass variables gathered elsewhere.
func WithEnviron(environ func() []string) Option {
	option := func(o *options) {
		o.environ = environ
	}
	return option
}

// WithDefaults adds programmatic default values keyed by dot-path
// (e.g. "server.port"); they override the code defaults ([Defaulter]) and tags. Repeated calls merge,
// a later call winning on a shared key. The values are deep-copied when
// WithDefaults is called — every map key and value, slice, array and pointer
// target reachable through exported fields, those an unexported embedded
// struct promotes included — so changing the caller's data afterwards
// changes nothing, including what a [Loader] built from the option reads
// later. Other unexported struct fields, channels and functions are copied
// by value.
func WithDefaults(defaults map[string]any) Option {
	snapshot := Clone(defaults)
	option := func(o *options) {
		if o.defaults == nil {
			o.defaults = make(map[string]any, len(snapshot))
		}
		maps.Copy(o.defaults, snapshot)
	}
	return option
}

// WithBaseProvider adds p, any koanf provider or one of your own, loaded
// above the defaults and below the config files — the place for a remote
// store (Consul, etcd, S3) that local files and the environment refine. parser is nil for a provider that
// returns a map (Read), or the parser for one that returns bytes
// (ReadBytes): a file, an HTTP body. [YAMLParser] is the one for YAML. Base
// providers load in the order added.
//
// A provider that implements [ContextProvider] is read with the load's
// context. A provider whose read fails or panics fails the load with
// [ErrSource], and a reloader keeps the config it has; a panic's stack is
// logged at Error through [WithLogger]'s logger. Source options such as
// [WithInvalidEntries] apply only to this provider.
func WithBaseProvider(p Provider, parser Parser, opts ...SourceOption) Option {
	s := providerSource{provider: p, parser: parser, reads: newPlainReads()}
	for _, opt := range opts {
		opt(&s)
	}
	option := func(o *options) {
		o.base = append(o.base, s)
	}
	return option
}

// WithOverrideProvider adds p, any koanf provider or one of your own, loaded
// above the environment, at the highest precedence — the place for explicit CLI flags (see the
// kongprovider package) and other operator overrides. Override providers
// load in the order added, a later one winning on a shared key. parser,
// [ContextProvider] and failures follow [WithBaseProvider].
func WithOverrideProvider(p Provider, parser Parser, opts ...SourceOption) Option {
	s := providerSource{provider: p, parser: parser, reads: newPlainReads()}
	for _, opt := range opts {
		opt(&s)
	}
	option := func(o *options) {
		o.overrides = append(o.overrides, s)
	}
	return option
}

// DecodeHook is a function [WithDecodeHook] takes, of one of three shapes. Each
// is called for a value about to be set, and told where it comes from and where
// it goes: by type with the value, by kind with the value, or as a
// reflect.Value of each, from holding the value.
//
// It returns the value to set in its place, which is the one it was given when
// the hook has nothing to say about it. It may return any value a source could
// hold there; a [reflect.Value] stands for what it holds. Returning nil leaves
// the field unset.
//
// The to a hook by value gets can be set, and a hook that sets it returns nil.
//
// No hook is called for a null. One added after a hook that returned nil is
// still called: its from is the type of an empty interface, reflect.Invalid or a
// reflect.Value that is not valid, and its data nil.
type DecodeHook interface {
	~func(from, to reflect.Type, data any) (any, error) |
		~func(from, to reflect.Kind, data any) (any, error) |
		~func(from, to reflect.Value) (any, error)
}

// WithDecodeHook adds a hook that sees every value before it is decoded. Hooks
// run in the order added, each given what the one before it returned, and
// config converts what the last returns. So a hook can take over a conversion
// config would otherwise make or refuse: splitting a slice on ";", say, reading
// a number as seconds, or decoding a custom type from a map.
func WithDecodeHook[H DecodeHook](hook H) Option {
	option := func(o *options) {
		o.decodeHooks = append(o.decodeHooks, decodeHookOf(hook))
	}
	return option
}

// WithUnknownKeys decides what a load does with input no field reads: keys a
// config file, provider or WithDefaults sets that no field decodes, and
// environment variables under a [WithEnvPrefixes] prefix that name no key
// under any of them.
// handle is called with them whenever there are any, at every [Load] and
// every reload, each with the key or variable it most likely misspells. A
// nil return lets the load go on without them; an error fails it with
// [ErrValidation], the error kept as its cause. Return unknown to fail as the
// default does, or a copy holding only the keys that matter:
//
//	config.WithUnknownKeys(func(ctx context.Context, unknown *config.UnknownKeysError) error {
//	    logger.WarnContext(ctx, "config input no field reads", "error", unknown)
//	    return nil
//	})
//
// Without it, a load fails on unknown input, naming each key (server.prot,
// items[0].prot, named["primary"].prot) and each variable (APP_SERVER_PROT),
// so a misspelling cannot leave a service running on the default it was meant
// to override. A nil handle restores that default. Claim the variables other
// programs read under the same prefix with [WithVariablesOf],
// [WithKnownVariables] or [WithVariableFilter]: a claimed variable is not
// unknown.
//
// The decoder reports the keys it did not use while it decodes the merged
// sources, so the check follows decoding exactly: into slice elements and map
// entries of structs, through squashed structs, and past input a decode hook
// or a self-decoding type consumes. A map's own keys, anything beneath an
// interface, and keys a config:",remain" field collects are accepted. A
// section no field holds is one key (legacy, not legacy.old). The merged tree
// does not record which source set a key, so keys are named, not their
// sources; values are never reported. Keys a source under
// [WithUnknownEntries] claims go to that source's report, and handle sees
// only the rest.
//
// A top-level key beginning with x- is accepted and reported nowhere: it is
// the source's own, such as the section holding a YAML anchor. It is an
// unknown key like any other when the config has a top-level key or alias
// beginning with x-, which it may misspell.
func WithUnknownKeys(handle func(ctx context.Context, unknown *UnknownKeysError) error) Option {
	option := func(o *options) {
		o.unknownKeys = handle
	}
	return option
}

// WithAllowUnknownKeys lets a load succeed when a source sets a key no field
// decodes, or the environment a variable under the prefix that names no key —
// for a file or a prefix shared with another program — by accepting every one
// silently. Use [WithUnknownKeys] to accept them and still report them.
func WithAllowUnknownKeys() Option {
	option := WithUnknownKeys(acceptUnknown)
	return option
}

func acceptUnknown(context.Context, *UnknownKeysError) error { return nil }

// unknownInput is the load's verdict on input no field reads: the keys the
// decoder left unused in merged, and the variables under env's prefixes that
// named no key. Without a handler, either fails the load.
func (o *options) unknownInput(ctx context.Context, root reflect.Type, node *schema.Node, merged map[string]any, unused []keypath.Path, env schema.Env, variables []string, additional []UnknownKey) (*UnknownKeysError, error) {
	if len(unused) == 0 && len(variables) == 0 && len(additional) == 0 {
		return nil, nil
	}
	unknown := &UnknownKeysError{Type: root, Keys: slices.Clone(additional)}
	for _, at := range unused {
		unknown.Keys = append(unknown.Keys, UnknownKey(input.UnusedKey(node, at)))
	}
	for _, name := range variables {
		variable := UnknownKey{Key: name, Hint: env.ElementHint(name)}
		if variable.Hint == "" {
			variable.Suggestion = env.Closest(name)
		}
		unknown.Variables = append(unknown.Variables, variable)
	}
	byKey := func(a, b UnknownKey) int {
		n := strings.Compare(a.Key, b.Key)
		return n
	}
	slices.SortFunc(unknown.Keys, byKey)
	unknown.Keys = slices.Compact(unknown.Keys)
	slices.SortFunc(unknown.Variables, byKey)
	if o.unknownKeys == nil {
		return nil, unknown
	}
	err := o.unknownKeys(ctx, unknown.clone())
	if err != nil {
		return nil, err
	}
	return unknown, nil
}

// WithSecretPopulator sets the secret resolver. It runs after decoding with
// the load's context and a pointer to the decoded config; its error or panic
// fails the load with [ErrSecretProvider]. So does a load without one whose
// type has a secret tag that isn't ,optional, naming each such key: the field
// would otherwise hold only what the sources set.
func WithSecretPopulator(p SecretPopulator) Option {
	option := func(o *options) {
		o.secrets = p
	}
	return option
}

// WithPostLoad registers a hook that runs after decoding and secret
// resolution, and before validation: the place for derivation and
// normalization decode hooks cannot express — collapsing a shorthand into its
// canonical form, expanding a profile into the knobs it stands for, deriving
// a default from the host.
//
// Because the hook runs inside the load, a reloader applies it on every
// reload before deciding whether to swap, so normalization is covered by
// validate-before-swap. The same work done after Load returns is not: under a
// reloader the new config is already live by the time it fails.
//
// The hook mutates *cfg in place. Its error fails the load with
// [ErrPostLoad] and, under a reloader, keeps the previous config. Hooks run
// in registration order; the first error stops the chain. A hook written for
// a type other than the one loaded fails the load before any source is read.
func WithPostLoad[T any](fn func(ctx context.Context, cfg *T) error) Option {
	hook := postLoadHook{target: reflect.TypeFor[*T]()}
	if fn != nil {
		hook.run = func(ctx context.Context, cfg any) error {
			err := fn(ctx, cfg.(*T))
			return err
		}
	}
	option := func(o *options) {
		o.postLoad = append(o.postLoad, hook)
	}
	return option
}

// WithValidator sets the validator. nil restores the default: a
// go-playground validator that names fields by config key. Register
// [FieldName] on a custom go-playground validator to get the same naming.
func WithValidator(v Validator) Option {
	option := func(o *options) {
		o.validator = v
	}
	return option
}

// WithSkipValidation disables validation — the validator, validate:"required"
// included, and every Validate method (see [Validatable]). Unknown keys still
// fail the load; [WithUnknownKeys] decides those separately.
func WithSkipValidation() Option {
	option := func(o *options) {
		o.skipValid = true
	}
	return option
}

// WithLogger sets the logger for load diagnostics: at debug level the sources
// loaded, and environment variables that are empty or that a [WithUnknownKeys]
// handler accepted, at warn level the keys set under a former name, and the
// stack of a source that panics. A load given none, or a nil one, logs
// nothing: its error and [Snapshot] say what a program acts on. A program
// that builds its logger from the config gives the load a logger whose level
// is a [slog.LevelVar], and sets the level once the config has loaded.
func WithLogger(logger *slog.Logger) Option {
	option := func(o *options) {
		o.logger = logger
	}
	return option
}

// log is WithLogger's logger, or one that discards.
func (o *options) log() *slog.Logger {
	if o.logger != nil {
		return o.logger
	}
	discard := slog.New(slog.DiscardHandler)
	return discard
}

// checkGiven refuses an option given nil where a load needs something to call.
func (o *options) checkGiven() error {
	for _, sources := range []struct {
		name string
		list []providerSource
	}{
		{"base", o.base},
		{"override", o.overrides},
	} {
		for i, source := range sources.list {
			if source.provider == nil && source.entries == nil {
				err := fmt.Errorf("%w: %s provider %d is nil", ErrOption, sources.name, i)
				return err
			}
		}
	}
	for i, hook := range o.decodeHooks {
		if hook == nil {
			err := fmt.Errorf("%w: WithDecodeHook hook %d is nil", ErrOption, i)
			return err
		}
	}
	for i, hook := range o.postLoad {
		if hook.run == nil {
			err := fmt.Errorf("%w: WithPostLoad hook %d is nil", ErrOption, i)
			return err
		}
	}
	return nil
}

// checkHookTypes reports a post-load hook written for a type other than cfg,
// or for a pointer to a config type.
func (o *options) checkHookTypes(cfg reflect.Type) error {
	for i, h := range o.postLoad {
		err := schema.RefusePointer(h.target.Elem())
		if err != nil {
			err = fmt.Errorf("%w %d: %w", ErrPostLoad, i, err)
			return err
		}
		if h.target != cfg {
			err = fmt.Errorf("%w %d is for %s, the load produces %s", ErrPostLoad, i, gowalker.TypeText(h.target), gowalker.TypeText(cfg))
			return err
		}
	}
	return nil
}
