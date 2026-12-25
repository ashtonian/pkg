//go:build unit

package cache

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/ashtonian/pkg/httpx/internal/httpxtest"
	"github.com/ashtonian/pkg/httpx/internal/semantics"
)

// varying answers with the request's values for the fields of vary.
func varying(vary string, kv ...string) responder {
	respond := func(_ int, r *http.Request) *http.Response {
		var body []string
		for name := range strings.SplitSeq(vary, ", ") {
			body = append(body, r.Header.Get(name))
		}
		response := httpxtest.Reply(http.StatusOK, strings.Join(body, "+"), append(kv, "Vary", vary)...)
		return response
	}
	return respond
}

// wantAnswer sends a GET with headers kv and checks its body and whether it
// came from the store.
func wantAnswer(t *testing.T, rt http.RoundTripper, body string, hit bool, kv ...string) {
	t.Helper()
	got := call(t.Context(), rt, kv...)
	if got.err != nil || got.body != body || strings.HasPrefix(got.status, "httpx; hit") != hit {
		t.Errorf("%v received %+v, want body %q, from the store %t", kv, got, body, hit)
	}
}

func TestCacheKeepsVaryVariants(t *testing.T) {
	o := &httpxtest.Upstream{Respond: varying("Accept, Accept-Language", "Cache-Control", "max-age=60")}
	ct := newCache(t, o)
	const accept, language = "Accept", "Accept-Language"

	for _, hit := range []bool{false, true} {
		wantAnswer(t, ct, "json+en", hit, accept, "json", language, "en")
		wantAnswer(t, ct, "json+fr", hit, accept, "json", language, "fr")
		wantAnswer(t, ct, "+en", hit, language, "en")
		wantAnswer(t, ct, "+", hit)
	}
	wantAnswer(t, ct, "json+en", true, accept, " json\t", language, "en")
	wantOriginCalls(t, o, 4)
}

func TestCacheVariantBound(t *testing.T) {
	store := httpxtest.Must(NewMemory())
	o := &httpxtest.Upstream{Respond: varying("Accept", "Cache-Control", "max-age=60")}
	ct := httpxtest.Must(New(o, store, WithMaxVaryVariants(2)))
	defer func() { _ = ct.Close() }()

	for _, accept := range []string{"a", "b", "c"} {
		wantAnswer(t, ct, accept, false, "Accept", accept)
	}
	wantAnswer(t, ct, "b", true, "Accept", "b")
	wantAnswer(t, ct, "c", true, "Accept", "c")
	wantAnswer(t, ct, "a", false, "Accept", "a")
	wantAnswer(t, ct, "b", false, "Accept", "b") // stored before c
	stored := store.Len()
	if stored != 3 {
		t.Errorf("the store holds %d entries, want two variants and their index", stored)
	}

	for i := range 100 {
		value := fmt.Sprint(i)
		wantAnswer(t, ct, value, false, "Accept", value)
	}
	stored = store.Len()
	if stored != 3 {
		t.Errorf("after 100 more variants the store holds %d entries, want 3", stored)
	}
}

func TestCacheInvalidationRemovesEveryVariant(t *testing.T) {
	store := httpxtest.Must(NewMemory())
	o := &httpxtest.Upstream{Respond: varying("Accept", "Cache-Control", "max-age=60")}
	ct := httpxtest.Must(New(o, store))
	defer func() { _ = ct.Close() }()
	wantAnswer(t, ct, "a", false, "Accept", "a")
	wantAnswer(t, ct, "b", false, "Accept", "b")

	sendItems(t, ct, http.MethodPost, nil)

	stored := store.Len()
	if stored != 0 {
		t.Errorf("the store still holds %d entries", stored)
	}
	wantAnswer(t, ct, "a", false, "Accept", "a")
	wantAnswer(t, ct, "b", false, "Accept", "b")
}

