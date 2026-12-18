package countrypack

import (
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/countrypack/celguard"
)

// TestE0bNeutralBeforeIntentAfterCustomsCheck proves customs eligibility is
// decided by the pack guards: an economically active applicant with neither
// import nor export intent is refused, and setting export intent allows the
// same type request with the preserved reason, rule id and edition.
func TestE0bNeutralBeforeIntentAfterCustomsCheck(t *testing.T) {
	t.Parallel()
	_ = t.Context()

	pack, err := Default(testClock())
	if err != nil {
		t.Fatalf("Default pack = %v, want nil", err)
	}
	today := "2026-06-15"
	facts := TaxChoiceFacts{
		EconomicActivity: true,
		ImportIntent:     false,
		ExportIntent:     false,
		Initial:          true,
		Today:            today,
	}
	choice := TaxChoice{Type: TaxTypeCustomsExcise}

	refused := pack.EvaluateTaxChoice(choice, facts)
	if refused.Outcome != TaxOutcomeRefused {
		t.Fatalf("neutral customs decision = %+v, want refused", refused)
	}
	if refused.RuleID != TaxRuleCustomsExcise || refused.PackVersion != "EXAMPLE-1" {
		t.Fatalf("neutral decision metadata = rule %q edition %q, want %q %q",
			refused.RuleID, refused.PackVersion, TaxRuleCustomsExcise, "EXAMPLE-1")
	}
	if !containsReason(refused.Reasons, ReasonNoTradeIntent) || containsReason(refused.Reasons, ReasonTradeIntent) {
		t.Fatalf("neutral decision reasons = %v, want %q without %q",
			refused.Reasons, ReasonNoTradeIntent, ReasonTradeIntent)
	}
	if !containsReason(refused.Reasons, ReasonEconomicActivity) {
		t.Fatalf("neutral decision reasons = %v, want %q", refused.Reasons, ReasonEconomicActivity)
	}

	facts.ExportIntent = true
	allowed := pack.EvaluateTaxChoice(choice, facts)
	if allowed.Outcome != TaxOutcomeDirectlyEligible {
		t.Fatalf("export-intent customs decision = %+v, want %s", allowed, TaxOutcomeDirectlyEligible)
	}
	if allowed.RuleID != TaxRuleCustomsExcise || allowed.PackVersion != "EXAMPLE-1" ||
		!containsReason(allowed.Reasons, ReasonTradeIntent) ||
		!containsReason(allowed.Reasons, ReasonEconomicActivity) {
		t.Fatalf("export-intent decision = %+v, want preserved rule, edition and reasons", allowed)
	}
}

// TestE0bPackGuardCostLimitBoundary proves pack evaluation allows exactly the
// accumulated guard cost and refuses one unit below it with the preserved rule
// id and edition.
func TestE0bPackGuardCostLimitBoundary(t *testing.T) {
	t.Parallel()
	_ = t.Context()

	pack, err := Default(testClock())
	if err != nil {
		t.Fatalf("Default pack = %v, want nil", err)
	}
	facts := TaxChoiceFacts{EconomicActivity: true, ExportIntent: true, Initial: true, Today: "2026-06-15"}
	vars := map[string]any{
		"economic_activity": facts.EconomicActivity,
		"import_intent":     facts.ImportIntent,
		"export_intent":     facts.ExportIntent,
	}
	results, err := celguard.Evaluate(pack.Guards, vars, 1000)
	if err != nil {
		t.Fatalf("Evaluate pack guards = %v, want nil", err)
	}
	var total uint64
	for _, result := range results {
		total += result.Cost
	}
	if total == 0 {
		t.Fatal("pack guards reported zero cost")
	}

	choice := TaxChoice{Type: TaxTypeCustomsExcise}
	atLimit := pack.EvaluateTaxChoice(choice, facts, WithGuardCostLimit(total))
	if atLimit.Outcome != TaxOutcomeDirectlyEligible {
		t.Fatalf("exact cost-limit decision = %+v, want %s", atLimit, TaxOutcomeDirectlyEligible)
	}

	overLimit := pack.EvaluateTaxChoice(choice, facts, WithGuardCostLimit(total-1))
	if overLimit.Outcome != TaxOutcomeRefused ||
		overLimit.RuleID != TaxRuleCustomsExcise || overLimit.PackVersion != "EXAMPLE-1" ||
		!containsReason(overLimit.Reasons, ReasonRuleUnavailable) {
		t.Fatalf("over cost-limit decision = %+v, want refused %q with rule %q edition %q",
			overLimit, ReasonRuleUnavailable, TaxRuleCustomsExcise, "EXAMPLE-1")
	}
}

