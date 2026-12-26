package paymentcontract

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/domain"
)

func TestInstructionFixturesAtPackScale(t *testing.T) {
	t.Parallel()
	for action, def := range Instructions() {
		data, err := os.ReadFile(filepath.Join("..", "..", "api", "testdata", "payments", action+".json"))
		if err != nil {
			t.Fatal(err)
		}
		in := def.New()
		if err := json.Unmarshal(data, in); err != nil {
			t.Fatal(err)
		}
		if *in.Marker() != domain.VersionOne(def.Schema) || in.Subject() == "" || !Valid(in) {
			t.Errorf("invalid fixture for %s", action)
		}
		if issues := Normalise(in, 2); len(issues) != 0 {
			t.Errorf("%s: %v", action, issues)
		}
	}
}

func TestPlanWireChecksPrecedeBusinessRules(t *testing.T) {
	t.Parallel()
	p := &PlanActivated{
		PlanReference: "PLAN-1", AccountReference: "ACC-1",
		CoveredLiabilities: []LiabilityAmount{{LiabilityReference: "LIA-1", Amount: "12"}},
		Instalments:        []Instalment{{Number: 1, DueDate: "2027-02-28", Capital: "10", Interest: "0"}},
	}
	// Balancing the schedule belongs to the posting handler.
	if !Valid(p) || len(Normalise(p, 0)) != 0 || p.Instalments[0].Interest != "0" {
		t.Fatalf("valid wire values rejected: %+v", p)
	}
	p.CoveredLiabilities[0].LiabilityReference = " "
	p.CoveredLiabilities[0].Amount = "0"
	p.Instalments[0] = Instalment{DueDate: "2027-02-29", Capital: "0.001", Interest: "-1"}
	const invalidAmount = "amount_scale_invalid"
	want := []Issue{
		{"/covered_liabilities/0/liability_reference", "required"},
		{"/covered_liabilities/0/amount", invalidAmount},
		{"/instalments/0/number", "positive_required"},
		{"/instalments/0/due_date", "date_invalid"},
		{"/instalments/0/capital", invalidAmount},
		{"/instalments/0/interest", invalidAmount},
	}
	if got := Normalise(p, 2); Valid(p) || !slices.Equal(got, want) {
		t.Fatalf("invalid schedule: got %v, want %v", got, want)
	}
}
