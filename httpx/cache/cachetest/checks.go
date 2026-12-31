package cachetest

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/ashtonian/pkg/httpx/cache"
)

// A store that counts in whole seconds can hold ttl, and has dropped the entry
// once expiryWait has passed.
const (
	ttl        = time.Second
	expiryWait = 2 * time.Second
)

// storeKey returns a key of the form and length the transport gives a request
// with a long query and credentials.
func storeKey(name string) string {
	key := "GET https://api.example.com/Items?name=" + name + "&cursor=" + strings.Repeat("Aa0", 150) + " id:" + strings.Repeat("0f", 32)
	return key
}

// fullResponse returns a stored response with every field set. Its body is not
// text, and its Vary names a header the request did not have.
func fullResponse() *cache.Response {
	requested := time.Date(2026, time.January, 2, 3, 4, 5, 678901000, time.UTC)
	response := &cache.Response{
		StatusCode:   http.StatusNonAuthoritativeInfo,
		Header:       http.Header{"Content-Type": {"application/octet-stream"}, "Link": {"</b>; rel=next", "</a>; rel=prev"}, "X-Empty": {""}},
		Body:         []byte("\x00\xff\r\nbody"),
		RequestTime:  requested,
		ResponseTime: requested.Add(1500 * time.Millisecond),
		VaryHeaders:  http.Header{"Accept-Language": {"en", "fr"}, "X-Absent": nil},
	}
	return response
}

// varyIndex returns a value of the form the transport stores under the key of
// a response with Vary.
func varyIndex() *cache.Response {
	index := &cache.Response{
		Body:        []byte(`{"fields":["Accept-Language"],"variants":[]}`),
		RequestTime: time.Date(2026, time.January, 2, 3, 4, 5, 678901000, time.UTC),
		VaryHeaders: http.Header{"*": {"index v1"}},
	}
	return index
}

// numbered returns a response whose every field but the times says n.
func numbered(n int) *cache.Response {
	text := strconv.Itoa(n)
	response := &cache.Response{
		StatusCode:  http.StatusOK + n%100,
		Header:      http.Header{"X-Entry": {text}},
		Body:        []byte(strings.Repeat(text+" ", 50)),
		VaryHeaders: http.Header{"Accept": {text}},
	}
	return response
}

func storeChecks(c config) []check[cache.Store] {
	checks := []check[cache.Store]{
		{"a miss is nil, false and no error", checkMiss},
		{"a response comes back with every field", checkResponse},
		{"a Vary index comes back with every field", checkIndex},
		{"Set replaces the whole value", checkReplace},
		{"Delete removes one key", checkDelete},
		{"an entry expires at its ttl", func(ctx context.Context, store cache.Store) error {
			err := checkExpiry(ctx, store, c.wait)
			return err
		}},
		{"values are not changed", checkImmutable},
		{"a canceled context is an error", checkCanceled},
		{"concurrent calls see whole values", checkConcurrent},
	}
	if c.oversizedBody > 0 {
		checks = append(checks, check[cache.Store]{"ErrCapacity leaves nothing under the key", func(ctx context.Context, store cache.Store) error {
			err := checkCapacity(ctx, store, c.oversizedBody)
			return err
		}})
	}
	return checks
}

func checkMiss(ctx context.Context, store cache.Store) error {
	err := wantMiss(ctx, store, storeKey("absent"), "a key that was never set")
	if err != nil {
		return err
	}
	key := storeKey("present")
	err = set(ctx, store, key, "a response", fullResponse(), 0)
	if err != nil {
		return err
	}
	err = wantMiss(ctx, store, strings.ToLower(key), "a key that differs from a stored one in letter case")
	return err
}

func checkResponse(ctx context.Context, store cache.Store) error {
	key := storeKey("response")
	err := set(ctx, store, key, "a response with every field set", fullResponse(), time.Hour)
	if err != nil {
		return err
	}
	err = wantValue(ctx, store, key, "a response with every field set", fullResponse())
	return err
}

func checkIndex(ctx context.Context, store cache.Store) error {
	const what = "a Vary index, which has StatusCode 0, no Header and no ResponseTime"
	key := storeKey("index")
	err := set(ctx, store, key, what, varyIndex(), time.Hour)
	if err != nil {
		return err
	}
	err = wantValue(ctx, store, key, what, varyIndex())
	return err
}

