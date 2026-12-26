package accounting

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/accounting/acctest"
	"github.com/mtjikuzu/civiclevy/internal/auth"
)

const (
	budgetURL   = "/api/v1/revenue-budgets"
	annualDraft = `{"fiscal_year":2026,"lines":[
        {"month":"2025-04","ledger_account":"4100","tax_type":"vat","office":"A","amount":"12.34"},
        {"month":"2026-03","ledger_account":"4110","tax_type":"income_tax","office":"B","amount":"0.01"}]}`
	staleBudget   = "budget_version_stale"
	annualTotal   = "12.35"
	secondSigner  = "budget-checker"
	invalidBudget = "invalid"
)

func budgetSetup(t *testing.T) requestFixture {
	t.Helper()
	store := accountStore(t)
	if err := store.ApplyRuntimeGrants(t.Context()); err != nil {
		t.Fatal(err)
	}
	fixtures := acctest.New(t)
	if err := LoadChart(t.Context(), store, fixtures.Pack.Accounting.Chart); err != nil {
		t.Fatal(err)
	}
	handler, err := NewRequests(store, fixtures.Pack, fixtures.Clock).OfficerHandler()
	if err != nil {
		t.Fatal(err)
	}
	return requestFixture{handler: handler, maker: checker("budget-maker", officer), other: checker("budget-reader", officer)}
}

func (f requestFixture) draftBudget(t *testing.T, body string) string {
	t.Helper()
	response := f.call(t, f.maker, budgetURL, body, 200, "")
	var d Request
	if err := json.Unmarshal([]byte(response), &d); err != nil || d.Kind != "revenue_budget" || d.State != draftState || d.Reference == "" || d.Amount != annualTotal {
		t.Fatalf("budget draft = %s, %v", response, err)
	}
	return d.Reference
}

func TestRevenueBudgetApprovalHistoryAndStaleRevisions(t *testing.T) {
	t.Parallel()
	f := budgetSetup(t)
	first := f.draftBudget(t, annualDraft)
	signer := checker(firstSigner, supervisorRole)
	submit := func(ref string) {
		t.Helper()
		f.call(t, f.maker, RequestsPath+ref+submitPath, revOne, 200, "")
	}
	submit(first)
	f.call(t, signer, RequestsPath+first+decisionPath, approveTwo, 200, "")
	f.checkBudget(t, first, 1, "current")
	revision := `{"replaces_version":1,` + strings.Replace(annualDraft[1:], "2025-04", "2025-05", 1)
	second := f.draftBudget(t, revision)
	competing := f.draftBudget(t, revision)
	submit(second)
	submit(competing)
	f.call(t, checker(secondSigner, supervisorRole), RequestsPath+second+decisionPath, approveTwo, 200, "")
	f.checkBudget(t, second, 2, "current")
	f.checkBudget(t, first, 1, "superseded")
	f.call(t, signer, RequestsPath+competing+decisionPath, approveTwo, 409, staleBudget)
	f.assertRequest(t, f.maker, RequestsPath+competing, pendingReview, 2, annualTotal)
	stale := f.draftBudget(t, revision)
	f.call(t, f.maker, RequestsPath+stale+submitPath, revOne, 409, staleBudget)
	f.checkBudget(t, second, 2, "current")
	outside := f.other
	outside.Office, outside.Offices = "B", []auth.Office{"B"}
	f.call(t, outside, budgetURL+"/"+second, "", 404, "")
}

func (f requestFixture) checkBudget(t *testing.T, ref string, version int, state string) {
	t.Helper()
	body := f.call(t, f.other, budgetURL+"/"+ref, "", 200, "")
	var got struct {
		State     string
		Version   int
		Replaces  int `json:"replaces_version"`
		Lines     []struct{ Amount, Month, Office string }
		Approvals []struct{ Actor, Level string }
	}
	if err := json.Unmarshal([]byte(body), &got); err != nil || got.State != state || got.Version != version || got.Replaces != version-1 {
		t.Fatalf("budget %s = %s, %v", ref, body, err)
	}
	month, signer := "2025-04", firstSigner
	if version == 2 {
		month, signer = "2025-05", secondSigner
	}
	if len(got.Lines) != 2 || got.Lines[0].Amount != "12.34" || got.Lines[0].Month != month || got.Lines[1].Month != "2026-03" || got.Lines[1].Office != "B" {
		t.Fatal(body)
	}
	if len(got.Approvals) != 1 || got.Approvals[0].Actor != signer || got.Approvals[0].Level != supervisorRole {
		t.Fatal(body)
	}
}

