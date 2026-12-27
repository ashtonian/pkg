package config

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"path/filepath"
	"reflect"
	"slices"
	"strings"

	"github.com/ashtonian/pkg/config/internal/cfgerr"
	"github.com/ashtonian/pkg/config/internal/defaults"
	"github.com/ashtonian/pkg/config/internal/input"
	"github.com/ashtonian/pkg/config/internal/schema"
	"github.com/ashtonian/pkg/config/internal/validate"
	"github.com/go-viper/mapstructure/v2"
)

// Load builds a configuration of type T: it merges the sources in
// precedence order, decodes them into a new T — failing on a key no field
// decodes, unless [WithUnknownKeys] decides otherwise — then resolves
// secrets, runs the post-load hooks, validates with the validator and, when
// *T is [Validatable], with its Validate method.
//
// Source precedence, highest first:
//
//  1. Override providers ([WithOverrideProvider], including kongprovider's CLI flags)
//  2. Environment variables ([WithEnvPrefix], [WithEnvPrefixes])
//  3. Config files ([WithFile], [WithRequiredFile]), a later file winning
//  4. Base providers ([WithBaseProvider])
//  5. Programmatic defaults ([WithDefaults])
//  6. Code defaults ([Defaulter])
//  7. Struct-tag defaults (default:"value")
//
// ctx reaches the secret populator, every post-load hook, a context-aware
// validator and every [ContextProvider]. Once ctx ends no further stage
// runs: a load whose context has ended reads no source and calls nothing of
// the caller's, and one that ends mid-load stops before the next provider
// or file, the environment, decoding, the variable filter, a report
// callback, the secret populator, the next post-load hook or validation,
// returning an error that wraps ctx.Err()
// and its [context.Cause]. A stage already running observes ctx itself.
//
// Keys match fields regardless of letter case, as decoding does. Each
// source's keys are rewritten into the fields' own spelling before the
// sources merge, so a higher source wins whatever case it used; a source that
// spells one field two ways fails with [ErrValidation]. An element struct's
// `default` tags apply to every map entry and slice element the sources
// create, below what they set.
//
// Every error wraps one category sentinel ([ErrFileRead], [ErrFileParse],
// [ErrSource], [ErrSecretProvider], [ErrPostLoad], [ErrValidation]) and its
// cause, so errors.Is and errors.As reach either. The errors this package
// writes quote no value meant for a sensitive field: a decode failure on a
// field that is, or could hold, a sensitive value — a decode hook's failure
// included — names the field, its type and at most the kind of value given,
// and a parse failure names the source and line and never quotes it (see
// [ParseError]). A failure on an ordinary field keeps its decoder's message,
// which may quote the value (time.Parse does). Errors returned by the
// caller's own providers, secret populator, post-load hooks, validator and
// Validate method are passed through as they were written.
//
// T is the config struct itself: a pointer to one fails with [ErrSchema], here
// and wherever else this package takes the config type.
func Load[T any](ctx context.Context, opts ...Option) (*T, error) {
	o := buildOptions(opts)
	o.provenance = false // Load returns no snapshot to carry it
	l, err := load[T](ctx, o, nil)
	return l.cfg, err
}

// Decode builds a T from data — nested maps keyed by field key, as a parsed
// document or a plugin's settings block holds them — through the pipeline
// Load runs: tag defaults beneath it, aliases and separators, strict keys,
// decode hooks, secrets, post-load hooks and validation. data loads as a base
// provider and is copied; opts add to the load as they add to Load's, and a
// source they add loads above data. As in Load, a secret tag needs a
// [WithSecretPopulator] or ,optional, even when data holds its value.
//
//	type Plugin struct {
//	    Name    string        `config:"name" validate:"required"`
//	    Timeout time.Duration `config:"timeout" default:"5s"`
//	}
//	p, err := config.Decode[Plugin](ctx, map[string]any{"name": "audit"})
func Decode[T any](ctx context.Context, data map[string]any, opts ...Option) (*T, error) {
	src, err := NewMapProvider(func(context.Context) (map[string]any, error) { return data, nil }, "")
	if err != nil {
		return nil, err
	}
	p, err := Load[T](ctx, append([]Option{WithBaseProvider(src, nil)}, opts...)...)
	return p, err
}

