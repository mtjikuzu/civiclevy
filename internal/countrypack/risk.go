package countrypack

import "time"

// Risk assessment bands.
const (
	RiskOutcomeStandard = "standard"
	RiskOutcomeReview   = "review"
)

// Rule identifiers recorded with a risk assessment.
const (
	RuleRisk = "risk.evaluate"
)

// Reason codes recorded with a risk assessment so each trigger can be
// replayed independently.
const (
	ReasonNewImporterExpectedRefund = "new_importer_expected_refund"
	ReasonPossibleShellCompany      = "possible_shell_company"
)

// RiskFacts are the explicit trade and financial inputs section 4 evaluates.
// Empty money strings, a nil employee count or an empty date mean the input is
// missing, never zero. Identity, nationality and candidate data are absent.
type RiskFacts struct {
	Kind                string
	ImportIntent        bool
	FirstImportIntentOn string
	ExpectedRefund      string
	IncorporationDate   string
	EmployeeCount       *int
	AnnualTurnover      string
	AssessedOn          string
}

// RiskDecision is the explainable deterministic risk outcome. Any trigger
// gives review, otherwise standard.
type RiskDecision struct {
	Outcome     string   `json:"outcome"`
	RuleID      string   `json:"rule_id"`
	PackVersion string   `json:"pack_version"`
	Reasons     []string `json:"reasons"`
}

// EvaluateRisk applies every section 4 risk rule independently and collects
// every reason. The new-importer window starts on the first approved import
// intent; the refund threshold is compared in exact minor units.
func (p *Pack) EvaluateRisk(facts RiskFacts) RiskDecision {
	decision := RiskDecision{
		Outcome:     RiskOutcomeStandard,
		RuleID:      RuleRisk,
		PackVersion: p.Edition,
		Reasons:     []string{},
	}
	if p.riskRefundTriggered(facts) {
		decision.Reasons = append(decision.Reasons, ReasonNewImporterExpectedRefund)
	}
	if p.riskShellTriggered(facts) {
		decision.Reasons = append(decision.Reasons, ReasonPossibleShellCompany)
	}
	if len(decision.Reasons) > 0 {
		decision.Outcome = RiskOutcomeReview
	}
	return decision
}

func (p *Pack) riskRefundTriggered(facts RiskFacts) bool {
	if !facts.ImportIntent || facts.ExpectedRefund == "" {
		return false
	}
	today, ok := parseRiskDate(facts.AssessedOn)
	if !ok {
		return false
	}
	first, ok := p.firstImportIntentDate(facts, today)
	if !ok {
		return false
	}
	age := riskDayDifference(first, today)
	if age < 0 || age >= p.Risk.NewImporterWindowDays {
		return false
	}
	refund, err := parseMoneyMinor(facts.ExpectedRefund, p.FractionalDigits)
	if err != nil {
		return false
	}
	threshold, err := parseMoneyMinor(p.Risk.RefundFlagThreshold, p.FractionalDigits)
	if err != nil {
		return false
	}
	return refund >= threshold
}

func (p *Pack) firstImportIntentDate(facts RiskFacts, today time.Time) (time.Time, bool) {
	if facts.FirstImportIntentOn == "" {
		return today, true
	}
	return parseRiskDate(facts.FirstImportIntentOn)
}

func (p *Pack) riskShellTriggered(facts RiskFacts) bool {
	if facts.Kind != PartyKindOrganisation {
		return false
	}
	if facts.EmployeeCount == nil || *facts.EmployeeCount != 0 || facts.AnnualTurnover == "" {
		return false
	}
	turnover, err := parseMoneyMinor(facts.AnnualTurnover, p.FractionalDigits)
	if err != nil || turnover != 0 {
		return false
	}
	incorporated, ok := parseRiskDate(facts.IncorporationDate)
	if !ok {
		return false
	}
	today, ok := parseRiskDate(facts.AssessedOn)
	if !ok {
		return false
	}
	age := riskDayDifference(incorporated, today)
	return age >= 0 && age < p.Risk.ShellAgeDays
}

func parseRiskDate(value string) (time.Time, bool) {
	if value == "" {
		return time.Time{}, false
	}
	parsed, err := time.Parse(time.DateOnly, value)
	if err != nil {
		return time.Time{}, false
	}
	return parsed, true
}

func riskDayDifference(from, to time.Time) int {
	return int(to.Sub(from) / (24 * time.Hour))
}
