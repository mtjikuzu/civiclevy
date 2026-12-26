package wiring

import (
	"log/slog"
	"strings"
	"testing"
)

func TestBuildRefusesInstructionAuthorityWhenRealFilingSelected(t *testing.T) {
	t.Parallel()
	_, registry, filingStore := openModuleStores(t)
	c, pack := wiringPack(t)
	env := fullEnvironment(t)
	if _, err := filingStore.Exec(t.Context(),
		`UPDATE derivation_authority SET authority = 'instruction' WHERE instruction_kind = 'pause'`); err != nil {
		t.Fatalf("set pause authority to instruction: %v", err)
	}
	services, err := Build(registry, pack, c, func(key string) string { return env[key] },
		slog.New(slog.DiscardHandler), WithFilingStore(filingStore))
	if err == nil || services != nil || !strings.Contains(err.Error(), "pause") ||
		!strings.Contains(err.Error(), "instruction") {
		t.Fatalf("Build with pause on instruction = %v, %v; want refusal naming pause", services, err)
	}
	if _, err := filingStore.Exec(t.Context(),
		`UPDATE derivation_authority SET authority = 'fact' WHERE instruction_kind = 'pause'`); err != nil {
		t.Fatalf("restore pause authority to fact: %v", err)
	}
	services, err = Build(registry, pack, c, func(key string) string { return env[key] },
		slog.New(slog.DiscardHandler), WithFilingStore(filingStore))
	if err != nil || services == nil {
		t.Fatalf("Build with fact authority = %v, %v; want services to start", services, err)
	}
}
