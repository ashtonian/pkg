//go:build unit || integration

package httpx

import (
	"net/http"
	"time"
)

// recordingLogHook captures exactly what a LoggingHook receives.
type recordingLogHook struct {
	req  *http.Request
	resp *http.Response
	err  error
}

func (h *recordingLogHook) LogRequest(req *http.Request) { h.req = req }
func (h *recordingLogHook) LogResponse(_ *http.Request, resp *http.Response, _ time.Duration, err error) {
	h.resp, h.err = resp, err
}

// must unwraps a constructor result in tests where the configuration is
// known to be valid.
func must[T any](v T, err error) T {
	if err != nil {
		panic(err)
	}
	return v
}
