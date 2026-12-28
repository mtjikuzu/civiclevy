package filing

import (
	"context"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/testpack"
)

var f3iInternalInstant = time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)

func f3iInternalPack(t *testing.T) *countrypack.Pack {
	t.Helper()
	pack, err := testpack.Default(clock.NewFixedClock(f3iInternalInstant))
	if err != nil {
		t.Fatalf("load pack: %v", err)
	}
	return pack
}

func TestF3iYearEndTransitionRejectsInvalidInputs(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name                          string
		start, oldEnd, newEnd, anchor string
	}{
		{"bad effective start", "bad", "12-31", "03-31", "2026-12-15"},
		{"bad old end", "2026-01-01", "bad", "03-31", "2026-12-15"},
		{"bad new end", "2026-01-01", "12-31", "bad", "2026-12-15"},
		{"bad anchor", "2026-01-01", "12-31", "03-31", "bad"},
	}
	for _, tc := range cases {
		if _, err := yearEndTransitionFor(tc.start, tc.oldEnd, tc.newEnd, tc.anchor); err == nil {
			t.Fatalf("%s = nil error, want error", tc.name)
		}
	}
	if months := transitionalMonths("2026-01-01", "2026-01-01"); months != 1 {
		t.Fatalf("same-day transitional months = %d, want 1", months)
	}
}

func TestF3iYearEndTransitionRejectsInvalidCalendarInput(t *testing.T) {
	t.Parallel()
	if _, err := oldFiscalYearStart("2026-01-01", "bad", "2026-12-15"); err == nil {
		t.Fatal("oldFiscalYearStart bad year end = nil error")
	}
	if _, err := oldFiscalYearStart("bad", "12-31", "2026-12-15"); err == nil {
		t.Fatal("oldFiscalYearStart bad start = nil error")
	}
	if _, err := newYearEndExclusive("bad", "2026-12-15", "2026-01-01"); err == nil {
		t.Fatal("newYearEndExclusive bad year end = nil error")
	}
	if _, err := newYearEndExclusive("03-31", "bad", "2026-01-01"); err == nil {
		t.Fatal("newYearEndExclusive bad anchor = nil error")
	}
	if got, err := oldFiscalYearStart("2026-01-01", "12-31", "2025-12-01"); err != nil {
		t.Fatalf("oldFiscalYearStart before effective start: %v", err)
	} else if got != "2026-01-01" {
		t.Fatalf("oldFiscalYearStart before start = %q", got)
	}
	if got, err := newYearEndExclusive("03-31", "2025-12-01", "2026-01-01"); err != nil {
		t.Fatalf("newYearEndExclusive before start: %v", err)
	} else if got != "2026-04-01" {
		t.Fatalf("newYearEndExclusive before start = %q", got)
	}
}

func TestF3iYearEndPlanHelpersSkipIneligibleViews(t *testing.T) {
	t.Parallel()
	pack := f3iInternalPack(t)
	base := RegistrationView{
		RegistrationReference: "typereg-income", TaxType: "income_tax", Frequency: "annual",
		FiscalYearEnd: "12-31", EffectiveStart: "2026-01-01", ViewState: ViewReady,
	}
	payload := inboxPayload{PreviousYearEnd: "12-31", NewYearEnd: "03-31"}
	cases := []struct {
		name string
		view RegistrationView
	}{
		{"stale view", func() RegistrationView { v := base; v.ViewState = ViewStale; return v }()},
		{"non-income view", func() RegistrationView { v := base; v.TaxType = "vat"; return v }()},
		{"missing return type", func() RegistrationView { v := base; v.Frequency = "quarterly"; return v }()},
	}
	for _, tc := range cases {
		if _, relevant, err := yearEndPlanFor(pack, tc.view, payload, "2026-12-15"); err != nil || relevant {
			t.Fatalf("%s = relevant %v err %v, want skipped", tc.name, relevant, err)
		}
	}
	if _, relevant, err := yearEndPlanFor(pack, base, inboxPayload{
		PreviousYearEnd: "12-31", NewYearEnd: "12-31",
	}, "2026-12-15"); err != nil || relevant {
		t.Fatalf("unchanged year end = relevant %v err %v, want skipped", relevant, err)
	}
	if isIncomeView(nil, base) || !isIncomeView(pack, base) {
		t.Fatal("isIncomeView pack checks are wrong")
	}
}

func TestF3iYearEndPlanFallbacksAndErrors(t *testing.T) {
	t.Parallel()
	pack := f3iInternalPack(t)
	base := RegistrationView{
		RegistrationReference: "typereg-income", TaxType: "income_tax", Frequency: "annual",
		FiscalYearEnd: "12-31", EffectiveStart: "2026-01-01", ViewState: ViewReady,
	}
	payload := inboxPayload{PreviousYearEnd: "12-31", NewYearEnd: "03-31"}
	fallback := base
	fallback.FiscalYearEnd = "03-31"
	if _, relevant, err := yearEndPlanFor(pack, fallback, inboxPayload{
		PreviousYearEnd: "bad", NewYearEnd: "06-30",
	}, "2026-12-15"); err != nil || !relevant {
		t.Fatalf("fallback year end plan = relevant %v err %v, want relevant", relevant, err)
	}
	packFallback := base
	packFallback.FiscalYearEnd = ""
	if _, relevant, err := yearEndPlanFor(pack, packFallback, inboxPayload{
		PreviousYearEnd: "", NewYearEnd: "06-30",
	}, "2026-12-15"); err != nil || !relevant {
		t.Fatalf("pack fallback year end plan = relevant %v err %v, want relevant", relevant, err)
	}
	badStart := base
	badStart.EffectiveStart = "bad"
	if _, _, err := yearEndPlanFor(pack, badStart, payload, "2026-12-15"); err == nil {
		t.Fatal("year end plan with invalid start = nil error, want error")
	}
}

