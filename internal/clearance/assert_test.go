package clearance

import "testing"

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