// merger collects one load's sources into merged. Each source's tree is read
// whole and its struct keys rewritten into the fields' own spelling
// (input.KeyWalk), so precedence holds whatever letter case a source used. Every
// source is read and prepared before any merges (see mergeLayers).
// With provenance or shadowed-input reporting, origins records what set
// each value as the trees merge; with shadowed-input reporting, inputs
// records what each non-default source set.
type merger struct {
	merged     map[string]any // the merge so far, the merger's own (see input.Merge)
	root       reflect.Type
	schema     *schema.Node
	sources    []string
	aliased    []FormerKey // keys sources set under an alias tag's name, by source
	origins    *originNode // nil unless the load attributes values or finds shadowed inputs
	provenance bool        // origins holds all provenance reads, not only what shadow detection does
	inputs     *inputs     // nil unless the load finds shadowed inputs
	// unkeyed is the config:"-" fields of the typed sections the merge
	// keeps, set on the decoded config (see input.UnkeyedSections).
	unkeyed input.UnkeyedSections
	// keyClaims drops the entries naming keys a WithKeysOf type reads.
	keyClaims keyClaims
	// logger logs where a source that panicked was (see cfgerr.Recover), and
	// that a reload kept what a pipe held.
	logger *slog.Logger
	// at is told the stages the merge enters; nil where no load follows them.
	at *progress
}

// newMerger returns a merger that has merged nothing.
func newMerger(root reflect.Type, node *schema.Node, logger *slog.Logger) *merger {
	l := &merger{merged: map[string]any{}, root: root, schema: node, logger: logger}
	return l
}

// rewrite is data as it merges: maps keyed by anything but strings keyed
// by their text, and every key naming a field spelled as the field is.
func (l *merger) rewrite(name string, data map[string]any) (map[string]any, error) {
	rewrite, err := l.walk(&input.KeyWalk{Schema: l.schema}, name, data)
	return rewrite, err
}

// walk is rewrite through w, which then holds what the walk recorded.
func (l *merger) walk(w *input.KeyWalk, name string, data map[string]any) (map[string]any, error) {
	tree, err := w.Source(name, l.root, data)
	if err != nil {
		return nil, err
	}
	l.noteAliased(name, w.Aliased)
	return tree, nil
}

// noteAliased records the keys the source called name set under an alias
// tag's name.
func (l *merger) noteAliased(name string, keys []input.AliasedKey) {
	for _, k := range keys {
		l.aliased = append(l.aliased, FormerKey{Key: k.Key, Former: k.Former, Source: name})
	}
}

// merge merges tree into the load and, when the load attributes values, the
// same tree into the origins, so what merges and what is attributed are one
// tree. A source's rank is its position in the merge. Without provenance the
// origins serve shadow detection alone, which defaults never take part in:
// they merge first, so they hold nothing a source set.
func (l *merger) merge(name string, tree map[string]any, label labeler) {
	l.mergeSource(name, tree, nil, label)
}

// mergeSource is merge for a source whose walk recorded unkeyed, the
// config:"-" fields of the typed sections it sets.
func (l *merger) mergeSource(name string, tree map[string]any, unkeyed []input.UnkeyedFields, label labeler) {
	input.Merge(tree, l.merged)
	l.unkeyed.Merge(tree, unkeyed)
	rank := len(l.sources)
	if l.origins != nil && (l.provenance || !label.defaults()) {
		l.origins.merge(tree, &originMerge{label: label, rank: rank, provenance: l.provenance})
	}
	if l.inputs != nil {
		l.inputs.add(name, rank, tree, label)
	}
	l.sources = append(l.sources, name)
}

