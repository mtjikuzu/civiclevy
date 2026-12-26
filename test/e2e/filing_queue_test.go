package e2e

import (
	"encoding/json"
	"fmt"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/registration"
)

// storedFilingInstructionCount reads the registry's durable Filing
// instruction queue directly, so registry journeys stop reaching into its
// tables through the retired simulation.
func storedFilingInstructionCount(t *testing.T, a *app, instruction, caseRef, taxpayer, registrationRef string) int64 {
	t.Helper()
	if a == nil || a.store == nil {
		t.Fatal("production wiring has no registry store")
	}
	var query string
	var args []any
	switch instruction {
	case "pause":
		query = `SELECT count(*) FROM filing_instruction
		         WHERE ($1 = '' OR case_ref = $1)
		           AND ($2 = '' OR taxpayer = $2)
		           AND ($3 = '' OR registration = $3)
		           AND instruction = $4`
		args = []any{caseRef, taxpayer, registrationRef, instruction}
	case registration.FilingInstructionTruncate, registration.FilingInstructionRestore:
		if registrationRef != "" {
			t.Fatalf("stored %s instruction count does not filter by registration", instruction)
		}
		query = `SELECT count(*) FROM deregistration_filing_instruction
		         WHERE ($1 = '' OR case_ref = $1)
		           AND ($2 = '' OR taxpayer = $2)
		           AND instruction = $3`
		args = []any{caseRef, taxpayer, instruction}
	default:
		t.Fatalf("unknown stored Filing instruction %q", instruction)
	}
	var count int64
	if err := a.store.QueryRow(t.Context(), query, args...).Scan(&count); err != nil {
		t.Fatalf("count stored %s Filing instructions: %v", instruction, err)
	}
	return count
}

func storedFilingFinalPeriodInstruction(t *testing.T, a *app, caseRef string) registration.FilingFinalPeriodInstruction {
	t.Helper()
	if a == nil || a.store == nil {
		t.Fatal("production wiring has no registry store")
	}
	var raw []byte
	if err := a.store.QueryRow(t.Context(),
		`SELECT payload FROM deregistration_filing_instruction
		 WHERE case_ref = $1 AND instruction = $2
		 ORDER BY position NULLS LAST LIMIT 1`,
		caseRef, registration.FilingInstructionTruncate).Scan(&raw); err != nil {
		t.Fatalf("read stored final-period Filing instruction for %s: %v", caseRef, err)
	}
	var instruction registration.FilingFinalPeriodInstruction
	if err := json.Unmarshal(raw, &instruction); err != nil {
		t.Fatalf("decode stored final-period Filing instruction for %s: %s", caseRef, fmt.Sprint(err))
	}
	return instruction
}
