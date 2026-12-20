package registration

import (
	"errors"
	"testing"
)

func TestDailyServiceStoreErrorPaths(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	boom := errors.New("boom")
	errDB := errDBTX{err: boom}

	if _, _, err := latestTaxpayerActivity(ctx, errDB, "taxpayer-1"); err == nil {
		t.Fatal("latestTaxpayerActivity with failing DB = nil error")
	}
	if _, err := loadDormancyCandidates(ctx, errDB); err == nil {
		t.Fatal("loadDormancyCandidates with failing DB = nil error")
	}
	if _, err := loadDormancyCandidates(ctx, rowsDBTX{rows: &failingRows{remaining: 1, scanErr: boom}}); err == nil {
		t.Fatal("loadDormancyCandidates scan error = nil")
	}
	if _, err := loadDormancyCandidates(ctx, rowsDBTX{rows: &failingRows{err: boom}}); err == nil {
		t.Fatal("loadDormancyCandidates iterate error = nil")
	}
	if _, err := transitionTaxpayerDormantRow(ctx, errDB, "taxpayer-1", 1); err == nil {
		t.Fatal("transitionTaxpayerDormantRow with failing DB = nil error")
	}
	if _, _, err := lockDailyRunState(ctx, errDB); err == nil {
		t.Fatal("lockDailyRunState with failing DB = nil error")
	}
	if err := updateDailyRunState(ctx, errDB, "2026-01-01", fixedInstant, 0, 0); err == nil {
		t.Fatal("updateDailyRunState with failing DB = nil error")
	}
}
