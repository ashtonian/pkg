package patch

import (
	"encoding/json"

	"github.com/ashtonian/pkg/quarry/core"
)

// Input is a parsed patch or an encoded merge document awaiting schema validation.
type Input interface {
	prepare(*PatchSchema, *core.ParserConfig) (*ParsedPatch, error)
}

func (p *ParsedPatch) prepare(_ *PatchSchema, _ *core.ParserConfig) (*ParsedPatch, error) {
	return p, nil
}

type mergeBody struct {
	data []byte
	err  error
}

func (m mergeBody) prepare(s *PatchSchema, cfg *core.ParserConfig) (*ParsedPatch, error) {
	if m.err != nil {
		return nil, m.err
	}
	p, err := ParseMergePatch(m.data, s, cfg)
	return p, err
}

// Prepare validates a merge body or returns an already parsed patch. The caller
// must check ownership of the parsed result against its permitted schemas.
func Prepare(body Input, s *PatchSchema, cfg *core.ParserConfig) (*ParsedPatch, error) {
	if body == nil {
		return nil, nil
	}
	p, err := body.prepare(s, cfg)
	return p, err
}

// Merge encodes a Go merge-patch value once. Validation uses the destination's schema.
func Merge(value any) Input {
	data, err := json.Marshal(value)
	body := mergeBody{data: data, err: err}
	return body
}
