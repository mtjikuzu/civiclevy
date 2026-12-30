package risk

import (
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/testpack"
)

const (
	testAssessedOn     = "2026-06-15"
	testTwoMonthsAgo   = "2026-04-15"
	testStructuringOnA = "2026-06-08"
	testStructuringOnB = "2026-06-12"
	testFutureOn       = "2027-01-01"
	testBadDate        = "not-a-date"
	testTierTwo        = "tier_2"
)

func testClock() clock.Clock {
	return clock.NewFixedClock(time.Date(2026, time.June, 15, 12, 0, 0, 0, time.UTC))
}

func referenceConfig(t *testing.T) Config {
	t.Helper()
	pack, err := testpack.Default(testClock())
	if err != nil {
		t.Fatalf("testpack.Default: %v", err)
	}
	cfg, err := FromPack(pack)
	if err != nil {
		t.Fatalf("FromPack: %v", err)
	}
	return cfg
}

func baseConfig() Config {
	share, _ := parseRatioLimit("0.50")
	multiple, _ := parseRatioLimit("2.00")
	return Config{
		AmberThreshold:          40,
		RedThreshold:            70,
		NewRegistrationMonths:   6,
		StructuringDays:         30,
		StructuringBandMinor:    1_000_000,
		PayoutAccountChangeDays: 30,
		TurnoverShare:           share,
		InputVatMultiple:        multiple,
		Rules:                   map[string]Rule{},
	}
}

func minorPointer(value int64) *int64 { return &value }

func ratioFacts(refund, turnover, input, output int64) Facts {
	return Facts{
		RefundMinor: refund,
		Return: &ReturnFacts{
			DeclaredTurnoverMinor: minorPointer(turnover),
			InputVATMinor:         minorPointer(input),
			OutputVATMinor:        minorPointer(output),
		},
	}
}

func ruleResult(t *testing.T, got Result, kind string) RuleResult {
	t.Helper()
	for _, rule := range got.Rules {
		if rule.Kind == kind {
			return rule
		}
	}
	t.Fatalf("result has no rule %q: %+v", kind, got.Rules)
	return RuleResult{}
}

func assertFiredRule(t *testing.T, got Result, kind string, weight int, minimumLane string) {
	t.Helper()
	rule := ruleResult(t, got, kind)
	if !rule.Fired || rule.Weight != weight || rule.MinimumLane != minimumLane {
		t.Fatalf("rule %s = %+v, want fired weight=%d minimumLane=%q",
			kind, rule, weight, minimumLane)
	}
	if rule.Fact == "" {
		t.Fatalf("rule %s has no fact", kind)
	}
}

func TestJP17FirstClaimAndNewRegistrationScore(t *testing.T) {
	t.Parallel()
	cfg := referenceConfig(t)
	got := Score(cfg, Facts{
		AssessedOn:   testAssessedOn,
		FirstClaim:   true,
		RegisteredOn: testTwoMonthsAgo,
	})
	if got.Score != 45 || got.Lane != LaneAmber {
		t.Fatalf("score = %d lane = %q, want 45 amber", got.Score, got.Lane)
	}
	assertFiredRule(t, got, RuleFirstClaim, 20, LaneAmber)
	assertFiredRule(t, got, RuleNewRegistration, 25, "")
	if len(got.Rules) != 6 {
		t.Fatalf("rules listed = %d, want the six configured rules", len(got.Rules))
	}
	ratio := ruleResult(t, got, RuleRatioOutlier)
	if ratio.Fired || ratio.Fact == "" {
		t.Fatalf("ratio outlier without return = %+v, want not fired with explanation", ratio)
	}
}

func TestJP17FirstClaimMinimumLaneLiftsScore(t *testing.T) {
	t.Parallel()
	cfg := Config{
		AmberThreshold: 40,
		RedThreshold:   70,
		Rules: map[string]Rule{
			RuleFirstClaim: {Weight: 20, MinimumLane: LaneAmber},
		},
	}
	got := Score(cfg, Facts{FirstClaim: true})
	if got.Score != 20 || got.Lane != LaneAmber {
		t.Fatalf("score = %d lane = %q, want 20 amber", got.Score, got.Lane)
	}
	assertFiredRule(t, got, RuleFirstClaim, 20, LaneAmber)
}

