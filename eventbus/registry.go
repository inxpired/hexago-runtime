package eventbus

import (
	"encoding/json"
	"fmt"
	"reflect"
	"sync"
)

// LocalRegistry is the in-process Registry implementation. Maps an
// event-name string to a factory that returns a fresh zero-value
// DomainEvent of the registered concrete type, and JSON-decodes wire
// bytes back into a value of that type via reflect.
//
// Used by NATSBus to reconstruct typed events from wire payloads. The
// zero value is not usable; call NewLocalRegistry.
type LocalRegistry struct {
	mu        sync.RWMutex
	factories map[string]func() DomainEvent
}

var _ Registry = (*LocalRegistry)(nil)

// NewLocalRegistry returns an empty LocalRegistry ready for Register
// calls.
func NewLocalRegistry() *LocalRegistry {
	return &LocalRegistry{
		factories: make(map[string]func() DomainEvent),
	}
}

// Register binds name to factory. Re-registering an existing name
// replaces the previous factory.
func (r *LocalRegistry) Register(name string, factory func() DomainEvent) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.factories[name] = factory
}

// Names returns every event name currently registered, sorted
// alphabetically. Used by network-bus implementations for boot-time
// sanity checks (e.g. log a warning if a publish call uses a name
// not in this list — a typo guard). The
// returned slice is a fresh copy; mutating it does not affect the
// registry.
func (r *LocalRegistry) Names() []string {
	r.mu.RLock()
	defer r.mu.RUnlock()
	out := make([]string, 0, len(r.factories))
	for name := range r.factories {
		out = append(out, name)
	}
	sortStrings(out)
	return out
}

// sortStrings is a minimal alphabetical sort helper. Inlined to avoid
// depending on the wider sort package from a leaf data type — pulls in
// less code and the registry is rarely large enough for the algorithm
// difference to matter.
func sortStrings(s []string) {
	// insertion sort — O(n^2) but simple and zero-imports. Registries
	// hold tens of events at most.
	for i := 1; i < len(s); i++ {
		for j := i; j > 0 && s[j-1] > s[j]; j-- {
			s[j-1], s[j] = s[j], s[j-1]
		}
	}
}

// Decode constructs a fresh value via the registered factory for name
// and JSON-decodes data into it. The factory is expected to return a
// non-pointer DomainEvent (the shape `hexago make event` emits); we
// reflect a settable pointer to that value, decode into it, and return
// the resulting DomainEvent. Pointer-typed factories are also accepted
// — Unmarshal handles both.
//
// Returns a non-nil error when:
//   - name has no registered factory ("event not registered")
//   - the factory returns nil
//   - encoding/json fails to unmarshal the wire bytes (a genuine
//     type-incompatible drift between the wire JSON and the registered
//     Go struct, e.g. a field's JSON type changed)
//
// Decode uses plain json.Unmarshal, not a DisallowUnknownFields
// decoder, so a publisher/subscriber struct-shape drift limited to an
// added, renamed, or removed field does NOT produce an error here:
// unknown JSON keys are silently dropped and unmatched struct fields
// stay at their zero value. This is deliberate — see doc.go's Encoding
// section for the rolling-deploy rationale (#4261).
func (r *LocalRegistry) Decode(name string, data []byte) (DomainEvent, error) {
	r.mu.RLock()
	factory, ok := r.factories[name]
	r.mu.RUnlock()
	if !ok {
		return nil, fmt.Errorf("eventbus: event %q not registered", name)
	}
	if factory == nil {
		return nil, fmt.Errorf("eventbus: event %q has nil factory", name)
	}
	zero := factory()
	if zero == nil {
		return nil, fmt.Errorf("eventbus: factory for %q returned nil", name)
	}

	// JSON cannot unmarshal into a non-addressable value — take a
	// pointer to a fresh, settable copy of the factory's zero value.
	// reflect.New on the value's type yields a pointer to a fresh
	// zero, which Unmarshal can populate.
	rv := reflect.ValueOf(zero)
	switch rv.Kind() {
	case reflect.Pointer:
		// Factory already returns a pointer. Allocate a fresh value
		// of the pointed-to type so Unmarshal has somewhere to
		// write.
		fresh := reflect.New(rv.Type().Elem())
		if err := json.Unmarshal(data, fresh.Interface()); err != nil {
			return nil, fmt.Errorf("eventbus: decode %q: %w", name, err)
		}
		ev, ok := fresh.Interface().(DomainEvent)
		if !ok {
			return nil, fmt.Errorf("eventbus: decoded value for %q does not implement DomainEvent", name)
		}
		return ev, nil
	default:
		// Factory returns a value type. Allocate a settable pointer
		// to a fresh zero of that type.
		fresh := reflect.New(rv.Type())
		if err := json.Unmarshal(data, fresh.Interface()); err != nil {
			return nil, fmt.Errorf("eventbus: decode %q: %w", name, err)
		}
		ev, ok := fresh.Elem().Interface().(DomainEvent)
		if !ok {
			return nil, fmt.Errorf("eventbus: decoded value for %q does not implement DomainEvent", name)
		}
		return ev, nil
	}
}
