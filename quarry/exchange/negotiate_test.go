//go:build unit

package exchange_test

import (
	"fmt"
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/ashtonian/pkg/quarry/exchange"
)

// An answer's media type is the offer Accept gives the highest quality, the
// most specific range that matches an offer giving its quality, and the first
// offer among equals.
func TestNegotiate(t *testing.T) {
	const (
		json    = "application/json"
		hex     = "application/x-hexjson"
		profile = `application/x-test; profile="a,b"; charset=UTF-8`
	)
	for _, tt := range []struct {
		name       string
		accept     []string
		offers     []string
		want       int
		acceptable bool
	}{
		{"no Accept", nil, []string{json, hex}, 0, true},
		{"one offer named", []string{hex}, []string{json, hex}, 1, true},
		{"a type in capitals", []string{"Application/X-HexJSON"}, []string{json, hex}, 1, true},
		{"the higher quality", []string{json + ";q=0.5, " + hex}, []string{json, hex}, 1, true},
		{"a tie", []string{hex + ", " + json}, []string{json, hex}, 0, true},
		{"a tie of the offers turned round", []string{hex + ", " + json}, []string{hex, json}, 0, true},
		{"any type", []string{"*/*"}, []string{json, hex}, 0, true},
		{"a type before its range", []string{"application/*;q=0.9, application/json;q=0.1"}, []string{json, hex}, 1, true},
		{"a range before any type", []string{"*/*;q=0.9, application/*;q=0.1", "text/html;q=0.2"}, []string{json, "text/html"}, 1, true},
		{"an offer refused", []string{json + ";q=0, */*;q=0.1"}, []string{json, hex}, 1, true},
		{"several fields", []string{json + ";q=0.3", hex + ";q=0.4"}, []string{json, hex}, 1, true},
		{"a q that is no quality", []string{hex + ";q=bogus, " + json + ";q=0.2"}, []string{json, hex}, 0, true},
		{"a q above 1", []string{hex + ";q=1.5, " + json + ";q=0.2"}, []string{json, hex}, 0, true},
		{"an element that does not read", []string{`;;, ` + hex}, []string{json, hex}, 1, true},
		{"none acceptable", []string{"text/html"}, []string{json, hex}, 0, false},
		{"every offer refused", []string{"*/*;q=0"}, []string{json, hex}, 0, false},
		{"an empty Accept", []string{""}, []string{json, hex}, 0, false},
		{"a parameter the offer carries", []string{`application/x-test;profile="a,b"`}, []string{json, profile}, 1, true},
		{"a parameter of another value", []string{`application/x-test;profile="a,B"`}, []string{json, profile}, 0, false},
		{"a parameter the offer lacks", []string{"application/json;profile=x"}, []string{json, profile}, 0, false},
		{"a charset in another case", []string{"application/x-test;charset=utf-8"}, []string{json, profile}, 1, true},
		{"more parameters first", []string{`application/x-test, application/x-test;profile="a,b";q=0`}, []string{json, profile}, 0, false},
		{"more parameters last", []string{`application/x-test;profile="a,b", application/x-test;q=0`}, []string{json, profile}, 1, true},
		{"an offer that is no media type", []string{"*/*"}, []string{"", json}, 1, true},
		{"no offer", []string{"*/*"}, nil, 0, false},
		{"no offer and no Accept", nil, nil, 0, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			got, acceptable := exchange.Negotiate(tt.accept, tt.offers)
			assert.Equal(t, tt.want, got)
			assert.Equal(t, tt.acceptable, acceptable)
		})
	}
}

// A handler of an application's own answers in the encoding the client asks
// for, as the routes' binding does.
func ExampleNegotiate() {
	offers := []string{"application/json", "application/msgpack"}
	for _, accept := range [][]string{{"application/msgpack, application/json;q=0.5"}, nil, {"text/html"}} {
		i, acceptable := exchange.Negotiate(accept, offers)
		if !acceptable {
			fmt.Println("406")
			continue
		}
		fmt.Println(offers[i])
	}
	// Output:
	// application/msgpack
	// application/json
	// 406
}
