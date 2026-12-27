package accounting

import (
	"context"
	"errors"
	"fmt"
)

// ErrAccountingModeRegression refuses a start in simulated mode once the real
// journal holds a Filing handoff the simulation never recorded.
var ErrAccountingModeRegression = errors.New("accounting_mode_regression")

// CheckSimulatedModeStart reports ErrAccountingModeRegression when any Filing
// entry in the real journal has no matching business reference in the
// simulation's journal.
func CheckSimulatedModeStart(ctx context.Context, st *Store) error {
	var regression bool
	err := st.QueryRow(ctx, `SELECT EXISTS (
		SELECT 1 FROM accounting.ledger_entry real_entry
		WHERE real_entry.source = $1
		  AND NOT EXISTS (
			SELECT 1 FROM accounting.journal simulated
			WHERE simulated.source = real_entry.source
			  AND simulated.business_reference = real_entry.business_reference
		  )
	)`, handoffSource).Scan(&regression)
	if err != nil {
		return fmt.Errorf("check accounting mode regression: %w", err)
	}
	if regression {
		return ErrAccountingModeRegression
	}
	return nil
}