// The fields of the latest response select variants; those stored under other
// fields go, and so do all of them when the response stops varying.
func TestCacheVaryChangeReplacesVariants(t *testing.T) {
	store := httpxtest.Must(NewMemory())
	vary := "Accept"
	o := &httpxtest.Upstream{Respond: func(n int, r *http.Request) *http.Response {
		if vary == "" {
			response := httpxtest.Reply(http.StatusOK, "same", "Cache-Control", "max-age=60")
			return response
		}
		response := varying(vary, "Cache-Control", "max-age=60")(n, r)
		return response
	}}
	ct := httpxtest.Must(New(o, store))
	defer func() { _ = ct.Close() }()
	en := []string{"Accept", "a", "Accept-Language", "en"}
	fr := []string{"Accept", "b", "Accept-Language", "fr"}
	wantAnswer(t, ct, "a", false, en...)
	wantAnswer(t, ct, "b", false, fr...)

	vary = "Accept-Language"
	wantAnswer(t, ct, "de", false, "Accept", "c", "Accept-Language", "de")
	stored := store.Len()
	if stored != 2 {
		t.Errorf("the store holds %d entries, want one variant and its index", stored)
	}
	wantAnswer(t, ct, "en", false, en...)
	wantAnswer(t, ct, "de", true, "Accept", "other", "Accept-Language", "de")

	vary = ""
	wantAnswer(t, ct, "same", false, fr...)
	wantAnswer(t, ct, "same", true, en...)
	stored = store.Len()
	if stored != 1 {
		t.Errorf("the store holds %d entries, want the one response", stored)
	}
}

func TestCacheVariantsExpireAlone(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ages := map[string]string{"long": "max-age=600", "short": "max-age=60"}
		o := &httpxtest.Upstream{Respond: func(n int, r *http.Request) *http.Response {
			accept := r.Header.Get("Accept")
			response := varying("Accept", "Cache-Control", ages[accept])(n, r)
			return response
		}}
		ct := newCache(t, o)
		wantAnswer(t, ct, "long", false, "Accept", "long")
		wantAnswer(t, ct, "short", false, "Accept", "short") // leaves the index first

		time.Sleep(2 * time.Minute)

		wantAnswer(t, ct, "long", true, "Accept", "long")
		wantAnswer(t, ct, "short", false, "Accept", "short")
	})
}

func TestCacheVariantsStayInTheirPartition(t *testing.T) {
	o := &httpxtest.Upstream{Respond: func(n int, r *http.Request) *http.Response {
		response := varying("Accept, X-Api-Key", "Cache-Control", "max-age=60")(n, r)
		response.Header.Set("Vary", "Accept")
		return response
	}}
	ct := newCache(t, o)
	for _, hit := range []bool{false, true} {
		wantAnswer(t, ct, "a+one", hit, "Accept", "a", "X-Api-Key", "one")
		wantAnswer(t, ct, "a+two", hit, "Accept", "a", "X-Api-Key", "two")
	}
}

func TestCacheVariantsInASharedStore(t *testing.T) {
	store := httpxtest.Must(NewMemory())
	o := &httpxtest.Upstream{Respond: varying("Accept", "Cache-Control", "max-age=60")}
	first, second := httpxtest.Must(New(o, store)), httpxtest.Must(New(o, store))
	defer func() { _, _ = first.Close(), second.Close() }()

	wantAnswer(t, first, "a", false, "Accept", "a")
	wantAnswer(t, second, "b", false, "Accept", "b")
	wantAnswer(t, second, "a", true, "Accept", "a")
	wantAnswer(t, first, "b", true, "Accept", "b")

	sendItems(t, second, http.MethodPost, nil)
	wantAnswer(t, first, "a", false, "Accept", "a")
	wantAnswer(t, first, "b", false, "Accept", "b")
}

// racingStore stands in for another process at work on the same store.
type racingStore struct {
	*Memory
	forget   bool   // the next Get finds nothing, as just before another's Set
	afterSet func() // runs once, after the next Set
}

