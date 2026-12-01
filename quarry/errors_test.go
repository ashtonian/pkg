//go:build unit

package quarry_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/quarry"
	"github.com/ashtonian/pkg/quarry/core"
	"github.com/ashtonian/pkg/quarry/filter"
	"github.com/ashtonian/pkg/quarry/patch"
	"github.com/ashtonian/pkg/quarry/quarryhttp"
)

type isEntity struct {
	ID   string `json:"id"   quarry:"filter"`
	Name string `json:"name" quarry:"filter,patch"`
}

// Code identity survives wrapping alongside cause, path and operation index.
func TestParseError_IsByCode(t *testing.T) {
	p, err := quarry.New[isEntity](onSQLite, "is_entities")
	require.NoError(t, err)

	_, err = p.ParseFilter(`{"absent":1}`)
	wrapped := fmt.Errorf("list devices: %w", err)
	assert.ErrorIs(t, wrapped, filter.ECodeUnknownField)
	assert.NotErrorIs(t, wrapped, filter.ECodeInvalidOperator)

	_, err = p.ParsePatch([]byte(`[{"op":"replace","path":"/nope","value":1}]`))
	var pe *core.ParseError
	require.ErrorAs(t, fmt.Errorf("update: %w", err), &pe)
	assert.ErrorIs(t, err, patch.ECodePatchFieldNotFound)
	assert.Equal(t, "/nope", pe.Path)
	require.NotNil(t, pe.Index)
	assert.Equal(t, 0, *pe.Index)

	cause := errors.New("decoder failed")
	coded := core.NewError(filter.ECodeInvalidJSON, "", core.WithCause(cause))
	assert.ErrorIs(t, coded, cause, "the cause stays reachable")
	assert.ErrorIs(t, coded, filter.ECodeInvalidJSON)
	uncoded, alsoUncoded := core.NewError("", ""), core.NewError("", "")
	assert.NotErrorIs(t, uncoded, alsoUncoded, "an empty code matches nothing")
}

// Each root sentinel is reached with errors.Is from the call that returns
// it, under one prefix naming the package and the table once; the sentinel
// itself carries none.
func TestRootSentinels_OnePrefixShape(t *testing.T) {
	type device struct {
		ID       string `json:"id"        db:"id"        quarry:"filter"`
		TenantID int64  `json:"tenant_id" db:"tenant_id"`
		Name     string `json:"name"      db:"name"      quarry:"filter,patch"`
	}
	devices := quarry.MustNew[device](onSQLite, "devices", quarry.TenantColumn("tenant_id"))
	other := quarry.MustNew[device](onSQLite, "devices", quarry.TenantColumn("tenant_id"))
	rename, err := devices.ParseMergePatch([]byte(`{"name":"x"}`))
	require.NoError(t, err)
	foreign, err := other.ParseMergePatch([]byte(`{"name":"x"}`))
	require.NoError(t, err)
	tenant := quarry.Scope{Tenant: "1"}
	reg := quarry.NewSchemaRegistry()
	quarry.MustRegisterResource(reg, devices)
	// A batch's targets are judged against the rows its Current reads, so
	// ErrUpdateBatchTargets comes from a database: the corpus holds it to
	// this shape (UpdateBatch_MissingTargetNamesItsResourceOnce).
	run := func(build func() error) error {
		buildErr := build()
		return buildErr
	}

	for _, tt := range []struct {
		name string
		err  error
		want error
	}{
		{"a list without a tenant", run(func() error { _, err := devices.BuildList(nil, quarry.Scope{}); return err }), quarry.ErrTenantRequired},
		{"an update without a tenant", run(func() error { _, err := devices.BuildUpdate(rename, quarry.ByID("a"), quarry.Scope{}); return err }), quarry.ErrTenantRequired},
		{"a tenant the column cannot hold", run(func() error { _, err := devices.BuildList(nil, quarry.Scope{Tenant: "abc"}); return err }), quarry.ErrTenantInvalid},
		{"no target", run(func() error { _, err := devices.BuildUpdate(rename, quarry.Target{}, tenant); return err }), quarry.ErrNoTarget},
		{"a key of another type", run(func() error { _, err := devices.BuildUpdate(rename, quarry.ByID(7), tenant); return err }), quarry.ErrKeyInvalid},
		{"one of several keys of another type", run(func() error { _, err := devices.BuildUpdate(rename, quarry.ByIDs("a", 7), tenant); return err }), quarry.ErrKeyInvalid},
		{"a key holding U+0000", run(func() error { _, err := devices.BuildUpdate(rename, quarry.ByID("a\x00b"), tenant); return err }), quarry.ErrKeyInvalid},
		{"a key of invalid UTF-8", run(func() error { _, err := devices.BuildUpdate(rename, quarry.ByIDs("a", "\xff"), tenant); return err }), quarry.ErrKeyInvalid},
		{"a batch key holding U+0000", run(func() error {
			_, err := devices.BuildUpdateBatch([]quarry.RowUpdate{{Key: quarry.Key{"a\x00"}, Patch: rename}}, tenant)
			return err
		}), quarry.ErrKeyInvalid},
		{"a batch key of another type", run(func() error {
			_, err := devices.BuildUpdateBatch([]quarry.RowUpdate{{Key: quarry.Key{7}, Patch: rename}}, tenant)
			return err
		}), quarry.ErrKeyInvalid},
		{"a widening scope", run(func() error {
			_, err := devices.BuildUpdate(rename, quarry.ByID("a"), quarry.Scope{Tenant: "1", IncludeDeleted: true})
			return err
		}), quarry.ErrWriteScope},
		{"another resource's patch", run(func() error { _, err := devices.BuildUpdate(foreign, quarry.ByID("a"), tenant); return err }), quarry.ErrForeign},
		{"a taken name", quarry.RegisterResource(reg, other), quarry.ErrRegistered},
	} {
		t.Run(tt.name, func(t *testing.T) {
			require.ErrorIs(t, tt.err, tt.want)
			msg := tt.err.Error()
			assert.True(t, strings.HasPrefix(msg, "quarry: devices: "), msg)
			assert.Equal(t, 1, strings.Count(msg, "quarry:"), msg)
			assert.Equal(t, 1, strings.Count(msg, "devices"), msg)
			assert.NotContains(t, tt.want.Error(), "quarry:")
			_, isParseError := errors.AsType[*core.ParseError](tt.err)
			assert.False(t, isParseError, "the server's mistake, never the request's")
		})
	}
}

