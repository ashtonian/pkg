package retry

import (
	"context"
	"sync/atomic"
)

type resendKey struct{}

// resendState numbers the sends of one request. Every send of the request
// shares issued; count is this send's own number.
type resendState struct {
	issued *atomic.Int32
	count  int
}

// ResendCount returns which resend of its request ctx belongs to: 0 for the
// first send, then 1, 2 and so on for each retry and each hedge, in the
// order the retry and hedging layers issue them. A request sent through
// both layers has one sequence.
//
// A transport below those layers reads it from its request's context. A
// tracing transport sets a client span's http.request.resend_count from it.
func ResendCount(ctx context.Context) int {
	state, _ := ctx.Value(resendKey{}).(resendState)
	return state.count
}

// trackResends returns ctx carrying the sequence its request's resends are
// numbered in. A layer that may send a request again derives every send's
// context from the result, so that a layer below continues the sequence.
func trackResends(ctx context.Context) context.Context {
	state, _ := ctx.Value(resendKey{}).(resendState)
	if state.issued != nil {
		return ctx
	}
	tracked := context.WithValue(ctx, resendKey{}, resendState{issued: new(atomic.Int32)})
	return tracked
}

// asResend returns ctx for one more send of its request, a retry or a
// hedge, with the next number of the sequence.
func asResend(ctx context.Context) context.Context {
	tracked := trackResends(ctx)
	state, _ := tracked.Value(resendKey{}).(resendState)
	count := state.issued.Add(1)
	next := resendState{issued: state.issued, count: int(count)}
	resend := context.WithValue(ctx, resendKey{}, next)
	return resend
}