func (s *racingStore) Set(ctx context.Context, key string, value *Response, ttl time.Duration) error {
	err := s.Memory.Set(ctx, key, value, ttl)
	after := s.afterSet
	s.afterSet = nil
	if after != nil {
		after()
	}
	return err
}

func (s *racingStore) Get(ctx context.Context, key string) (*Response, bool, error) {
	if s.forget {
		s.forget = false
		return nil, false, nil
	}
	entry, ok, err := s.Memory.Get(ctx, key)
	return entry, ok, err
}

// Two processes that write the index at once lose one's variant. An
// invalidation doesn't find it, so nothing may serve it afterwards.
func TestCacheNeverServesAnUnlistedVariant(t *testing.T) {
	store := &racingStore{Memory: httpxtest.Must(NewMemory())}
	version := "v1"
	o := &httpxtest.Upstream{Respond: func(_ int, r *http.Request) *http.Response {
		body := r.Header.Get("Accept") + version
		response := httpxtest.Reply(http.StatusOK, body, "Cache-Control", "max-age=60", "Vary", "Accept")
		return response
	}}
	ct, another := httpxtest.Must(New(o, store)), httpxtest.Must(New(o, store))
	defer func() { _, _ = ct.Close(), another.Close() }()
	wantAnswer(t, ct, "av1", false, "Accept", "a")
	now := time.Now()
	entry := &Response{
		StatusCode: http.StatusOK, Header: http.Header{"Cache-Control": {"max-age=60"}, "Vary": {"Accept"}},
		Body: []byte("bv1"), RequestTime: now, ResponseTime: now, VaryHeaders: map[string][]string{"Accept": {"b"}},
	}
	target := ct.targetKey(httpxtest.Must(http.NewRequestWithContext(t.Context(), http.MethodGet, httpxtest.ItemsURL, nil)))
	other := ct.stripes[stripeOf(target)].beginRead(target, target)
	store.forget = true // the other process saw no index
	stored, err := ct.put(t.Context(), other, entry)
	other.release()
	if err != nil || !stored {
		t.Fatalf("put = %t, %v", stored, err)
	}

	sendItems(t, ct, http.MethodPost, nil)
	version = "v2"

	left := store.Len()
	if left != 1 {
		t.Fatalf("the store holds %d entries, want the variant that no index lists", left)
	}
	// The other process looks between this one's index and its variant.
	store.afterSet = func() { wantAnswer(t, another, "av2", false, "Accept", "a") }
	wantAnswer(t, ct, "av2", false, "Accept", "a")
	wantAnswer(t, ct, "bv2", false, "Accept", "b")
}

// An entry stored under the key itself by a release without indexes is used,
// and its first other variant replaces it.
func TestCacheReadsEntriesStoredWithoutAnIndex(t *testing.T) {
	store := httpxtest.Must(NewMemory())
	o := &httpxtest.Upstream{Respond: varying("Accept", "Cache-Control", "max-age=60")}
	ct := httpxtest.Must(New(o, store))
	defer func() { _ = ct.Close() }()
	key := ct.targetKey(httpxtest.Must(http.NewRequestWithContext(t.Context(), http.MethodGet, httpxtest.ItemsURL, nil)))
	now := time.Now()
	err := store.Set(t.Context(), key, &Response{
		StatusCode: http.StatusOK, Header: http.Header{"Cache-Control": {"max-age=60"}, "Vary": {"Accept"}},
		Body: []byte("old"), RequestTime: now, ResponseTime: now, VaryHeaders: map[string][]string{"Accept": {"a"}},
	}, time.Minute)
	if err != nil {
		t.Fatal(err)
	}

	wantAnswer(t, ct, "old", true, "Accept", "a")
	wantAnswer(t, ct, "b", false, "Accept", "b")
	wantAnswer(t, ct, "a", false, "Accept", "a")
	wantAnswer(t, ct, "b", true, "Accept", "b")
}

