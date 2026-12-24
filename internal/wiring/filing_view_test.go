package wiring

import (
	"context"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/filing"
)

type wiringSnapshotReader struct {
	snapshot filing.Snapshot
}

func (r wiringSnapshotReader) RegistrationSnapshot(context.Context, string) (filing.Snapshot, error) {
	return r.snapshot, nil
}

func TestFilingViewRepairerClaimsThroughSharedJobs(t *testing.T) {
	t.Parallel()
	_, _, filingStore := openModuleStores(t)
	instant := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	c := clock.NewFixedClock(instant)
	if newFilingViewRepairer(nil, nil, c) != nil {
		t.Fatal("newFilingViewRepairer without Filing store = non-nil")
	}
	reader := wiringSnapshotReader{snapshot: filing.Snapshot{
		RegistrationReference: "typereg-wire-repair",
		Date:                  "2026-12-15",
		Cutoff:                instant,
		Eligibility:           "eligible",
		Facts: &filing.SnapshotFacts{
			DetailsVersion: 2, Revision: 3, TaxType: "vat", State: "active",
			EffectiveStart: "2026-12-15", Frequency: "monthly",
		},
	}}
	repairer := newFilingViewRepairer(filingStore, reader, c)
	if repairer == nil {
		t.Fatal("newFilingViewRepairer returned nil")
	}
	result, err := repairer.RepairRegistration(t.Context(), "typereg-wire-repair")
	if err != nil || result.Status != filing.ViewRepairRestored {
		t.Fatalf("first repair = %+v, %v, want restored", result, err)
	}
	repeated, err := repairer.RepairRegistration(t.Context(), "typereg-wire-repair")
	if err != nil || repeated.Status != filing.ViewRepairSkipped {
		t.Fatalf("repeated repair = %+v, %v, want skipped", repeated, err)
	}
	var completed int
	if err := filingStore.QueryRow(t.Context(),
		`SELECT count(*) FROM job_run
		 WHERE job = $1 AND scope = $2 AND completed_at IS NOT NULL`,
		filing.ViewRepairJob, "typereg-wire-repair").Scan(&completed); err != nil {
		t.Fatalf("count completed repair jobs: %v", err)
	}
	if completed != 1 {
		t.Fatalf("completed repair jobs = %d, want 1", completed)
	}
}
