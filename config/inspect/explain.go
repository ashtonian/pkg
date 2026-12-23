package inspect

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"reflect"
	"slices"
	"strings"

	"github.com/ashtonian/pkg/config/internal/diff"
	"github.com/ashtonian/pkg/config/internal/redact"
	"github.com/ashtonian/pkg/config/internal/schema"

	"github.com/ashtonian/pkg/config"
)

// explainRow is one key of an explanation.
type explainRow struct {
	Key        string          `json:"key"`
	Value      string          `json:"value"`
	Input      config.Source   `json:"input"`
	Transforms []config.Source `json:"transforms,omitempty"`
	Exact      bool            `json:"exact"`
}

// PrintExplain writes where each value of cfg came from: the key, the value as
// [PrintRedacted] shows it — sensitive values redacted — the input source the
// merge kept, and the stages that changed it after decoding. provenance is the
// Provenance of the snapshot that holds cfg, which [config.LoadSnapshot] and a
// [config.Loader] with [config.WithProvenance] record; nil is an error.
//
// [WithFormat] selects FormatTable (the default) or FormatJSON (an array of
// rows); keys come in declaration order, or by name with [WithSortByName].
// It returns the first write error, or an error for any other format.
func PrintExplain[T any](cfg *T, provenance map[string]config.Origin, opts ...PrintOption) error {
	if provenance == nil {
		err := errors.New("config: the snapshot has no provenance; load it with LoadSnapshot or a Loader with WithProvenance")
		return err
	}
	po := defaultPrintOptions()
	for _, opt := range opts {
		opt(&po)
	}
	format := po.formatOr(FormatTable)
	if format != FormatTable && format != FormatJSON {
		err := fmt.Errorf("config: PrintExplain writes %q or %q, not %q", FormatTable, FormatJSON, format)
		return err
	}

	var rows []explainRow
	root, err := schema.Root(reflect.TypeFor[T]())
	if err != nil {
		return err
	}
	values := map[string]string{}
	entries, err := collectEntriesChecked(cfg)
	if err != nil {
		return err
	}
	for _, e := range entries {
		values[e.name] = e.value
	}
	seen := make(map[string]bool, len(provenance))
	err = diff.CompareEvery(root, diff.RootValue(cfg), func(d *diff.Delta) {
		key := d.Path.String()
		o, ok := provenance[key]
		if !ok {
			return
		}
		value, ok := values[key]
		if !ok {
			value = d.Value(0).Text // scalar lists have one printer row, but one origin per element
		}
		seen[key] = true
		rows = append(rows, explainRow{Key: key, Value: value, Input: o.Input, Transforms: o.Transforms, Exact: o.Exact})
	})
	if err != nil {
		return err
	}
	// A value no walk reaches — beneath a container compared whole — keeps
	// its provenance row, with no value shown.
	for _, key := range slices.Sorted(maps.Keys(provenance)) {
		if !seen[key] {
			o := provenance[key]
			rows = append(rows, explainRow{Key: key, Value: redact.Placeholder, Input: o.Input, Transforms: o.Transforms, Exact: o.Exact})
		}
	}
	if po.sortByName {
		slices.SortFunc(rows, func(a, b explainRow) int {
			n := cmp.Compare(a.Key, b.Key)
			return n
		})
	}

	if format == FormatJSON {
		enc := json.NewEncoder(po.writer)
		enc.SetIndent("", "  ")
		err = enc.Encode(rows)
		return err
	}
	err = explainTable(po.writer, rows)
	return err
}

func explainTable(w io.Writer, rows []explainRow) error {
	keyW, valW := len("KEY"), len("VALUE")
	sources := make([]string, len(rows))
	for i, r := range rows {
		keyW, valW = max(keyW, len(r.Key)), max(valW, len(r.Value))
		var b strings.Builder
		b.WriteString(r.Input.String())
		for _, t := range r.Transforms {
			b.WriteString(" → " + t.String())
		}
		if !r.Exact {
			b.WriteString(" (inexact)")
		}
		sources[i] = b.String()
	}
	ew := &errWriter{w: w}
	row := fmt.Sprintf("%%-%ds  %%-%ds  %%s\n", keyW, valW)
	ew.printf(row, "KEY", "VALUE", "SOURCE")
	ew.printf("%s\n", strings.Repeat("-", keyW+valW+30))
	for i, r := range rows {
		ew.printf(row, r.Key, r.Value, sources[i])
	}
	return ew.err
}