func checkReplace(ctx context.Context, store cache.Store) error {
	key := storeKey("replaced")
	for _, value := range []*cache.Response{fullResponse(), varyIndex(), numbered(1)} {
		err := set(ctx, store, key, "a value", value, time.Hour)
		if err != nil {
			return err
		}
	}
	err := wantValue(ctx, store, key, "a value that replaced another", numbered(1))
	return err
}

func checkDelete(ctx context.Context, store cache.Store) error {
	deleted, kept := storeKey("deleted"), storeKey("kept")
	for _, key := range []string{deleted, kept} {
		err := set(ctx, store, key, "a value", numbered(1), time.Hour)
		if err != nil {
			return err
		}
	}
	err := store.Delete(ctx, deleted)
	if err != nil {
		err = fmt.Errorf("deleting a stored key: %w", err)
		return err
	}
	err = store.Delete(ctx, deleted)
	if err != nil {
		err = fmt.Errorf("deleting a key that is not there: %w, want no error", err)
		return err
	}
	err = wantMiss(ctx, store, deleted, "a deleted key")
	if err != nil {
		return err
	}
	err = wantValue(ctx, store, kept, "a value whose neighbor was deleted", numbered(1))
	return err
}

func checkExpiry(ctx context.Context, store cache.Store, wait func(time.Duration)) error {
	kept := map[string]time.Duration{"a ttl of an hour": time.Hour, "ttl 0": 0, "a negative ttl": -time.Second}
	for what, keptTTL := range kept {
		err := set(ctx, store, storeKey(what), what, numbered(1), keptTTL)
		if err != nil {
			return err
		}
	}
	expiring := storeKey("expiring")
	err := set(ctx, store, expiring, "a value", numbered(2), ttl)
	if err != nil {
		return err
	}
	wait(expiryWait)
	err = wantMiss(ctx, store, expiring, fmt.Sprintf("a value stored %s ago with a ttl of %s", expiryWait, ttl))
	if err != nil {
		return err
	}
	for what := range kept {
		err = wantValue(ctx, store, storeKey(what), fmt.Sprintf("a value stored %s ago with %s", expiryWait, what), numbered(1))
		if err != nil {
			return err
		}
	}
	return nil
}

// checkImmutable holds on to the value it stores and the one it reads, as a
// transport does while it sends a body, and overwrites and deletes the entry.
func checkImmutable(ctx context.Context, store cache.Store) error {
	key := storeKey("immutable")
	given := fullResponse()
	err := set(ctx, store, key, "a value", given, time.Hour)
	if err != nil {
		return err
	}
	returned, _, err := store.Get(ctx, key)
	if err != nil {
		err = fmt.Errorf("getting a stored key: %w", err)
		return err
	}
	err = compare(returned, fullResponse())
	if err != nil {
		err = fmt.Errorf("getting a stored key: %w", err)
		return err
	}
	err = set(ctx, store, key, "a value", numbered(1), time.Hour)
	if err != nil {
		return err
	}
	err = store.Delete(ctx, key)
	if err != nil {
		err = fmt.Errorf("deleting a stored key: %w", err)
		return err
	}
	err = compare(given, fullResponse())
	if err != nil {
		err = fmt.Errorf("the store changed the value Set was given: %w", err)
		return err
	}
	err = compare(returned, fullResponse())
	if err != nil {
		err = fmt.Errorf("a value Get returned changed when its key was set again and deleted: %w", err)
		return err
	}
	return nil
}

func checkCanceled(ctx context.Context, store cache.Store) error {
	key := storeKey("canceled")
	err := set(ctx, store, key, "a value", numbered(1), time.Hour)
	if err != nil {
		return err
	}
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	var ignored []string
	_, _, err = store.Get(canceled, key)
	if err == nil {
		ignored = append(ignored, "Get")
	}
	err = store.Set(canceled, key, numbered(2), time.Hour)
	if err == nil {
		ignored = append(ignored, "Set")
	}
	err = store.Delete(canceled, key)
	if err == nil {
		ignored = append(ignored, "Delete")
	}
	if len(ignored) > 0 {
		err = fmt.Errorf("%s returned no error for a canceled context", strings.Join(ignored, ", "))
		return err
	}
	return nil
}

