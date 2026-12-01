//go:build unit

package exchange

import (
	"errors"
	"net/textproto"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/quarry/core"
	"github.com/ashtonian/pkg/quarry/filter"
)

// A tagger's tag is sent as a strong entity-tag, and a tag no entity-tag
// holds is the tagger's error.
func TestEntityTag(t *testing.T) {
	etag, err := entityTag("AbC-_09")
	require.NoError(t, err)
	assert.Equal(t, `"AbC-_09"`, etag)
	for _, tag := range []string{"", `a"b`, "a b", "a\tb", "a\x7fb"} {
		_, err = entityTag(tag)
		assert.Error(t, err, "%q", tag)
	}
}

// Preconditions are evaluated in RFC 9110 §13.2.2's order: If-Match by the
// strong comparison, then If-None-Match by the weak one, which a GET or a
// HEAD fails as not modified and any other method as failed. A state with
// no tag matches only "*".
func TestPreconditions_Evaluate(t *testing.T) {
	const current = `"v2"`
	for _, tt := range []struct {
		name      string
		match     []string
		noneMatch []string
		method    string
		etag      string
		want      outcome
	}{
		{"none", nil, nil, "PATCH", current, proceed},
		{"If-Match names the state", []string{current}, nil, "PATCH", current, proceed},
		{"If-Match in a list", []string{`"v1", "v2"`}, nil, "PATCH", current, proceed},
		{"If-Match across fields", []string{`"v1"`, current}, nil, "PATCH", current, proceed},
		{"If-Match names another", []string{`"v1"`}, nil, "PATCH", current, failed},
		{"If-Match weak never matches", []string{`W/"v2"`}, nil, "PATCH", current, failed},
		{"If-Match *", []string{"*"}, nil, "PATCH", current, proceed},
		{"If-Match * with no tag", []string{"*"}, nil, "PATCH", "", proceed},
		{"If-Match a tag, no tag", []string{current}, nil, "PATCH", "", failed},
		{"If-None-Match names it on a GET", nil, []string{current}, "GET", current, notModified},
		{"If-None-Match weakly on a HEAD", nil, []string{`W/"v2"`}, "HEAD", current, notModified},
		{"If-None-Match names it on a write", nil, []string{current}, "PUT", current, failed},
		{"If-None-Match another", nil, []string{`"v1"`}, "GET", current, proceed},
		{"If-None-Match * on a GET", nil, []string{"*"}, "GET", "", notModified},
		{"If-None-Match * on a write", nil, []string{"*"}, "POST", "", failed},
		{"If-None-Match a tag, no tag", nil, []string{current}, "GET", "", proceed},
		{"If-Match fails before If-None-Match", []string{`"v1"`}, []string{current}, "GET", current, failed},
		{"If-Match holds, If-None-Match decides", []string{current}, []string{current}, "GET", current, notModified},
		{"If-None-Match past text that is no tag", nil, []string{`"v1", junk, "v2"`}, "GET", current, proceed},
	} {
		t.Run(tt.name, func(t *testing.T) {
			header := textproto.MIMEHeader{}
			if tt.match != nil {
				header["If-Match"] = tt.match
			}
			if tt.noneMatch != nil {
				header["If-None-Match"] = tt.noneMatch
			}
			p, err := readPreconditions(Request{Header: header})
			require.NoError(t, err)
			got := p.evaluate(tt.method, tt.etag)
			assert.Equal(t, tt.want, got)
		})
	}
}

// An If-Match the grammar does not read is refused, never read as no
// condition, so a write is never made without the precondition its client
// sent.
func TestPreconditions_RefuseAnIfMatchThatDoesNotRead(t *testing.T) {
	for _, value := range []string{"v1", `"v1`, `"v1" "v2"`, `W/v1`, "\"a\x01b\""} {
		_, err := readPreconditions(Request{Header: textproto.MIMEHeader{"If-Match": {value}}})
		pe, ok := errors.AsType[*core.ParseError](err)
		require.True(t, ok, "%q: %v", value, err)
		assert.Equal(t, string(filter.ECodeInvalidListParam), pe.Code, value)
		assert.Equal(t, "If-Match", pe.Details["header"], value)
	}
}
