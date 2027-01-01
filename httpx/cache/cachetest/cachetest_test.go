//go:build unit

package cachetest

import (
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/ashtonian/pkg/httpx/cache"
)

const oversized = 1 << 17

func newMemory(t *testing.T) *cache.Memory {
	t.Helper()
	memory, err := cache.NewMemory(cache.WithMaxBytes(1 << 16))
	if err != nil {
		t.Fatal(err)
	}
	return memory
}

// brokenStore is a cache.Memory with some of its calls replaced.
type brokenStore struct {
	*cache.Memory
	get         func(context.Context, string) (*cache.Response, bool, error)
	set         func(context.Context, string, *cache.Response, time.Duration) error
	remove      func(context.Context, string) error
	setQuery    func(context.Context, string, string, *cache.Response, time.Duration) error
	removeEntry func(context.Context, string) error
}

func (s brokenStore) Get(ctx context.Context, key string) (*cache.Response, bool, error) {
	if s.get == nil {
		value, found, err := s.Memory.Get(ctx, key)
		return value, found, err
	}
	value, found, err := s.get(ctx, key)
	return value, found, err
}

func (s brokenStore) Set(ctx context.Context, key string, value *cache.Response, ttl time.Duration) error {
	if s.set == nil {
		err := s.Memory.Set(ctx, key, value, ttl)
		return err
	}
	err := s.set(ctx, key, value, ttl)
	return err
}

func (s brokenStore) Delete(ctx context.Context, key string) error {
	if s.remove == nil {
		err := s.Memory.Delete(ctx, key)
		return err
	}
	err := s.remove(ctx, key)
	return err
}

func (s brokenStore) SetQuery(ctx context.Context, target, key string, value *cache.Response, ttl time.Duration) error {
	if s.setQuery == nil {
		err := s.Memory.SetQuery(ctx, target, key, value, ttl)
		return err
	}
	err := s.setQuery(ctx, target, key, value, ttl)
	return err
}

func (s brokenStore) DeleteEntry(ctx context.Context, key string) error {
	if s.removeEntry == nil {
		err := s.Memory.DeleteEntry(ctx, key)
		return err
	}
	err := s.removeEntry(ctx, key)
	return err
}

// storing returns a store that keeps what kept makes of each value.
func storing(memory *cache.Memory, kept func(cache.Response) *cache.Response) brokenStore {
	store := brokenStore{Memory: memory, set: func(ctx context.Context, key string, value *cache.Response, ttl time.Duration) error {
		err := memory.Set(ctx, key, kept(*value), ttl)
		return err
	}}
	return store
}

// failures returns what each check finds wrong with a store.
func failures[S cache.Store](t *testing.T, checks []check[S], newStore func(*testing.T) S) map[string]string {
	t.Helper()
	failed := make(map[string]string)
	for _, requirement := range checks {
		synctest.Test(t, func(t *testing.T) {
			err := requirement.run(t.Context(), newStore(t))
			if err != nil {
				failed[requirement.name] = err.Error()
			}
		})
	}
	return failed
}

func wantFailure(t *testing.T, failed map[string]string, name string, texts []string) {
	t.Helper()
	message, found := failed[name]
	if !found {
		t.Fatalf("%q passed; failed: %v", name, failed)
	}
	for _, text := range texts {
		if !strings.Contains(message, text) {
			t.Errorf("%q says %q, want it to name %q", name, message, text)
		}
	}
}

