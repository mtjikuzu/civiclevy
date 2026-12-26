package filing

import (
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

func TestF5bClearanceServiceGuards(t *testing.T) {
	t.Parallel()
	pack := f2gInternalPack(t)
	checker := auth.Principal{
		ID: "checker", Roles: []auth.Role{auth.RoleChecker},
		Office: "A", Offices: []auth.Office{"A"}, Segments: []string{"small"},
	}
	var nilService *ReviewClearanceService
	if _, err := nilService.ClearObligation(t.Context(), checker, "ob-1",
		ReviewClearanceInput{Reason: "done"}); err == nil {
		t.Fatal("nil service cleared obligation")
	}
	if _, err := nilService.ClearReturn(t.Context(), checker, "return-1",
		ReviewClearanceInput{Reason: "done"}); err == nil {
		t.Fatal("nil service cleared return")
	}
	empty := NewReviewClearanceService(&store.Store{}, nil, nil)
	if _, err := empty.ClearObligation(t.Context(), checker, "ob-1",
		ReviewClearanceInput{Reason: "done"}); err == nil {
		t.Fatal("service without pack cleared obligation")
	}
	if _, err := NewReviewClearanceService(nil, pack, nil).ClearReturn(
		t.Context(), checker, "return-1",
		ReviewClearanceInput{Reason: "done"}); err == nil {
		t.Fatal("service without store cleared return")
	}
	if _, err := NewReviewClearanceService(nil, pack, nil).ClearObligation(
		t.Context(), checker, "ob-1", ReviewClearanceInput{Reason: "done"}); err == nil {
		t.Fatal("service without store cleared obligation")
	}
}

func TestF5bServiceClockFallbacks(t *testing.T) {
	t.Parallel()
	clearance := NewReviewClearanceService(nil, nil, nil)
	if clearance.now().IsZero() {
		t.Fatal("nil clock did not fall back to real time")
	}
	work := &RequestService{}
	if work.listWorkNow().IsZero() {
		t.Fatal("nil work clock did not fall back to real time")
	}
	items := []WorkItem{
		{Reference: "b", AgeDays: 1},
		{Reference: "a", AgeDays: 1},
		{Reference: "old", AgeDays: 3},
	}
	sortWorkItems(items)
	if items[0].Reference != "old" || items[1].Reference != "a" ||
		items[2].Reference != "b" {
		t.Fatalf("sorted work items = %+v", items)
	}
}

func TestF5bClearanceValidationTrimsAndRequiresReason(t *testing.T) {
	t.Parallel()
	reason, linked, err := validateReviewClearanceInput(ReviewClearanceInput{
		Reason: "  checked  ", LinkedReturn: "  return-2 ",
	})
	if err != nil || reason != "checked" || linked != "return-2" {
		t.Fatalf("clearance input = %q %q %v", reason, linked, err)
	}
	for _, input := range []ReviewClearanceInput{
		{},
		{Reason: "   "},
	} {
		if _, _, err := validateReviewClearanceInput(input); err == nil {
			t.Fatalf("blank clearance reason %q accepted", input.Reason)
		}
	}
}

func TestF5bWorkKindAcceptsNonRequestKinds(t *testing.T) {
	t.Parallel()
	pack := f2gInternalPack(t)
	for _, tc := range []struct {
		kind string
		ok   bool
	}{
		{"", true},
		{"extension", true},
		{WorkKindHandoff, true},
		{WorkKindReviewFlag, true},
		{"missing", false},
	} {
		if err := validateWorkKind(pack, tc.kind); (err == nil) != tc.ok {
			t.Fatalf("validateWorkKind(%q) = %v, want ok=%v", tc.kind, err, tc.ok)
		}
	}
}

func TestF5bRestoredReviewFlaggedAt(t *testing.T) {
	t.Parallel()
	now := time.Date(2027, 1, 7, 9, 0, 0, 0, time.UTC)
	older := time.Date(2027, 1, 5, 9, 0, 0, 0, time.UTC)
	if got := restoredReviewFlaggedAt(restorationObligation{}, "", now); got != nil {
		t.Fatalf("cleared flag timestamp = %v, want nil", got)
	}
	if got := restoredReviewFlaggedAt(restorationObligation{
		reviewFlag: ReviewFlagFinalPeriodMismatch, reviewFlaggedAt: &older,
	}, ReviewFlagFinalPeriodMismatch, now); got != older {
		t.Fatalf("preserved flag timestamp = %v, want %v", got, older)
	}
	if got := restoredReviewFlaggedAt(restorationObligation{
		reviewFlag: "old",
	}, ReviewFlagFinalPeriodMismatch, now); got != now {
		t.Fatalf("new flag timestamp = %v, want %v", got, now)
	}
}