func TestF3iYearEndApplyRefusesMissingPackAndUnknownReturnType(t *testing.T) {
	t.Parallel()
	projector := &ViewProjector{clock: clock.NewFixedClock(f3iInternalInstant)}
	if err := projector.applyYearEnd(context.Background(), nil, Event{}, inboxPayload{}); err == nil {
		t.Fatal("applyYearEnd without pack = nil error, want error")
	}
	badPack := &countrypack.Pack{}
	if _, err := projector.yearEndAnchor(Event{}, inboxPayload{}, f3iInternalInstant); err == nil {
		t.Fatal("yearEndAnchor without pack timezone = nil error, want error")
	}
	projector.pack = badPack
	if _, err := projector.yearEndAnchor(Event{}, inboxPayload{}, f3iInternalInstant); err == nil {
		t.Fatal("yearEndAnchor with empty timezone = nil error, want error")
	}
	pack := f3iInternalPack(t)
	plan := yearEndPlan{
		View: RegistrationView{
			RegistrationReference: "typereg-income", TaxType: "income_tax",
			Frequency: "annual", EffectiveStart: "2026-01-01",
		},
		ReturnType: "missing",
		Transition: yearEndTransition{Start: "2026-01-01", End: "2027-04-01", Months: 15},
	}
	if err := applyYearEndPlan(context.Background(), nil, pack, Event{},
		inboxPayload{}, f3iInternalInstant, plan); err == nil {
		t.Fatal("applyYearEndPlan with unknown return type = nil error, want error")
	}
}

func TestF3iYearEndAnchorAndEmptyViewLookup(t *testing.T) {
	t.Parallel()
	pack := f3iInternalPack(t)
	projector := &ViewProjector{pack: pack, clock: clock.NewFixedClock(f3iInternalInstant)}
	if day, err := projector.yearEndAnchor(Event{Time: f3iInternalInstant},
		inboxPayload{}, f3iInternalInstant); err != nil || day != "2026-12-15" {
		t.Fatalf("anchor from event time = %q, %v", day, err)
	}
	if day, err := projector.yearEndAnchor(Event{}, inboxPayload{},
		f3iInternalInstant); err != nil || day != "2026-12-15" {
		t.Fatalf("anchor from clock = %q, %v", day, err)
	}
	badPack := *pack
	badPack.Timezone = ""
	bad := &ViewProjector{pack: &badPack, clock: clock.NewFixedClock(f3iInternalInstant)}
	if err := bad.applyYearEnd(context.Background(), nil, Event{Time: f3iInternalInstant},
		inboxPayload{}); err == nil {
		t.Fatal("applyYearEnd with invalid pack timezone = nil error")
	}
	views, err := yearEndViews(context.Background(), nil, inboxPayload{})
	if err != nil || views != nil {
		t.Fatalf("yearEndViews without taxpayer = %v, %v", views, err)
	}
	badView := RegistrationView{
		RegistrationReference: "typereg-income", TaxType: "income_tax", Frequency: "annual",
		FiscalYearEnd: "12-31", EffectiveStart: "bad", ViewState: ViewReady,
	}
	if _, err := yearEndPlans(pack, []RegistrationView{badView},
		inboxPayload{PreviousYearEnd: "12-31", NewYearEnd: "03-31"}, "2026-12-15"); err == nil {
		t.Fatal("yearEndPlans with invalid view start = nil error")
	}
}

func TestF3iNormalYearEndObligationsRefusalsAndFutureStart(t *testing.T) {
	t.Parallel()
	pack := f3iInternalPack(t)
	returnType, found := pack.ReturnType("income_annual")
	if !found {
		t.Fatal("pack has no income_annual return type")
	}
	plan := yearEndPlan{
		View: RegistrationView{
			RegistrationReference: "typereg-income", TaxType: "income_tax",
			Frequency: "annual", EffectiveStart: "2026-01-01",
		},
		ReturnType: "income_annual", NewEnd: "03-31",
	}
	badPack := *pack
	badPack.Timezone = ""
	if _, err := normalYearEndObligations(&badPack, plan, returnType, "2027-04-01",
		f3iInternalInstant); err == nil {
		t.Fatal("normalYearEndObligations invalid timezone = nil error")
	}
	if got, err := normalYearEndObligations(pack, plan, returnType, "2099-01-01",
		f3iInternalInstant); err != nil || len(got) != 0 {
		t.Fatalf("future normal years = %d, %v; want none", len(got), err)
	}
	badFrequency := plan
	badFrequency.View.Frequency = "bad"
	if _, err := normalYearEndObligations(pack, badFrequency, returnType, "2027-04-01",
		f3iInternalInstant); err == nil {
		t.Fatal("normalYearEndObligations invalid frequency = nil error")
	}
}