// readProvider reads a provider — a map, or bytes through parser — or an
// entry source, and prepares it. A read that fails or panics is ErrSource
// with the provider's error; bytes the parser rejects are ErrSource with a
// *ParseError; a read that takes no context is left behind when ctx ends
// (see callRead). When the load attributes values, an OriginProvider's
// annotations name the source of each value; any other provider is src's
// own.
func (l *merger) readProvider(ctx context.Context, name string, p providerSource, src Source) (*layer, error) {
	if p.entries != nil {
		provider, err := l.readEntries(ctx, name, p, src)
		return provider, err
	}
	op, ok := p.provider.(OriginProvider)
	if ok && p.parser == nil && (l.provenance || l.inputs != nil) {
		var data map[string]any
		var annotations map[string]Source
		err := cfgerr.Recover(ctx, l.logger, name, func() error {
			var readErr error
			data, annotations, readErr = op.ReadWithOrigins(ctx)
			return readErr
		})
		if err != nil {
			err = fmt.Errorf("loading %s: %w: %w", name, ErrSource, err)
			return nil, err
		}
		provider, err := l.prepareProvider(name, data, p, func(tree map[string]any) (labeler, error) {
			label, annotationLabelerErr := annotationLabeler(l.schema, tree, annotations, src)
			return label, annotationLabelerErr
		})
		return provider, err
	}
	pr := bind(ctx, p.provider)
	var data map[string]any
	if p.parser == nil {
		read, err := callRead(ctx, l.logger, name, p, pr.Read)
		if err != nil {
			return nil, err
		}
		data = read
	} else {
		b, err := callRead(ctx, l.logger, name, p, pr.ReadBytes)
		if err != nil {
			return nil, err
		}
		parsed, parseErr := l.parse(ctx, name, p.parser, b)
		if parseErr != nil {
			err = fmt.Errorf("loading %s: %w: %w", name, ErrSource, parseErr)
			return nil, err
		}
		data = parsed
	}
	provider, err := l.prepareProvider(name, data, p, func(map[string]any) (labeler, error) {
		label := constant(src)
		return label, nil
	})
	return provider, err
}

// addFlat adds a map keyed by dot-path, as prepareFlat prepares it.
func (l *merger) addFlat(name string, flat map[string]any, label labeler) error {
	y, err := l.prepareFlat(name, flat, label)
	if err != nil {
		return err
	}
	l.mergeLayer(y, nil)
	return nil
}

// prepareFlat is prepare for a map keyed by dot-path, nested from a copy:
// nesting writes into the maps flat holds.
func (l *merger) prepareFlat(name string, flat map[string]any, label labeler) (*layer, error) {
	nested := input.NestDotted(input.SettledMap(flat))
	prepareFlat, err := l.prepare(name, nested, label)
	return prepareFlat, err
}

// addSchemaDefaults merges the defaults the config type declares, its tags and
// then what its Defaulters change. The Defaulters are handed the tags decoded
// through hook.
func (l *merger) addSchemaDefaults(hook mapstructure.DecodeHookFunc) error {
	declared, err := defaults.Of(l.root, l.schema, hook)
	if err != nil {
		return err
	}
	if declared.Tags != nil {
		l.noteAliased(defaults.TagsName, declared.Aliased)
		l.merge(defaults.TagsName, declared.Tags, constant(Source{Kind: SourceTag}))
	}
	if declared.Code != nil {
		l.merge("SetDefaults", declared.Code, constant(Source{Kind: SourceCodeDefaults}))
	}
	return nil
}

// loadResult is one load's outcome: the config, the config files it read and
// what they held — which a Loaded needs to keep an optional file from
// vanishing unnoticed and to tell whether a file changed since — with
// provenance, where each key's value came from, and when the load finds
// them, the shadowed inputs and every source's inputs.
type loadResult[T any] struct {
	cfg      *T
	files    loadedFiles
	origins  map[string]Origin
	unknown  *UnknownKeysError
	shadowed []Shadow
	former   []FormerKey
	inputs   *inputs
}

// abandoned is why a load whose context has ended stops: cfgerr.Ended's error,
// named for the load. It is nil while ctx has not ended.
func abandoned(ctx context.Context) error {
	err := cfgerr.Ended(ctx)
	if err != nil {
		err = fmt.Errorf("loading config abandoned: %w", err)
		return err
	}
	return nil
}

// loadSchema is schema.Root for a load or a key check: when the default
// validator judges the load, it also refuses the validate tags that
// validator cannot read.
func loadSchema(t reflect.Type, o *options) (*schema.Node, error) {
	root, err := schema.Root(t)
	if err != nil {
		return nil, err
	}
	if o.validator == nil && !o.skipValid {
		err = validate.DefaultRules(t)
		if err != nil {
			return nil, err
		}
	}
	return root, nil
}