// checkConcurrent has several goroutines set, get and delete a few keys. Any
// value read must be one that was set, whole.
func checkConcurrent(ctx context.Context, store cache.Store) error {
	const workers, rounds, keys = 8, 20, 3
	failures := make([]error, workers)
	var group sync.WaitGroup
	for worker := range workers {
		group.Go(func() {
			for round := range rounds {
				n := worker*rounds + round
				err := useConcurrently(ctx, store, storeKey(strconv.Itoa(n%keys)), n)
				if err != nil {
					failures[worker] = err
					return
				}
			}
		})
	}
	group.Wait()
	for _, err := range failures {
		if err != nil {
			return err
		}
	}
	return nil
}

func useConcurrently(ctx context.Context, store cache.Store, key string, n int) error {
	err := set(ctx, store, key, "a value, concurrently", numbered(n), time.Hour)
	if err != nil {
		return err
	}
	got, found, err := store.Get(ctx, key)
	if err != nil {
		err = fmt.Errorf("getting a key others write: %w", err)
		return err
	}
	if found {
		writer, atoiErr := strconv.Atoi(got.Header.Get("X-Entry"))
		if atoiErr != nil {
			err = fmt.Errorf("a value read while others write has Header %v, which no Set was given", got.Header)
			return err
		}
		err = compare(got, numbered(writer))
		if err != nil {
			err = fmt.Errorf("a value read while others write is not one that was set: %w", err)
			return err
		}
	}
	if n%4 == 0 {
		err = store.Delete(ctx, key)
		if err != nil {
			err = fmt.Errorf("deleting a key others write: %w", err)
			return err
		}
	}
	return nil
}

func checkCapacity(ctx context.Context, store cache.Store, size int) error {
	key := storeKey("oversized")
	err := set(ctx, store, key, "a value that fits", numbered(1), time.Hour)
	if err != nil {
		return err
	}
	oversized := numbered(2)
	oversized.Body = make([]byte, size)
	err = store.Set(ctx, key, oversized, time.Hour)
	if !errors.Is(err, cache.ErrCapacity) {
		err = fmt.Errorf("setting a value whose Body has %d bytes returned %w, want cache.ErrCapacity", size, orNil(err))
		return err
	}
	err = wantMiss(ctx, store, key, "a key whose last Set returned cache.ErrCapacity")
	return err
}

func targetChecks() []check[cache.QueryStore] {
	checks := []check[cache.QueryStore]{
		{"Delete removes every entry of its target", checkDeleteTarget},
		{"DeleteEntry removes one entry", checkDeleteEntry},
	}
	return checks
}

// targets are two resources, each with a GET entry under the target itself and
// two QUERY entries.
type targets struct {
	target, first, second string
	other, otherQuery     string
}

func setTargets(ctx context.Context, store cache.QueryStore) (targets, error) {
	stored := targets{
		target: storeKey("target"), first: storeKey("first"), second: storeKey("second"),
		other: storeKey("other"), otherQuery: storeKey("other-query"),
	}
	for _, target := range []string{stored.target, stored.other} {
		err := set(ctx, store, target, "a value", numbered(1), time.Hour)
		if err != nil {
			return targets{}, err
		}
	}
	for _, query := range []struct{ target, key string }{
		{stored.target, stored.first},
		{stored.target, stored.second},
		{stored.target, stored.second}, // indexed once, however often it is set
		{stored.other, stored.otherQuery},
	} {
		err := store.SetQuery(ctx, query.target, query.key, numbered(1), time.Hour)
		if err != nil {
			err = fmt.Errorf("SetQuery of a value: %w", err)
			return targets{}, err
		}
	}
	return stored, nil
}

func checkDeleteTarget(ctx context.Context, store cache.QueryStore) error {
	stored, err := setTargets(ctx, store)
	if err != nil {
		return err
	}
	err = store.Delete(ctx, stored.target)
	if err != nil {
		err = fmt.Errorf("deleting a target: %w", err)
		return err
	}
	for key, what := range map[string]string{
		stored.target: "a deleted target",
		stored.first:  "the first query of a deleted target",
		stored.second: "the second query of a deleted target",
	} {
		err = wantMiss(ctx, store, key, what)
		if err != nil {
			return err
		}
	}
	for key, what := range map[string]string{
		stored.other:      "another target than the one deleted",
		stored.otherQuery: "a query of another target than the one deleted",
	} {
		err = wantValue(ctx, store, key, what, numbered(1))
		if err != nil {
			return err
		}
	}
	return nil
}

