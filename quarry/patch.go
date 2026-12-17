package quarry

import (
	"fmt"

	"github.com/ashtonian/pkg/quarry/patch"
)

// ParsePatch validates and parses a JSON Patch document.
func (a *resourceAPI) ParsePatch(body []byte, opts ...PatchOption) (*patch.ParsedPatch, error) {
	r := a.core
	cfg := newPatchOptConfig(opts)
	parsed, err := patch.NewParser(r.patchSchema, r.cfg, cfg.parse...).Parse(body)
	if err != nil {
		return nil, err
	}
	held, err := cfg.hold(parsed)
	return held, err
}

// ParseMergePatch validates and parses a JSON Merge Patch (RFC 7396) body.
func (a *resourceAPI) ParseMergePatch(body []byte, opts ...PatchOption) (*patch.ParsedPatch, error) {
	r := a.core
	cfg := newPatchOptConfig(opts)
	parsed, err := patch.ParseMergePatch(body, r.patchSchema, r.cfg, cfg.parse...)
	if err != nil {
		return nil, err
	}
	held, err := cfg.hold(parsed)
	return held, err
}

// MergePatchMap validates a JSON Merge Patch given as a map — decoded
// elsewhere, or built in code — exactly as ParseMergePatch validates its
// body: a nested map merges, any other value (a Go value of the path's type
// included) replaces, nil removes. No JSON round trip.
func (a *resourceAPI) MergePatchMap(m map[string]any, opts ...PatchOption) (*patch.ParsedPatch, error) {
	r := a.core
	cfg := newPatchOptConfig(opts)
	parsed, err := patch.ParseMergePatchMap(m, r.patchSchema, r.cfg, cfg.parse...)
	if err != nil {
		return nil, err
	}
	held, err := cfg.hold(parsed)
	return held, err
}

// ServerMergePatchMap is MergePatchMap for a write the server makes, which
// may also set the `quarry:"server"` fields (ParseServerMergePatch).
func (a *resourceAPI) ServerMergePatchMap(m map[string]any) (*patch.ParsedPatch, error) {
	parsed, err := a.core.serverMergePatchMap(m)
	return parsed, err
}

// serverMergePatchMap is ServerMergePatchMap.
func (r *resourceCore) serverMergePatchMap(m map[string]any) (*patch.ParsedPatch, error) {
	parsed, err := patch.ParseMergePatchMap(m, r.serverPatchSchema, r.cfg)
	return parsed, err
}

// ValidateOperations validates JSON Patch operations built in code against
// the patch schema, as ParsePatch validates a body: paths, operations,
// value types, limits. Use it instead of assembling a ParsedPatch by hand.
func (a *resourceAPI) ValidateOperations(ops []patch.RawPatchOp, opts ...PatchOption) (*patch.ParsedPatch, error) {
	r := a.core
	cfg := newPatchOptConfig(opts)
	parsed, err := patch.NewParser(r.patchSchema, r.cfg, cfg.parse...).ParseOps(ops)
	if err != nil {
		return nil, err
	}
	held, err := cfg.hold(parsed)
	return held, err
}

// ValidateServerOperations is ValidateOperations for a write the server
// makes, against the server patch schema.
func (a *resourceAPI) ValidateServerOperations(ops []patch.RawPatchOp) (*patch.ParsedPatch, error) {
	r := a.core
	validateServerOperations, err := patch.NewParser(r.serverPatchSchema, r.cfg).ParseOps(ops)
	return validateServerOperations, err
}

// applyPatchOptions holds parsed, a create's, replace's or merge's
// operations, to opts. Their bodies are parsed without WithPatchFindings'
// findings, which only an update's Judge decides.
func applyPatchOptions(parsed *patch.ParsedPatch, opts []PatchOption) (*patch.ParsedPatch, error) {
	cfg := newPatchOptConfig(opts)
	held, err := cfg.hold(parsed)
	return held, err
}

// ParseServerMergePatch parses a JSON Merge Patch the server itself writes:
// it may also set the `quarry:"server"` fields — columns only the server
// sets, such as a rotated credential's fingerprint. Never pass it a request
// body; ParseMergePatch is the request path. The result applies through the
// same repositories, ApplyValidatedPatch included.
func (a *resourceAPI) ParseServerMergePatch(body []byte) (*patch.ParsedPatch, error) {
	r := a.core
	serverMergePatch, err := patch.ParseMergePatch(body, r.serverPatchSchema, r.cfg)
	return serverMergePatch, err
}

