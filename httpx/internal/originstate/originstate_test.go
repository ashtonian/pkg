//go:build unit

package originstate

import (
	"fmt"
	"sync"
	"testing"

	"github.com/ashtonian/pkg/httpx/internal/httpxtest"
	"github.com/ashtonian/pkg/httpx/origin"
)

func TestOriginStatesEvictsLeastRecentlyUsed(t *testing.T) {
	created := 0
	var evicted []origin.Origin
	s := New(2, func(origin.Origin) int { created++; return created }, func(o origin.Origin, _ int) { evicted = append(evicted, o) })
	a, b, c := httpxtest.Must(origin.Parse(httpxtest.OriginA)), httpxtest.Must(origin.Parse(httpxtest.OriginB)), httpxtest.Must(origin.Parse(httpxtest.OriginC))

	s.Get(a)
	s.Get(b)
	s.Get(a) // b is now least recently used
	s.Get(c)

	if len(evicted) != 1 || evicted[0] != b {
		t.Fatalf("evicted = %v, want [b]", evicted)
	}
	v, peekOK := s.Peek(a)
	if !peekOK || v != 1 {
		t.Fatalf("a = %d, %v; its state must survive", v, peekOK)
	}
	_, matched := s.Peek(b)
	if matched {
		t.Fatal("b should be gone")
	}
	v = s.Get(b)
	if v != 4 {
		t.Fatalf("b comes back with fresh state, got %d", v)
	}
}

func TestOriginStatesReplace(t *testing.T) {
	n := 0
	s := New(4, func(origin.Origin) int { n++; return n }, nil)
	a := httpxtest.Must(origin.Parse(httpxtest.OriginA))
	_, sOK := s.Replace(a)
	if sOK {
		t.Fatal("replacing an absent origin reports nothing")
	}
	s.Get(a)
	old, matched := s.Replace(a)
	if !matched || old != 1 {
		t.Fatalf("replace returned %d, %v", old, matched)
	}
	v := s.Get(a)
	if v != 2 {
		t.Fatalf("a = %d after replace, want fresh state 2", v)
	}
}

func TestOriginStatesConcurrentUse(t *testing.T) {
	s := New(8, func(origin.Origin) *sync.Mutex {
		mutex := new(sync.Mutex)
		return mutex
	}, nil)
	var wg sync.WaitGroup
	for i := range 32 {
		wg.Go(func() {
			for j := range 100 {
				o := httpxtest.Must(origin.Parse(fmt.Sprintf("https://h%d.example.com", (i+j)%16)))
				s.Get(o)
				s.Peek(o)
				if j%10 == 0 {
					s.Replace(o)
				}
			}
		})
	}
	wg.Wait()
	n := s.Len()
	if n > 8 {
		t.Fatalf("len = %d, over the bound", n)
	}
}