// load is Load's pipeline. abandoned guards each boundary before a stage
// the caller supplies — a Defaulter, a provider, a file's parser, the
// environ function, decode hooks, the variable filter, a report callback,
// the secret populator, a post-load hook, the validator — so a load whose
// context has ended starts none of them, and one that ends inside such a
// stage fails as abandoned. at is told each stage as the load enters it.
func load[T any](ctx context.Context, o *options, at *progress) (loadResult[T], error) {
	none := loadResult[T]{}
	err := abandoned(ctx)
	if err != nil {
		return none, err
	}
	at.enter(schemaStage)
	root := reflect.TypeFor[T]()
	node, err := loadSchema(root, o)
	if err != nil {
		err = fmt.Errorf("loading config: %w", err)
		return none, err
	}
	err = o.checkHookTypes(reflect.TypeFor[*T]())
	if err != nil {
		return none, err
	}
	err = o.checkVariableClaims()
	if err != nil {
		err = fmt.Errorf("loading config: %w", err)
		return none, err
	}
	err = o.keyClaims.check()
	if err != nil {
		err = fmt.Errorf("loading config: %w", err)
		return none, err
	}
	err = o.checkMaxFileBytes()
	if err != nil {
		err = fmt.Errorf("loading config: %w", err)
		return none, err
	}
	// A fresh instance per load: nothing from an earlier load (a key since
	// deleted from a file, say) can survive into this one.
	l := newMerger(root, node, o.log())
	l.keyClaims = o.keyClaims
	l.at = at
	var rec *originRecorder
	switch {
	case o.provenance:
		rec = newOriginRecorder(node)
		l.origins, l.provenance = rec.tree, true
	case o.findsShadowed():
		l.origins = newOriginRoot()
	}
	if o.findsShadowed() {
		l.inputs = newInputs(node, l.origins, o.inputDigests)
	}
	at.enter(defaultsStage)
	hook := o.decodeHook(nil)
	err = l.addSchemaDefaults(hook)
	if err != nil {
		return none, err
	}
	if len(o.defaults) > 0 {
		addFlatErr := l.addFlat("WithDefaults", o.defaults, constant(Source{Kind: SourceDefaults}))
		if addFlatErr != nil {
			return none, addFlatErr
		}
	}
	err = abandoned(ctx)
	if err != nil {
		return none, err
	}
	at.enter(sourcesStage)
	layers, read, err := l.readLayers(ctx, o)
	if err != nil {
		return none, err
	}
	files, env, unmatchedEnv := read.files, read.env, read.unmatchedEnv
	at.enter(entriesStage)
	verdicts, err := l.judgeEntries(ctx, o, layers)
	if err != nil {
		return none, err
	}
	// A source's claim on an unknown key looks for the defaults here.
	var below map[string]any
	if o.claimsUnknown() {
		below = input.SettledMap(l.merged)
	}
	err = l.mergeLayers(ctx, layers, verdicts)
	if err != nil {
		return none, err
	}
	o.log().DebugContext(ctx, "config sources loaded", "sources", l.sources)
	if len(l.aliased) > 0 {
		o.log().WarnContext(ctx, "config keys set under a former name; rename them", slog.Any("keys", formerKeyTexts(l.aliased)))
	}
	var shadowed []Shadow
	if l.inputs != nil {
		err = abandoned(ctx)
		if err != nil {
			return none, err
		}
		at.enter(shadowedStage)
		shadowed, err = o.judgeShadowed(ctx, root, l.inputs)
		if err != nil {
			return none, err
		}
	}
	err = abandoned(ctx)
	if err != nil {
		return none, err
	}

	at.enter(defaultsStage)
	merged := l.merged
	elements := defaults.NewElements(hook, rec != nil)
	err = elements.Fill(root, merged)
	if err != nil {
		return none, err
	}
	if rec != nil {
		rec.values = rec.tree.fill(merged, elements)
	}
	cfg := new(T)
	// The decoder's own record of the keys it left unused is what strict
	// keys checks, so strictness follows decoding exactly: squash, remain,
	// custom decoders, decode hooks and weak typing included.
	if rec != nil {
		hook = o.decodeHook(rec.observeHook)
	}
	at.enter(decodeStage)
	md, err := input.Decode(hook, node, merged, cfg)
	if err != nil {
		err = fmt.Errorf("%w: %w", ErrValidation, err)
		return none, err
	}
	l.unkeyed.Apply(node, reflect.ValueOf(cfg).Elem())
	err = abandoned(ctx)
	if err != nil {
		return none, err
	}
	at.enter(unknownStage)
	if len(read.emptyEnv) > 0 {
		o.log().DebugContext(ctx, "environment variables are empty and set nothing", slog.Any("names", read.emptyEnv))
	}
	if len(unmatchedEnv) > 0 {
		references, referenceErr := referencedVariables(node, reflect.ValueOf(cfg))
		if referenceErr != nil {
			return none, referenceErr
		}
		unmatchedEnv = slices.DeleteFunc(unmatchedEnv, func(name string) bool {
			del := references[name] || o.knownVariables[name] || o.variableFilter != nil && o.variableFilter(name) || o.claimsVariable(name)
			return del
		})
	}
	err = abandoned(ctx)
	if err != nil {
		return none, err
	}
	unclaimed := o.keyClaims.unclaimed(node, merged, md.Unused)
	claimed, unused, additional := l.claimUnknown(merged, below, unclaimed, layers)
	unknown, err := o.unknownInput(ctx, root, node, merged, unused, env, unmatchedEnv, additional)
	if err != nil {
		err = fmt.Errorf("%w: %w", ErrValidation, err)
		return none, err
	}
	if len(unmatchedEnv) > 0 {
		o.log().DebugContext(ctx, "environment variables under the prefix name no config key", slog.Any("names", unmatchedEnv))
	}
	accepted, err := reportUnknown(ctx, layers, claimed)
	if err != nil {
		return none, err
	}
	unknown = unknown.withKeys(root, accepted)

	// stage runs one stage that may change the decoded config, recording
	// what it changed when provenance is on.
	cv := reflect.ValueOf(cfg).Elem()
	stage := func(src Source, run func() error) error {
		stopped := abandoned(ctx)
		if stopped != nil {
			return stopped
		}
		if rec == nil {
			runErr := run()
			return runErr
		}
		stageErr := rec.stage(cv, src, run)
		return stageErr
	}
	at.enter(secretsStage)
	if o.secrets != nil {
		stageErr := stage(Source{Kind: SourceSecrets}, func() error {
			secretsErr := cfgerr.Recover(ctx, l.logger, "secret populator", func() error {
				populateErr := o.secrets(ctx, cfg)
				return populateErr
			})
			if secretsErr != nil {
				secretsErr = fmt.Errorf("%w: %w", ErrSecretProvider, secretsErr)
				return secretsErr
			}
			return nil
		})
		if stageErr != nil {
			return none, stageErr
		}
	} else {
		unpopulatedErr := checkSecretsPopulated(node)
		if unpopulatedErr != nil {
			unpopulatedErr = fmt.Errorf("%w: %w", ErrSecretProvider, unpopulatedErr)
			return none, unpopulatedErr
		}
	}

	// After secrets, so a hook can derive from resolved credentials; before
	// validation, so the validator judges the normalized struct.
	for i, hook := range o.postLoad {
		at.enter(postLoadStage(i))
		stageErr := stage(positionSource(SourcePostLoad, i), func() error {
			runErr := hook.run(ctx, cfg)
			if runErr != nil {
				runErr = fmt.Errorf("%w %d: %w", ErrPostLoad, i, runErr)
				return runErr
			}
			return nil
		})
		if stageErr != nil {
			return none, stageErr
		}
	}

	at.enter(validateStage)
	validateConfigErr := o.validateConfig(ctx, cfg)
	if validateConfigErr != nil {
		stopped := abandoned(ctx)
		if stopped != nil {
			return none, stopped
		}
		return none, validateConfigErr
	}

	out := loadResult[T]{cfg: cfg, files: files, unknown: unknown, shadowed: shadowed, former: sortedFormerKeys(l.aliased), inputs: l.inputs}
	if rec != nil {
		at.enter(provenanceStage)
		out.origins, err = rec.origins(cv)
		if err != nil {
			err = fmt.Errorf("recording provenance: %w", err)
			return none, err
		}
	}
	return out, nil
}

