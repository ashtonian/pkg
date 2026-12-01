package exchangetest

import (
	"bytes"
	"context"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/textproto"
)

// Handler is h, a net/http binding's handler, as a Binding: each request
// served in the process as a client sends it, its path escaped as it
// travels.
func Handler(h http.Handler) Binding {
	roundTrip := func(ctx context.Context, req Sent) (Received, error) {
		target := req.Path
		if len(req.Query) > 0 {
			target += "?" + req.Query.Encode()
		}
		r := httptest.NewRequestWithContext(ctx, req.Method, target, bytes.NewReader(req.Body))
		maps.Copy(r.Header, http.Header(req.Header))
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, r)
		got := Received{Status: rec.Code, Header: textproto.MIMEHeader(rec.Header()), Body: rec.Body.Bytes()}
		return got, nil
	}
	binding := BindingFunc(roundTrip)
	return binding
}
