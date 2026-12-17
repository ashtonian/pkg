//go:build unit

package client

import (
	"bytes"
	"encoding/json"
	jsonv2 "encoding/json/v2"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"
)

// loose is an interface type without methods of another name than any.
type loose any

// reading is a row whose attributes are an untyped document.
type reading struct {
	ID    string         `json:"id"`
	Count int64          `json:"count,omitempty"`
	Attrs map[string]any `json:"attrs"`
	Extra loose          `json:"extra,omitempty"`
}

// Numbers float64 does not tell from others.
const (
	wideNumber = "9007199254740993"
	longNumber = "0.1234567890123456789"
	hugeNumber = "123456789012345678901234567890"
)

// readingText is a reading's JSON, and wantReading the row it is.
const readingText = `{"id":"a","count":7,"attrs":{"n":` + wideNumber + `,"deep":[{"d":` + longNumber + `}]},"extra":` + hugeNumber + `}`

func wantReading() reading {
	want := reading{
		ID: "a", Count: 7, Extra: json.Number(hugeNumber),
		Attrs: map[string]any{"n": json.Number(wideNumber), "deep": []any{map[string]any{"d": json.Number(longNumber)}}},
	}
	return want
}

// checkDecoded compares values by their Go syntax, which tells a
// json.Number from a string and a float64.
func checkDecoded(t *testing.T, want, got any) {
	t.Helper()
	if !reflect.DeepEqual(want, got) {
		t.Errorf("decoded\n%#v\nwant\n%#v", got, want)
	}
}

// Every answer keeps a number an any receives as the digits sent, however
// its caller decodes it: with encoding/json, its Decoder, encoding/json/v2 or
// Unmarshal.
func TestAnswers_KeepANumbersDigits(t *testing.T) {
	rows := []reading{wantReading()}
	for _, decoder := range []struct {
		name   string
		decode func(data []byte, v any) error
	}{
		{"json.Unmarshal", json.Unmarshal},
		{"json.Decoder", func(data []byte, v any) error {
			dec := json.NewDecoder(bytes.NewReader(data))
			err := dec.Decode(v)
			return err
		}},
		{"json/v2", func(data []byte, v any) error {
			err := jsonv2.Unmarshal(data, v)
			return err
		}},
		{"Unmarshal", Unmarshal},
	} {
		for _, tt := range []struct {
			name, body string
			into, want any
		}{
			{"Page", `{"items":[` + readingText + `],"page_info":{}}`, &Page[reading]{}, &Page[reading]{Items: rows}},
			{
				"CreateAnswer", `{"created":[` + readingText + `],"updated":[` + readingText + `],"existing":[` + readingText + `]}`,
				&CreateAnswer[reading]{}, &CreateAnswer[reading]{Created: rows, Updated: rows, Existing: rows},
			},
			{"PatchAnswer", `{"updated":[` + readingText + `]}`, &PatchAnswer[reading]{}, &PatchAnswer[reading]{Updated: rows}},
			{"DeleteAnswer", `{"deleted":[` + readingText + `]}`, &DeleteAnswer[reading]{}, &DeleteAnswer[reading]{Deleted: rows}},
			{"Row", readingText, &Row[reading]{}, &Row[reading]{Item: wantReading()}},
			{"Nullable", `{"n":` + wideNumber + `}`, &Nullable[map[string]any]{}, new(Set(map[string]any{"n": json.Number(wideNumber)}))},
			{
				"Error", `{"code":"E2067","message":"m","details":{"limit":` + wideNumber + `}}`,
				&Error{}, &Error{Code: CodeInvalidListParam, Message: "m", Details: map[string]any{"limit": json.Number(wideNumber)}},
			},
		} {
			t.Run(tt.name+"/"+decoder.name, func(t *testing.T) {
				into := reflect.New(reflect.TypeOf(tt.into).Elem()).Interface()
				err := decoder.decode([]byte(tt.body), into)
				if err != nil {
					t.Fatal(err)
				}
				checkDecoded(t, tt.want, into)
			})
		}
	}
}

// The rows an answer carries as JSON text, a refused request's details and
// any value Unmarshal is given read their numbers as an answer's rows do.
func TestNumbers_OutsideAnAnswersType(t *testing.T) {
	expanded := map[string]map[string]json.RawMessage{"readings": {"a": json.RawMessage(readingText)}}
	rows, err := ExpandedRowsOf[reading](expanded, "readings")
	if err != nil {
		t.Fatal(err)
	}
	checkDecoded(t, map[string]reading{"a": wantReading()}, rows)

	body := `{"code":"E2067","message":"m","details":{"limit":` + wideNumber + `}}`
	refused, ok := errors.AsType[*Error](DecodeError(422, []byte(body)))
	if !ok {
		t.Fatal("no *Error")
	}
	checkDecoded(t, map[string]any{"limit": json.Number(wideNumber)}, refused.Details)

	// A type of the application's own over an answer's has none of its
	// methods.
	type readings Page[reading]
	var page readings
	err = Unmarshal([]byte(`{"items":[`+readingText+`],"page_info":{}}`), &page)
	if err != nil {
		t.Fatal(err)
	}
	checkDecoded(t, []reading{wantReading()}, page.Items)
}

