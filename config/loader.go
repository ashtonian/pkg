package config

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"fmt"
	"log/slog"
	"slices"
)

// Loader runs [Load]'s pipeline with one set of options any number of times.
// Each load returns a [Loaded], which remembers what the load read, so that
// [Loaded.Reload] can say what changed since. A reloader is built on one; a
// caller that decides for itself when to load again can use it directly.
//
// A Loader does not change once built: its methods may be called from several
// goroutines, as far as the providers and hooks among its options allow.
type Loader[T any] struct {
	opts []Option
	// digestKey keys the digests of what each source set, so that a load is
	// compared with an earlier one without keeping a value.
	digestKey []byte
	files     []string
	logger    *slog.Logger
}

// NewLoader returns a Loader for the config type T and opts, the options
// [Load] takes. It reads nothing.
func NewLoader[T any](opts ...Option) *Loader[T] {
	owned := slices.Clone(opts)
	o := buildOptions(owned)
	digestKey := make([]byte, sha256.Size)
	_, _ = rand.Read(digestKey) // never fails: crypto/rand crashes the program instead
	loader := &Loader[T]{opts: owned, digestKey: digestKey, files: o.filePaths(), logger: o.logger}
	return loader
}

// Files returns the config files the options name, in the order they merge,
// whether or not they exist: what to watch for a change.
func (l *Loader[T]) Files() []string {
	files := slices.Clone(l.files)
	return files
}

// Logger returns the logger [WithLogger] gave, nil when it gave none.
func (l *Loader[T]) Logger() *slog.Logger {
	return l.logger
}

// Load runs the pipeline as [Load] does and fails as it does, a panic in the
// caller's code included. The result's Snapshot lists the inputs a
// higher-precedence source outranks.
func (l *Loader[T]) Load(ctx context.Context) (*Loaded[T], error) {
	loaded, err := l.load(ctx, nil, nil)
	return loaded, err
}

// load runs the pipeline and, after prev, follows the files prev read and
// lists what changed since; prev is nil for a first load. at follows the
// load's stages for a load that recovers a panic (see reload).
func (l *Loader[T]) load(ctx context.Context, prev *Loaded[T], at *progress) (*Loaded[T], error) {
	o := buildOptions(l.opts)
	o.inputDigests = l.digestKey
	if prev != nil {
		o.followFiles(prev.files)
	}
	result, err := load[T](ctx, o, at)
	if err != nil {
		return nil, err
	}
	loaded := &Loaded[T]{
		Snapshot: Snapshot[T]{Config: result.cfg, Provenance: result.origins, UnknownKeys: result.unknown, Shadowed: result.shadowed, FormerKeys: result.former},
		loader:   l,
		files:    result.files,
	}
	if result.inputs == nil {
		return loaded, nil // a zero Loader's: no options, so no source to compare
	}
	at.enter(compareStage)
	if prev != nil {
		loaded.ShadowedChanges = result.inputs.changedSince(prev.inputs)
	}
	loaded.inputs = result.inputs.bySource()
	return loaded, nil
}

// Loaded is what one load by a [Loader] read. It holds no source's values
// beyond the config itself, and what it remembers of them is keyed digests,
// with one exception: of a config path that is a pipe it keeps the bytes it
// read, which a reload cannot read again. Printing a Loaded does not show
// them.
type Loaded[T any] struct {
	// Snapshot is what the load read, as [LoadSnapshot] returns it. Its
	// Provenance is recorded when the options include [WithProvenance].
	Snapshot Snapshot[T]
	// ShadowedChanges lists the inputs that changed since the load this one
	// reloaded, while a higher-precedence source holds their key: a key a
	// source set anew, changed or removed to no effect. It is nil for a load
	// [Loader.Load] returned.
	ShadowedChanges []Shadow

	loader *Loader[T]
	files  loadedFiles
	inputs map[string]sourceInputs
}

// Reload runs the pipeline again and returns what it read this time, with
// ShadowedChanges filled in. l does not change, so a caller that rejects the
// result reloads l again.
//
// A config file l read is required: a reload that finds it gone fails with
// [ErrFileRead] rather than quietly reverting its keys to lower-precedence
// values. A pipe l read that yields nothing more keeps what it held (see
// [WithFile]).
//
// A panic is an error here, where [Loader.Load] passes it on: the caller
// holds a config to keep using. Whatever panics in the pipeline, a hook, a
// handler or a method of the caller's or this package's own code, fails the
// reload with the category an error from the same stage carries:
// [ErrPostLoad] for a post-load hook, [ErrSource] for a [WithInvalidEntries]
// report, [ErrValidation] for decoding, a SetDefaults and validation. The
// error names the stage and not what the code panicked with, which may quote
// a value. The stack is logged at Error, as "config reload panicked", to the
// logger [WithLogger] gave.
func (l *Loaded[T]) Reload(ctx context.Context) (*Loaded[T], error) {
	if l.loader == nil {
		err := fmt.Errorf("%w: Reload of a Loaded that no Loader returned", ErrOption)
		return nil, err
	}
	loaded, err := l.loader.reload(ctx, l)
	return loaded, err
}

// Loader returns the Loader whose load l is, and nil for a Loaded no Loader
// returned. Its [Loader.Files] are the files to watch for a change to what l
// read.
func (l *Loaded[T]) Loader() *Loader[T] {
	return l.loader
}

// FileDigest returns the SHA-256 of the bytes the load parsed from the config
// file at path, one of [Loader.Files], and whether the load holds one: it
// read that file, and the path is a regular file. Any other path, a pipe
// say, yields its bytes once, so the load keeps no digest of it. Comparing
// the digest with the file now tells whether the file has changed since,
// which a watch started after the load cannot.
func (l *Loaded[T]) FileDigest(path string) ([sha256.Size]byte, bool) {
	file := l.files[path]
	return file.digest, file.regular
}
