package config

import (
	"context"
	"fmt"
	"log/slog"
	"reflect"
	"slices"

	"github.com/ashtonian/pkg/config/internal/cfgerr"
	"github.com/ashtonian/pkg/config/internal/decode"
	"github.com/ashtonian/pkg/config/internal/defaults"
	"github.com/ashtonian/pkg/config/internal/input"
	"github.com/ashtonian/pkg/config/internal/keypath"
	"github.com/ashtonian/pkg/config/internal/schema"
)

// pipeline is what the stages of one load share. load runs them in order.
type pipeline struct {
	options *options
	root    reflect.Type
	node    *schema.Node
	merger  *merger
	// recorder attributes each value to what set it, nil unless the load
	// keeps provenance.
	recorder *originRecorder
	// hook decodes the defaults: the caller's decode hooks, then the built-in
	// ones.
	hook decode.Hook
	at   *progress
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
	node, err := o.checkDeclarations(root)
	if err != nil {
		return none, err
	}
	p := newPipeline(root, node, o, at)
	err = p.addDefaults()
	if err != nil {
		return none, err
	}
	err = abandoned(ctx)
	if err != nil {
		return none, err
	}
	sources, err := p.mergeSources(ctx)
	if err != nil {
		return none, err
	}
	shadowed, err := p.findShadowed(ctx)
	if err != nil {
		return none, err
	}
	err = abandoned(ctx)
	if err != nil {
		return none, err
	}
	err = p.fillElements()
	if err != nil {
		return none, err
	}
	cfg := new(T)
	unused, err := p.decode(cfg)
	if err != nil {
		return none, err
	}
	err = abandoned(ctx)
	if err != nil {
		return none, err
	}
	unknown, err := p.checkUnknown(ctx, cfg, sources, unused)
	if err != nil {
		return none, err
	}
	err = p.populateSecrets(ctx, cfg)
	if err != nil {
		return none, err
	}
	// After secrets, so a hook can derive from resolved credentials; before
	// validation, so the validator judges the normalized struct.
	err = p.runPostLoad(ctx, cfg)
	if err != nil {
		return none, err
	}
	err = p.validate(ctx, cfg)
	if err != nil {
		return none, err
	}
	origins, err := p.origins(cfg)
	if err != nil {
		return none, err
	}
	out := loadResult[T]{
		cfg:      cfg,
		files:    sources.files,
		origins:  origins,
		unknown:  unknown,
		shadowed: shadowed,
		former:   sortedFormerKeys(p.merger.aliased),
		inputs:   p.merger.inputs,
	}
	return out, nil
}

// checkDeclarations is root's schema, once what the type declares and the
// options ask for can be honoured.
func (o *options) checkDeclarations(root reflect.Type) (*schema.Node, error) {
	node, err := loadSchema(root, o)
	if err != nil {
		err = fmt.Errorf("loading config: %w", err)
		return nil, err
	}
	err = o.checkGiven()
	if err != nil {
		err = fmt.Errorf("loading config: %w", err)
		return nil, err
	}
	err = o.checkHookTypes(reflect.PointerTo(root))
	if err != nil {
		return nil, err
	}
	err = o.checkVariableClaims()
	if err != nil {
		err = fmt.Errorf("loading config: %w", err)
		return nil, err
	}
	err = o.keyClaims.check()
	if err != nil {
		err = fmt.Errorf("loading config: %w", err)
		return nil, err
	}
	err = o.checkMaxFileBytes()
	if err != nil {
		err = fmt.Errorf("loading config: %w", err)
		return nil, err
	}
	return node, nil
}

// newPipeline is a load of root, whose schema is node, that has merged
// nothing. Each load has a merger of its own: nothing from an earlier one (a
// key since deleted from a file, say) can survive into it.
func newPipeline(root reflect.Type, node *schema.Node, o *options, at *progress) *pipeline {
	l := newMerger(root, node, o.log())
	l.keyClaims = o.keyClaims
	l.at = at
	p := &pipeline{options: o, root: root, node: node, merger: l, at: at}
	switch {
	case o.provenance:
		p.recorder = newOriginRecorder(node)
		l.origins, l.provenance = p.recorder.tree, true
	case o.findsShadowed():
		l.origins = newOriginRoot()
	}
	if o.findsShadowed() {
		l.inputs = newInputs(node, l.origins, o.inputDigests)
	}
	return p
}

