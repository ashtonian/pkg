package httpxtest

import (
	"io"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// origin is a scripted upstream: respond builds each response and every
// request is recorded.
type Upstream struct {
	mu       sync.Mutex
	requests []*http.Request
	Respond  func(n int, r *http.Request) *http.Response
}

func (o *Upstream) RoundTrip(r *http.Request) (*http.Response, error) {
	o.mu.Lock()
	o.requests = append(o.requests, r.Clone(r.Context()))
	n := len(o.requests)
	o.mu.Unlock()
	resp := o.Respond(n, r)
	if resp.Request == nil {
		resp.Request = r
	}
	return resp, nil
}

func (o *Upstream) Count() int {
	o.mu.Lock()
	defer o.mu.Unlock()
	count := len(o.requests)
	return count
}

func (o *Upstream) Last() *http.Request {
	o.mu.Lock()
	defer o.mu.Unlock()
	last := o.requests[len(o.requests)-1]
	return last
}

// PathUpstream answers each request with the status mapped to its path
// (default 200). A request whose path has a gate blocks until the gate
// closes or its context ends.
type PathUpstream struct {
	mu     sync.Mutex
	status map[string]int
	gates  map[string]chan struct{}
	sent   map[string]int // by host
	Panics map[string]bool
}

func NewPathUpstream() *PathUpstream {
	p := &PathUpstream{status: map[string]int{}, gates: map[string]chan struct{}{}, sent: map[string]int{}, Panics: map[string]bool{}}
	return p
}

func (p *PathUpstream) Respond(path string, status int) {
	p.mu.Lock()
	p.status[path] = status
	p.mu.Unlock()
}

func (p *PathUpstream) Gate(path string) (open func()) {
	g := make(chan struct{})
	p.mu.Lock()
	p.gates[path] = g
	p.mu.Unlock()
	open = func() { close(g) }
	return open
}

func (p *PathUpstream) RoundTrip(r *http.Request) (*http.Response, error) {
	p.mu.Lock()
	p.sent[r.URL.Host]++
	status := p.status[r.URL.Path]
	g := p.gates[r.URL.Path]
	boom := p.Panics[r.URL.Path]
	p.mu.Unlock()
	if boom {
		panic("origin panicked")
	}
	if g != nil {
		select {
		case <-g:
		case <-r.Context().Done():
			err := r.Context().Err()
			return nil, err
		}
	}
	if status == 0 {
		status = http.StatusOK
	}
	roundTrip := &http.Response{StatusCode: status, Body: http.NoBody, Request: r}
	return roundTrip, nil
}

func (p *PathUpstream) Count(host string) int {
	p.mu.Lock()
	defer p.mu.Unlock()
	count := p.sent[host]
	return count
}

// HedgedUpstream answers attempt n, counted from zero across every request,
// after latency(n) with the body "n", or with its context's error once that
// ends. It records when each attempt was launched on the bubble's clock.
type HedgedUpstream struct {
	start   time.Time
	latency func(attempt int) time.Duration
	mu      sync.Mutex
	at      []time.Duration
}

func NewHedgedUpstream(latency func(attempt int) time.Duration) *HedgedUpstream {
	upstream := &HedgedUpstream{start: time.Now(), latency: latency}
	return upstream
}

func (u *HedgedUpstream) RoundTrip(r *http.Request) (*http.Response, error) {
	u.mu.Lock()
	n := len(u.at)
	u.at = append(u.at, time.Since(u.start))
	u.mu.Unlock()
	select {
	case <-time.After(u.latency(n)):
		roundTrip := &http.Response{StatusCode: 200, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(strconv.Itoa(n))), Request: r}
		return roundTrip, nil
	case <-r.Context().Done():
		err := r.Context().Err()
		return nil, err
	}
}

func (u *HedgedUpstream) Launches() []time.Duration {
	u.mu.Lock()
	defer u.mu.Unlock()
	launches := slices.Clone(u.at)
	return launches
}

// SlowUpstream holds every request for latency and counts how many it holds
// at once.
type SlowUpstream struct {
	Latency time.Duration
	Active  atomic.Int32
	Peak    atomic.Int32
}

func (u *SlowUpstream) RoundTrip(r *http.Request) (*http.Response, error) {
	n := u.Active.Add(1)
	defer u.Active.Add(-1)
	for old := u.Peak.Load(); old < n && !u.Peak.CompareAndSwap(old, n); old = u.Peak.Load() {
	}
	select {
	case <-time.After(u.Latency):
		roundTrip := &http.Response{StatusCode: 200, Header: http.Header{}, Body: http.NoBody, Request: r}
		return roundTrip, nil
	case <-r.Context().Done():
		err := r.Context().Err()
		return nil, err
	}
}

// ScriptedUpstream answers attempt n with statuses[n-1] (the last status
// repeats) and records every body it receives.
type ScriptedUpstream struct {
	mu       sync.Mutex
	Statuses []int
	Header   http.Header
	Bodies   []string
}

func (u *ScriptedUpstream) RoundTrip(r *http.Request) (*http.Response, error) {
	var body []byte
	if r.Body != nil {
		body, _ = io.ReadAll(r.Body)
		_ = r.Body.Close()
	}
	u.mu.Lock()
	defer u.mu.Unlock()
	u.Bodies = append(u.Bodies, string(body))
	status := u.Statuses[min(len(u.Bodies), len(u.Statuses))-1]
	roundTrip := &http.Response{StatusCode: status, Header: u.Header.Clone(), Body: http.NoBody, Request: r}
	return roundTrip, nil
}

func (u *ScriptedUpstream) Attempts() int {
	u.mu.Lock()
	defer u.mu.Unlock()
	attempts := len(u.Bodies)
	return attempts
}

// TimedReply is one scripted answer from a TimedUpstream.
type TimedReply struct {
	Status int
	Header http.Header
}

// TimedUpstream answers each attempt with the next scripted reply, the last
// repeating, and records when each attempt arrived on the bubble's clock.
type TimedUpstream struct {
	start   time.Time
	replies []TimedReply
	mu      sync.Mutex
	at      []time.Duration
}

func NewTimedUpstream(replies ...TimedReply) *TimedUpstream {
	upstream := &TimedUpstream{start: time.Now(), replies: replies}
	return upstream
}

func (u *TimedUpstream) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.Body != nil {
		_, _ = io.Copy(io.Discard, r.Body)
		_ = r.Body.Close()
	}
	u.mu.Lock()
	defer u.mu.Unlock()
	u.at = append(u.at, time.Since(u.start))
	rep := u.replies[min(len(u.at), len(u.replies))-1]
	header := rep.Header.Clone()
	if header == nil {
		header = http.Header{}
	}
	roundTrip := &http.Response{StatusCode: rep.Status, Header: header, Body: http.NoBody, Request: r}
	return roundTrip, nil
}

// AttemptTimes is when each attempt arrived, from the upstream's start.
func (u *TimedUpstream) AttemptTimes() []time.Duration {
	u.mu.Lock()
	defer u.mu.Unlock()
	attemptTimes := slices.Clone(u.at)
	return attemptTimes
}

func StatusReply(code int) TimedReply {
	r := TimedReply{Status: code}
	return r
}

func RetryAfterReply(code int, value string) TimedReply {
	afterReply := TimedReply{Status: code, Header: http.Header{"Retry-After": {value}}}
	return afterReply
}
