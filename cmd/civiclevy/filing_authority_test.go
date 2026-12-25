package main

import (
	"io"
	"strings"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/store"
	"github.com/mtjikuzu/civiclevy/internal/store/storetest"
	"github.com/mtjikuzu/civiclevy/internal/wiring"
)

func TestRunRefusesInstructionAuthorityWhenRealFilingSelected(t *testing.T) {
	t.Parallel()
	dbURL := storetest.URL(t)
	registry, err := store.New(t.Context(), dbURL)
	if err != nil {
		t.Fatalf("open registry store: %v", err)
	}
	t.Cleanup(registry.Close)
	if err := registry.Init(t.Context()); err != nil {
		t.Fatalf("apply registry migrations: %v", err)
	}
	filingStore, err := wiring.OpenFilingStore(t.Context(), dbURL)
	if err != nil {
		t.Fatalf("open Filing store: %v", err)
	}
	t.Cleanup(filingStore.Close)
	if err := filingStore.Init(t.Context()); err != nil {
		t.Fatalf("apply Filing migrations: %v", err)
	}
	if _, err := filingStore.Exec(t.Context(),
		`UPDATE derivation_authority SET authority = 'instruction' WHERE instruction_kind = 'pause'`); err != nil {
		t.Fatalf("set pause authority to instruction: %v", err)
	}
	env := map[string]string{"DATABASE_URL": dbURL}
	err = runWithListener(t.Context(), func(key string) string { return env[key] },
		io.Discard, listenLocal(t))
	if err == nil || !strings.Contains(err.Error(), "pause") ||
		!strings.Contains(err.Error(), "instruction") {
		t.Fatalf("runWithListener with pause on instruction = %v, want refusal naming pause", err)
	}
}