func TestSuiteFindsWhatAStoreBreaks(t *testing.T) {
	tests := []struct {
		name  string
		store func(*cache.Memory) brokenStore
		check string
		says  []string
		only  bool // the store passes every other check
	}{
		{"refuses a value that is not an HTTP response", func(memory *cache.Memory) brokenStore {
			store := brokenStore{Memory: memory, set: func(ctx context.Context, key string, value *cache.Response, ttl time.Duration) error {
				if value.StatusCode < 100 || value.StatusCode > 599 {
					err := fmt.Errorf("refusing a value with status %d", value.StatusCode)
					return err
				}
				err := memory.Set(ctx, key, value, ttl)
				return err
			}}
			return store
		}, "a Vary index comes back with every field", []string{"Vary index", "StatusCode 0", "refusing a value with status 0"}, false},
		{"keeps status, header and body only", func(memory *cache.Memory) brokenStore {
			store := storing(memory, func(value cache.Response) *cache.Response {
				kept := &cache.Response{StatusCode: value.StatusCode, Header: value.Header, Body: value.Body}
				return kept
			})
			return store
		}, "a response comes back with every field", []string{"RequestTime", "ResponseTime", "VaryHeaders"}, false},
		{"drops a Vary name without values", func(memory *cache.Memory) brokenStore {
			store := storing(memory, func(value cache.Response) *cache.Response {
				value.VaryHeaders = maps.Clone(value.VaryHeaders)
				maps.DeleteFunc(value.VaryHeaders, func(_ string, values []string) bool {
					empty := len(values) == 0
					return empty
				})
				kept := &value
				return kept
			})
			return store
		}, "a response comes back with every field", []string{"VaryHeaders", "X-Absent"}, false},
		{"keeps the body as text", func(memory *cache.Memory) brokenStore {
			store := storing(memory, func(value cache.Response) *cache.Response {
				value.Body = []byte(strings.ToValidUTF8(string(value.Body), "?"))
				kept := &value
				return kept
			})
			return store
		}, "a response comes back with every field", []string{"Body"}, false},
		{"reports a miss as an error", func(memory *cache.Memory) brokenStore {
			store := brokenStore{Memory: memory, get: func(ctx context.Context, key string) (*cache.Response, bool, error) {
				value, found, err := memory.Get(ctx, key)
				if err == nil && !found {
					err = errors.New("no rows")
				}
				return value, found, err
			}}
			return store
		}, "a miss is nil, false and no error", []string{"no rows"}, false},
		{"folds the key's case", func(memory *cache.Memory) brokenStore {
			store := brokenStore{
				Memory: memory,
				get: func(ctx context.Context, key string) (*cache.Response, bool, error) {
					value, found, err := memory.Get(ctx, strings.ToLower(key))
					return value, found, err
				},
				set: func(ctx context.Context, key string, value *cache.Response, ttl time.Duration) error {
					err := memory.Set(ctx, strings.ToLower(key), value, ttl)
					return err
				},
				remove: func(ctx context.Context, key string) error {
					err := memory.Delete(ctx, strings.ToLower(key))
					return err
				},
			}
			return store
		}, "a miss is nil, false and no error", []string{"letter case"}, true},
		{"keeps the first value", func(memory *cache.Memory) brokenStore {
			store := brokenStore{Memory: memory, set: func(ctx context.Context, key string, value *cache.Response, ttl time.Duration) error {
				_, found, err := memory.Get(ctx, key)
				if err != nil || found {
					return err
				}
				err = memory.Set(ctx, key, value, ttl)
				return err
			}}
			return store
		}, "Set replaces the whole value", []string{"StatusCode is 203, want 201"}, false},
		{"fails to delete what is not there", func(memory *cache.Memory) brokenStore {
			store := brokenStore{Memory: memory, remove: func(ctx context.Context, key string) error {
				_, found, err := memory.Get(ctx, key)
				if err == nil && !found {
					err = errors.New("0 rows affected")
				}
				if err != nil {
					return err
				}
				err = memory.Delete(ctx, key)
				return err
			}}
			return store
		}, "Delete removes one key", []string{"not there", "0 rows affected"}, false},
		{"ignores the ttl", func(memory *cache.Memory) brokenStore {
			store := brokenStore{Memory: memory, set: func(ctx context.Context, key string, value *cache.Response, _ time.Duration) error {
				err := memory.Set(ctx, key, value, 0)
				return err
			}}
			return store
		}, "an entry expires at its ttl", []string{"2s ago with a ttl of 1s"}, true},
		{"expires an entry stored without a ttl", func(memory *cache.Memory) brokenStore {
			store := brokenStore{Memory: memory, set: func(ctx context.Context, key string, value *cache.Response, ttl time.Duration) error {
				err := memory.Set(ctx, key, value, max(ttl, time.Nanosecond))
				return err
			}}
			return store
		}, "an entry expires at its ttl", []string{"ttl"}, false},
		{"reuses the buffer it returned", func(memory *cache.Memory) brokenStore {
			var mu sync.Mutex
			var returned []*cache.Response
			store := brokenStore{
				Memory: memory,
				get: func(ctx context.Context, key string) (*cache.Response, bool, error) {
					value, found, err := memory.Get(ctx, key)
					if value == nil {
						return value, found, err
					}
					lent := new(cache.Response)
					*lent = *value
					lent.Body = slices.Clone(value.Body)
					mu.Lock()
					returned = append(returned, lent)
					mu.Unlock()
					return lent, found, err
				},
				remove: func(ctx context.Context, key string) error {
					mu.Lock()
					for _, lent := range returned {
						clear(lent.Body)
					}
					returned = nil
					mu.Unlock()
					err := memory.Delete(ctx, key)
					return err
				},
			}
			return store
		}, "values are not changed", []string{"Get returned", "Body"}, false},
		{"ignores its context", func(memory *cache.Memory) brokenStore {
			store := brokenStore{
				Memory: memory,
				get: func(ctx context.Context, key string) (*cache.Response, bool, error) {
					value, found, err := memory.Get(context.WithoutCancel(ctx), key)
					return value, found, err
				},
				remove: func(ctx context.Context, key string) error {
					err := memory.Delete(context.WithoutCancel(ctx), key)
					return err
				},
			}
			return store
		}, "a canceled context is an error", []string{"Get, Delete returned no error"}, true},
		{"keeps the older entry when one is too large", func(memory *cache.Memory) brokenStore {
			store := brokenStore{Memory: memory, set: func(ctx context.Context, key string, value *cache.Response, ttl time.Duration) error {
				if len(value.Body) >= oversized {
					return cache.ErrCapacity
				}
				err := memory.Set(ctx, key, value, ttl)
				return err
			}}
			return store
		}, "ErrCapacity leaves nothing under the key", []string{"cache.ErrCapacity", "a value, true"}, true},
		{"drops a value that is too large without an error", func(memory *cache.Memory) brokenStore {
			store := brokenStore{Memory: memory, set: func(ctx context.Context, key string, value *cache.Response, ttl time.Duration) error {
				err := memory.Set(ctx, key, value, ttl)
				if errors.Is(err, cache.ErrCapacity) {
					return nil
				}
				return err
			}}
			return store
		}, "ErrCapacity leaves nothing under the key", []string{"returned nil, want cache.ErrCapacity"}, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			failed := failures(t, storeChecks(config{wait: time.Sleep, oversizedBody: oversized}), func(t *testing.T) cache.Store {
				store := tt.store(newMemory(t))
				return store
			})
			wantFailure(t, failed, tt.check, tt.says)
			if tt.only && len(failed) != 1 {
				t.Errorf("failed %v, want only %q", failed, tt.check)
			}
		})
	}
}

