package sqlimport

import "sync"

// LookupCache resolves foreign keys built incrementally during an
// import run. The legacy schema typically uses opaque integer IDs
// (`customer_id INT`) that the new schema models as typed value
// objects (`CustomerID string` / UUIDs). Each [Mapping] for the
// referenced table populates the cache as it loads, and dependent
// mappings consult it to resolve their FK references.
//
// Usage shape:
//
//	customers := sqlimport.NewLookupCache[int64, string]()
//
//	// First mapping: import customers, populate cache.
//	customerMap := sqlimport.Mapping[domain.Customer]{
//	    SourceTable: "customers",
//	    Map: func(row map[string]any) (domain.Customer, error) {
//	        legacyID := row["id"].(int64)
//	        c := domain.LoadCustomer( ... )
//	        customers.Put(legacyID, c.ID().String())
//	        return c, nil
//	    },
//	    ...
//	}
//
//	// Second mapping: import orders, resolve FK via cache.
//	orderMap := sqlimport.Mapping[domain.Order]{
//	    SourceTable: "orders",
//	    Map: func(row map[string]any) (domain.Order, error) {
//	        newCustomerID, ok := customers.Get(row["customer_id"].(int64))
//	        if !ok {
//	            return domain.Order{}, sqlimport.ErrSkipRow
//	        }
//	        return domain.LoadOrder( ..., newCustomerID, ... ), nil
//	    },
//	    ...
//	}
//
// Concurrency: the cache is safe for concurrent Get / Put. The driver
// in [Run] is sequential so concurrent access only matters when the
// caller fans out work themselves; the safety is cheap insurance.
type LookupCache[K comparable, V any] struct {
	mu sync.RWMutex
	m  map[K]V
}

// NewLookupCache returns an empty [LookupCache].
func NewLookupCache[K comparable, V any]() *LookupCache[K, V] {
	return &LookupCache[K, V]{m: make(map[K]V)}
}

// Put stores the mapping from legacy key to new value. A second Put
// for the same key overwrites — useful for re-runs that re-import
// the same source row, but callers that want strict insert-once
// semantics should check Has first.
func (c *LookupCache[K, V]) Put(key K, val V) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.m[key] = val
}

// Get returns the new value for the given legacy key. The second
// return is false if the key has not been Put.
func (c *LookupCache[K, V]) Get(key K) (V, bool) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	v, ok := c.m[key]
	return v, ok
}

// Has reports whether key has been Put. Equivalent to discarding the
// first return of Get; provided for readability.
func (c *LookupCache[K, V]) Has(key K) bool {
	c.mu.RLock()
	defer c.mu.RUnlock()
	_, ok := c.m[key]
	return ok
}

// Len reports the number of entries in the cache.
func (c *LookupCache[K, V]) Len() int {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return len(c.m)
}