func checkDeleteEntry(ctx context.Context, store cache.QueryStore) error {
	stored, err := setTargets(ctx, store)
	if err != nil {
		return err
	}
	for _, key := range []string{stored.first, stored.target, storeKey("absent")} {
		err = store.DeleteEntry(ctx, key)
		if err != nil {
			err = fmt.Errorf("DeleteEntry of one key: %w", err)
			return err
		}
	}
	for key, what := range map[string]string{
		stored.first:  "a query DeleteEntry removed",
		stored.target: "a target DeleteEntry removed",
	} {
		err = wantMiss(ctx, store, key, what)
		if err != nil {
			return err
		}
	}
	err = wantValue(ctx, store, stored.second, "a query whose target and sibling DeleteEntry removed", numbered(1))
	return err
}

func set(ctx context.Context, store cache.Store, key, what string, value *cache.Response, ttl time.Duration) error {
	err := store.Set(ctx, key, value, ttl)
	if err != nil {
		err = fmt.Errorf("setting %s: %w, want it stored as given", what, err)
		return err
	}
	return nil
}

func wantMiss(ctx context.Context, store cache.Store, key, what string) error {
	got, found, err := store.Get(ctx, key)
	if got != nil || found || err != nil {
		err = fmt.Errorf("getting %s returned (%s, %t, %w), want (nil, false, nil)", what, describe(got), found, orNil(err))
		return err
	}
	return nil
}

func wantValue(ctx context.Context, store cache.Store, key, what string, want *cache.Response) error {
	got, found, err := store.Get(ctx, key)
	if err != nil {
		err = fmt.Errorf("getting %s: %w", what, err)
		return err
	}
	if !found || got == nil {
		err = fmt.Errorf("getting %s returned (%s, %t, nil), want the value and true", what, describe(got), found)
		return err
	}
	err = compare(got, want)
	if err != nil {
		err = fmt.Errorf("getting %s: %w", what, err)
		return err
	}
	return nil
}

func describe(value *cache.Response) string {
	if value == nil {
		return "nil"
	}
	return "a value"
}

var errNil = errors.New("nil")

// orNil makes a nil error printable with %w.
func orNil(err error) error {
	if err == nil {
		return errNil
	}
	return err
}

// compare names each field of got that is not want's.
func compare(got, want *cache.Response) error {
	if got == nil {
		err := errors.New("the value is nil")
		return err
	}
	var differences []error
	differs := func(field string, gotValue, wantValue any) {
		difference := fmt.Errorf("%s is %v, want %v", field, gotValue, wantValue)
		differences = append(differences, difference)
	}
	if got.StatusCode != want.StatusCode {
		differs("StatusCode", got.StatusCode, want.StatusCode)
	}
	if !sameHeader(got.Header, want.Header) {
		differs("Header", got.Header, want.Header)
	}
	if !bytes.Equal(got.Body, want.Body) {
		differs("Body", strconv.Quote(string(got.Body)), strconv.Quote(string(want.Body)))
	}
	if !got.RequestTime.Equal(want.RequestTime) {
		differs("RequestTime", got.RequestTime, want.RequestTime)
	}
	if !got.ResponseTime.Equal(want.ResponseTime) {
		differs("ResponseTime", got.ResponseTime, want.ResponseTime)
	}
	if !sameHeader(got.VaryHeaders, want.VaryHeaders) {
		differs("VaryHeaders", got.VaryHeaders, want.VaryHeaders)
	}
	err := errors.Join(differences...)
	return err
}

// sameHeader compares names and values. A name without values counts: in
// VaryHeaders it is a header the request did not have.
func sameHeader(got, want http.Header) bool {
	if len(got) != len(want) {
		return false
	}
	for name, values := range want {
		gotValues, present := got[name]
		if !present || !slices.Equal(gotValues, values) {
			return false
		}
	}
	return true
}
