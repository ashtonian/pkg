package inspect

import (
	"bytes"
	"errors"
	"reflect"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/ashtonian/pkg/config"
	"github.com/ashtonian/pkg/config/internal/configtest"
	"github.com/ashtonian/pkg/config/internal/redact"
	"github.com/ashtonian/pkg/config/internal/schema"
)

// inspectionRuns counts TestInspectionDoesNotDecodeTags's runs in the process.
var inspectionRuns atomic.Int32 //nolint:gochecknoglobals // it counts across -count's runs

func TestInspectionDoesNotDecodeTags(t *testing.T) {
	type cfg struct {
		Value configtest.CountedText `config:"value" example:"example"`
	}
	// The cache keeps cfg's entry for the process, and an entry validates its
	// tags once: only the test's first run in the process sees that decode.
	want := int32(0)
	inspectionRunCount := inspectionRuns.Add(1)
	if inspectionRunCount == 1 {
		want = 1
	}
	before := configtest.CountedTextDecodes.Load()
	for _, format := range []string{FormatTable, FormatJSON, FormatYAML} {
		var out bytes.Buffer
		err := PrintRedacted(cfg{Value: "live"}, WithWriter(&out), WithFormat(format))
		if err != nil {
			t.Fatal(err)
		}
		outBytes := out.Bytes()
		if !bytes.Contains(outBytes, []byte("live")) {
			t.Fatal(out.String())
		}
	}
	_, redactedMapCheckedErr := RedactedMapChecked(cfg{})
	if redactedMapCheckedErr != nil {
		t.Fatal(redactedMapCheckedErr)
	}
	_, redactedTreeCheckedErr := RedactedTreeChecked(cfg{})
	if redactedTreeCheckedErr != nil {
		t.Fatal(redactedTreeCheckedErr)
	}
	_, fieldsCheckedErr := config.FieldsChecked[cfg]()
	if fieldsCheckedErr != nil {
		t.Fatal(fieldsCheckedErr)
	}
	got := configtest.CountedTextDecodes.Load() - before
	if got != 0 {
		t.Fatalf("inspection decoded tags %d times", got)
	}
	var wg sync.WaitGroup
	for range 12 {
		wg.Go(func() {
			_, err := schema.Root(reflect.TypeFor[cfg]())
			if err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	got = configtest.CountedTextDecodes.Load() - before
	if got != want {
		t.Fatalf("load-time validation decoded the example %d times; want %d", got, want)
	}
}

type conflictingInspection struct {
	Port  int `config:"Port"`
	Other int `config:"PORT"`
}

func TestInspectionReportsStructuralErrorsWithoutPartialOutput(t *testing.T) {
	for _, cfg := range []any{
		conflictingInspection{80, 90},
		struct {
			Good    int
			Dynamic any
		}{Good: 42, Dynamic: conflictingInspection{80, 90}},
	} {
		for _, format := range []string{FormatTable, FormatJSON, FormatYAML} {
			var out bytes.Buffer
			err := PrintRedacted(cfg, WithWriter(&out), WithFormat(format))
			unexpected := !errors.Is(err, config.ErrSchema) || out.Len() != 0
			if unexpected {
				t.Fatalf("format=%s err=%v output=%q", format, err, out.String())
			}
		}
		got, err := RedactedMapChecked(cfg)
		if !errors.Is(err, config.ErrSchema) || got != nil {
			t.Fatalf("map=%v err=%v", got, err)
		}
		redactedTreeChecked, err := RedactedTreeChecked(cfg)
		if !errors.Is(err, config.ErrSchema) || redactedTreeChecked != nil {
			t.Fatalf("tree=%v err=%v", redactedTreeChecked, err)
		}
		unexpected := RedactedMap(cfg) != nil || RedactedTree(cfg) != nil
		if unexpected {
			t.Fatal("legacy diagnostics returned partial values")
		}
	}
	got, err := config.FieldsChecked[conflictingInspection]()
	if !errors.Is(err, config.ErrSchema) || got != nil {
		t.Fatalf("fields=%v err=%v", got, err)
	}
	got = config.Fields[conflictingInspection]()
	if got != nil {
		t.Fatal(got)
	}
	_, err = config.Load[conflictingInspection](t.Context())
	if !errors.Is(err, config.ErrSchema) {
		t.Fatal(err)
	}
	_, err = config.FieldsChecked[int]()
	if !errors.Is(err, config.ErrSchema) {
		t.Fatal(err)
	}
}

func TestInspectionKeepsConservativeRedactionWithoutTagValidation(t *testing.T) {
	type cfg struct {
		Value string `config:"value" sensitive:"yes" example:"a"`
	}
	for _, format := range []string{FormatTable, FormatJSON, FormatYAML} {
		var out bytes.Buffer
		err := PrintRedacted(cfg{"never-print-me"}, WithWriter(&out), WithFormat(format))
		if err != nil {
			t.Fatal(err)
		}
		unexpected := bytes.Contains(out.Bytes(), []byte("never-print-me")) || !bytes.Contains(out.Bytes(), []byte(redact.Placeholder))
		if unexpected {
			t.Fatal(out.String())
		}
	}
	_, err := config.Load[cfg](t.Context())
	if !errors.Is(err, config.ErrSchema) {
		t.Fatal(err)
	}
}