func (o *options) validateConfig(ctx context.Context, cfg any) error {
	err := cfgerr.Ended(ctx)
	if err != nil {
		return err
	}
	if !o.skipValid {
		err = o.fieldRules(ctx, cfg)
		if err != nil {
			if errors.Is(err, ErrSchema) {
				return err
			}
			err = validate.RuleViolation(reflect.ValueOf(cfg), err)
			return err
		}
		v, ok := any(cfg).(Validatable)
		if ok {
			err = v.Validate()
			if err != nil {
				err = &validate.Error{
					Msg:   fmt.Sprintf("%s: %s", ErrValidation, err),
					Cause: err,
				}
				return err
			}
		}
	}
	err = cfgerr.Ended(ctx)
	return err
}

// fieldRules runs the load's validator over cfg — the default validator's
// tags, or WithValidator's — without the Validate method a load runs after
// it. It is nil under WithSkipValidation.
func (o *options) fieldRules(ctx context.Context, cfg any) error {
	switch {
	case o.skipValid:
		return nil
	case o.validator == nil:
		err := validate.RefuseCycles(cfg)
		if err != nil {
			return err
		}
		err = validate.Default(ctx, cfg)
		return err
	}
	err := runValidator(ctx, o.validator, cfg)
	return err
}

// sourcesRead is what reading a load's sources finds beside its layers: the
// digest of each config file read, and the environment's schema, the
// variables under its prefixes that it did not match and the empty ones,
// which set nothing.
type sourcesRead struct {
	files        loadedFiles
	env          schema.Env
	unmatchedEnv []string
	emptyEnv     []string
}