// addDefaults merges the defaults the type declares, then WithDefaults'.
func (p *pipeline) addDefaults() error {
	p.at.enter(defaultsStage)
	p.hook = composeDecodeHooks(p.options.decodeHooks)
	err := p.merger.addSchemaDefaults(p.hook)
	if err != nil {
		return err
	}
	if len(p.options.defaults) == 0 {
		return nil
	}
	err = p.merger.addFlat("WithDefaults", p.options.defaults, constant(Source{Kind: SourceDefaults}))
	return err
}

// mergedSources is what merging a load's sources leaves for the check of the
// keys and variables no field reads.
type mergedSources struct {
	sourcesRead
	layers []*layer
	// defaults is the merge beneath every source, nil unless a source claims
	// its unknown keys: its claim looks for the defaults there.
	defaults map[string]any
}

// mergeSources reads every source, judges the entries of those that may
// withhold some, and merges them over the defaults.
func (p *pipeline) mergeSources(ctx context.Context) (mergedSources, error) {
	none := mergedSources{}
	p.at.enter(sourcesStage)
	layers, read, err := p.merger.readLayers(ctx, p.options)
	if err != nil {
		return none, err
	}
	p.at.enter(entriesStage)
	verdicts, err := p.merger.judgeEntries(ctx, p.options, layers)
	if err != nil {
		return none, err
	}
	sources := mergedSources{sourcesRead: read, layers: layers}
	if p.options.claimsUnknown() {
		sources.defaults = input.SettledMap(p.merger.merged)
	}
	err = p.merger.mergeLayers(ctx, layers, verdicts)
	if err != nil {
		return none, err
	}
	p.options.log().DebugContext(ctx, "config sources loaded", slog.Any("sources", p.merger.sources))
	if len(p.merger.aliased) > 0 {
		p.options.log().WarnContext(ctx, "config keys set under a former name; rename them", slog.Any("keys", formerKeyTexts(p.merger.aliased)))
	}
	return sources, nil
}

// findShadowed reports the shadowed inputs, none unless the load finds them.
func (p *pipeline) findShadowed(ctx context.Context) ([]Shadow, error) {
	if p.merger.inputs == nil {
		return nil, nil
	}
	err := abandoned(ctx)
	if err != nil {
		return nil, err
	}
	p.at.enter(shadowedStage)
	shadowed, err := p.options.judgeShadowed(ctx, p.root, p.merger.inputs)
	return shadowed, err
}

// fillElements gives the map entries and slice elements the sources created
// their defaults.
func (p *pipeline) fillElements() error {
	p.at.enter(defaultsStage)
	elements := defaults.NewElements(p.hook, p.recorder != nil)
	err := elements.Fill(p.root, p.merger.merged)
	if err != nil {
		return err
	}
	if p.recorder != nil {
		p.recorder.values = p.recorder.tree.fill(p.merger.merged, elements)
	}
	return nil
}

// decode decodes the merge into cfg, a pointer to the config, and returns the
// keys no field read. Strict keys checks that record of the
// decoder's own, so strictness follows decoding exactly: squash, remain,
// custom decoders, decode hooks and weak typing included.
func (p *pipeline) decode(cfg any) ([]keypath.Path, error) {
	hook := p.hook
	if p.recorder != nil && hook != nil {
		hook = p.recorder.observeHook(hook)
	}
	p.at.enter(decodeStage)
	out := reflect.ValueOf(cfg).Elem()
	unused, err := input.Decode(hook, p.node, p.merger.merged, out)
	if err != nil {
		err = fmt.Errorf("%w: %w", ErrValidation, err)
		return nil, err
	}
	p.merger.unkeyed.Apply(p.node, out)
	return unused, nil
}