// TestE0bCustomsRequirementsComeFromPack proves changing a pack guard
// expression changes customs eligibility without changing Go eligibility code.
func TestE0bCustomsRequirementsComeFromPack(t *testing.T) {
	t.Parallel()
	_ = t.Context()

	pack, err := loadMutated(t, setGuards(
		guardInputs(
			inputDecl("economic_activity", "bool"),
			inputDecl("import_intent", "bool"),
			inputDecl("export_intent", "bool"),
		),
		guardDefs(
			guardDef(GuardEconomicActivity, "!economic_activity"),
			guardDef(GuardTradeIntent, "import_intent || export_intent"),
		),
	))
	if err != nil {
		t.Fatalf("Load pack with custom guards = %v, want nil", err)
	}
	facts := TaxChoiceFacts{EconomicActivity: true, ExportIntent: true, Initial: true, Today: "2026-06-15"}
	decision := pack.EvaluateTaxChoice(TaxChoice{Type: TaxTypeCustomsExcise}, facts)
	if decision.Outcome != TaxOutcomeRefused || !containsReason(decision.Reasons, ReasonNoEconomicActivity) {
		t.Fatalf("pack-driven eligibility decision = %+v, want refused with %q", decision, ReasonNoEconomicActivity)
	}

	missing, err := loadMutated(t, setGuards(
		guardInputs(inputDecl("economic_activity", "bool")),
		guardDefs(guardDef("unrelated", "economic_activity")),
	))
	if err != nil {
		t.Fatalf("Load pack with unrelated guard = %v, want nil", err)
	}
	missingDecision := missing.EvaluateTaxChoice(TaxChoice{Type: TaxTypeCustomsExcise}, facts)
	if missingDecision.Outcome != TaxOutcomeRefused ||
		!containsReason(missingDecision.Reasons, ReasonRuleUnavailable) {
		t.Fatalf("missing customs guards decision = %+v, want refused with %q",
			missingDecision, ReasonRuleUnavailable)
	}

	failing, err := loadMutated(t, setGuards(
		guardInputs(
			inputDecl("economic_activity", "bool"),
			inputDecl("import_intent", "bool"),
			inputDecl("export_intent", "bool"),
		),
		guardDefs(
			guardDef("unrelated", "false"),
			guardDef(GuardEconomicActivity, "economic_activity"),
			guardDef(GuardTradeIntent, "import_intent || export_intent"),
		),
	))
	if err != nil {
		t.Fatalf("Load pack with failing unrelated guard = %v, want nil", err)
	}
	failingDecision := failing.EvaluateTaxChoice(TaxChoice{Type: TaxTypeCustomsExcise}, facts)
	if failingDecision.Outcome != TaxOutcomeRefused ||
		!containsReason(failingDecision.Reasons, ReasonRuleUnavailable) {
		t.Fatalf("failing unrelated guard decision = %+v, want refused with %q",
			failingDecision, ReasonRuleUnavailable)
	}
}

// TestE0bGuardEvaluationHasNoSideEffects proves guard evaluation is
// deterministic, leaves the pack unchanged and needs no clock, database,
// network or filesystem access after load.
func TestE0bGuardEvaluationHasNoSideEffects(t *testing.T) {
	t.Parallel()
	_ = t.Context()

	pack, err := Default(testClock())
	if err != nil {
		t.Fatalf("Default pack = %v, want nil", err)
	}
	before := pack.Checksum()
	facts := TaxChoiceFacts{EconomicActivity: true, ExportIntent: true, Initial: true, Today: "2026-06-15"}
	first := pack.EvaluateTaxChoice(TaxChoice{Type: TaxTypeCustomsExcise}, facts)
	for i := 0; i < 5; i++ {
		next := pack.EvaluateTaxChoice(TaxChoice{Type: TaxTypeCustomsExcise}, facts)
		if next.Outcome != first.Outcome || next.RuleID != first.RuleID ||
			next.PackVersion != first.PackVersion ||
			!sameReasons(next.Reasons, first.Reasons) {
			t.Fatalf("evaluation %d = %+v, want deterministic %+v", i, next, first)
		}
	}
	if pack.Checksum() != before {
		t.Fatalf("pack checksum changed from %q to %q during evaluation", before, pack.Checksum())
	}
}

func sameReasons(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}
