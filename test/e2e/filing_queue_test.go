package e2e

import (
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/registration"
)

// storedFilingInstructionCount reads the simulated Filing queue through its
// own query surface, so registry journeys stop reaching into its tables.
func storedFilingInstructionCount(t *testing.T, a *app, instruction, caseRef, taxpayer, registrationRef string) int64 {
	t.Helper()
	if a == nil || a.services == nil || a.services.SuspensionFiling == nil {
		t.Fatal("production wiring has no simulated Filing queue")
	}
	count, err := a.services.SuspensionFiling.StoredInstructionCount(t.Context(), a.store,
		instruction, caseRef, taxpayer, registrationRef)
	if err != nil {
		t.Fatalf("count stored %s Filing instructions: %v", instruction, err)
	}
	return count
}

func storedFilingFinalPeriodInstruction(t *testing.T, a *app, caseRef string) registration.FilingFinalPeriodInstruction {
	t.Helper()
	if a == nil || a.services == nil || a.services.SuspensionFiling == nil {
		t.Fatal("production wiring has no simulated Filing queue")
	}
	instruction, err := a.services.SuspensionFiling.StoredFinalPeriodInstruction(t.Context(), a.store, caseRef)
	if err != nil {
		t.Fatalf("read stored final-period Filing instruction for %s: %v", caseRef, err)
	}
	return instruction
}
