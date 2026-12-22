package countrypack

import (
	"encoding/json"
	"errors"
	"slices"
	"testing"
)

func TestVATReplayUnavailableWithoutMatchingEdition(t *testing.T) {
	t.Parallel()
	p, err := loadDatedVAT(t, nil)
	if err != nil {
		t.Fatal(err)
	}
	archive, err := json.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	var records VATRecords
	facts := TaxChoiceFacts{Resident: true, EconomicActivity: true, AnnualTurnover: "20", Today: "2026-07-01", SkipStart: true}
	p.EvaluateTaxChoice(TaxChoice{Type: TaxTypeVAT}, facts, WithEvaluationDay("2026-06-30"), records.Capture)
	if len(records) != 1 {
		t.Fatalf("captured %d decisions", len(records))
	}
	original := records[0]
	if original.RowID != "early" || original.Outcome != TaxOutcomeDirectlyEligible {
		t.Fatal(original)
	}
	for _, tc := range []struct {
		name          string
		data          []byte
		checksum, row string
		available     bool
	}{
		{"missing", nil, p.Checksum(), "early", false},
		{"corrupt", []byte("{"), p.Checksum(), "early", false},
		{"checksum mismatch", archive, "wrong", "early", false},
		{"row mismatch", archive, p.Checksum(), "late", false},
		{"original evaluation day", archive, p.Checksum(), "early", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			record := original
			record.RowID = tc.row
			got, err := record.Replay(tc.data, tc.checksum)
			if tc.available {
				if err != nil || got.Outcome != original.Outcome {
					t.Fatalf("got %+v, %v", got, err)
				}
			} else if !errors.Is(err, ErrReplayUnavailable) || got.Outcome != "" {
				t.Fatalf("unexpected fallback %+v, %v", got, err)
			}
		})
	}
}

func TestVATBasisCapturesOnlyCoveredBatchChoices(t *testing.T) {
	t.Parallel()
	p, err := loadDatedVAT(t, nil)
	if err != nil {
		t.Fatal(err)
	}
	choices := []TaxChoice{{Type: TaxTypeIncome}, {Type: TaxTypeVAT}}
	for _, step := range []struct{ day, row string }{
		{"0001-01-01", ""},
		{"2026-06-30", "early"},
		{"2026-07-01", "late"},
	} {
		var records VATRecords
		facts := TaxChoiceFacts{Today: step.day, Resident: true, EconomicActivity: true, AnnualTurnover: "20", SkipStart: true}
		decisions := p.EvaluateTaxChoices(choices, facts, records.Capture)
		if step.row == "" {
			if len(records) != 0 || !slices.Contains(decisions[1].Reasons, ReasonMissingPolicy) {
				t.Fatalf("outside coverage: %+v", decisions)
			}
			continue
		}
		if len(records) != 1 || records[0].RowID != step.row || !slices.Contains(records[0].AvailableTypes, TaxTypeIncome) {
			t.Fatalf("%s basis: %+v", step.day, records)
		}
	}
}
