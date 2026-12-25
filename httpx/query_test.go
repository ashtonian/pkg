//go:build unit

package httpx

import (
	"errors"
	"net/http"
	"reflect"
	"testing"
)

func TestParseAcceptQuery(t *testing.T) {
	h := http.Header{"Accept-Query": {
		`"Application/JsonPath", application/sql;charset="UTF-8"`,
		`"3d/example"; version=v1;version="v2";note="a,b;\"c\\d", text/*, */*`,
	}}
	want := []QueryMediaRange{
		{MediaType: "application/jsonpath"},
		{MediaType: "application/sql", Params: map[string]string{"charset": "UTF-8"}},
		{MediaType: "3d/example", Params: map[string]string{"version": "v2", "note": `a,b;"c\d`}},
		{MediaType: "text/*"},
		{MediaType: "*/*"},
	}
	got, err := ParseAcceptQuery(h)
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("ranges = %#v, %v, want %#v", got, err, want)
	}
	got, err = ParseAcceptQuery(nil)
	if got != nil || err != nil {
		t.Fatalf("absent field = %#v, %v", got, err)
	}
}

func TestInvalidAcceptQuery(t *testing.T) {
	for _, value := range []string{
		"application", "3d/example", "text/*+json", "*/json", "text/plain,", "text/plain ;a=b",
		"text/plain;a", "text/plain;A=b", "text/plain;q=0.5", "text/plain;a=?1", "(text/plain)",
		`"text/plain;a=b"`, `" text/plain"`, `text/plain;x="\n"`, `text/plain;x="ü"`, `text/plain;x="oops`,
	} {
		t.Run(value, func(t *testing.T) {
			h := http.Header{"Accept-Query": {"application/json", value}}
			got, err := ParseAcceptQuery(h)
			if got != nil || !errors.Is(err, ErrInvalidAcceptQuery) {
				t.Fatalf("invalid field = %#v, %v", got, err)
			}
		})
	}
}