func TestRevenueBudgetValidatesOnSubmission(t *testing.T) {
	t.Parallel()
	f := budgetSetup(t)
	for _, tc := range []struct{ from, to, field, reason string }{
		{"4100", "5100", "ledger_account", "account_not_revenue"},
		{"2025-04", "2025-03", "month", "month_outside_year"},
		{"vat", "unknown", "tax_type", invalidBudget},
		{`"A"`, `"unknown"`, "office", invalidBudget},
	} {
		draft := f.draftBudget(t, strings.Replace(annualDraft, tc.from, tc.to, 1))
		body := f.call(t, f.maker, RequestsPath+draft+submitPath, revOne, 422, tc.reason)
		if !strings.Contains(body, `"/lines/0/`+tc.field+`"`) {
			t.Fatal(body)
		}
	}
}

func TestRevenueBudgetDraftAccessEditsAndReplay(t *testing.T) {
	t.Parallel()
	f := budgetSetup(t)
	f.call(t, f.maker, budgetURL, `{"unknown":1}`, 400, "")
	f.call(t, f.maker, budgetURL, revOne, 422, invalidBudget)
	f.call(t, checker(firstSigner, supervisorRole), budgetURL, annualDraft, 403, "role_missing")
	for _, amount := range []string{"-1.00", "92233720368547758.07"} {
		f.call(t, f.maker, budgetURL, strings.Replace(annualDraft, "12.34", amount, 1), 422, invalidBudget)
	}
	f.key = "draft-budget"
	ref := f.draftBudget(t, annualDraft)
	if replay := f.draftBudget(t, annualDraft); replay != ref {
		t.Fatal("replay created a new proposal")
	}
	outside := f.maker
	outside.Office, outside.Offices = "B", []auth.Office{"B"}
	f.call(t, outside, budgetURL, annualDraft, 403, "")
	f.key = ""
	edit := `{"request_reference":"` + ref + `","revision":1,` + annualDraft[1:]
	f.call(t, f.other, budgetURL, edit, 404, "")
	f.call(t, f.maker, budgetURL, edit, 200, "")
	f.call(t, f.maker, budgetURL, edit, 409, "revision_conflict")
	f.call(t, f.maker, RequestsPath+ref+submitPath, revTwo, 200, "")
	f.call(t, f.maker, budgetURL+"/"+ref, "", 404, "")
	f.call(t, checker(firstSigner, supervisorRole), RequestsPath+ref+decisionPath, approveThree, 200, "")
	otherOffice := f
	otherOffice.maker = outside
	foreignRef := otherOffice.draftBudget(t, annualDraft)
	f.call(t, outside, RequestsPath+foreignRef+submitPath, revOne, 404, "")
}

func isBudgetIssue(err error) bool {
	issues, ok := errors.AsType[requestIssues](err)
	return ok && issues[0].Reason == invalidBudget
}

func TestRevenueBudgetRejectsInvalidHeaderAndDuplicateDimensions(t *testing.T) {
	t.Parallel()
	f := acctest.New(t)
	var b budgetDraft
	if err := json.Unmarshal([]byte(annualDraft), &b); err != nil {
		t.Fatal(err)
	}
	revenue := map[string]bool{"4100": true}
	b.Lines[1] = b.Lines[0]
	b.Lines[1].Amount = "0.00"
	if err := b.validate(f.Pack, revenue); !isBudgetIssue(err) {
		t.Fatalf("duplicate dimensions: %v", err)
	}
	if err := (budgetDraft{}).validate(f.Pack, revenue); !isBudgetIssue(err) {
		t.Fatalf("empty budget: %v", err)
	}
	delete(f.Pack.Accounting.Approvals, budgetKind)
	if _, err := NewRequests(nil, f.Pack, f.Clock).OfficerHandler(); err == nil {
		t.Fatal("missing budget approval schedule accepted")
	}
}