func TestQuarryCodesCatalog(t *testing.T) {
	codes := quarry.Codes()
	require.NotEmpty(t, codes)
	seen := make(map[quarry.Code]bool)
	for _, code := range codes {
		assert.False(t, seen[code], "duplicate code %s", code)
		seen[code] = true
		assert.NotEmpty(t, code.ErrorMessage(), code)
		assert.Contains(t, []int{400, 404, 409, 422, 500}, quarryhttp.Status(code), code)
		assert.True(t, code.IsErrorUserFacing(), code)
	}
	assert.Contains(t, seen, quarry.Code("E2061"))
	assert.Contains(t, seen, quarry.Code("E2064"))
}

// A retired code is one a release raised and quarry raises no longer. Its
// identifier never names another error: a client that branches on it, or a
// log that recorded it, would read the new error as the old one.
func TestCodeCatalog_NeverReusesARetiredCode(t *testing.T) {
	type retiredCode struct {
		Code         string `json:"code"`
		Status       int    `json:"status"`
		Message      string `json:"message"`
		LastReleased string `json:"last_released"`
	}
	data, err := os.ReadFile("testdata/retired_error_codes.json")
	require.NoError(t, err)
	var retired []retiredCode
	err = json.Unmarshal(data, &retired)
	require.NoError(t, err)
	require.NotEmpty(t, retired)
	catalog := make(map[string]bool)
	for _, code := range quarry.Codes() {
		catalog[code.String()] = true
	}
	seen := make(map[string]bool)
	for _, code := range retired {
		assert.False(t, catalog[code.Code], "%s was retired after %s and names no other error", code.Code, code.LastReleased)
		assert.False(t, seen[code.Code], "%s is listed twice", code.Code)
		assert.NotZero(t, code.Status, code.Code)
		assert.NotEmpty(t, code.Message, code.Code)
		assert.NotEmpty(t, code.LastReleased, code.Code)
		seen[code.Code] = true
	}
}

func TestCodeCatalog_MatchesItsWireSnapshot(t *testing.T) {
	type entry struct {
		Code    string `json:"code"`
		Status  int    `json:"status"`
		Message string `json:"message"`
	}
	codes := quarry.Codes()
	slices.Sort(codes)
	got := make([]entry, len(codes))
	for i, code := range codes {
		got[i] = entry{code.String(), quarryhttp.Status(code), code.ErrorMessage()}
	}
	encoded, err := json.Marshal(got)
	require.NoError(t, err)
	want, err := os.ReadFile("testdata/error_codes.json")
	require.NoError(t, err)
	assert.JSONEq(t, string(want), string(encoded))
}

