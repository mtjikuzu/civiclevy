package filing_test

import (
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/filing"
	"github.com/mtjikuzu/civiclevy/internal/filing/formula"
)

func f4hPayeFormula(t *testing.T) (*countrypack.Pack, formula.Definition, formula.Policy) {
	t.Helper()
	pack := f1fReferencePack(t)
	def, ok := pack.ReturnDefinition("paye_monthly", "2026-12-01")
	if !ok {
		t.Fatal("reference pack has no paye_monthly definition")
	}
	policy := formula.Policy{
		Currency: pack.Currency, Scale: pack.FractionalDigits, Rounding: pack.Rounding,
		TINValid: pack.TINRule().ValidTIN,
	}
	return pack, filing.FormulaDefinition(def), policy
}

type f4hPayeCase struct {
	name, remuneration, withheld string
	reason, tier, pointer        string
}

func TestF4hReferencePayeMonthlyComputesWithheldAndValidates(t *testing.T) {
	t.Parallel()
	pack, def, policy := f4hPayeFormula(t)
	cases := []f4hPayeCase{
		{name: "matching withheld passes with no warnings",
			remuneration: "120000.00", withheld: "12000.00"},
		{name: "wrong withheld is blocking total_mismatch",
			remuneration: "120000.00", withheld: "12000.01",
			reason: "total_mismatch", tier: formula.TierBlocking,
			pointer: "/fields/total_paye_declared"},
		{name: "negative withheld is refused",
			remuneration: "120000.00", withheld: "-1.00",
			reason: "negative_not_allowed", tier: formula.TierBlocking,
			pointer: "/fields/total_paye_declared"},
		{name: "negative remuneration is refused",
			remuneration: "-100.00", withheld: "-10.00",
			reason: "remuneration_negative", tier: formula.TierBlocking,
			pointer: "/fields/total_remuneration"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f4hAssertPayeCase(t, pack, def, policy, tc)
		})
	}
}

func f4hAssertPayeCase(t *testing.T, pack *countrypack.Pack,
	def formula.Definition, policy formula.Policy, tc f4hPayeCase,
) {
	t.Helper()
	issues := f4hEvaluatePaye(t, pack, def, policy, tc.remuneration, tc.withheld)
	if tc.reason == "" {
		if len(issues) != 0 {
			t.Fatalf("issues = %+v, want none", issues)
		}
		return
	}
	f4hAssertPayeIssue(t, issues, tc.reason, tc.tier, tc.pointer)
}

func f4hEvaluatePaye(t *testing.T, pack *countrypack.Pack,
	def formula.Definition, policy formula.Policy, remuneration, withheld string,
) []formula.Issue {
	t.Helper()
	inputs := map[string]any{
		"total_remuneration":  vatMoney(t, pack, remuneration),
		"total_paye_declared": vatMoney(t, pack, withheld),
	}
	computed, err := formula.Evaluate(def, inputs, "2026-12-01", policy)
	if err != nil {
		t.Fatalf("Evaluate: %v", err)
	}
	remunerationMinor := inputs["total_remuneration"].(domain.Money).MinorUnits()
	f1gAssertComputedMinor(t, computed, "total_paye_declared", remunerationMinor/10)
	issues, err := formula.Validate(def, inputs, computed, nil, policy)
	if err != nil {
		t.Fatalf("Validate: %v", err)
	}
	return issues
}

func f4hAssertPayeIssue(t *testing.T, issues []formula.Issue,
	reason, tier, pointer string,
) {
	t.Helper()
	for _, issue := range issues {
		if issue.Reason == reason && issue.Tier == tier &&
			issue.Pointer == pointer && issue.Detail != "" {
			return
		}
	}
	t.Fatalf("issues = %+v, want %s %s at %s with detail", issues, tier, reason, pointer)
}

