package countrypack

import (
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/clock"
)

// testNow is a fixed instant inside the EXAMPLE-1 validity window.
func testClock() clock.Clock {
	return clock.NewFixedClock(time.Date(2026, 6, 15, 12, 0, 0, 0, time.UTC))
}

// validPackBytes returns the embedded reference pack.
func validPackBytes(t *testing.T) []byte {
	t.Helper()
	data, err := packsFS.ReadFile("packs/republic-of-example.json")
	if err != nil {
		t.Fatalf("read embedded pack: %v", err)
	}
	return data
}

// loadMutated applies mutate to a decoded copy of the valid pack, re-encodes
// it and loads the result.
func loadMutated(t *testing.T, mutate func(m map[string]any)) (*Pack, error) {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal(validPackBytes(t), &m); err != nil {
		t.Fatalf("decode pack: %v", err)
	}
	mutate(m)
	data, err := json.Marshal(m)
	if err != nil {
		t.Fatalf("encode pack: %v", err)
	}
	return Load(data, testClock())
}

// obj returns m[key] as a nested object, panicking when absent or mistyped.
func obj(m map[string]any, key string) map[string]any {
	v, ok := m[key].(map[string]any)
	if !ok {
		panic(fmt.Sprintf("pack key %q is not an object", key))
	}
	return v
}

// arr returns m[key] as an array, panicking when absent or mistyped.
func arr(m map[string]any, key string) []any {
	v, ok := m[key].([]any)
	if !ok {
		panic(fmt.Sprintf("pack key %q is not an array", key))
	}
	return v
}

// set replaces m[key] with v.
func set(m map[string]any, key string, v any) {
	m[key] = v
}