func TestOptionsConfigureTheSuite(t *testing.T) {
	var waited time.Duration
	c := newConfig([]Option{WithSynctest(), WithOversizedBody(oversized), WithWait(func(d time.Duration) { waited += d })})
	if !c.synctest || c.oversizedBody != oversized {
		t.Errorf("WithSynctest and WithOversizedBody(%d) gave %+v", oversized, c)
	}
	c.wait(time.Second)
	if waited != time.Second {
		t.Errorf("the suite waits %s through WithWait, want 1s", waited)
	}
}

func TestSuiteFindsMixedValues(t *testing.T) {
	// Each field of a value is its own row, so a reader can see two writers'.
	var mu sync.Mutex
	bodies := make(map[string][]byte)
	memory := newMemory(t)
	store := brokenStore{
		Memory: memory,
		set: func(ctx context.Context, key string, value *cache.Response, ttl time.Duration) error {
			mu.Lock()
			bodies[key] = value.Body
			mu.Unlock()
			time.Sleep(time.Millisecond)
			err := memory.Set(ctx, key, value, ttl)
			return err
		},
		get: func(ctx context.Context, key string) (*cache.Response, bool, error) {
			value, found, err := memory.Get(ctx, key)
			if value == nil {
				return value, found, err
			}
			mixed := new(cache.Response)
			*mixed = *value
			mu.Lock()
			mixed.Body = bodies[key]
			mu.Unlock()
			return mixed, found, err
		},
	}
	synctest.Test(t, func(t *testing.T) {
		err := checkConcurrent(t.Context(), store)
		message := fmt.Sprint(err)
		if !strings.Contains(message, "is not one that was set: Body") {
			t.Errorf("err=%v, want the mixed Body", err)
		}
	})
}