// readLayers reads every source above the defaults into a layer, in rank
// order: the base providers, the config files, the environment and the
// override providers. Nothing merges until every source is read (see
// mergeLayers).
func (l *merger) readLayers(ctx context.Context, o *options) ([]*layer, sourcesRead, error) {
	read := sourcesRead{files: loadedFiles{}}
	var layers []*layer
	for i, src := range o.base {
		err := abandoned(ctx)
		if err != nil {
			return nil, read, err
		}
		y, err := l.readProvider(ctx, fmt.Sprintf("base provider %d", i), src, positionSource(SourceBase, i))
		if err != nil {
			return nil, read, err
		}
		layers = append(layers, y)
	}
	for _, f := range o.files {
		err := abandoned(ctx)
		if err != nil {
			return nil, read, err
		}
		file, err := f.read(ctx, o.maxFileBytes)
		if err != nil {
			return nil, read, err
		}
		switch {
		case file.err == nil:
		case !f.required && errors.Is(file.err, fs.ErrNotExist):
			continue // absence is the one failure an optional file is allowed
		default:
			err = fmt.Errorf("%w: %w", ErrFileRead, file.err)
			return nil, read, err
		}
		if file.spent && l.logger != nil {
			l.logger.WarnContext(ctx, "config file pipe yielded nothing; keeping what it held", slog.String("path", f.path))
		}
		parser, registered := o.fileParser(f.path)
		data, parseErr := l.parse(ctx, f.path, parser, file.data)
		if parseErr != nil {
			parseErr.Unregistered = !registered
			err = fmt.Errorf("%w: %w", ErrFileParse, parseErr)
			return nil, read, err
		}
		y, err := l.prepare("config file "+f.path, data, constant(Source{Kind: SourceFile, Name: f.path}))
		if err != nil {
			return nil, read, err
		}
		layers = append(layers, y)
		loaded := loadedFile{regular: file.regular, piped: file.piped}
		if file.regular {
			loaded.digest = sha256.Sum256(file.data)
		}
		read.files[f.path] = loaded
	}
	stopped := abandoned(ctx)
	if stopped != nil {
		return nil, read, stopped
	}
	if len(o.envPrefixes) > 0 {
		// Named from T's fields so a key with an underscore in it
		// (config:"max_conns") keeps it; see schema.Env.
		read.env = schema.NewEnv(schema.VariableFields(l.root), o.envPrefixes)
		var environ []string
		err := cfgerr.Recover(ctx, l.logger, "env "+read.env.Pattern(), func() error {
			environ = o.environ()
			return nil
		})
		if err != nil {
			err = fmt.Errorf("loading env vars: %w: %w", ErrSource, err)
			return nil, read, err
		}
		variables, err := read.env.Read(environ)
		if err != nil {
			err = fmt.Errorf("loading env vars: %w: %w", ErrValidation, err)
			return nil, read, err
		}
		read.unmatchedEnv, read.emptyEnv = variables.Unmatched, variables.Empty
		y, err := l.prepareFlat("env "+read.env.Pattern(), variables.Values, envLabeler(read.env.Pattern(), variables.From))
		if err != nil {
			return nil, read, err
		}
		layers = append(layers, y)
	}
	for i, src := range o.overrides {
		err := abandoned(ctx)
		if err != nil {
			return nil, read, err
		}
		y, err := l.readProvider(ctx, fmt.Sprintf("override provider %d", i), src, positionSource(SourceOverride, i))
		if err != nil {
			return nil, read, err
		}
		layers = append(layers, y)
	}
	err := abandoned(ctx)
	return layers, read, err
}