// statusAnswerer is how middleware that imports no quarry package reads a
// status from an error, through the deprecated ErrorHTTPStatus methods.
type statusAnswerer interface {
	ErrorHTTPStatus() int
}

// quarryhttp answers each code with its status, an undefined code as
// invalid input; the deprecated ErrorHTTPStatus methods answer the same
// until they go.
func TestStatus_AnswersEachCode(t *testing.T) {
	assert.Equal(t, http.StatusUnprocessableEntity, quarryhttp.Status("E9999"))
	assert.Equal(t, http.StatusBadRequest, quarryhttp.Status(filter.ECodeInvalidUUID))
	assert.Equal(t, http.StatusNotFound, quarryhttp.Status(quarry.ECodeSchemaNotFound))
	for _, code := range quarry.Codes() {
		var fromCode statusAnswerer = code
		var fromError statusAnswerer = core.NewError(code, "")
		want := quarryhttp.Status(code)
		assert.Equal(t, want, fromCode.ErrorHTTPStatus(), code)
		assert.Equal(t, want, fromError.ErrorHTTPStatus(), code)
	}
}

// tagMarker is a tag value an error must not repeat: reflect writes an
// unnamed struct type with its fields' tags, values included.
const tagMarker = "tag-value-marker"

// markedRow is an unnamed struct type, as a row type may be.
type markedRow = struct {
	ID string `json:"id" db:"id" note:"tag-value-marker"`
}

type markedDocRow struct {
	ID  string `json:"id" db:"id"`
	Doc struct {
		Kind string `json:"kind" note:"tag-value-marker"`
	} `json:"doc" db:"doc" quarry:"patch"`
}

type markedFilterRow struct {
	ID   string `json:"id" db:"id"`
	Meta struct {
		X int `json:"x" note:"tag-value-marker"`
	} `json:"meta" db:"meta" quarry:"filter"`
}

// An error naming a row, document, patch-target or filter-field type names
// it as gowalker.TypeText writes it: without its fields' tags.
func TestTypeText_ErrorsLeaveOutTagValues(t *testing.T) {
	docs := func(t *testing.T) *quarry.Resource[markedDocRow] {
		t.Helper()
		r, err := quarry.New[markedDocRow](onPostgres, "docs", quarry.ColumnType("doc", core.SQLJSONB), quarry.CustomizeSchemas(func(s quarry.Schemas) error {
			err := s.Patch.AddPath("/doc/*", &patch.PathSchema{AllowedOps: []patch.PatchOp{patch.PatchOpReplace}, DataType: core.FieldTypeAny, SQLColumn: "doc"})
			return err
		}))
		require.NoError(t, err)
		return r
	}
	for _, tt := range []struct {
		name string
		err  func(t *testing.T) error
		want string
	}{
		{
			name: "row type",
			err: func(t *testing.T) error {
				_, err := quarry.New[markedRow](onPostgres, "rows", quarry.TenantColumn("tenant_id"))
				return err
			},
			want: `tenant column "tenant_id" is not a column of struct { ID string }`,
		},
		{
			name: "stored document type",
			err: func(t *testing.T) error {
				scanner, err := docs(t).RowScanner()
				require.NoError(t, err)
				_, err = scanner.Scan(scanStrings(`{"Kind":"x"}`))
				return err
			},
			want: `JSON member "/Kind" is noncanonical for struct { Kind string }; use "kind"`,
		},
		{
			name: "patch target type",
			err: func(t *testing.T) error {
				_, err := docs(t).ParsePatch([]byte(`[{"op":"replace","path":"/doc/nope","value":1}]`))
				return err
			},
			want: `struct { Kind string } has no member "nope"`,
		},
		{
			name: "filter field type",
			err: func(t *testing.T) error {
				_, err := quarry.New[markedFilterRow](onPostgres, "filters", quarry.ColumnType("meta", core.SQLDate))
				return err
			},
			want: `column "meta" declares a civil date; use core.Date, not struct { X int }`,
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			err := tt.err(t)
			require.Error(t, err)
			assert.NotContains(t, err.Error(), tagMarker)
			assert.Contains(t, err.Error(), tt.want)
		})
	}
}
