package delivery

import (
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/auth"
)

func testRegistry(t *testing.T, senders map[string]Sender) *Registry {
	t.Helper()
	registry := NewRegistry()
	for _, name := range slices.Sorted(maps.Keys(senders)) {
		err := registry.Register(Destination{
			ID:            name,
			Subscriptions: []Subscription{{EventType: "*"}},
			Grant:         auth.Principal{Fields: []string{"*"}},
			Sender:        senders[name],
		})
		if err != nil {
			t.Fatalf("register test destination %s: %v", name, err)
		}
	}
	return registry
}

func requireEqual[T comparable](t *testing.T, label string, got, want T) {
	t.Helper()
	if got != want {
		t.Fatalf("%s = %v, want %v", label, got, want)
	}
}

func requireTrue(t *testing.T, label string, ok bool) {
	t.Helper()
	if !ok {
		t.Fatal(label)
	}
}

func requireNoError(t *testing.T, label string, err error) {
	t.Helper()
	if err != nil {
		t.Fatalf("%s: %v", label, err)
	}
}

func requireErrorContains(t *testing.T, label string, err error, want string) {
	t.Helper()
	if err == nil || !strings.Contains(err.Error(), want) {
		t.Fatalf("%s = %v, want containing %q", label, err, want)
	}
}
