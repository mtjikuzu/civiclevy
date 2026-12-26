package countrypack

import "testing"

func TestStartPoliciesValidatedAtLoad(t *testing.T) {
	t.Parallel()
	if _, err := loadMutated(t, func(m map[string]any) { set(obj(m, "taxes"), "fiscalYearEnd", "02-30") }); err == nil {
		t.Fatal("accepted invalid year end")
	}
	for _, tc := range []struct {
		key   string
		value any
		index int
	}{
		{"vatStartMonths", 0, 1}, {"vatStartMonths", 3, 1}, {"vatStartMonths", 1, 0},
		{"incomeStart", "unknown", 0}, {"incomeStart", "commencement", 1}, {"startAlignment", "weekday", 0}, {"startHorizonDays", 0, 0}, {"backdateDays", -1, 0},
	} {
		_, err := loadMutated(t, func(m map[string]any) {
			set(arr(obj(m, "taxes"), "types")[tc.index].(map[string]any), tc.key, tc.value)
		})
		if err == nil {
			t.Errorf("accepted %s=%v", tc.key, tc.value)
		}
	}
}

func TestStartBoundariesAndBackdateAuthority(t *testing.T) {
	t.Parallel()
	pack, err := loadMutated(t, func(m map[string]any) {
		tax := arr(obj(m, "taxes"), "types")[1].(map[string]any)
		tax["backdateDays"] = 30
		tax["startAlignment"] = "first_of_month"
		tax["startHorizonDays"] = 31
	})
	if err != nil {
		t.Fatal(err)
	}
	facts := TaxChoiceFacts{Today: "2026-12-01", Resident: true, EconomicActivity: true, AnnualTurnover: "500000.00"}
	for _, tc := range []struct {
		day, want string
		override  bool
	}{
		{"2026-11-01", "", false}, {"2026-10-01", ReasonBackdatedStart, false}, {"2026-10-01", "", true}, {"2026-11-03", ReasonStartNotAligned, true}, {"2027-01-01", "", false}, {"2027-02-01", ReasonBeyondStartHorizon, true},
	} {
		var opts []EvalOption
		if tc.override {
			opts = append(opts, WithBackdateAuthority())
		}
		d := pack.EvaluateTaxChoice(TaxChoice{Type: TaxTypeVAT, RequestedStart: tc.day}, facts, opts...)
		if tc.want == "" && d.Outcome != TaxOutcomeDirectlyEligible || tc.want != "" && !containsReason(d.Reasons, tc.want) {
			t.Fatal(tc, d)
		}
	}
	tax, _ := pack.TaxDefinition(TaxTypeVAT)
	if tax.AlignedStart("2026-12-31") != "2027-01-01" || tax.AlignedStart(facts.Today) != facts.Today {
		t.Fatal("incorrect aligned default")
	}
	if got := tax.ApprovalStart("2026-11-01", facts.Today, "2026-12-02"); got != "2026-11-01" {
		t.Fatal(got)
	}
}

func TestE13tGSTUsesVATCalendarAtApproval(t *testing.T) {
	t.Parallel()
	pack, err := loadMutated(t, func(m map[string]any) {
		setOff := obj(obj(m, "accounting"), "setOff")
		setOff["accountOrder"] = append(arr(setOff, "accountOrder"), "gst")
		taxes := obj(m, "taxes")
		taxes["types"] = append(arr(taxes, "types"), map[string]any{
			"code": "gst", "label": "GST", "eligibility": "vat", "vatStartMonths": 2,
			"prerequisites": []string{}, "companions": []string{}, "independentMoves": []string{},
		})
	})
	if err != nil {
		t.Fatal(err)
	}
	tax, ok := pack.TaxDefinition("gst")
	if !ok {
		t.Fatal("missing GST")
	}
	for _, tc := range []struct{ start, approved, want string }{
		{"2027-01-01", "2026-12-31", "2027-02-01"},
		{"2027-01-01", "2026-12-01", "2027-02-01"},
		{"2027-03-01", "2026-12-31", "2027-03-01"},
	} {
		if got := tax.ApprovalStart(tc.start, "2026-11-30", tc.approved); got != tc.want {
			t.Error(tc, got)
		}
	}
}
