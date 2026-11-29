//go:build unit

package httpx

import (
	"errors"
	"net/http"
	"testing"
	"testing/synctest"
	"time"
)

func stored(body string) *CachedResponse {
	cachedResponse := &CachedResponse{StatusCode: 200, Header: http.Header{}, Body: []byte(body)}
	return cachedResponse
}

func TestMemoryCacheEvictsLeastRecentlyUsed(t *testing.T) {
	c := must(NewMemoryCache(WithMaxEntries(2)))
	err := c.Set(t.Context(), "a", stored("1"), 0)
	if err != nil {
		t.Fatal(err)
	}
	err = c.Set(t.Context(), "b", stored("2"), 0)
	if err != nil {
		t.Fatal(err)
	}
	_, _, err = c.Get(t.Context(), "a")
	if err != nil {
		t.Fatal(err)
	} // a is now the most recently used
	err = c.Set(t.Context(), "c", stored("3"), 0)
	if err != nil {
		t.Fatal(err)
	}

	_, cOK, err := c.Get(t.Context(), "b")
	if cOK || err != nil {
		t.Error("b should have been evicted")
	}
	for _, k := range []string{"a", "c"} {
		_, matched, getErr := c.Get(t.Context(), k)
		if !matched || getErr != nil {
			t.Errorf("%s should still be stored", k)
		}
	}
	cLen := c.Len()
	if cLen != 2 {
		t.Errorf("Len = %d", c.Len())
	}
}

func TestMemoryCacheBoundsBytes(t *testing.T) {
	c := must(NewMemoryCache(WithMaxBytes(10)))
	err := c.Set(t.Context(), "k1", stored("12345"), 0)
	if err != nil {
		t.Fatal(err)
	} // 2 + 5 = 7 bytes
	err = c.Set(t.Context(), "k2", stored("12"), 0)
	if err != nil {
		t.Fatal(err)
	} // 2 + 2 = 4 bytes, over the budget
	_, cOK, err := c.Get(t.Context(), "k1")
	if cOK || err != nil {
		t.Error("k1 should have been evicted to fit k2")
	}
	bytes := c.Bytes()
	if bytes > 10 {
		t.Errorf("Bytes = %d, over the cap", c.Bytes())
	}
	err = c.Set(t.Context(), "big", stored("far more than ten bytes"), 0)
	if !errors.Is(err, ErrCacheCapacity) {
		t.Fatal(err)
	}
	_, matched, err := c.Get(t.Context(), "big")
	if matched || err != nil {
		t.Error("an entry larger than the cap must not be stored")
	}
}

func TestMemoryCacheExpiresEntries(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c := must(NewMemoryCache())
		err := c.Set(t.Context(), "k", stored("v"), time.Minute)
		if err != nil {
			t.Fatal(err)
		}
		time.Sleep(59 * time.Second)
		_, cOK, err := c.Get(t.Context(), "k")
		if !cOK || err != nil {
			t.Fatal("entry expired early")
		}
		time.Sleep(2 * time.Second)
		_, matched, err := c.Get(t.Context(), "k")
		if matched || err != nil {
			t.Fatal("entry outlived its TTL")
		}
		unexpected := c.Len() != 0 || c.Bytes() != 0
		if unexpected {
			t.Fatalf("expired entry still accounted: len=%d bytes=%d", c.Len(), c.Bytes())
		}
	})
}

func TestMemoryCacheReplaceAndDelete(t *testing.T) {
	c := must(NewMemoryCache())
	err := c.Set(t.Context(), "k", stored("old"), 0)
	if err != nil {
		t.Fatal(err)
	}
	err = c.Set(t.Context(), "k", stored("new!"), 0)
	if err != nil {
		t.Fatal(err)
	}
	v, cOK, err := c.Get(t.Context(), "k")
	unexpected := err != nil || !cOK || string(v.Body) != "new!" || c.Len() != 1 || c.Bytes() != 5
	if unexpected {
		t.Fatalf("replace: entry=%v error=%v len=%d bytes=%d", v, err, c.Len(), c.Bytes())
	}
	err = c.Delete(t.Context(), "k")
	if err != nil {
		t.Fatal(err)
	}
	_, matched, err := c.Get(t.Context(), "k")
	unexpected = err != nil || matched || c.Len() != 0 || c.Bytes() != 0
	if unexpected {
		t.Fatal("delete left the entry behind")
	}
}
