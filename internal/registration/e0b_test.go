package registration

import (
	"encoding/json"
	"net/http"
	"os"
	"strings"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
)

func loadExpensiveGuardsPack(t *testing.T) *countrypack.Pack {
	t.Helper()
	data, err := os.ReadFile("../countrypack/packs/republic-of-example.json")
	if err != nil {
		t.Fatalf("read reference pack: %v", err)
	}
	var raw map[string]any
	if err := json.Unmarshal(data, &raw); err != nil {
		t.Fatalf("decode reference pack: %v", err)
	}
	guards, ok := raw["guards"].([]any)
	if !ok {
		t.Fatal("reference pack guards are missing")
	}
	expensive := strings.Repeat("export_intent && ", 20) + "export_intent"
	for _, entry := range guards {
		guard, isObject := entry.(map[string]any)
		if !isObject {
			continue
		}
		if guard["name"] == countrypack.GuardTradeIntent {
			guard["expression"] = expensive
		}
	}
	mutated, err := json.Marshal(raw)
	if err != nil {
		t.Fatalf("encode mutated pack: %v", err)
	}
	pack, err := countrypack.Load(mutated, clock.NewFixedClock(fixedInstant))
	if err != nil {
		t.Fatalf("load mutated pack: %v", err)
	}
	return pack
}

// TestE0bCostLimitOverrun proves a type request whose guard exceeds the test
// budget of 10 units stops evaluation, records the refusal with the preserved
// reason, rule id and edition, and persists no request row.
func TestE0bCostLimitOverrun(t *testing.T) {
	t.Parallel()
	_ = t.Context()

	const budget uint64 = 10
	pack := loadExpensiveGuardsPack(t)
	s := newTestServerWithPack(t, pack, WithGuardCostLimit(budget))
	app := approveBusiness(t, s, "000000201", "Olive", "Oscar", "500000.00", []any{})

	// Without the limit the same guard would allow the customs request.
	facts := countrypack.TaxChoiceFacts{
		EconomicActivity: true, ExportIntent: true, Initial: false, Today: fixedInstant.Format("2006-01-02"),
	}
	generous := pack.EvaluateTaxChoice(
		countrypack.TaxChoice{Type: countrypack.TaxTypeCustomsExcise},
		facts, countrypack.WithGuardCostLimit(1000),
	)
	if generous.Outcome != countrypack.TaxOutcomeDirectlyEligible {
		t.Fatalf("generous budget decision = %+v, want %s", generous, countrypack.TaxOutcomeDirectlyEligible)
	}
	limited := pack.EvaluateTaxChoice(
		countrypack.TaxChoice{Type: countrypack.TaxTypeCustomsExcise},
		facts, countrypack.WithGuardCostLimit(budget),
	)
	if limited.Outcome != countrypack.TaxOutcomeRefused ||
		limited.RuleID != countrypack.TaxRuleCustomsExcise ||
		limited.PackVersion != "EXAMPLE-1" ||
		!containsText(limited.Reasons, countrypack.ReasonRuleUnavailable) {
		t.Fatalf("limited decision = %+v, want refused %q rule %q edition %q",
			limited, countrypack.ReasonRuleUnavailable, countrypack.TaxRuleCustomsExcise, "EXAMPLE-1")
	}

	rec := s.request(t, tokenOwner, http.MethodPost, laterTaxTypesPath(app.Taxpayer.TIN),
		requestTaxTypesBody(t, []any{map[string]any{"type": "customs_excise"}}), "")
	assertStatus(t, rec, http.StatusUnprocessableEntity)
	problem := decodeProblem(t, rec)
	if issue, ok := findIssue(problem.Errors, "/selections/0"); !ok || issue.Reason != "refused" ||
		!strings.Contains(issue.Detail, countrypack.ReasonRuleUnavailable) {
		t.Fatalf("cost-limit refusal issues = %+v, want preserved reason %q", problem.Errors, countrypack.ReasonRuleUnavailable)
	}
	if got := scalarInt(t, s.store,
		`SELECT count(*) FROM audit_record WHERE action = 'refusal' AND outcome = 'failed' AND actor = 'principal-owner' AND target = $1 AND target_kind = 'party' AND reason = 'validation_failed'`,
		app.Party); got != 1 {
		t.Fatalf("cost-limit refusal audit rows = %d, want 1", got)
	}
	if got := scalarInt(t, s.store, `SELECT count(*) FROM type_registration WHERE taxpayer = $1`, app.TaxpayerRef); got != 0 {
		t.Fatalf("persisted type registration rows = %d, want 0", got)
	}
	if got := scalarInt(t, s.store, `SELECT count(*) FROM type_registration WHERE taxpayer = $1 AND type = 'customs_excise'`, app.TaxpayerRef); got != 0 {
		t.Fatalf("persisted customs request rows = %d, want 0", got)
	}
}

func containsText(values []string, want string) bool {
	for _, value := range values {
		if value == want {
			return true
		}
	}
	return false
}