// ApplyValidatedPatch applies an already-parsed patch to target and returns
// the patched value, never mutating target (patch.Applier). A patch this
// resource did not parse, by hand or against another schema, is ErrForeign,
// and one with findings (WithPatchFindings) ErrUnjudged.
func (r *Resource[T]) ApplyValidatedPatch(parsed *patch.ParsedPatch, target T) (T, error) {
	err := r.core.ownsPatch(parsed, "patch")
	if err != nil {
		var zero T
		return zero, err
	}
	applyValidatedPatch, err := r.applier.Apply(parsed, target)
	return applyValidatedPatch, err
}

// ownsPatch refuses a patch neither of the resource's patch schemas
// validated. A WithPaths view shares its base's patch schemas, so each
// accepts the other's patches.
func (r *resourceCore) ownsPatch(p *patch.ParsedPatch, role string) error {
	if p.ParsedFor(r.patchSchema) || p.ParsedFor(r.serverPatchSchema) {
		return nil
	}
	err := fmt.Errorf("quarry: %s: %s: %w", r.table, role, ErrForeign)
	return err
}

// ApplyPatch validates a JSON Patch document and applies it to a struct.
func (r *Resource[T]) ApplyPatch(body []byte, target T, opts ...PatchOption) (T, error) {
	var zero T
	parsed, err := r.ParsePatch(body, opts...)
	if err != nil {
		return zero, err
	}
	applyPatch, err := r.ApplyValidatedPatch(parsed, target)
	return applyPatch, err
}

// PatchOption configures a patch or create body's parse: the policy and
// the request's validators it is held to (patch.ApplyPolicy).
type PatchOption func(*patchOptConfig)

type patchOptConfig struct {
	policy     *patch.PatchPolicyConstraints
	validators []patch.PatchValidator
	// parse are the options of the patch's parse (WithPatchFindings).
	parse []patch.ParseOption
}

// newPatchOptConfig is opts applied in order.
func newPatchOptConfig(opts []PatchOption) patchOptConfig {
	var cfg patchOptConfig
	for _, opt := range opts {
		opt(&cfg)
	}
	return cfg
}

// hold is parsed, refused where it breaks the policy or a validator.
func (c patchOptConfig) hold(parsed *patch.ParsedPatch) (*patch.ParsedPatch, error) {
	err := patch.ApplyPolicy(parsed, c.policy, c.validators...)
	if err != nil {
		return nil, err
	}
	return parsed, nil
}

// WithPatchFindings keeps the declared constraints a patch breaks (an enum,
// a bound, an element count, a null for a column that holds none), and the
// members of a typed document it could leave as the document's type never
// writes them (patch.Finding.Member), as the patch's findings
// (patch.ParsedPatch.Findings) rather than refuse the body, so that the
// function of the update's Judge option is the one judge of the row it would
// leave. Everything else a parse refuses it still refuses, with the same
// error: the grammar, an unknown member, an operation a field does not
// allow, a value of another type, and the policy and validators of the other
// options (patch.WithFindings).
//
// A patch with findings is written by an update with Judge alone: any
// other write, ApplyValidatedPatch and a build are ErrUnjudged. The option
// changes a patch's parse, not a create's or replace's, whose bodies are
// refused as ever.
func WithPatchFindings() PatchOption {
	patchOption := func(c *patchOptConfig) { c.parse = append(c.parse, patch.WithFindings()) }
	return patchOption
}

// WithPatchConstraints holds the parsed operations to pc: its forbidden
// paths, value constraints and validators. A later WithPatchConstraints
// replaces an earlier one.
func WithPatchConstraints(pc *patch.PatchPolicyConstraints) PatchOption {
	patchOption := func(c *patchOptConfig) { c.policy = pc }
	return patchOption
}

// WithPatchValidators holds every parsed operation to validators, after
// the policy's own (WithPatchConstraints): a request's checks, each
// closing over the application's identity of the caller. Repeated, it
// adds to the validators in order. A nil validator fails the parse as a
// server error.
func WithPatchValidators(validators ...patch.PatchValidator) PatchOption {
	patchOption := func(c *patchOptConfig) { c.validators = append(c.validators, validators...) }
	return patchOption
}

// Merge supplies an application merge-patch struct to Update or BuildUpdate,
// which parses it and refuses the constraints it breaks: parse it first
// (MergePatchMap with WithPatchFindings) to leave them to Judge.
func Merge(value any) patch.Input {
	input := patch.Merge(value)
	return input
}