func TestJP31TrustedTraderTierLowersScore(t *testing.T) {
	t.Parallel()
	cfg := referenceConfig(t)
	base := Facts{
		AssessedOn:   testAssessedOn,
		FirstClaim:   true,
		RegisteredOn: testTwoMonthsAgo,
	}
	got := Score(cfg, base)
	if got.Score != 45 {
		t.Fatalf("base score = %d, want 45", got.Score)
	}
	reduced := Score(cfg, Facts{
		AssessedOn: testAssessedOn, FirstClaim: true,
		RegisteredOn: testTwoMonthsAgo, TrustedTraderTier: testTierTwo,
	})
	if reduced.Score != 25 {
		t.Fatalf("trusted trader score = %d, want 25", reduced.Score)
	}
	rule := ruleResult(t, reduced, RuleTrustedTrader)
	if !rule.Fired || rule.Weight != -20 || rule.Fact != "trusted_trader_tier="+testTierTwo {
		t.Fatalf("trusted trader rule = %+v", rule)
	}
	// A lower score keeps a fired rule's minimum lane.
	if reduced.Lane != LaneAmber {
		t.Fatalf("trusted trader lane = %q, want amber from first_claim", reduced.Lane)
	}
	for _, tier := range []string{"", "none", "unknown"} {
		plain := Score(cfg, Facts{
			AssessedOn: testAssessedOn, FirstClaim: true,
			RegisteredOn: testTwoMonthsAgo, TrustedTraderTier: tier,
		})
		if plain.Score != 45 {
			t.Fatalf("tier %q score = %d, want 45", tier, plain.Score)
		}
		if hasRule(plain, RuleTrustedTrader) {
			t.Fatalf("tier %q listed a trusted trader rule: %+v", tier, plain.Rules)
		}
	}
}

func TestFromPackHandlesMissingTrustedTraderTable(t *testing.T) {
	t.Parallel()
	pack, err := testpack.Default(testClock())
	if err != nil {
		t.Fatalf("testpack.Default: %v", err)
	}
	pack.Risk.Scoring.TrustedTrader = nil
	cfg, err := FromPack(pack)
	if err != nil || cfg.TrustedTrader != nil {
		t.Fatalf("config without trusted trader table = %+v, %v", cfg.TrustedTrader, err)
	}
}

func TestTrustedTraderReductionStopsAtZero(t *testing.T) {
	t.Parallel()
	cfg := baseConfig()
	cfg.TrustedTrader = map[string]int{testTierTwo: -20}
	got := Score(cfg, Facts{TrustedTraderTier: testTierTwo})
	if got.Score != 0 {
		t.Fatalf("score below zero = %d, want 0", got.Score)
	}
	rule := ruleResult(t, got, RuleTrustedTrader)
	if !rule.Fired || rule.Weight != -20 {
		t.Fatalf("clamped trusted trader rule = %+v", rule)
	}
	if plain := Score(baseConfig(), Facts{TrustedTraderTier: testTierTwo}); plain.Score != 0 ||
		hasRule(plain, RuleTrustedTrader) {
		t.Fatalf("config without tiers = %+v", plain)
	}
	if len(baseConfig().TrustedTrader) != 0 {
		t.Fatal("base config must not carry trusted trader tiers")
	}
}

func hasRule(got Result, kind string) bool {
	for _, rule := range got.Rules {
		if rule.Kind == kind {
			return true
		}
	}
	return false
}

func TestJP17StructuringFiresAboveBand(t *testing.T) {
	t.Parallel()
	cfg := baseConfig()
	cfg.Rules = map[string]Rule{
		RuleStructuring: {Weight: 30, MinimumLane: LaneAmber},
	}
	facts := Facts{
		AssessedOn: testAssessedOn,
		Claims: []Claim{
			{On: testStructuringOnA, AmountMinor: 400_000},
			{On: testStructuringOnB, AmountMinor: 400_000},
			{On: testAssessedOn, AmountMinor: 400_000},
		},
	}
	got := Score(cfg, facts)
	if got.Score != 30 || got.Lane != LaneAmber {
		t.Fatalf("score = %d lane = %q, want 30 amber", got.Score, got.Lane)
	}
	assertFiredRule(t, got, RuleStructuring, 30, LaneAmber)
	if got.Rules[0].Fact != "claims_in_window=3,total_minor=1200000" {
		t.Fatalf("structuring fact = %q", got.Rules[0].Fact)
	}
}

