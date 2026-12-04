package quarry

import (
	"fmt"

	"github.com/ashtonian/pkg/quarry/patch"
)

// ParsePatch validates and parses a JSON Patch document.
func (a *resourceAPI) ParsePatch(body []byte, opts ...PatchOption) (*patch.ParsedPatch, error) {
	r := a.core
	parsed, err := patch.NewParser(r.patchSchema, r.cfg).Parse(body)
	if err != nil {
		return nil, err
	}
	patchOptions, err := applyPatchOptions(parsed, opts)
	return patchOptions, err
}

// ParseMergePatch validates and parses a JSON Merge Patch (RFC 7396) body.
func (a *resourceAPI) ParseMergePatch(body []byte, opts ...PatchOption) (*patch.ParsedPatch, error) {
	r := a.core
	parsed, err := patch.ParseMergePatch(body, r.patchSchema, r.cfg)
	if err != nil {
		return nil, err
	}
	mergePatch, err := applyPatchOptions(parsed, opts)
	return mergePatch, err
}

// MergePatchMap validates a JSON Merge Patch given as a map — decoded
// elsewhere, or built in code — exactly as ParseMergePatch validates its
// body: a nested map merges, any other value (a Go value of the path's type
// included) replaces, nil removes. No JSON round trip.
func (a *resourceAPI) MergePatchMap(m map[string]any, opts ...PatchOption) (*patch.ParsedPatch, error) {
	r := a.core
	parsed, err := patch.ParseMergePatchMap(m, r.patchSchema, r.cfg)
	if err != nil {
		return nil, err
	}
	patchMap, err := applyPatchOptions(parsed, opts)
	return patchMap, err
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
	parsed, err := patch.NewParser(r.patchSchema, r.cfg).ParseOps(ops)
	if err != nil {
		return nil, err
	}
	validateOperations, err := applyPatchOptions(parsed, opts)
	return validateOperations, err
}

// ValidateServerOperations is ValidateOperations for a write the server
// makes, against the server patch schema.
func (a *resourceAPI) ValidateServerOperations(ops []patch.RawPatchOp) (*patch.ParsedPatch, error) {
	r := a.core
	validateServerOperations, err := patch.NewParser(r.serverPatchSchema, r.cfg).ParseOps(ops)
	return validateServerOperations, err
}

func applyPatchOptions(parsed *patch.ParsedPatch, opts []PatchOption) (*patch.ParsedPatch, error) {
	var cfg patchOptConfig
	for _, o := range opts {
		o(&cfg)
	}
	err := patch.ApplyPolicy(parsed, cfg.policy, cfg.validators...)
	if err != nil {
		return nil, err
	}
	return parsed, nil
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
// resource did not parse, by hand or against another schema, is ErrForeign.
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

// Merge supplies an application merge-patch struct to Update or BuildUpdate.
func Merge(value any) patch.Input {
	input := patch.Merge(value)
	return input
}
