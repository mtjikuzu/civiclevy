package delivery

import (
	"fmt"
	"maps"
	"path"
	"slices"
	"strings"
	"sync"

	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/outbox"
)

// Subscription selects the committed events one destination wants. Every
// non-empty criterion must match the event; a criterion may be an exact value
// or a path.Match pattern such as "io.civiclevy.registry.*". An empty
// Subscription is invalid so no destination ever receives events implicitly.
type Subscription struct {
	Source      string
	EventType   string
	Action      string
	TargetKind  string
	Destination string
}

func (s Subscription) validate() error {
	if s.Source == "" && s.EventType == "" && s.Action == "" && s.TargetKind == "" && s.Destination == "" {
		return fmt.Errorf("subscription must select at least one event criterion")
	}
	for name, pattern := range map[string]string{
		"source":      s.Source,
		"event type":  s.EventType,
		"action":      s.Action,
		"target kind": s.TargetKind,
		"destination": s.Destination,
	} {
		if pattern == "" {
			continue
		}
		if strings.TrimSpace(pattern) == "" {
			return fmt.Errorf("%s pattern is blank", name)
		}
		if _, err := path.Match(pattern, ""); err != nil {
			return fmt.Errorf("invalid %s pattern %q: %w", name, pattern, err)
		}
	}
	return nil
}

func (s Subscription) matches(meta eventMeta) bool {
	return matchesPattern(s.Source, meta.Source) &&
		matchesPattern(s.EventType, meta.EventType) &&
		matchesPattern(s.Action, meta.Action) &&
		matchesPattern(s.TargetKind, meta.TargetKind) &&
		matchesPattern(s.Destination, meta.Destination)
}

func matchesPattern(pattern, value string) bool {
	if pattern == "" {
		return true
	}
	matched, err := path.Match(pattern, value)
	return err == nil && matched
}

type eventMeta struct {
	Source      string
	EventType   string
	Action      string
	TargetKind  string
	Destination string
}

func metaFromEvent(event outbox.Event) eventMeta {
	return eventMeta{
		EventType:   event.Type,
		Action:      event.Data.Action,
		TargetKind:  event.Data.TargetKind,
		Destination: event.Data.Destination,
	}
}

func metaFromDeliveryEvent(source string, event Event) eventMeta {
	return eventMeta{
		Source:      source,
		EventType:   event.Type,
		Action:      event.Action,
		TargetKind:  event.TargetKind,
		Destination: event.Destination,
	}
}

// Destination is one local delivery recipient. It is registered with a stable
// identifier, the explicit set of events it subscribes to, the grant that
// controls its payload projection and the sender that receives deliveries.
type Destination struct {
	ID            string
	Subscriptions []Subscription
	Grant         auth.Principal
	Sender        Sender
	EventSender   EventSender
}

func (d Destination) subscribed(meta eventMeta) bool {
	for _, sub := range d.Subscriptions {
		if sub.matches(meta) {
			return true
		}
	}
	return false
}

// Registry is the explicit set of local destinations the dispatcher consults
// for each committed event. Registration is validated and duplicate identifiers
// are rejected. An empty registry delivers nothing.
type Registry struct {
	mu           sync.RWMutex
	destinations map[string]Destination
}

// NewRegistry builds an empty destination registry.
func NewRegistry() *Registry {
	return &Registry{destinations: map[string]Destination{}}
}

// Register adds destination d. It rejects a missing identifier, a duplicate
// identifier and an invalid subscription. An empty subscription set is valid
// and selects no events.
func (r *Registry) Register(d Destination) error {
	if r == nil {
		return fmt.Errorf("delivery registry unavailable")
	}
	if strings.TrimSpace(d.ID) == "" {
		return fmt.Errorf("destination identifier is required")
	}
	subs := slices.Clone(d.Subscriptions)
	for i := range subs {
		if err := subs[i].validate(); err != nil {
			return fmt.Errorf("destination %q subscription %d: %w", d.ID, i, err)
		}
	}
	d.Subscriptions = subs
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.destinations == nil {
		r.destinations = map[string]Destination{}
	}
	if _, exists := r.destinations[d.ID]; exists {
		return fmt.Errorf("destination %q already registered", d.ID)
	}
	r.destinations[d.ID] = d
	return nil
}

// Destination returns the registered destination with id.
func (r *Registry) Destination(id string) (Destination, bool) {
	if r == nil {
		return Destination{}, false
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	d, ok := r.destinations[id]
	if !ok {
		return Destination{}, false
	}
	d.Subscriptions = slices.Clone(d.Subscriptions)
	return d, true
}

// Names returns the registered destination identifiers in sorted order.
func (r *Registry) Names() []string {
	if r == nil {
		return nil
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	return slices.Sorted(maps.Keys(r.destinations))
}

// Subscribers returns the destinations subscribed to event in sorted order.
func (r *Registry) Subscribers(event outbox.Event) []string {
	return r.subscribersFor(metaFromEvent(event))
}

func (r *Registry) subscribersFor(meta eventMeta) []string {
	if r == nil {
		return nil
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	out := make([]string, 0)
	for id, d := range r.destinations {
		if d.subscribed(meta) {
			out = append(out, id)
		}
	}
	slices.Sort(out)
	return out
}

// Subscribed reports whether destination is registered and explicitly
// subscribed to event.
func (r *Registry) Subscribed(destination string, event outbox.Event) bool {
	if r == nil {
		return false
	}
	return r.subscribed(destination, metaFromEvent(event))
}

func (r *Registry) subscribed(destination string, meta eventMeta) bool {
	if r == nil {
		return false
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	d, ok := r.destinations[destination]
	return ok && d.subscribed(meta)
}