func TestJP17ScoreBoundsAndDeterminism(t *testing.T) {
	t.Parallel()
	cfg := baseConfig()
	for _, kind := range orderedRuleKinds() {
		cfg.Rules[kind] = Rule{Weight: 60}
	}
	allFired := Facts{
		AssessedOn:             testAssessedOn,
		FirstClaim:             true,
		RegisteredOn:           testTwoMonthsAgo,
		RefundMinor:            600_000,
		Return:                 ratioFacts(600_000, 1, 1, 0).Return,
		Claims:                 []Claim{{On: testAssessedOn, AmountMinor: 600_000}},
		PayoutAccountChangedOn: testAssessedOn,
		SharedPayoutAccount:    true,
	}
	cases := []struct {
		name  string
		facts Facts
	}{
		{"empty facts", Facts{}},
		{"all rules fire", allFired},
		{"malformed facts", Facts{
			AssessedOn: testBadDate, RegisteredOn: testBadDate,
			PayoutAccountChangedOn: testBadDate,
			Claims:                 []Claim{{On: testBadDate, AmountMinor: 100}},
		}},
		{"future registration and change", Facts{
			AssessedOn: testAssessedOn, RegisteredOn: testFutureOn,
			PayoutAccountChangedOn: testFutureOn,
			Claims:                 []Claim{{On: testFutureOn, AmountMinor: 100}},
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			first := Score(cfg, tc.facts)
			second := Score(cfg, tc.facts)
			if !reflect.DeepEqual(first, second) {
				t.Fatalf("same facts gave different results: %+v vs %+v", first, second)
			}
			if first.Score < 0 || first.Score > MaxScore {
				t.Fatalf("score = %d, want 0..%d", first.Score, MaxScore)
			}
			if laneRank(first.Lane) < 0 {
				t.Fatalf("lane = %q, want green, amber or red", first.Lane)
			}
		})
	}
	if got := Score(cfg, allFired); got.Score != MaxScore || got.Lane != LaneRed {
		t.Fatalf("all rules = %+v, want capped red score", got)
	}
}

func TestRulesTriggerOnFactsAndBoundaries(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name      string
		kind      string
		facts     Facts
		wantFired bool
	}{
		{"first claim", RuleFirstClaim, Facts{FirstClaim: true}, true},
		{"not first claim", RuleFirstClaim, Facts{}, false},
		{"new registration young", RuleNewRegistration, Facts{AssessedOn: testAssessedOn, RegisteredOn: testTwoMonthsAgo}, true},
		{"new registration anniversary", RuleNewRegistration, Facts{AssessedOn: testAssessedOn, RegisteredOn: "2025-12-15"}, false},
		{"new registration future", RuleNewRegistration, Facts{AssessedOn: testAssessedOn, RegisteredOn: "2026-07-01"}, false},
		{"new registration missing", RuleNewRegistration, Facts{AssessedOn: testAssessedOn}, false},
		{"new registration malformed", RuleNewRegistration, Facts{AssessedOn: testAssessedOn, RegisteredOn: testBadDate}, false},
		{"ratio outlier", RuleRatioOutlier, ratioFacts(900_000, 1_000_000, 0, 0), true},
		{"structuring above", RuleStructuring, structuringFacts([]Claim{{testStructuringOnA, 400_000}, {testStructuringOnB, 400_000}, {testAssessedOn, 400_000}}), true},
		{"structuring at band", RuleStructuring, structuringFacts([]Claim{{testStructuringOnA, 500_000}, {testStructuringOnB, 500_000}}), false},
		{"structuring window edge", RuleStructuring, structuringFacts([]Claim{{testAssessedOn, 600_000}, {"2026-05-16", 600_000}}), false},
		{"structuring future", RuleStructuring, structuringFacts([]Claim{{testAssessedOn, 600_000}, {"2026-06-16", 600_000}}), false},
		{"structuring malformed and nonpositive", RuleStructuring, structuringFacts([]Claim{{testBadDate, 600_000}, {testAssessedOn, 0}}), false},
		{"payout account changed inside", RulePayoutAccountChanged, Facts{AssessedOn: testAssessedOn, PayoutAccountChangedOn: "2026-06-01"}, true},
		{"payout account changed edge", RulePayoutAccountChanged, Facts{AssessedOn: testAssessedOn, PayoutAccountChangedOn: "2026-05-16"}, false},
		{"payout account changed future", RulePayoutAccountChanged, Facts{AssessedOn: testAssessedOn, PayoutAccountChangedOn: "2026-06-16"}, false},
		{"payout account changed missing", RulePayoutAccountChanged, Facts{AssessedOn: testAssessedOn}, false},
		{"shared payout account", RuleSharedPayoutAccount, Facts{SharedPayoutAccount: true}, true},
		{"not shared payout account", RuleSharedPayoutAccount, Facts{}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			cfg := baseConfig()
			cfg.Rules = map[string]Rule{tc.kind: {Weight: 10}}
			got := Score(cfg, tc.facts)
			if len(got.Rules) != 1 {
				t.Fatalf("rules = %+v, want one", got.Rules)
			}
			rule := got.Rules[0]
			if rule.Kind != tc.kind || rule.Fired != tc.wantFired || rule.Weight != 10 {
				t.Fatalf("rule = %+v, want kind=%s fired=%v", rule, tc.kind, tc.wantFired)
			}
			if got.Score != map[bool]int{true: 10, false: 0}[tc.wantFired] {
				t.Fatalf("score = %d for fired=%v", got.Score, tc.wantFired)
			}
		})
	}
}

