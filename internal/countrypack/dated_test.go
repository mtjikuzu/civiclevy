package countrypack

import (
	"encoding/json"
	"errors"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/clock"
)

func loadDatedVAT(t *testing.T, change func(map[string]any, map[string]any)) (*Pack, error) {
	t.Helper()
	return loadMutated(t, func(m map[string]any) {
		vat := obj(obj(m, "taxes"), "vat")
		delete(vat, "voluntaryFrom")
		delete(vat, "directFrom")
		first := map[string]any{"id": "early", "from": m["validFrom"], "until": "2026-07-01", "value": map[string]any{"voluntaryFrom": "10", "directFrom": "20"}}
		last := map[string]any{"id": "late", "from": "2026-07-01", "value": map[string]any{"voluntaryFrom": "30", "directFrom": "40"}}
		vat["thresholds"] = []any{last, first}
		if change != nil {
			change(first, last)
		}
	})
}

func TestDatedVATUsesEvaluationDayOnReplay(t *testing.T) {
	t.Parallel()
	p, err := loadDatedVAT(t, nil)
	if err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	replay, err := Load(data, clock.NewFixedClock(testClock().Now().AddDate(0, 2, 0)))
	if err != nil {
		t.Fatal(err)
	}
	if replay.Checksum() != p.Checksum() {
		t.Fatal("pack changed on reload")
	}
	for _, tc := range []struct{ day, turnover, want string }{
		{"2026-06-30", "10", TaxOutcomeVoluntaryOnly},
		{"2026-06-30", "20", TaxOutcomeDirectlyEligible},
		{"2026-07-01", "20", TaxOutcomeRefused},
		{"2026-07-01", "30", TaxOutcomeVoluntaryOnly},
		{"2026-07-01", "40", TaxOutcomeDirectlyEligible},
	} {
		facts := TaxChoiceFacts{Today: tc.day, Resident: true, EconomicActivity: true, AnnualTurnover: tc.turnover}
		for _, pack := range []*Pack{p, replay} {
			d := pack.EvaluateTaxChoice(TaxChoice{Type: TaxTypeVAT, RequestedStart: "2026-07-01"}, facts)
			if d.Outcome != tc.want {
				t.Errorf("%+v got %+v", tc, d)
			}
		}
	}
}

func TestDatedVATRejectsInvalidCoverageAtLoad(t *testing.T) {
	t.Parallel()
	for name, change := range map[string]func(map[string]any, map[string]any){
		"duplicate":         func(a, b map[string]any) { b["id"] = a["id"] },
		"blank":             func(a, _ map[string]any) { a["id"] = " " },
		"overlap":           func(_, b map[string]any) { b["from"] = "2026-06-30" },
		"gap":               func(_, b map[string]any) { b["from"] = "2026-07-02" },
		"leading gap":       func(a, _ map[string]any) { a["from"] = "2026-01-02" },
		"final day missing": func(_, b map[string]any) { b["until"] = "2035-12-31" },
		"empty interval":    func(a, _ map[string]any) { a["until"] = a["from"] },
		"invalid day":       func(_, b map[string]any) { b["from"] = "2026-06-31" },
		"invalid end":       func(_, b map[string]any) { b["until"] = "bad" },
		"unordered amounts": func(a, _ map[string]any) { obj(a, "value")["directFrom"] = "10" },
		"excess precision":  func(_, b map[string]any) { obj(b, "value")["directFrom"] = "40.001" },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if _, err := loadDatedVAT(t, change); err == nil {
				t.Fatal("loaded invalid VAT policy")
			}
		})
	}
}

func TestVATMissingPolicyOutsideEdition(t *testing.T) {
	t.Parallel()
	p, err := Default(testClock())
	if err != nil {
		t.Fatal(err)
	}
	rows := p.vatRows()
	for _, day := range []string{p.ValidFrom, p.ValidUntil} {
		row, err := rows.Lookup(p, day)
		if err != nil || row.ID != p.Taxes.VAT.Edition || row.Value.DirectFrom != p.Taxes.VAT.DirectFrom || row.Value.VoluntaryFrom != p.Taxes.VAT.VoluntaryFrom {
			t.Fatalf("legacy row on %s = %+v, %v", day, row, err)
		}
	}
	for _, day := range []string{"2025-12-31", "2036-01-01", "2026-02-30", ""} {
		if _, err := rows.Lookup(p, day); !errors.Is(err, ErrMissingPolicy) {
			t.Errorf("%q: %v", day, err)
		}
		facts := TaxChoiceFacts{Today: day, Resident: true, EconomicActivity: true, AnnualTurnover: p.Taxes.VAT.DirectFrom, SkipStart: true}
		d := p.EvaluateTaxChoice(TaxChoice{Type: TaxTypeVAT}, facts)
		if d.Outcome != TaxOutcomeRefused || !containsReason(d.Reasons, ReasonMissingPolicy) {
			t.Errorf("%q: %+v", day, d)
		}
	}
}

func TestDatedVATChecksumAndAmbiguousInput(t *testing.T) {
	t.Parallel()
	p, err := loadDatedVAT(t, nil)
	if err != nil {
		t.Fatal(err)
	}
	checksum := p.Checksum()
	p.Taxes.VAT.Thresholds[0].Value.DirectFrom = "41"
	if p.Checksum() == checksum {
		t.Fatal("dated threshold value omitted from checksum")
	}
	_, err = loadMutated(t, func(m map[string]any) {
		obj(obj(m, "taxes"), "vat")["thresholds"] = p.Taxes.VAT.Thresholds
	})
	if err == nil {
		t.Fatal("accepted dated and legacy thresholds together")
	}
}

func TestVATBackdatedActivationUsesDecisionDay(t *testing.T) {
	t.Parallel()
	p, err := loadDatedVAT(t, nil)
	if err != nil {
		t.Fatal(err)
	}
	facts := TaxChoiceFacts{Today: "2026-06-30", Resident: true, EconomicActivity: true, AnnualTurnover: "20", SkipStart: true}
	d := p.EvaluateTaxChoice(TaxChoice{Type: TaxTypeVAT, RequestedStart: facts.Today}, facts, WithEvaluationDay("2026-07-01"))
	if d.Outcome != TaxOutcomeRefused || !containsReason(d.Reasons, ReasonTurnoverBelowVoluntary) || d.RequestedStart != facts.Today {
		t.Fatalf("backdated VAT decision = %+v", d)
	}
}
