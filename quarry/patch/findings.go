package patch

import (
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/ashtonian/pkg/quarry/core"
)

// ErrUnjudged is returned for a patch with findings (WithFindings) given to
// anything that writes or applies it without saying they were judged: what
// it breaks would otherwise be stored with nothing to say so.
// It is the server's mistake, never the request's.
var ErrUnjudged = errors.New("patch: the patch breaks constraints nothing judged")

// Finding is a declared constraint an operation breaks, or a member of a
// typed document it could leave as the document's type never writes it, kept
// on the parsed patch by a parse under WithFindings.
type Finding struct {
	// Operation is the operation's index in ParsedPatch.Operations.
	Operation int
	// Path is the path the operation names.
	Path string
	// Constraint names the broken constraint (core.ConstraintEnum, …) and
	// Limit is the schema's, as ConstraintError holds them; both are empty
	// for a Null and a Member.
	Constraint string
	Limit      string
	// Null reports a null written to, or a remove of, a field whose column
	// holds none. No judgment can accept it: there is nothing to store.
	Null bool
	// Member is the path of a member of a typed document that the patch could
	// leave as the document's type never writes it: missing, where the type
	// always writes it, or empty, where the type leaves it out (omitempty,
	// omitzero). For a JSON Patch it is Path itself, or the map or list
	// holding it where a remove of one of its entries may leave it empty or a
	// fixed-size array would change length; for a merge a path below Path.
	// It is empty for any other finding. It is found without the stored row,
	// which may hold the rest of the document. No judgment can accept it:
	// what the store would hold is not what the type writes.
	Member string
	// Err is the refusal a parse without WithFindings returns for it
	// (E2077).
	Err *core.Error
}

// ParseOption configures a parse of a patch.
type ParseOption func(*parseConfig)

type parseConfig struct {
	findings bool
}

// WithFindings keeps the declared constraints a patch breaks (an enum, a
// bound, an element count, a null where the column holds none) and the
// members of a typed document it could leave as the document's type never
// writes them (Finding.Member) as findings of the parsed patch
// (ParsedPatch.Findings) rather than refuse it, so that the application can
// judge the row the patch would leave. Everything else is refused as ever,
// with the error a parse without it returns: the grammar, an unknown path or
// member, an operation a path does not allow, a value of another type, a
// merge into a type with JSON methods of its own, a relation's keys, a
// validator whose failure is no *ConstraintError, and the value of a test,
// which writes nothing.
//
// A patch with findings is ErrUnjudged to everything that writes or applies
// it, but for a composition told they were judged (WithFindingsJudged).
func WithFindings() ParseOption {
	option := func(c *parseConfig) { c.findings = true }
	return option
}

func newParseConfig(opts []ParseOption) parseConfig {
	var cfg parseConfig
	for _, opt := range opts {
		opt(&cfg)
	}
	return cfg
}

// nullError is the failure of a null written to a field that holds none.
type nullError struct {
	reason string
}

func (e *nullError) Error() string { return e.reason }

// finding is f as a finding, and whether it is one: the failure of a
// declared constraint, of a null the field does not hold, or of a member
// its document's type never writes so, which findingsOf names by its path
// (memberError.pointer).
func (f stepFailure) finding() (Finding, bool) {
	if f.code != ECodePatchValueInvalid {
		return Finding{}, false
	}
	broken, isConstraint := errors.AsType[*ConstraintError](f.cause)
	if isConstraint {
		finding := Finding{Constraint: broken.Constraint, Limit: broken.Limit}
		return finding, true
	}
	_, isNull := errors.AsType[*nullError](f.cause)
	if isNull {
		finding := Finding{Null: true}
		return finding, true
	}
	_, isMember := errors.AsType[*memberError](f.cause)
	if isMember {
		return Finding{}, true
	}
	return Finding{}, false
}

// refuses reports whether failures, those of op on the path ps, refuse the
// patch rather than stay on it as findings.
func (c parseConfig) refuses(ps *PathSchema, op PatchOp, failures []stepFailure) bool {
	if len(failures) == 0 {
		return false
	}
	if !c.findings || op == PatchOpTest {
		return true
	}
	// A merge's null is a remove, checked for nullability before it is for
	// permission: a path that can be neither removed nor replaced takes none.
	writable := op != PatchOpRemove || ps.AllowsOp(PatchOpRemove) || ps.AllowsOp(PatchOpReplace)
	if !writable {
		return true
	}
	refused := slices.ContainsFunc(failures, func(f stepFailure) bool {
		_, isFinding := f.finding()
		refuses := !isFinding
		return refuses
	})
	return refused
}

// findingsOf are failures, the kept ones of the operation at index in the
// patch, as findings framed as a refusal frames them.
func findingsOf(failures []stepFailure, index int, op PatchOp, path string, at position) []Finding {
	failures = boundFailures(failures)
	findings := make([]Finding, 0, len(failures))
	for _, f := range failures {
		finding, _ := f.finding()
		finding.Operation = index
		finding.Path = path
		member, isMember := errors.AsType[*memberError](f.cause)
		if isMember {
			finding.Member = member.pointer(path)
		}
		finding.Err = operationFailure(f, op, path, at)
		findings = append(findings, finding)
	}
	return findings
}

// Findings are the declared constraints the patch breaks and the document
// members it could leave as their type never writes them, in operation
// order: none unless it was parsed WithFindings. An operation that has more
// than ten keeps the first ten, the first's Err carrying how many there were
// (DetailFailureCount).
func (p *ParsedPatch) Findings() []Finding {
	findings := slices.Clone(p.findings)
	return findings
}

// checkJudged refuses a patch with findings.
func checkJudged(p *ParsedPatch) error {
	if len(p.findings) == 0 {
		return nil
	}
	paths := make([]string, 0, len(p.findings))
	for _, f := range p.findings {
		paths = append(paths, f.Path)
	}
	named := strings.Join(slices.Compact(paths), ", ")
	err := fmt.Errorf("%w: %s", ErrUnjudged, named)
	return err
}
