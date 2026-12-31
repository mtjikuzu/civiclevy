package payments

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/paymentcontract"
)

func TestSenderFamilyPureHelpers(t *testing.T) {
	t.Parallel()
	for _, family := range paymentcontract.SenderFamilies() {
		if !FamilyKnown(family) {
			t.Errorf("known family %q reported unknown", family)
		}
	}
	for _, family := range []string{"", "payments", "REFUND", "other"} {
		if FamilyKnown(family) {
			t.Errorf("unknown family %q reported known", family)
		}
	}
	for _, tc := range []struct {
		family, kind string
		want         bool
	}{
		{"refund", "refund", false},
		{"refund", "plan", false},
		{"plan", "plan", false},
		{"plan", "refund", false},
		{"clearing", "problem", true},
		{"clearing", "refund", false},
		{"clearing", "plan", false},
		{"tourist_refund", "plan", false},
		{"other", "refund", false},
	} {
		if got := workInFlightBelongsToFamily(tc.family, tc.kind); got != tc.want {
			t.Errorf("belongs(%q, %q) = %t, want %t", tc.family, tc.kind, got, tc.want)
		}
	}
	items := []WorkInFlightItem{
		{Source: Source, Kind: "refund", Reference: "REF-2"},
		{Source: Source, Kind: "plan", Reference: "PLAN-1"},
		{Source: Source, Kind: "problem", Reference: "PROB-2"},
		{Source: Source, Kind: "problem", Reference: "PROB-1"},
	}
	if refunds := workInFlightForFamily(items, "refund"); len(refunds) != 0 {
		t.Fatalf("refund work = %+v, want none", refunds)
	}
	if plans := workInFlightForFamily(items, "plan"); len(plans) != 0 {
		t.Fatalf("plan work = %+v, want none", plans)
	}
	clearing := workInFlightForFamily(items, "clearing")
	if len(clearing) != 2 || workInFlightDetail(clearing) != "Work in flight: PROB-1, PROB-2." {
		t.Fatalf("clearing work = %+v", clearing)
	}
}

func TestSenderFamilyRecordViews(t *testing.T) {
	t.Parallel()
	switched := time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC)
	record := senderFamilyRecord{Family: "refund", State: SenderFamilyStateReal, SwitchedAt: &switched, Revision: 2}
	view := record.view()
	if view.Family != "refund" || view.State != SenderFamilyStateReal || view.Revision != 2 ||
		view.SwitchedAt == nil || !view.SwitchedAt.Equal(switched) {
		t.Fatalf("family view = %+v", view)
	}
	*view.SwitchedAt = switched.Add(time.Hour)
	if !record.SwitchedAt.Equal(switched) {
		t.Fatal("family view aliased the stored switched instant")
	}
	empty := senderFamilyRecord{Family: "plan", State: SenderFamilyStateSimulated, Revision: 1}.view()
	if empty.SwitchedAt != nil {
		t.Fatalf("simulated view has switched_at = %v", empty.SwitchedAt)
	}
	adoption := senderFamilyAdoptionRecord{
		Family: "refund", Reference: "REF-1", AdoptedAt: switched, AdoptedBy: "principal-1", Revision: 1,
	}.view()
	if adoption.Family != "refund" || adoption.Reference != "REF-1" || adoption.Revision != 1 ||
		!adoption.AdoptedAt.Equal(switched) {
		t.Fatalf("adoption view = %+v", adoption)
	}
	if senderFamilyState(view) != SenderFamilyStateReal {
		t.Fatal("family history state did not read the view state")
	}
	if senderFamilyState(nil) != "" || senderFamilyState("other") != "" {
		t.Fatal("non-family history value produced a state")
	}
}

func TestSenderFamilyValidationError(t *testing.T) {
	t.Parallel()
	if newSenderFamilyValidationError() != nil {
		t.Fatal("empty validation error should be nil")
	}
	var validation *senderFamilyValidationError
	if !errors.As(newSenderFamilyValidationError(api.FieldError{
		Pointer: "/reference", Reason: "required", Detail: "required",
	}), &validation) || validation.Error() != "sender family validation failed" || len(validation.issues) != 1 {
		t.Fatalf("validation error = %v", validation)
	}
}

func TestSenderFamilyUnavailableService(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	var nilService *SenderFamilyService
	if _, err := nilService.List(ctx); !errors.Is(err, domain.ErrUnavailable) {
		t.Fatalf("nil service list = %v", err)
	}
	if _, err := nilService.Takeover(ctx, auth.Principal{}, "req", "refund"); !errors.Is(err, domain.ErrUnavailable) {
		t.Fatalf("nil service takeover = %v", err)
	}
	if _, err := nilService.Adopt(ctx, auth.Principal{}, "req", "refund",
		SenderFamilyAdoptionRequest{Reference: "REF-1"}); !errors.Is(err, domain.ErrUnavailable) {
		t.Fatalf("nil service adopt = %v", err)
	}
	now := time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC)
	c := clock.NewFixedClock(now)
	noLedger := NewSenderFamilyService(SenderFamilyDeps{Store: &Store{}, Clock: c})
	if _, err := noLedger.List(ctx); !errors.Is(err, domain.ErrUnavailable) {
		t.Fatalf("list without ledger = %v", err)
	}
	if _, err := noLedger.Takeover(ctx, auth.Principal{}, "req", "refund"); !errors.Is(err, domain.ErrUnavailable) {
		t.Fatalf("takeover without ledger = %v", err)
	}
	if _, err := noLedger.Adopt(ctx, auth.Principal{}, "req", "refund",
		SenderFamilyAdoptionRequest{Reference: " "}); err == nil || !strings.Contains(err.Error(), "validation") {
		t.Fatalf("blank reference = %v", err)
	}
	if service := NewSenderFamilyService(SenderFamilyDeps{Clock: c}); service.writer == nil {
		t.Fatal("service did not build a writer from its clock")
	}
}
