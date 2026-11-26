package sqlimport

import (
	"sync"
	"testing"
)

func TestLookupCache_PutGet_RoundTrip(t *testing.T) {
	c := NewLookupCache[int64, string]()
	c.Put(1, "uuid-1")
	c.Put(2, "uuid-2")

	if v, ok := c.Get(1); !ok || v != "uuid-1" {
		t.Errorf("Get(1): got (%q, %v), want (uuid-1, true)", v, ok)
	}
	if v, ok := c.Get(2); !ok || v != "uuid-2" {
		t.Errorf("Get(2): got (%q, %v), want (uuid-2, true)", v, ok)
	}
}

func TestLookupCache_Get_MissingKey(t *testing.T) {
	c := NewLookupCache[string, int]()
	if _, ok := c.Get("nope"); ok {
		t.Error("Get on missing key returned ok=true")
	}
}

func TestLookupCache_Has_Reflects_Put(t *testing.T) {
	c := NewLookupCache[int, int]()
	if c.Has(7) {
		t.Error("Has(7) before Put: want false")
	}
	c.Put(7, 700)
	if !c.Has(7) {
		t.Error("Has(7) after Put: want true")
	}
}

func TestLookupCache_Put_Overwrites(t *testing.T) {
	c := NewLookupCache[int, string]()
	c.Put(1, "first")
	c.Put(1, "second")
	if v, _ := c.Get(1); v != "second" {
		t.Errorf("Get(1) after overwrite: got %q, want second", v)
	}
}

func TestLookupCache_Len(t *testing.T) {
	c := NewLookupCache[int, int]()
	if c.Len() != 0 {
		t.Errorf("Len on empty cache: got %d, want 0", c.Len())
	}
	c.Put(1, 10)
	c.Put(2, 20)
	c.Put(2, 22) // overwrite — Len unchanged
	if c.Len() != 2 {
		t.Errorf("Len after 2 distinct keys: got %d, want 2", c.Len())
	}
}

func TestLookupCache_ConcurrentPutGet_NoRace(t *testing.T) {
	c := NewLookupCache[int, int]()
	var wg sync.WaitGroup
	const N = 100

	for i := range N {
		wg.Add(2)
		go func(k int) {
			defer wg.Done()
			c.Put(k, k*10)
		}(i)
		go func(k int) {
			defer wg.Done()
			_, _ = c.Get(k)
		}(i)
	}
	wg.Wait()

	// Spot-check that all puts landed.
	if c.Len() != N {
		t.Errorf("Len after %d concurrent Puts: got %d, want %d", N, c.Len(), N)
	}
	for i := range N {
		v, ok := c.Get(i)
		if !ok || v != i*10 {
			t.Errorf("Get(%d): got (%d, %v), want (%d, true)", i, v, ok, i*10)
		}
	}
}