func TestF4hDerivesMonthlyPayrollObligationsWithPackDueDate(t *testing.T) {
	t.Parallel()
	pack := f1dReferencePack(t)
	view := f1dActiveView()
	view.RegistrationReference = "typereg-paye"
	view.TaxType = "paye"
	view.Frequency = "monthly"
	view.EffectiveStart = "2026-07-01"

	got, err := filing.DeriveObligations(view, pack, "2026-07-01")
	if err != nil {
		t.Fatalf("DeriveObligations: %v", err)
	}
	if len(got) != 12 {
		t.Fatalf("payroll obligations = %d, want 12", len(got))
	}
	wantStatutory := []string{
		"2026-08-15", "2026-09-15", "2026-10-15", "2026-11-15",
		"2026-12-15", "2027-01-15", "2027-02-15", "2027-03-15",
		"2027-04-15", "2027-05-15", "2027-06-15", "2027-07-15",
	}
	wantEffective := []string{
		"2026-08-17", "2026-09-15", "2026-10-15", "2026-11-16",
		"2026-12-15", "2027-01-15", "2027-02-15", "2027-03-15",
		"2027-04-15", "2027-05-17", "2027-06-15", "2027-07-15",
	}
	for i, obligation := range got {
		wantStart := time.Date(2026, time.July+time.Month(i), 1, 0, 0, 0, 0, time.UTC).Format(time.DateOnly)
		wantEnd := time.Date(2026, time.August+time.Month(i), 1, 0, 0, 0, 0, time.UTC).Format(time.DateOnly)
		if obligation.ReturnType != "paye_monthly" ||
			obligation.RegistrationReference != "typereg-paye" ||
			obligation.PeriodStart != wantStart || obligation.PeriodEnd != wantEnd ||
			obligation.OpensOn != wantEnd ||
			obligation.StatutoryDueDate != wantStatutory[i] ||
			obligation.EffectiveDueDate != wantEffective[i] ||
			obligation.State != filing.ObligationScheduled ||
			obligation.Reference != filing.ObligationReference("typereg-paye", "paye_monthly", wantStart) {
			t.Fatalf("payroll obligation %d = %+v, want paye_monthly %s..%s statutory %s effective %s",
				i, obligation, wantStart, wantEnd, wantStatutory[i], wantEffective[i])
		}
	}
}

func TestF4hServesPayeMonthlyDefinitionAndSubmitsDeclaredWithheld(t *testing.T) {
	t.Parallel()
	pack := f1fReferencePack(t)
	handler, st := f1iHandler(t)
	insertFilingView(t, st, "typereg-paye", "000000001", "principal-owner", "A", "paye")
	insertFilingObligation(t, st, f1eObligation{
		ref: "ob-paye", registration: "typereg-paye", returnType: "paye_monthly",
		periodStart: "2026-12-01", opensOn: "2027-01-01",
		statutory: "2027-01-15", effective: "2027-01-15", state: "open",
	})

	f4hAssertServedPayeDefinition(t, pack)
	opened := f1iOpenReturn(t, handler, "ob-paye")
	if opened.ReturnType != "paye_monthly" || opened.DefinitionVersion != 1 {
		t.Fatalf("opened paye return = %+v", opened)
	}
	f4hAssertSubmittedPayeReturn(t, handler, opened.Reference)
}

func f4hAssertServedPayeDefinition(t *testing.T, pack *countrypack.Pack) {
	t.Helper()
	defRec := f1fRequest(t, filing.NewHandler(pack, f1fClock()), http.MethodGet,
		filing.ReturnDefinitionsPath+"/paye_monthly?date=2026-12-01")
	if defRec.Code != http.StatusOK {
		t.Fatalf("served paye definition status = %d; body=%s", defRec.Code, defRec.Body.String())
	}
	var def filing.ReturnDefinition
	if err := json.Unmarshal(defRec.Body.Bytes(), &def); err != nil {
		t.Fatalf("decode paye definition: %v; body=%s", err, defRec.Body.String())
	}
	if def.ReturnType != "paye_monthly" || def.Version != 1 || def.TaxDueField != "total_paye_declared" ||
		len(def.Fields) != 2 {
		t.Fatalf("served paye definition = %+v", def)
	}
}

func f4hAssertSubmittedPayeReturn(t *testing.T, handler http.Handler, ref string) {
	t.Helper()
	f1iDecodeReturn(t, f1iRequest(t, handler, f1eOwner1(), http.MethodPut,
		f1iDraftPath(ref), `{"revision":1,"fields":{`+
			`"total_remuneration":"120000.00","total_paye_declared":"12000.00"},`+
			`"schedules":{"paye_emp_list":[{`+
			`"employee_tin":"000000012","gross_remuneration":"120000.00",`+
			`"pension_deduction":"0.00","paye_withheld":"12000.00"}]}}`),
		http.StatusOK)
	clean := f1jDecodeValidation(t, f1iRequest(t, handler, f1eOwner1(), http.MethodPost,
		f1jValidationPath(ref), "{}"))
	if len(clean.Issues) != 0 || len(clean.Warnings) != 0 {
		t.Fatalf("paye validation = %+v, want clean", clean)
	}
	f1jAssertComputed(t, clean.Computed, map[string]string{"total_paye_declared": "12000.00"})
	view := f1lDecodeVersion(t, f1lSubmit(t, handler, f1eOwner1(), ref, `{}`, "f4h-paye"),
		http.StatusCreated)
	if view.DefinitionCode != "paye_monthly" || view.DefinitionVersion != 1 ||
		view.State != filing.ReturnStateSubmitted ||
		string(view.Content.Fields["total_paye_declared"]) != `"12000.00"` {
		t.Fatalf("submitted paye version = %+v", view)
	}
}