func structuringFacts(claims []Claim) Facts {
	return Facts{AssessedOn: testAssessedOn, Claims: claims}
}

func TestScoreThresholdsLanesAndCanonicalOrder(t *testing.T) {
	t.Parallel()
	order := orderedRuleKinds()
	cfg := baseConfig()
	for _, kind := range order {
		cfg.Rules[kind] = Rule{Weight: 10, MinimumLane: LaneGreen}
	}
	got := Score(cfg, Facts{})
	if got.Score != 0 || got.Lane != LaneGreen || len(got.Rules) != len(order) {
		t.Fatalf("empty score = %+v", got)
	}
	for i, kind := range order {
		if got.Rules[i].Kind != kind || got.Rules[i].Fired || got.Rules[i].Weight != 10 {
			t.Fatalf("rule %d = %+v, want %s not fired", i, got.Rules[i], kind)
		}
	}
	for _, tc := range []struct {
		weight int
		lane   string
	}{
		{0, LaneGreen}, {39, LaneGreen}, {40, LaneAmber}, {69, LaneAmber}, {70, LaneRed}, {99, LaneRed},
	} {
		t.Run(tc.lane+" at weight", func(t *testing.T) {
			t.Parallel()
			thresholdCfg := baseConfig()
			thresholdCfg.Rules = map[string]Rule{RuleFirstClaim: {Weight: tc.weight}}
			scored := Score(thresholdCfg, Facts{FirstClaim: true})
			if scored.Score != tc.weight || scored.Lane != tc.lane {
				t.Fatalf("score = %d lane = %q, want %d %s", scored.Score, scored.Lane, tc.weight, tc.lane)
			}
		})
	}
}

func TestMinimumLaneLiftsWhateverTheScore(t *testing.T) {
	t.Parallel()
	cfg := baseConfig()
	cfg.Rules = map[string]Rule{
		RuleSharedPayoutAccount: {Weight: 1, MinimumLane: LaneRed},
		RuleFirstClaim:          {Weight: 90, MinimumLane: LaneGreen},
	}
	got := Score(cfg, Facts{FirstClaim: true, SharedPayoutAccount: true})
	if got.Score != 91 || got.Lane != LaneRed {
		t.Fatalf("score = %d lane = %q, want 91 red", got.Score, got.Lane)
	}
}

func TestEvaluateRuleIgnoresUnknownKind(t *testing.T) {
	t.Parallel()
	fired, fact := evaluateRule("unknown", Facts{}, Config{})
	if fired || fact != "" {
		t.Fatalf("unknown rule = %v %q, want false empty", fired, fact)
	}
}