func TestSuiteFindsWhatAQueryStoreBreaks(t *testing.T) {
	tests := []struct {
		name  string
		store func(*cache.Memory) brokenStore
		check string
		says  []string
	}{
		{"does not index a query under its target", func(memory *cache.Memory) brokenStore {
			store := brokenStore{Memory: memory, setQuery: func(ctx context.Context, _, key string, value *cache.Response, ttl time.Duration) error {
				err := memory.Set(ctx, key, value, ttl)
				return err
			}}
			return store
		}, "Delete removes every entry of its target", []string{"query of a deleted target"}},
		{"removes a target's queries with its entry", func(memory *cache.Memory) brokenStore {
			store := brokenStore{Memory: memory, removeEntry: memory.Delete}
			return store
		}, "DeleteEntry removes one entry", []string{"a query whose target and sibling DeleteEntry removed"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			failed := failures(t, targetChecks(), func(t *testing.T) cache.QueryStore {
				store := tt.store(newMemory(t))
				return store
			})
			wantFailure(t, failed, tt.check, tt.says)
		})
	}
}

// setFields names the fields of value that are not zero.
func setFields(value *cache.Response) []string {
	var names []string
	fields := reflect.ValueOf(*value)
	for i := range fields.NumField() {
		field := fields.Field(i)
		if !field.IsZero() {
			names = append(names, fields.Type().Field(i).Name)
		}
	}
	return names
}

type originFunc func(*http.Request) (*http.Response, error)

func (f originFunc) RoundTrip(req *http.Request) (*http.Response, error) {
	resp, err := f(req)
	return resp, err
}

// The suite's samples have the shape of what the transport stores: a field it
// starts to use, or a new kind of value, fails here until the suite covers it.
func TestSamplesHaveTheShapeOfStoredValues(t *testing.T) {
	var stored []*cache.Response
	memory := newMemory(t)
	recording := brokenStore{Memory: memory, set: func(ctx context.Context, key string, value *cache.Response, ttl time.Duration) error {
		stored = append(stored, value)
		err := memory.Set(ctx, key, value, ttl)
		return err
	}}
	transport, err := cache.New(originFunc(func(req *http.Request) (*http.Response, error) {
		response := &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Cache-Control": {"max-age=60"}, "Vary": {"Accept-Language"}},
			Body:       io.NopCloser(strings.NewReader("body")),
			Request:    req,
		}
		return response, nil
	}), recording)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = transport.Close() }()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "https://api.example.com/items", nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := transport.RoundTrip(req)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	_ = resp.Body.Close()

	want := [][]string{setFields(varyIndex()), setFields(fullResponse())}
	var got [][]string
	for _, value := range stored {
		got = append(got, setFields(value))
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("the transport stored values with the fields %v, the suite's samples have %v", got, want)
	}
	everyField := reflect.TypeFor[cache.Response]().NumField()
	if len(want[1]) != everyField {
		t.Errorf("the suite's response sets %v, want all %d fields", want[1], everyField)
	}
}