// A 304 renews the variant it validated, and a 200 replaces that one only.
func TestCacheValidationTouchesOneVariant(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		o := &httpxtest.Upstream{Respond: func(n int, r *http.Request) *http.Response {
			accept := r.Header.Get("Accept")
			response := varying("Accept", "Cache-Control", "max-age=60", "ETag", `"`+accept+`"`)(n, r)
			validator := r.Header.Get("If-None-Match")
			switch {
			case validator == "":
			case validator != `"`+accept+`"`:
				t.Errorf("Accept %s validates %s", accept, validator)
			case accept == "same":
				response.StatusCode = http.StatusNotModified
				response.Body = http.NoBody
			default:
				response = httpxtest.Reply(http.StatusOK, "changed", "Cache-Control", "max-age=60", "Vary", "Accept")
			}
			return response
		}}
		ct := newCache(t, o)
		for _, accept := range []string{"same", "new", "idle"} {
			wantAnswer(t, ct, accept, false, "Accept", accept)
		}
		time.Sleep(2 * time.Minute)

		same := call(t.Context(), ct, "Accept", "same")
		if same.body != "same" || same.status != "httpx; fwd=stale; fwd-status=304" {
			t.Errorf("received %+v, want the variant after a 304", same)
		}
		wantAnswer(t, ct, "changed", false, "Accept", "new")
		wantAnswer(t, ct, "same", true, "Accept", "same")
		wantAnswer(t, ct, "changed", true, "Accept", "new")
		idle := call(t.Context(), ct, "Accept", "idle")
		if idle.status != "httpx; fwd=stale; stored" {
			t.Errorf("received %+v, want the untouched variant to be stale", idle)
		}
	})
}

// Replacing one variant doesn't discard the response of a fetch for another
// that is under way.
func TestCacheReplacingAVariantKeepsPendingOnes(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		o := &httpxtest.Upstream{Respond: func(n int, r *http.Request) *http.Response {
			accept := r.Header.Get("Accept")
			if accept == "slow" {
				time.Sleep(fetchTime)
			}
			response := varying("Accept", "Cache-Control", "max-age=60", "ETag", fmt.Sprintf(`"%d"`, n))(n, r)
			return response
		}}
		ct := newCache(t, o)
		wantAnswer(t, ct, "quick", false, "Accept", "quick")
		time.Sleep(2 * time.Minute)

		together(2, func(i int) outcome {
			accept := []string{"slow", "quick"}[i]
			got := call(t.Context(), ct, "Accept", accept)
			return got
		})

		wantAnswer(t, ct, "slow", true, "Accept", "slow")
		wantAnswer(t, ct, "quick", true, "Accept", "quick")
		wantOriginCalls(t, o, 3)
	})
}

// A response that was asked for before its variant was known, and arrives after
// a newer one replaced that variant, is not stored over it.
func TestCacheLateResponseKeepsTheNewerVariant(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		o := &httpxtest.Upstream{Respond: func(n int, _ *http.Request) *http.Response {
			if n == 1 {
				time.Sleep(5 * time.Minute)
			}
			response := httpxtest.Reply(http.StatusOK, fmt.Sprint(n), "Cache-Control", "max-age=60", "ETag", fmt.Sprintf(`"%d"`, n), "Vary", "Accept")
			if n == 3 {
				response.Header.Set("Cache-Control", "max-age=3600")
			}
			return response
		}}
		ct := newCache(t, o, WithCoalesceTimeout(0))
		var late outcome
		var wg sync.WaitGroup
		wg.Go(func() { late = call(t.Context(), ct, "Accept", "a") })
		synctest.Wait()
		wantAnswer(t, ct, "2", false, "Accept", "a")
		time.Sleep(2 * time.Minute)
		wantAnswer(t, ct, "3", false, "Accept", "a") // validates 2 and replaces it

		wg.Wait()

		if late.body != "1" {
			t.Errorf("the late caller received %+v, want its own response", late)
		}
		wantAnswer(t, ct, "3", true, "Accept", "a")
	})
}