// ParseError reports bytes a parser rejected: a config file, or a provider
// loaded with a parser. Its message names the line when the parser gave one,
// and leaves out the parser's own message, which may quote the source — a
// credential in a file whose syntax broke around it. Err is that message's
// error, for a diagnostic shown only where the source may be; errors.Unwrap
// and errors.As reach it. The message does say when a YAML file holds more
// than one document, and when a file was read as YAML only because its
// suffix has no parser.
type ParseError struct {
	// Source names what was parsed: a file path, or "base provider 0".
	Source string
	// Line is the line the parser reported, or 0.
	Line int
	// Unregistered reports a config file read as YAML because no parser is
	// registered for its suffix (see [WithFileParser]).
	Unregistered bool
	// Err is the parser's error.
	Err error
}

func (e *ParseError) Error() string {
	var b strings.Builder
	b.WriteString(e.Source + " does not parse")
	if e.Line > 0 {
		fmt.Fprintf(&b, " at line %d", e.Line)
	}
	if errors.Is(e.Err, errManyDocuments) {
		b.WriteString(": " + errManyDocuments.Error())
	} else {
		b.WriteString(" (the parser's message may quote the source and is not shown)")
	}
	if e.Unregistered {
		b.WriteString("; " + e.whyYAML())
	}
	msg := b.String()
	return msg
}

// whyYAML is why an Unregistered file was read as YAML.
func (e *ParseError) whyYAML() string {
	suffix := strings.ToLower(filepath.Ext(e.Source))
	if suffix == "" {
		return "it was read as YAML: its name has no suffix (see WithFileParser)"
	}
	why := fmt.Sprintf("it was read as YAML: no parser is registered for %s (see WithFileParser)", suffix)
	return why
}

func (e *ParseError) Unwrap() error { return e.Err }

// parse unmarshals the bytes of the source called name. A parser that
// panics rejects them: the *ParseError keeps what it panicked with, which
// may quote the bytes, out of its message.
func (l *merger) parse(ctx context.Context, name string, parser Parser, b []byte) (map[string]any, *ParseError) {
	var data map[string]any
	err := cfgerr.Recover(ctx, l.logger, name, func() error {
		unmarshal := parser.Unmarshal
		own, ok := parser.(yamlParser)
		if ok {
			unmarshal = own.unmarshalWritten
		}
		var unmarshalErr error
		data, unmarshalErr = unmarshal(b)
		return unmarshalErr
	})
	if err != nil {
		parseErr := &ParseError{Source: name, Line: input.ParserLine(err, b), Err: err}
		return nil, parseErr
	}
	return data, nil
}

// ctxValidator is the optional context-aware form of [Validator]
// (a ModelValidator implements it): its rules and message
// translation see the load's ctx.
type ctxValidator interface {
	StructCtx(ctx context.Context, v any) error
}

// runValidator checks cfg by v, with the load's ctx when v takes one.
func runValidator(ctx context.Context, v Validator, cfg any) error {
	cv, ok := v.(ctxValidator)
	if ok {
		err := cv.StructCtx(ctx, cfg)
		return err
	}
	err := v.Struct(cfg)
	return err
}

// A load reads and prepares every source before it merges any: each
// becomes a layer, the entries of the sources under WithInvalidEntries are
// judged against every layer (see judge.go), and then the layers merge in
// rank order through mergeLayer, the one path that builds a load's merge
// and each merge the judge tries.

