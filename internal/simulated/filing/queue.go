package filing

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/mtjikuzu/civiclevy/internal/registration"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

// StoredInstructionCount reports how many queued instructions of one kind
// match the supplied filters. Empty filters match every row. Pause rows live
// in filing_instruction and truncate or restore rows in
// deregistration_filing_instruction. Tests assert the simulation's durable
// queue through this method instead of querying the tables themselves.
func (a *LocalSuspensionFilingAdapter) StoredInstructionCount(ctx context.Context, st *store.Store,
	instruction, caseRef, taxpayer, registrationRef string,
) (int64, error) {
	if st == nil {
		return 0, errors.New("stored instruction count: store unavailable")
	}
	switch instruction {
	case "pause":
		var count int64
		err := st.QueryRow(ctx, `
			SELECT count(*) FROM filing_instruction
			WHERE ($1 = '' OR case_ref = $1)
			  AND ($2 = '' OR taxpayer = $2)
			  AND ($3 = '' OR registration = $3)
			  AND instruction = $4`,
			caseRef, taxpayer, registrationRef, instruction).Scan(&count)
		return count, err
	case registration.FilingInstructionTruncate, registration.FilingInstructionRestore:
		if registrationRef != "" {
			return 0, fmt.Errorf("stored %s instruction count does not filter by registration", instruction)
		}
		var count int64
		err := st.QueryRow(ctx, `
			SELECT count(*) FROM deregistration_filing_instruction
			WHERE ($1 = '' OR case_ref = $1)
			  AND ($2 = '' OR taxpayer = $2)
			  AND instruction = $3`,
			caseRef, taxpayer, instruction).Scan(&count)
		return count, err
	default:
		return 0, fmt.Errorf("unknown stored Filing instruction %q", instruction)
	}
}

// StoredInstructionDelivery reports how many queued truncate or restore
// instructions match the filters and whether every matching row has been
// marked delivered by the registry's dispatch hook.
func (a *LocalSuspensionFilingAdapter) StoredInstructionDelivery(ctx context.Context, st *store.Store,
	instruction, caseRef, taxpayer string,
) (int64, bool, error) {
	if st == nil {
		return 0, false, errors.New("stored instruction delivery: store unavailable")
	}
	if instruction != registration.FilingInstructionTruncate && instruction != registration.FilingInstructionRestore {
		return 0, false, fmt.Errorf("stored instruction delivery supports truncate and restore, not %q", instruction)
	}
	var count int64
	var complete bool
	err := st.QueryRow(ctx, `
		SELECT count(*), COALESCE(bool_and(delivered_at IS NOT NULL), false)
		FROM deregistration_filing_instruction
		WHERE ($1 = '' OR case_ref = $1)
		  AND ($2 = '' OR taxpayer = $2)
		  AND instruction = $3`,
		caseRef, taxpayer, instruction).Scan(&count, &complete)
	return count, complete, err
}

// StoredFinalPeriodInstruction reads the stored truncate payload for a case
// as the simulated Filing queue holds it.
func (a *LocalSuspensionFilingAdapter) StoredFinalPeriodInstruction(ctx context.Context, st *store.Store,
	caseRef string,
) (registration.FilingFinalPeriodInstruction, error) {
	if st == nil {
		return registration.FilingFinalPeriodInstruction{},
			errors.New("stored final-period instruction: store unavailable")
	}
	var raw []byte
	err := st.QueryRow(ctx, `
		SELECT payload FROM deregistration_filing_instruction
		WHERE case_ref = $1 AND instruction = $2
		ORDER BY position NULLS LAST LIMIT 1`,
		caseRef, registration.FilingInstructionTruncate).Scan(&raw)
	if err != nil {
		return registration.FilingFinalPeriodInstruction{},
			fmt.Errorf("read stored final-period instruction for %s: %w", caseRef, err)
	}
	var instruction registration.FilingFinalPeriodInstruction
	if err := json.Unmarshal(raw, &instruction); err != nil {
		return registration.FilingFinalPeriodInstruction{},
			fmt.Errorf("decode stored final-period instruction for %s: %w", caseRef, err)
	}
	return instruction, nil
}

// StoredRestoreInstruction reads the stored restore payload for a case as the
// simulated Filing queue holds it.
func (a *LocalSuspensionFilingAdapter) StoredRestoreInstruction(ctx context.Context, st *store.Store,
	caseRef string,
) (registration.FilingRestoreInstruction, error) {
	if st == nil {
		return registration.FilingRestoreInstruction{},
			errors.New("stored restore instruction: store unavailable")
	}
	var raw []byte
	err := st.QueryRow(ctx, `
		SELECT payload FROM deregistration_filing_instruction
		WHERE case_ref = $1 AND instruction = $2
		ORDER BY position NULLS LAST LIMIT 1`,
		caseRef, registration.FilingInstructionRestore).Scan(&raw)
	if err != nil {
		return registration.FilingRestoreInstruction{},
			fmt.Errorf("read stored restore instruction for %s: %w", caseRef, err)
	}
	var instruction registration.FilingRestoreInstruction
	if err := json.Unmarshal(raw, &instruction); err != nil {
		return registration.FilingRestoreInstruction{},
			fmt.Errorf("decode stored restore instruction for %s: %w", caseRef, err)
	}
	return instruction, nil
}
