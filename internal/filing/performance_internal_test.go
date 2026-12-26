package filing

import (
	"testing"
	"time"
)

func TestPerformanceSnapshotBuilderRejectsInvalidPeriod(t *testing.T) {
	t.Parallel()
	at := time.Date(2027, time.April, 1, 2, 0, 0, 0, time.UTC)
	if err := buildPerformanceSnapshot(t.Context(), nil, "bad-period", "2027-04-01", "UTC", at, at); err == nil {
		t.Fatal("buildPerformanceSnapshot accepted an invalid reporting period")
	}
}