// layer is one source, read and prepared to merge.
type layer struct {
	name  string
	label labeler
	// tree is what the source sets, keyed as the fields are (see input.KeyWalk):
	// all of it, or for a source set entry by entry, what lies outside its
	// entries.
	tree map[string]any
	// unkeyed is the config:"-" fields of the typed sections tree sets.
	unkeyed []input.UnkeyedFields
	// byEntry marks a source set entry by entry over the layers beneath it:
	// an entry source, or a provider WithInvalidEntries judges.
	byEntry bool
	entries []edit
	// withhold is set for a source WithInvalidEntries judges, whose report
	// receives what it withholds.
	withhold bool
	report   func(context.Context, []KeyError) error
	// refused is the entries refused as the source was prepared.
	refused []*KeyError
	// claimsUnknown is set for a source under WithUnknownEntries, whose
	// report receives the keys it sets that no field reads.
	claimsUnknown bool
	unknownReport func(context.Context, []UnknownKey) error
	// unknown is the keys the source sets that no field reads and that
	// never merge: an entry naming nothing config reads, and the keys
	// inside a withheld entry's value.
	unknown []UnknownKey
	// merged is what the source merged into the load, set as the load
	// merges it: tree, or for a source set entry by entry, the tree of the
	// entries set with tree merged over it.
	merged map[string]any
	// rank is the source's rank in the load's merge, set as it merges.
	rank int
}

// prepare is data, the tree of the source called name, as a layer whose
// values label attributes. A source that sets one field under two
// spellings fails.
func (l *merger) prepare(name string, data map[string]any, label labeler) (*layer, error) {
	w := input.KeyWalk{Schema: l.schema}
	tree, err := l.walk(&w, name, data)
	if err != nil {
		return nil, err
	}
	y := &layer{name: name, label: label, tree: tree, unkeyed: w.Unkeyed}
	return y, nil
}

// mergeLayer merges y, with edits, the entries of y that merge, set over
// what l holds, and returns the tree it merged and the entries it cannot
// set. A layer not set entry by entry merges its tree whole. y is left as
// it was: the judge merges a layer once for every set of entries it tries.
func (l *merger) mergeLayer(y *layer, edits []edit) (merged map[string]any, refused []refusal) {
	if !y.byEntry {
		l.mergeSource(y.name, y.tree, y.unkeyed, y.label)
		return y.tree, nil
	}
	t := newEditTree(func() map[string]any { return l.merged })
	var unkeyed []input.UnkeyedFields
	for i := range edits {
		err := t.set(&edits[i])
		if err != nil {
			refused = append(refused, refusal{at: i, err: err})
			continue
		}
		unkeyed = append(unkeyed, edits[i].unkeyed...)
	}
	input.Merge(y.tree, t.tree)
	l.mergeSource(y.name, t.tree, unkeyed, y.label)
	return t.tree, refused
}

// refusal is an entry a merge could not set: its index among the entries
// set, and why.
type refusal struct {
	at  int
	err error
}

// mergeLayers merges layers into the load in rank order, each with the
// entries its verdict keeps. A source WithInvalidEntries judges reports
// the others; any other source's entry that cannot be set fails the load.
func (l *merger) mergeLayers(ctx context.Context, layers []*layer, verdicts []entryVerdict) error {
	for i, y := range layers {
		l.at.enter(mergeStage)
		v := verdicts[i]
		y.unknown = append(y.unknown, v.unknown...)
		y.rank = len(l.sources)
		for _, e := range v.kept {
			l.noteAliased(y.name, e.aliased)
		}
		merged, refused := l.mergeLayer(y, v.kept)
		y.merged = merged
		invalid := slices.Concat(y.refused, v.withheld)
		for _, r := range refused {
			invalid = append(invalid, newKeyError(l.schema, v.kept[r.at].path, false, r.err))
		}
		if y.withhold {
			err := l.reportWithheld(ctx, y.name, y.report, invalid)
			if err != nil {
				return err
			}
		} else if len(invalid) > 0 {
			err := fmt.Errorf("loading %s: %w", y.name, joinKeyErrors(invalid))
			return err
		}
	}
	return nil
}
