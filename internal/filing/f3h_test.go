package filing_test

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/filing"
	"github.com/mtjikuzu/civiclevy/internal/filing/calendar"
	"github.com/mtjikuzu/civiclevy/internal/filing/formula"
)

func f3hIncomeFormula(t *testing.T) (*countrypack.Pack, formula.Definition, formula.Policy) {
	t.Helper()
	pack := f1fReferencePack(t)
	def, ok := pack.ReturnDefinition("income_annual", "2026-12-01")
	if !ok {
		t.Fatal("reference pack has no income_annual definition")
	}
	policy := formula.Policy{Currency: pack.Currency, Scale: pack.FractionalDigits, Rounding: pack.Rounding}
	return pack, filing.FormulaDefinition(def), policy
}

func TestF3hReferenceIncomeAnnualComputesBracketTaxAndValidation(t *testing.T) {
	t.Parallel()
	pack, def, policy := f3hIncomeFormula(t)
	computed, err := formula.Evaluate(def, map[string]any{
		"box_01_taxable_income": f1gReferenceMoney(t, pack, "200000.00"),
	}, "2026-12-01", policy)
	if err != nil {
		t.Fatalf("Evaluate: %v", err)
	}
	f1gAssertComputedMinor(t, computed, "box_02_tax_due", 3300000)

	assertIncomeIssues := func(t *testing.T, income, declared string, want ...formula.Issue) {
		t.Helper()
		var incomeMoney domain.Money
		if income == "-0.01" {
			var err error
			incomeMoney, err = domain.NewMoney(pack.Currency, pack.FractionalDigits, -1)
			if err != nil {
				t.Fatalf("negative income money: %v", err)
			}
		} else {
			incomeMoney = f1gReferenceMoney(t, pack, income)
		}
		declaredMoney := f1gReferenceMoney(t, pack, declared)
		inputs := map[string]any{
			"box_01_taxable_income": incomeMoney,
			"box_02_tax_due":        declaredMoney,
		}
		gotComputed, err := formula.Evaluate(def, inputs, "2026-12-01", policy)
		if err != nil {
			t.Fatalf("Evaluate validation case: %v", err)
		}
		issues, err := formula.Validate(def, inputs, gotComputed, nil, policy)
		if err != nil {
			t.Fatalf("Validate: %v", err)
		}
		if len(issues) != len(want) {
			t.Fatalf("issues = %+v, want %+v", issues, want)
		}
		for i := range want {
			if issues[i].Reason != want[i].Reason || issues[i].Tier != want[i].Tier ||
				issues[i].Pointer != want[i].Pointer {
				t.Fatalf("issue %d = %+v, want %+v", i, issues[i], want[i])
			}
		}
	}
	t.Run("matching declared tax passes", func(t *testing.T) {
		t.Parallel()
		assertIncomeIssues(t, "200000.00", "33000.00")
	})
	t.Run("wrong declared tax is blocking", func(t *testing.T) {
		t.Parallel()
		assertIncomeIssues(t, "200000.00", "33000.01", formula.Issue{
			Reason: "tax_due_mismatch", Tier: formula.TierBlocking, Pointer: "/fields/box_02_tax_due",
		})
	})
	t.Run("negative taxable income is blocking", func(t *testing.T) {
		t.Parallel()
		assertIncomeIssues(t, "-0.01", "0.00", formula.Issue{
			Reason: "taxable_income_negative", Tier: formula.TierBlocking, Pointer: "/fields/box_01_taxable_income",
		})
	})
}

func TestF3hIncomeAnnualPeriodsFollowViewFiscalYearEndAndDueRule(t *testing.T) {
	t.Parallel()
	pack := f1fReferencePack(t)
	returnType, ok := pack.ReturnType("income_annual")
	if !ok {
		t.Fatal("reference pack has no income_annual return type")
	}
	view := filing.RegistrationView{
		RegistrationReference: "typereg-income",
		TaxType:               "income_tax",
		Frequency:             "annual",
		FiscalYearEnd:         "03-31",
		EffectiveStart:        "2026-04-01",
		State:                 "active",
		ViewState:             filing.ViewReady,
	}
	periods, err := calendar.Periods(calendar.Schedule{
		Frequency:      view.Frequency,
		YearEnd:        view.FiscalYearEnd,
		EffectiveStart: view.EffectiveStart,
		Through:        "2028-03-31",
	})
	if err != nil {
		t.Fatalf("Periods: %v", err)
	}
	wantPeriods := []calendar.Period{
		{Start: "2026-04-01", End: "2027-04-01"},
		{Start: "2027-04-01", End: "2028-04-01"},
	}
	if len(periods) != len(wantPeriods) {
		t.Fatalf("periods = %+v, want %+v", periods, wantPeriods)
	}
	for i, want := range wantPeriods {
		if periods[i] != want {
			t.Fatalf("period %d = %+v, want %+v", i, periods[i], want)
		}
	}
	wantDue := []calendar.DueDates{
		{OpensOn: "2027-04-01", StatutoryDueDate: "2027-09-30", EffectiveDueDate: "2027-09-30"},
		{OpensOn: "2028-04-01", StatutoryDueDate: "2028-09-30", EffectiveDueDate: "2028-10-02"},
	}
	for i, period := range periods {
		due, err := calendar.ComputeDueDates(period, returnType, pack.Calendar)
		if err != nil {
			t.Fatalf("ComputeDueDates(%+v): %v", period, err)
		}
		if due != wantDue[i] {
			t.Fatalf("due dates for %+v = %+v, want %+v", period, due, wantDue[i])
		}
	}
}

func TestF3hServesIncomeAnnualDefinitionWithBracketTables(t *testing.T) {
	t.Parallel()
	handler := filing.NewHandler(f1fReferencePack(t), f1fClock())
	rec := f1fRequest(t, handler, http.MethodGet, filing.ReturnDefinitionsPath+"/income_annual?date=2026-12-01")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d; body=%s", rec.Code, rec.Body.String())
	}
	var def filing.ReturnDefinition
	if err := json.Unmarshal(rec.Body.Bytes(), &def); err != nil {
		t.Fatalf("decode definition: %v; body=%s", err, rec.Body.String())
	}
	if def.ReturnType != "income_annual" || def.Version != 1 || def.TaxDueField != "box_02_tax_due" ||
		len(def.Fields) != 2 || len(def.RateTables) != 0 {
		t.Fatalf("served income definition = %+v", def)
	}
	table, ok := def.BracketTables["income"]
	if !ok || len(table.Rows) != 1 || table.Rows[0].From != "2026-01-01" {
		t.Fatalf("bracket tables = %+v", def.BracketTables)
	}
	wantBands := []filing.ReturnBracketBand{
		{UpTo: "50000.00", Rate: "0"},
		{UpTo: "150000.00", Rate: "18"},
		{Rate: "30"},
	}
	gotBands := table.Rows[0].Bands
	if len(gotBands) != len(wantBands) {
		t.Fatalf("served bands = %+v, want %+v", gotBands, wantBands)
	}
	for i := range wantBands {
		if gotBands[i] != wantBands[i] {
			t.Fatalf("served band %d = %+v, want %+v", i, gotBands[i], wantBands[i])
		}
	}
}