// An answer decodes as encoding/json decodes its struct but for those
// numbers: the same value over what it held, the caller's decoder options,
// and the same error.
func TestAnswers_DecodeAsEncodingJSON(t *testing.T) {
	type item struct {
		ID    string `json:"id"`
		Count int    `json:"count"`
		Attrs any    `json:"attrs"`
	}
	type plain Page[item]
	for _, body := range []string{
		`null`, `{}`, `{"items":null}`, `{"items":[]}`, `[]`, `1`, `"x"`, ``, `{`, `{"items":[{]}`, `{"items":[]} x`,
		`{"items":[{"id":"b"}],"page_info":{"has_next_page":true,"end_cursor":"c","total_count":3}}`,
		`{"items":[{"id":"b","count":"3"}]}`, `{"items":[{"id":5}]}`, `{"items":[{"count":1.5}]}`, `{"items":{}}`, `{"page_info":[]}`,
		`{"ITEMS":[{"ID":"b"}]}`, `{"items":[{"id":"b","id":"c"}],"items":[{"count":2}]}`, "{\"items\":[{\"id\":\"\xff\"}]}",
		`{"items":[{"id":"b","attrs":{"s":"1","b":true,"z":null}}],"facets":{"f":[{"key":"k","count":2}]}}`,
		`{"unknown":1}`, `{"items":[{"unknown":1}]}`, `{"_relations":{"tags":{"a":["t"]}},"_expanded":{"tags":{"t":{"n":1}}}}`,
	} {
		for _, strict := range []bool{false, true} {
			t.Run(fmt.Sprintf("%.40s/%v", body, strict), func(t *testing.T) {
				held := func() Page[item] {
					page := Page[item]{Items: []item{{ID: "a", Count: 1}}, Truncated: map[string][]string{"tags": {"a"}}}
					return page
				}
				got, want := held(), plain(held())
				decode := func(v any) error {
					dec := json.NewDecoder(strings.NewReader(body))
					if strict {
						dec.DisallowUnknownFields()
					}
					err := dec.Decode(v)
					return err
				}
				wantErr, err := decode(&want), decode(&got)
				checkSameError(t, wantErr, err)
				if wantErr == nil {
					checkDecoded(t, want, plain(got))
				}
			})
		}
	}
}

// checkSameError compares two errors but for the name of the answer's type,
// which a type mismatch gives.
func checkSameError(t *testing.T, want, got error) {
	t.Helper()
	wantType, isType := errors.AsType[*json.UnmarshalTypeError](want)
	gotType, ok := errors.AsType[*json.UnmarshalTypeError](got)
	if isType && ok {
		same := wantType.Value == gotType.Value && wantType.Field == gotType.Field && wantType.Offset == gotType.Offset
		if !same {
			t.Errorf("error %+v, want %+v", gotType, wantType)
		}
		return
	}
	wantText, gotText := fmt.Sprintf("%T %v", want, want), fmt.Sprintf("%T %v", got, got)
	if wantText != gotText {
		t.Errorf("error %T (%v), want %T (%v)", got, got, want, want)
	}
}

// The caller's own unmarshalers for encoding/json/v2 still run, ahead of the
// rule for numbers.
func TestAnswers_KeepTheCallersUnmarshalers(t *testing.T) {
	upper := jsonv2.UnmarshalFunc(func(data []byte, v *string) error {
		*v = strings.ToUpper(strings.Trim(string(data), `"`))
		return nil
	})
	var page Page[reading]
	err := jsonv2.Unmarshal([]byte(`{"items":[{"id":"a","attrs":{"N":`+wideNumber+`}}]}`), &page, jsonv2.WithUnmarshalers(upper))
	if err != nil {
		t.Fatal(err)
	}
	checkDecoded(t, []reading{{ID: "A", Attrs: map[string]any{"N": json.Number(wideNumber)}}}, page.Items)
}

// A type no document reaches an interface in has no unmarshalers, so it
// decodes as it would without the rule, and only an interface type of a name
// of its own takes the wider ones.
func TestExactNumbers_AreWhatATypeReaches(t *testing.T) {
	type typed struct {
		Name string
		Next *typed
		Raw  json.RawMessage
		Own  Quoted[int]
	}
	for _, tt := range []struct {
		typ  reflect.Type
		want *jsonv2.Unmarshalers
	}{
		{nil, nil},
		{reflect.TypeFor[typed](), nil},
		{reflect.TypeFor[map[string][]*typed](), nil},
		{reflect.TypeFor[Nullable[any]](), nil},
		{reflect.TypeFor[error](), nil},
		{reflect.TypeFor[any](), numbers},
		{reflect.TypeFor[*map[string][]any](), numbers},
		{reflect.TypeFor[struct{ A struct{ B any } }](), numbers},
		{reflect.TypeFor[Page[typed]](), numbers},
		{reflect.TypeFor[[2]loose](), namedNumbers},
		{reflect.TypeFor[reading](), namedNumbers},
	} {
		for range 2 {
			got := ExactNumbers(tt.typ)
			if got != tt.want {
				t.Errorf("%v: %p, want %p", tt.typ, got, tt.want)
			}
		}
	}
}