// checkUnknown judges the keys and environment variables no field of cfg
// reads, as the options say, and returns those the load accepted. unused are
// the keys decoding left.
func (p *pipeline) checkUnknown(ctx context.Context, cfg any, sources mergedSources, unused []keypath.Path) (*UnknownKeysError, error) {
	p.at.enter(unknownStage)
	if len(sources.emptyEnv) > 0 {
		p.options.log().DebugContext(ctx, "environment variables are empty and set nothing", slog.Any("names", sources.emptyEnv))
	}
	variables, err := p.unreadVariables(cfg, sources.unmatchedEnv)
	if err != nil {
		return nil, err
	}
	err = abandoned(ctx)
	if err != nil {
		return nil, err
	}
	merged := p.merger.merged
	unclaimed := p.options.keyClaims.unclaimed(p.node, unused)
	claimed, rest, additional := p.merger.claimUnknown(merged, sources.defaults, unclaimed, sources.layers)
	unknown, err := p.options.unknownInput(ctx, p.root, p.node, merged, rest, sources.env, variables, additional)
	if err != nil {
		err = fmt.Errorf("%w: %w", ErrValidation, err)
		return nil, err
	}
	if len(variables) > 0 {
		p.options.log().DebugContext(ctx, "environment variables under the prefix name no config key", slog.Any("names", variables))
	}
	accepted, err := reportUnknown(ctx, sources.layers, claimed)
	if err != nil {
		return nil, err
	}
	unknown = unknown.withKeys(p.root, accepted)
	return unknown, nil
}

// unreadVariables is unmatched, the variables under the prefixes that name no
// key, without those cfg refers to and those the options account for.
func (p *pipeline) unreadVariables(cfg any, unmatched []string) ([]string, error) {
	if len(unmatched) == 0 {
		return unmatched, nil
	}
	references, err := referencedVariables(p.node, reflect.ValueOf(cfg))
	if err != nil {
		return nil, err
	}
	o := p.options
	unread := slices.DeleteFunc(unmatched, func(name string) bool {
		accounted := references[name] || o.knownVariables[name] || o.variableFilter != nil && o.variableFilter(name) || o.claimsVariable(name)
		return accounted
	})
	return unread, nil
}

// populateSecrets fills cfg's secrets, or refuses a type that needs them
// filled when no populator is given.
func (p *pipeline) populateSecrets(ctx context.Context, cfg any) error {
	p.at.enter(secretsStage)
	if p.options.secrets == nil {
		err := checkSecretsPopulated(p.node)
		if err != nil {
			err = fmt.Errorf("%w: %w", ErrSecretProvider, err)
			return err
		}
		return nil
	}
	err := p.change(ctx, cfg, Source{Kind: SourceSecrets}, func() error {
		secretsErr := cfgerr.Recover(ctx, p.merger.logger, "secret populator", func() error {
			populateErr := p.options.secrets(ctx, cfg)
			return populateErr
		})
		if secretsErr != nil {
			secretsErr = fmt.Errorf("%w: %w", ErrSecretProvider, secretsErr)
			return secretsErr
		}
		return nil
	})
	return err
}

// runPostLoad runs the post-load hooks in order.
func (p *pipeline) runPostLoad(ctx context.Context, cfg any) error {
	for i, hook := range p.options.postLoad {
		p.at.enter(postLoadStage(i))
		err := p.change(ctx, cfg, positionSource(SourcePostLoad, i), func() error {
			runErr := hook.run(ctx, cfg)
			if runErr != nil {
				runErr = fmt.Errorf("%w %d: %w", ErrPostLoad, i, runErr)
				return runErr
			}
			return nil
		})
		if err != nil {
			return err
		}
	}
	return nil
}

// change runs a stage that may change cfg, recording as src's what it changed
// when the load keeps provenance.
func (p *pipeline) change(ctx context.Context, cfg any, src Source, run func() error) error {
	err := abandoned(ctx)
	if err != nil {
		return err
	}
	if p.recorder == nil {
		err = run()
		return err
	}
	err = p.recorder.stage(reflect.ValueOf(cfg).Elem(), src, run)
	return err
}

// validate runs the validator and the Validate method over cfg.
func (p *pipeline) validate(ctx context.Context, cfg any) error {
	p.at.enter(validateStage)
	err := p.options.validateConfig(ctx, cfg)
	if err == nil {
		return nil
	}
	stopped := abandoned(ctx)
	if stopped != nil {
		return stopped
	}
	return err
}

// origins is where each value of cfg came from, nil unless the load keeps
// provenance.
func (p *pipeline) origins(cfg any) (map[string]Origin, error) {
	if p.recorder == nil {
		return nil, nil
	}
	p.at.enter(provenanceStage)
	origins, err := p.recorder.origins(reflect.ValueOf(cfg).Elem())
	if err != nil {
		err = fmt.Errorf("recording provenance: %w", err)
		return nil, err
	}
	return origins, nil
}
