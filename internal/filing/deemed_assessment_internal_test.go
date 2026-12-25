package filing

import (
	"errors"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

func TestF6eServiceRefusesMissingStoreOrPack(t *testing.T) {
	t.Parallel()
	var nilService *DeemedAssessmentService
	if _, err := nilService.Baseline(t.Context(), auth.Principal{}, "ob"); err == nil ||
		err.Error() != "filing store unavailable" {
		t.Fatalf("nil service Baseline error = %v, want filing store unavailable", err)
	}
	service := &DeemedAssessmentService{store: new(store.Store)}
	if _, err := service.Baseline(t.Context(), auth.Principal{}, "ob"); err == nil ||
		err.Error() != "filing pack unavailable" {
		t.Fatalf("packless service Baseline error = %v, want filing pack unavailable", err)
	}
	if got := deemedConflictReason(errors.New("not a conflict")); got != "" {
		t.Fatalf("deemedConflictReason(non-conflict) = %q, want empty", got)
	}
	if deemedEligibilityRefusal(errors.New("not a conflict")) {
		t.Fatal("deemedEligibilityRefusal(non-conflict) = true, want false")
	}
	if _, err := service.submissionBaseline(t.Context(), nil, obligationRecord{},
		"unknown", ""); err == nil {
		t.Fatal("submissionBaseline(unknown basis) = nil error, want estimate_basis_required")
	}
}
