package accounting

import (
	"errors"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/store/storetest"
)

func TestCheckSimulatedModeStartAllowsSimulationAhead(t *testing.T) {
	t.Parallel()
	f := newAssessmentFixture(t)
	if err := CheckSimulatedModeStart(t.Context(), f.store); err != nil {
		t.Fatalf("empty journal check = %v, want nil", err)
	}
}

func TestCheckSimulatedModeStartRefusesUnknownRealHandoff(t *testing.T) {
	t.Parallel()
	f := newAssessmentFixture(t)
	f.post(t, f.Handoff("MODE-REG", 1200))
	if err := CheckSimulatedModeStart(t.Context(), f.store); !errors.Is(err, ErrAccountingModeRegression) {
		t.Fatalf("check after real handoff = %v, want %v", err, ErrAccountingModeRegression)
	}
	if err := storetest.EnableAccountingSimulation(t.Context(), f.store); err != nil {
		t.Fatal(err)
	}
	if _, err := f.store.Exec(t.Context(), `INSERT INTO accounting.journal
		(source, kind, business_reference, handoff_reference, return_reference,
		 version_no, amount, currency, reverses, recorded_at)
		VALUES ($1, 'post', $2, $3, $4, 1, '1200.00', $5, '', $6)`,
		handoffSource, "MODE-REG/v1/post/1", "HO-MODE-REG", "MODE-REG",
		f.Pack.Currency, f.Clock.Now()); err != nil {
		t.Fatalf("record simulated handoff: %v", err)
	}
	if err := CheckSimulatedModeStart(t.Context(), f.store); err != nil {
		t.Fatalf("check after simulation saw handoff = %v, want nil", err)
	}
}
