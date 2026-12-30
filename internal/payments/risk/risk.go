// Package risk scores Payments risk facts against the pack's rule set.
// It is pure: callers supply the facts, and the package reads no storage,
// clock or I/O and never fetches facts itself.
package risk

import (
	"errors"
	"fmt"
	"math/big"
	"strconv"
	"strings"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

const ratioMissingFact = "missing"

// Rule identifiers configured under payments.risk.rules.
const (
	RuleFirstClaim           = "first_claim"
	RuleNewRegistration      = "new_registration"
	RuleRatioOutlier         = "ratio_outlier"
	RuleStructuring          = "structuring"
	RulePayoutAccountChanged = "payout_account_changed"
	RuleSharedPayoutAccount  = "shared_payout_account"
	RuleTrustedTrader        = "trusted_trader"
)

// Risk lanes in increasing severity.
const (
	LaneGreen = "green"
	LaneAmber = "amber"
	LaneRed   = "red"
)

// MaxScore is the highest score a set of rules can produce.
const MaxScore = 100

// Rule is one configured rule's contribution.
type Rule struct {
	Weight      int
	MinimumLane string
}

// RatioLimit is one exact positive pack threshold compared against a money
// ratio. Values are stored as rationals so comparisons never round.
type RatioLimit struct {
	text string
	rat  *big.Rat
}

func parseRatioLimit(text string) (RatioLimit, error) {
	value, err := domain.ParseDecimal(strings.TrimSpace(text), 9)
	if err != nil || !value.IsPositive() {
		return RatioLimit{}, errors.New("ratio limit must be a positive decimal")
	}
	rat, ok := new(big.Rat).SetString(value.String())
	if !ok {
		return RatioLimit{}, errors.New("ratio limit is not a number")
	}
	return RatioLimit{text: value.String(), rat: rat}, nil
}

// String returns the pack text of the limit, or "none" when unconfigured.
func (l RatioLimit) String() string {
	if l.text == "" {
		return "none"
	}
	return l.text
}

// Exceeded reports whether value is strictly greater than base times this limit.
func (l RatioLimit) Exceeded(value, base int64) bool {
	if l.rat == nil {
		return false
	}
	product := new(big.Rat).Mul(l.rat, new(big.Rat).SetInt64(base))
	return new(big.Rat).SetInt64(value).Cmp(product) > 0
}

// Config is a parsed payments.risk pack policy in exact minor units.
type Config struct {
	AmberThreshold          int
	RedThreshold            int
	AutomaticBandMinor      int64
	NewRegistrationMonths   int
	StructuringDays         int
	StructuringBandMinor    int64
	PayoutAccountChangeDays int
	TurnoverShare           RatioLimit
	InputVatMultiple        RatioLimit
	TrustedTrader           map[string]int
	Rules                   map[string]Rule
}

// Claim is one prior or current refund claim used by the structuring rule.
// AmountMinor is in the pack currency's minor units.
type Claim struct {
	On          string
	AmountMinor int64
}

// ReturnFacts is the declared turnover and VAT of the return period a
// refund's credit comes from. A nil metric is missing and never fires.
type ReturnFacts struct {
	DeclaredTurnoverMinor *int64
	InputVATMinor         *int64
	OutputVATMinor        *int64
}

// Facts are the explicit inputs each rule evaluates. Dates are YYYY-MM-DD
// calendar days. Missing or malformed facts never trigger a rule.
type Facts struct {
	AssessedOn             string
	FirstClaim             bool
	RegisteredOn           string
	RefundMinor            int64
	Return                 *ReturnFacts
	Claims                 []Claim
	PayoutAccountChangedOn string
	SharedPayoutAccount    bool
	TrustedTraderTier      string
}

// RuleResult explains one configured rule's outcome.
type RuleResult struct {
	Kind        string `json:"kind"`
	Fired       bool   `json:"fired"`
	Weight      int    `json:"weight"`
	MinimumLane string `json:"minimum_lane,omitempty"`
	Fact        string `json:"fact"`
}

// Result is the deterministic score, lane and per-rule explanation.
type Result struct {
	Score int          `json:"score"`
	Lane  string       `json:"lane"`
	Rules []RuleResult `json:"rules"`
}

func cloneTrustedTrader(source map[string]int) map[string]int {
	if source == nil {
		return nil
	}
	out := make(map[string]int, len(source))
	for tier, weight := range source {
		out[tier] = weight
	}
	return out
}

func cloneTrustedTrader(source map[string]int) map[string]int {
	if source == nil {
		return nil
	}
	out := make(map[string]int, len(source))
	for tier, weight := range source {
		out[tier] = weight
	}
	return out
}

// FromPack converts a validated pack's payments.risk policy into a Config.
func FromPack(p *countrypack.Pack) (Config, error) {
	if p == nil {
		return Config{}, errors.New("risk: missing pack")
	}
	return configFromPolicy(p, p.Payments.Risk)
}

func configFromPolicy(p *countrypack.Pack, policy countrypack.PaymentsRiskPolicy) (Config, error) {
	band, err := p.MoneyMinor(policy.StructuringBand)
	if err != nil {
		return Config{}, fmt.Errorf("risk: parse payments.risk.structuringBand: %w", err)
	}
	var automaticBand int64
	if policy.AutomaticBand != "" {
		automaticBand, err = p.MoneyMinor(policy.AutomaticBand)
		if err != nil {
			return Config{}, fmt.Errorf("risk: parse payments.risk.automaticBand: %w", err)
		}
	}
	cfg := Config{
		AmberThreshold:          policy.Thresholds.Amber,
		RedThreshold:            policy.Thresholds.Red,
		AutomaticBandMinor:      automaticBand,
		NewRegistrationMonths:   policy.NewRegistrationMonths,
		StructuringDays:         policy.StructuringDays,
		StructuringBandMinor:    band,
		PayoutAccountChangeDays: policy.PayoutAccountChangeDays,
		TrustedTrader:           cloneTrustedTrader(p.Risk.Scoring.TrustedTrader),
		Rules:                   make(map[string]Rule, len(policy.Rules)),
	}
	if _, configured := policy.Rules[RuleRatioOutlier]; configured {
		share, err := parseRatioLimit(policy.RatioOutlier.TurnoverShare)
		if err != nil {
			return Config{}, fmt.Errorf("risk: parse payments.risk.ratioOutlier.turnoverShare: %w", err)
		}
		multiple, err := parseRatioLimit(policy.RatioOutlier.InputVatMultiple)
		if err != nil {
			return Config{}, fmt.Errorf("risk: parse payments.risk.ratioOutlier.inputVatMultiple: %w", err)
		}
		cfg.TurnoverShare, cfg.InputVatMultiple = share, multiple
	}
	for kind, rule := range policy.Rules {
		cfg.Rules[kind] = Rule{Weight: rule.Weight, MinimumLane: rule.MinimumLane}
	}
	return cfg, nil
}

// Score evaluates every configured rule, sums the weights that fired, caps
// the total at MaxScore and applies the thresholds and any fired minimum lane.
func Score(cfg Config, facts Facts) Result {
	result := Result{Lane: LaneGreen, Rules: make([]RuleResult, 0, len(cfg.Rules))}
	total := 0
	for _, kind := range orderedRuleKinds() {
		ruleCfg, configured := cfg.Rules[kind]
		if !configured {
			continue
		}
		fired, fact := evaluateRule(kind, facts, cfg)
		result.Rules = append(result.Rules, RuleResult{
			Kind:        kind,
			Fired:       fired,
			Weight:      ruleCfg.Weight,
			MinimumLane: ruleCfg.MinimumLane,
			Fact:        fact,
		})
		if fired && ruleCfg.Weight > 0 {
			if ruleCfg.Weight >= MaxScore-total {
				total = MaxScore
			} else {
				total += ruleCfg.Weight
			}
		}
	}
	result.Score = total
	applyTrustedTrader(&result, cfg, facts)
	lane := scoreLane(result.Score, cfg)
	for _, rule := range result.Rules {
		if rule.Fired {
			lane = higherLane(lane, rule.MinimumLane)
		}
	}
	result.Lane = lane
	return result
}

func applyTrustedTrader(result *Result, cfg Config, facts Facts) {
	if facts.TrustedTraderTier == "" {
		return
	}
	weight, ok := cfg.TrustedTrader[facts.TrustedTraderTier]
	if !ok || weight >= 0 {
		return
	}
	result.Score += weight
	if result.Score < 0 {
		result.Score = 0
	}
	result.Rules = append(result.Rules, RuleResult{
		Kind: RuleTrustedTrader, Fired: true, Weight: weight,
		Fact: fmt.Sprintf("trusted_trader_tier=%s", facts.TrustedTraderTier),
	})
}

func applyTrustedTrader(result *Result, cfg Config, facts Facts) {
	if facts.TrustedTraderTier == "" {
		return
	}
	weight, ok := cfg.TrustedTrader[facts.TrustedTraderTier]
	if !ok || weight >= 0 {
		return
	}
	result.Score += weight
	if result.Score < 0 {
		result.Score = 0
	}
	result.Rules = append(result.Rules, RuleResult{
		Kind: RuleTrustedTrader, Fired: true, Weight: weight,
		Fact: fmt.Sprintf("trusted_trader_tier=%s", facts.TrustedTraderTier),
	})
}

func orderedRuleKinds() [6]string {
	return [6]string{
		RuleFirstClaim,
		RuleNewRegistration,
		RuleRatioOutlier,
		RuleStructuring,
		RulePayoutAccountChanged,
		RuleSharedPayoutAccount,
	}
}

func evaluateRule(kind string, facts Facts, cfg Config) (bool, string) {
	switch kind {
	case RuleFirstClaim:
		return ruleFirstClaim(facts)
	case RuleNewRegistration:
		return ruleNewRegistration(facts, cfg)
	case RuleRatioOutlier:
		return ruleRatioOutlier(facts, cfg)
	case RuleStructuring:
		return ruleStructuring(facts, cfg)
	case RulePayoutAccountChanged:
		return rulePayoutAccountChanged(facts, cfg)
	case RuleSharedPayoutAccount:
		return ruleSharedPayoutAccount(facts)
	default:
		return false, ""
	}
}

func ruleFirstClaim(facts Facts) (bool, string) {
	return facts.FirstClaim, fmt.Sprintf("first_claim=%t", facts.FirstClaim)
}

func ruleNewRegistration(facts Facts, cfg Config) (bool, string) {
	fact := fmt.Sprintf("registered_on=%s,assessed_on=%s", facts.RegisteredOn, facts.AssessedOn)
	registered, registeredOK := parseFactDate(facts.RegisteredOn)
	assessed, assessedOK := parseFactDate(facts.AssessedOn)
	if !registeredOK || !assessedOK || cfg.NewRegistrationMonths < 1 || registered.After(assessed) {
		return false, fact
	}
	cutoff := assessed.AddDate(0, -cfg.NewRegistrationMonths, 0)
	return registered.After(cutoff), fact
}

func ruleRatioOutlier(facts Facts, cfg Config) (bool, string) {
	fact := ratioOutlierFact(facts, cfg)
	if facts.Return == nil || facts.RefundMinor <= 0 {
		return false, fact
	}
	shareFired := facts.Return.DeclaredTurnoverMinor != nil &&
		cfg.TurnoverShare.Exceeded(facts.RefundMinor, *facts.Return.DeclaredTurnoverMinor)
	inputFired := facts.Return.InputVATMinor != nil && facts.Return.OutputVATMinor != nil &&
		cfg.InputVatMultiple.Exceeded(*facts.Return.InputVATMinor, *facts.Return.OutputVATMinor)
	return shareFired || inputFired, fact
}

func ratioOutlierFact(facts Facts, cfg Config) string {
	turnover, input, output := ratioMissingFact, ratioMissingFact, ratioMissingFact
	if facts.Return != nil {
		turnover = formatOptionalMinor(facts.Return.DeclaredTurnoverMinor)
		input = formatOptionalMinor(facts.Return.InputVATMinor)
		output = formatOptionalMinor(facts.Return.OutputVATMinor)
	}
	return fmt.Sprintf("refund_minor=%d,turnover_minor=%s,share_limit=%s,"+
		"input_vat_minor=%s,output_vat_minor=%s,multiple_limit=%s",
		facts.RefundMinor, turnover, cfg.TurnoverShare, input, output, cfg.InputVatMultiple)
}

func formatOptionalMinor(value *int64) string {
	if value == nil {
		return ratioMissingFact
	}
	return strconv.FormatInt(*value, 10)
}

func ruleStructuring(facts Facts, cfg Config) (bool, string) {
	count, total := claimedWithinWindow(facts, cfg)
	fact := fmt.Sprintf("claims_in_window=%d,total_minor=%s", count, total.String())
	return cfg.StructuringBandMinor > 0 && total.Cmp(big.NewInt(cfg.StructuringBandMinor)) > 0, fact
}

func claimedWithinWindow(facts Facts, cfg Config) (int, *big.Int) {
	total := new(big.Int)
	assessed, ok := parseFactDate(facts.AssessedOn)
	if !ok || cfg.StructuringDays < 1 {
		return 0, total
	}
	count := 0
	for _, claim := range facts.Claims {
		on, valid := parseFactDate(claim.On)
		if !valid || claim.AmountMinor <= 0 {
			continue
		}
		age := int(assessed.Sub(on) / (24 * time.Hour))
		if age < 0 || age >= cfg.StructuringDays {
			continue
		}
		count++
		total.Add(total, big.NewInt(claim.AmountMinor))
	}
	return count, total
}

func rulePayoutAccountChanged(facts Facts, cfg Config) (bool, string) {
	fact := fmt.Sprintf("payout_account_changed_on=%s", facts.PayoutAccountChangedOn)
	changed, changedOK := parseFactDate(facts.PayoutAccountChangedOn)
	assessed, assessedOK := parseFactDate(facts.AssessedOn)
	if !changedOK || !assessedOK || cfg.PayoutAccountChangeDays < 1 {
		return false, fact
	}
	age := int(assessed.Sub(changed) / (24 * time.Hour))
	return age >= 0 && age < cfg.PayoutAccountChangeDays, fact
}

func ruleSharedPayoutAccount(facts Facts) (bool, string) {
	return facts.SharedPayoutAccount, fmt.Sprintf("shared_payout_account=%t", facts.SharedPayoutAccount)
}

func scoreLane(score int, cfg Config) string {
	switch {
	case score >= cfg.RedThreshold:
		return LaneRed
	case score >= cfg.AmberThreshold:
		return LaneAmber
	default:
		return LaneGreen
	}
}

func higherLane(current, minimum string) string {
	if laneRank(minimum) > laneRank(current) {
		return minimum
	}
	return current
}

func laneRank(lane string) int {
	switch lane {
	case LaneGreen:
		return 0
	case LaneAmber:
		return 1
	case LaneRed:
		return 2
	default:
		return -1
	}
}

func parseFactDate(value string) (time.Time, bool) {
	if value == "" {
		return time.Time{}, false
	}
	day, err := time.Parse(time.DateOnly, value)
	if err != nil {
		return time.Time{}, false
	}
	return day, true
}
