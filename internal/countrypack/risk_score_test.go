package countrypack

import "testing"

func TestE14bEntryRules(t *testing.T) {
	t.Parallel()
	pack, err := Load(validPackBytes(t), testClock())
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name         string
		facts        EntryFacts
		total        int
		tier, factor string
	}{
		{"one debtor", EntryFacts{MaxLiquidatedDebtors: 1}, 0, "LOW", ""},
		{"repeat", EntryFacts{MaxLiquidatedDebtors: 2}, 40, "MEDIUM", repeatDirector},
		{"disqualified", EntryFacts{Disqualified: true}, 70, "HIGH", disqualifiedDirector},
		{"address only", EntryFacts{SharedAddress: true}, 10, "LOW", sharedAddress},
		{"account only", EntryFacts{SharedBank: true}, 30, "MEDIUM", sharedBank},
		{"before birthday", EntryFacts{YoungestBirthDate: "2005-04-02"}, 30, "MEDIUM", youngOwner},
		{"birthday", EntryFacts{YoungestBirthDate: "2005-04-01"}, 0, "LOW", ""},
		{"future birth", EntryFacts{YoungestBirthDate: "2027-04-01"}, 0, "LOW", ""},
		{"flagged", EntryFacts{HighRiskOwner: true}, 40, "MEDIUM", flaggedOwner},
		{"day 89", EntryFacts{VAT: true, Sector: "4690", RiskFacts: RiskFacts{IncorporationDate: "2026-01-02"}}, 30, "MEDIUM", rapidEntry},
		{"day 90", EntryFacts{VAT: true, Sector: "4690", RiskFacts: RiskFacts{IncorporationDate: "2026-01-01"}}, 0, "LOW", ""},
		{"outside sector", EntryFacts{VAT: true, Sector: "0111", RiskFacts: RiskFacts{IncorporationDate: "2026-03-01"}}, 0, "LOW", ""},
		{"no VAT", EntryFacts{Sector: "4690", RiskFacts: RiskFacts{IncorporationDate: "2026-03-01"}}, 0, "LOW", ""},
		{"future entry", EntryFacts{VAT: true, Sector: "4690", RiskFacts: RiskFacts{IncorporationDate: "2026-04-02"}}, 0, "LOW", ""},
		{"trade and ownership", EntryFacts{HighRiskOwner: true, RiskFacts: RiskFacts{ImportIntent: true, ExpectedRefund: pack.Risk.RefundFlagThreshold}}, 70, "HIGH", ReasonNewImporterExpectedRefund},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			tc.facts.AssessedOn = "2026-04-01"
			got := pack.ScoreEntry(tc.facts)
			if got.Total != tc.total || got.Tier != tc.tier {
				t.Fatalf("score %+v, want %d %s", got, tc.total, tc.tier)
			}
			if tc.factor != "" && got.Contributions[0].Factor != tc.factor {
				t.Fatalf("missing %s in %+v", tc.factor, got)
			}
		})
	}
}

func TestE14bRejectInvalidScoring(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		field string
		value any
	}{
		{"medium", 0}, {"high", 30}, {"high", 9999}, {"repeatDebtors", 1}, {"youngUnder", 0}, {"entryDays", -1},
		{"refundSectors", []string{}}, {"refundSectors", []string{"unknown"}}, {"refundSectors", []string{"4690", "4690"}}, {"weights", map[string]int{}},
	} {
		t.Run(tc.field, func(t *testing.T) {
			t.Parallel()
			_, err := loadMutated(t, func(m map[string]any) { obj(obj(m, "risk"), "scoring")[tc.field] = tc.value })
			if err == nil {
				t.Fatal("invalid scoring accepted")
			}
		})
	}
}