func TestFromPackReadsPolicyAndRejectsBadInput(t *testing.T) {
	t.Parallel()
	cfg := referenceConfig(t)
	if cfg.AmberThreshold != 40 || cfg.RedThreshold != 70 || cfg.AutomaticBandMinor != 100_000 || cfg.NewRegistrationMonths != 6 ||
		cfg.StructuringDays != 30 || cfg.StructuringBandMinor != 1_000_000 ||
		cfg.PayoutAccountChangeDays != 30 || len(cfg.Rules) != 6 ||
		cfg.TurnoverShare.String() != "0.50" || cfg.InputVatMultiple.String() != "2.00" {
		t.Fatalf("reference config = %+v", cfg)
	}
	if got := cfg.Rules[RuleSharedPayoutAccount]; got.Weight != 60 || got.MinimumLane != LaneRed {
		t.Fatalf("shared payout rule = %+v", got)
	}
	if _, err := FromPack(nil); err == nil {
		t.Fatal("FromPack(nil) succeeded")
	}
	bad := &countrypack.Pack{
		FractionalDigits: 2,
		Payments: countrypack.PaymentsPolicy{
			Risk: countrypack.PaymentsRiskPolicy{StructuringBand: testBadDate},
		},
	}
	if _, err := FromPack(bad); err == nil {
		t.Fatal("FromPack with malformed band succeeded")
	}
	badPolicy := &countrypack.Pack{
		FractionalDigits: 2,
		Payments: countrypack.PaymentsPolicy{
			Risk: countrypack.PaymentsRiskPolicy{
				StructuringBand: "100.00", AutomaticBand: "not-money",
			},
		},
	}
	if _, err := FromPack(badPolicy); err == nil {
		t.Fatal("FromPack with malformed automatic band succeeded")
	}
	for _, limits := range []countrypack.PaymentsRiskRatioOutlier{
		{}, {TurnoverShare: "0.50"}, {TurnoverShare: "0", InputVatMultiple: "2.00"},
		{TurnoverShare: "0.50", InputVatMultiple: "bad"},
	} {
		badRatio := &countrypack.Pack{
			FractionalDigits: 2,
			Payments: countrypack.PaymentsPolicy{
				Risk: countrypack.PaymentsRiskPolicy{
					StructuringBand: "100.00", RatioOutlier: limits,
					Rules: map[string]countrypack.PaymentsRiskRule{
						RuleRatioOutlier: {Weight: 40},
					},
				},
			},
		}
		if _, err := FromPack(badRatio); err == nil {
			t.Fatalf("FromPack with ratio limits %+v succeeded", limits)
		}
	}
}

type ratioRuleCase struct {
	name      string
	facts     Facts
	wantFired bool
	wantFact  []string
}

func TestJP17RatioOutlierFiresOnTurnoverOrVatRatio(t *testing.T) {
	t.Parallel()
	cases := []ratioRuleCase{
		{
			"refund above share of turnover", ratioFacts(900_000, 1_000_000, 0, 0), true,
			[]string{"refund_minor=900000", "turnover_minor=1000000", "share_limit=0.50"},
		},
		{
			"refund at share of turnover", ratioFacts(500_000, 1_000_000, 0, 0), false,
			[]string{"refund_minor=500000", "turnover_minor=1000000"},
		},
		{
			"input above multiple of output", ratioFacts(10_000, 1_000_000, 300_001, 150_000), true,
			[]string{"input_vat_minor=300001", "output_vat_minor=150000", "multiple_limit=2.00"},
		},
		{
			"input at multiple of output", ratioFacts(10_000, 1_000_000, 300_000, 150_000), false,
			[]string{"input_vat_minor=300000", "output_vat_minor=150000"},
		},
		{
			"no return behind claim", Facts{RefundMinor: 900_000}, false,
			[]string{"refund_minor=900000", "turnover_minor=missing"},
		},
		{
			"missing turnover does not fire", Facts{
				RefundMinor: 900_000,
				Return:      &ReturnFacts{InputVATMinor: minorPointer(0), OutputVATMinor: minorPointer(0)},
			}, false, []string{"turnover_minor=missing"},
		},
	}
	cfg := baseConfig()
	cfg.Rules = map[string]Rule{RuleRatioOutlier: {Weight: 40, MinimumLane: LaneAmber}}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assertRatioRuleCase(t, cfg, tc)
		})
	}
}

func assertRatioRuleCase(t *testing.T, cfg Config, tc ratioRuleCase) {
	t.Helper()
	got := Score(cfg, tc.facts)
	rule := ruleResult(t, got, RuleRatioOutlier)
	if rule.Fired != tc.wantFired {
		t.Fatalf("ratio rule = %+v, want fired=%v", rule, tc.wantFired)
	}
	for _, fragment := range tc.wantFact {
		if !strings.Contains(rule.Fact, fragment) {
			t.Fatalf("ratio fact %q missing %q", rule.Fact, fragment)
		}
	}
	if tc.wantFired && (got.Score != 40 || got.Lane != LaneAmber) {
		t.Fatalf("ratio score = %d lane = %q, want 40 amber", got.Score, got.Lane)
	}
}