// Callers of a cold key wait for the first response to learn what it varies
// on, then once more for their own variant.
func TestCacheCoalescesEachVariant(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		o := slowly(varying("Accept", "Cache-Control", "max-age=60"))
		ct := newCache(t, o)
		send := func(i int) outcome {
			got := call(t.Context(), ct, "Accept", fmt.Sprint(i%3))
			return got
		}

		cold := together(30, send)

		wantOriginCalls(t, o, 3)
		for i, got := range cold {
			want := fetchTime
			if i%3 > 0 {
				want = 2 * fetchTime
			}
			body := fmt.Sprint(i % 3)
			if got.body != body || got.took != want {
				t.Errorf("caller %d received %+v, want its variant after %s", i, got, want)
			}
		}

		time.Sleep(2 * time.Minute)
		sendItems(t, ct, http.MethodPost, nil)
		wantAnswer(t, ct, "9", false, "Accept", "9") // the index is known again
		known := together(30, send)
		for i, got := range known {
			if got.took != fetchTime {
				t.Errorf("caller %d took %s, want one fetch when the fields are known", i, got.took)
			}
		}
		wantOriginCalls(t, o, 8)
	})
}

// Variants whose responses can't be reused don't queue behind one another.
func TestCacheVariantsThatCannotBeStored(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		o := slowly(varying("Accept", "Cache-Control", "no-store"))
		ct := newCache(t, o)

		results := together(10, func(i int) outcome {
			got := call(t.Context(), ct, "Accept", fmt.Sprint(i%2))
			return got
		})

		wantOriginCalls(t, o, 10)
		for i, got := range results {
			if got.took > 2*fetchTime {
				t.Errorf("caller %d took %s, want at most two fetches", i, got.took)
			}
		}
	})
}

func TestCacheQueryVariants(t *testing.T) {
	store := httpxtest.Must(NewMemory())
	o := &httpxtest.Upstream{Respond: varying("Accept", "Cache-Control", "max-age=60")}
	ct := httpxtest.Must(New(o, store, WithQuery(64)))
	defer func() { _ = ct.Close() }()
	query := func(body, accept string) string {
		req := httpxtest.Must(http.NewRequestWithContext(t.Context(), semantics.MethodQuery, httpxtest.ItemsURL, strings.NewReader(body)))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", accept)
		resp, err := ct.RoundTrip(req)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		status := resp.Header.Get("Cache-Status")
		return status
	}
	ask := func() []string {
		statuses := []string{query("1", "a"), query("1", "b"), query("2", "a")}
		return statuses
	}
	stored, hit := "httpx; fwd=miss; stored", "httpx; hit"
	for _, want := range []string{stored, hit} {
		got := ask()
		if !slices.Equal(got, []string{want, want, want}) {
			t.Errorf("Cache-Status = %q, want %q for each", got, want)
		}
	}

	sendItems(t, ct, http.MethodPost, nil)

	left := store.Len()
	if left != 0 {
		t.Errorf("the store holds %d entries after the write", left)
	}
}

// Every version a request took is gone once it returned, whichever variants
// it moved between.
func TestCacheVariantReadsLeaveNothingBehind(t *testing.T) {
	ct := newCache(t, &httpxtest.Upstream{Respond: varying("Accept", "Cache-Control", "max-age=1, stale-while-revalidate=60")})
	var wg sync.WaitGroup
	for i := range 200 {
		wg.Go(func() { call(t.Context(), ct, "Accept", fmt.Sprint(i%20)) })
	}
	wg.Wait()
	_ = ct.Close()
	for i := range ct.stripes {
		active := len(ct.stripes[i].active)
		if active != 0 {
			t.Errorf("stripe %d still tracks %d keys", i, active)
		}
	}
}

func TestCacheMaxVaryVariantsValidation(t *testing.T) {
	_, err := New(&httpxtest.Upstream{}, nil, WithMaxVaryVariants(0))
	if err == nil {
		t.Fatal("the option was accepted")
	}
	message := err.Error()
	if !strings.Contains(message, "WithMaxVaryVariants must be >= 1") {
		t.Errorf("error = %q, want it to name the option", message)
	}
}
