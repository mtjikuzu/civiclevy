package countrypack

import (
	"time"

	"github.com/mtjikuzu/civiclevy/internal/countrypack/celguard"
)

// Tax type codes understood by the reference rules. The pack lists which
// types are enabled; these codes name the eligibility rule for each one.
const (
	TaxTypeIncome        = "income_tax"
	TaxTypeVAT           = "vat"
	TaxTypePAYE          = "paye"
	TaxTypeCustomsExcise = "customs_excise"
)

// Eligibility outcomes returned for one tax type choice.
const (
	TaxOutcomeRefused          = "refused"
	TaxOutcomeVoluntaryOnly    = "voluntary_only"
	TaxOutcomeDirectlyEligible = "directly_eligible"
)

// Rule identifiers recorded with each eligibility decision.
const (
	TaxRuleCatalogue     = "tax.catalogue"
	TaxRuleIncome        = "tax.income_tax"
	TaxRuleVAT           = "tax.vat"
	TaxRulePAYE          = "tax.paye"
	TaxRuleCustomsExcise = "tax.customs_excise"
)

// Safe reason codes explaining an eligibility decision.
const (
	ReasonPrerequisiteMissing      = "prerequisite_missing"
	ReasonResident                 = "resident"
	ReasonNotResident              = "not_resident"
	ReasonEconomicActivity         = "economic_activity"
	ReasonNoEconomicActivity       = "no_economic_activity"
	ReasonAnnualTurnoverMissing    = "annual_turnover_missing"
	ReasonAnnualTurnoverInvalid    = "annual_turnover_invalid"
	ReasonTurnoverBelowVoluntary   = "turnover_below_voluntary_threshold"
	ReasonTurnoverVoluntaryBand    = "turnover_in_voluntary_band"
	ReasonTurnoverDirect           = "turnover_at_or_above_direct_threshold"
	ReasonVoluntaryElectionNeeded  = "voluntary_election_required"
	ReasonEmployeesPresent         = "employees_present"
	ReasonNoEmployees              = "no_employees"
	ReasonTradeIntent              = "trade_intent"
	ReasonNoTradeIntent            = "no_trade_intent"
	ReasonTypeNotEnabled           = "type_not_enabled"
	ReasonRuleUnavailable          = "rule_unavailable"
	ReasonInvalidStartDate         = "invalid_start_date"
	ReasonBackdatedStart           = "backdated_start"
	ReasonBeyondStartHorizon       = "beyond_start_horizon"
	ReasonOutsidePackValidity      = "outside_pack_validity"
	ReasonOnCompletionNotAllowed   = "on_completion_not_allowed"
	ReasonRequestedStartCompletion = "on_completion"
)

const isoDateLayout = "2006-01-02"

// Guard names for the customs requirements declared by the pack.
const (
	GuardEconomicActivity = ReasonEconomicActivity
	GuardTradeIntent      = ReasonTradeIntent
)

// TaxChoice is one requested tax type, with the requested start day and the
// voluntary election flag used only where the pack allows a voluntary choice.
// An empty RequestedStart means on completion for an initial selection and the
// first aligned day on or after a later request.
type TaxChoice struct {
	Details         *RegistrationDetails `json:"details,omitempty"`
	BranchReference string               `json:"branch_reference,omitempty"`
	Type            string               `json:"type"`
	RequestedStart  string               `json:"requested_start,omitempty"`
	Voluntary       bool                 `json:"voluntary,omitempty"`
}

// TaxChoiceFacts are the profile facts section 4 evaluates. It carries no
// party identity, so decisions can never disclose candidate records.
type TaxChoiceFacts struct {
	OpenBranches      map[string]bool
	Individual        bool
	LegalForm         string
	SimplifiedVATOnly bool
	Resident          bool
	EconomicActivity  bool
	AnnualTurnover    string
	EmployeeCount     int
	ImportIntent      bool
	ExportIntent      bool
	Initial           bool
	Today             string
	SkipStart         bool
}

// TaxDecision is the explainable result for one tax choice. It records the
// outcome, rule id, pack edition and safe reasons, and is never stored by
// R7a.
type TaxDecision struct {
	RequiredEvidence  [][]string `json:"required_evidence"`
	BranchReference   string     `json:"branch_reference,omitempty"`
	Provisional       bool       `json:"provisional"`
	Companions        []string   `json:"companions,omitempty"`
	Type              string     `json:"type"`
	Outcome           string     `json:"outcome"`
	RuleID            string     `json:"rule_id"`
	PackVersion       string     `json:"pack_version"`
	Reasons           []string   `json:"reasons"`
	VoluntaryRequired bool       `json:"voluntary_required,omitempty"`
	RequestedStart    string     `json:"requested_start,omitempty"`
}

// FrequencyMonthly is the fallback filing frequency when the pack does not
// configure one for the scheduled type.
const FrequencyMonthly = "monthly"

// DefaultFinalReturnDueDays is the fallback calendar-day due interval for
// final returns generated when deregistration truncates a filing period.
const DefaultFinalReturnDueDays = 10

// DeregistrationDueInterval returns the pack's calendar-day due interval for a
// final return generated at deregistration. An unset interval falls back to
// the reference default of 10 calendar days.
func (p *Pack) DeregistrationDueInterval() int {
	if p != nil && p.Taxes.VAT.FinalReturnDueDays > 0 {
		return p.Taxes.VAT.FinalReturnDueDays
	}
	return DefaultFinalReturnDueDays
}

// ActivationSchedule returns the schedule facts stored with one type
// activation. Only VAT carries a filing schedule in the reference pack.
func (p *Pack) ActivationSchedule(taxType, effectiveStart string) (frequency, firstPeriodStart string) {
	if taxType != TaxTypeVAT {
		return "", ""
	}
	frequency = p.Taxes.VAT.Frequency
	if frequency == "" {
		frequency = FrequencyMonthly
	}
	return frequency, effectiveStart
}

// HasTaxType reports whether code is in the pack's enabled tax catalogue.
func (p *Pack) HasTaxType(code string) bool {
	_, ok := p.TaxDefinition(code)
	return ok
}

// EvaluateTaxChoice applies section 4 to one choice using the pack's
// configured thresholds, horizon and validity window.
func (p *Pack) EvaluateTaxChoice(choice TaxChoice, facts TaxChoiceFacts, opts ...EvalOption) TaxDecision {
	return p.evaluateChoice(choice, facts, nil, newEvalConfig(opts))
}

func (p *Pack) evaluateChoice(choice TaxChoice, facts TaxChoiceFacts, batch []TaxChoice, cfg evalConfig) TaxDecision {
	tax, ok := p.TaxDefinition(choice.Type)
	start := choice.StartDay(tax, facts.Initial, facts.Today)
	decision := TaxDecision{RequiredEvidence: [][]string{}, Type: choice.Type, BranchReference: choice.BranchReference, RuleID: TaxRuleCatalogue, PackVersion: p.Edition, RequestedStart: start}
	if !ok {
		decision.Outcome = TaxOutcomeRefused
		decision.Reasons = []string{ReasonTypeNotEnabled}
		return decision
	}
	decision.RuleID = "tax." + tax.Code
	decision.Provisional = tax.Provisional || tax.Category(choice.Details).Provisional
	decision.Companions = tax.Companions
	p.applyTaxPolicy(&decision, tax, facts, batch, cfg)
	if !facts.SkipStart {
		if reasons := p.taxStartReasons(tax, start, facts, cfg.backdateAuthorized); len(reasons) > 0 {
			decision.Outcome = TaxOutcomeRefused
			decision.Reasons = append(decision.Reasons, reasons...)
		}
	}
	decision.VoluntaryRequired = decision.Outcome == TaxOutcomeVoluntaryOnly
	p.addTaxEvidence(&decision, facts, cfg.evidenceChannel)
	return decision
}

// StartDay resolves omitted starts consistently for preview and persistence.
func (choice TaxChoice) StartDay(tax TaxType, initial bool, today string) string {
	start := choice.RequestedStart
	if start == "" {
		if initial {
			start = ReasonRequestedStartCompletion
		} else {
			start = tax.AlignedStart(today)
		}
	}
	return start
}

func (p *Pack) applyTaxPolicy(decision *TaxDecision, tax TaxType, facts TaxChoiceFacts, batch []TaxChoice, cfg evalConfig) {
	switch {
	case decision.BranchReference != "" && (!tax.BranchAccounts || !facts.OpenBranches[decision.BranchReference]):
		decision.Outcome, decision.Reasons = TaxOutcomeRefused, []string{"branch_unavailable"}
	case !tax.prerequisitesMet(cfg, batch):
		decision.Outcome, decision.Reasons = TaxOutcomeRefused, []string{ReasonPrerequisiteMissing}
	case (tax.IndividualOnly && !facts.Individual) || (!cfg.amendment && !p.TaxTypeAllowedForLegalForm(tax.Code, facts.LegalForm)):
		decision.Outcome, decision.Reasons = TaxOutcomeRefused, []string{"party_kind_ineligible"}
	case facts.SimplifiedVATOnly:
		decision.RuleID = "tax.digital_vat"
		decision.Outcome = TaxOutcomeRefused
		if tax.Code == TaxTypeVAT {
			decision.Outcome = TaxOutcomeDirectlyEligible
		}
		decision.Reasons = []string{"simplified_vat_only"}
	default:
		decision.Outcome, decision.Reasons = p.taxTypeEligibility(tax.Eligibility, facts, cfg)
	}
}

// EvaluateTaxChoices evaluates every supplied choice against the same facts.
func (p *Pack) EvaluateTaxChoices(choices []TaxChoice, facts TaxChoiceFacts, opts ...EvalOption) []TaxDecision {
	cfg := newEvalConfig(opts)
	decisions := make([]TaxDecision, 0, len(choices))
	for _, choice := range choices {
		decisions = append(decisions, p.evaluateChoice(choice, facts, choices, cfg))
	}
	return decisions
}

func (p *Pack) taxTypeEligibility(code string, facts TaxChoiceFacts, cfg evalConfig) (string, []string) {
	switch code {
	case GuardEconomicActivity:
		if !facts.EconomicActivity {
			return TaxOutcomeRefused, []string{ReasonNoEconomicActivity}
		}
		return TaxOutcomeDirectlyEligible, []string{ReasonEconomicActivity}
	case TaxTypeIncome:
		return p.incomeTaxEligibility(facts)
	case TaxTypeVAT:
		return p.vatEligibility(facts)
	case TaxTypePAYE:
		return p.payeEligibility(facts)
	case TaxTypeCustomsExcise:
		return p.customsEligibility(facts, cfg)
	default:
		return TaxOutcomeRefused, []string{ReasonRuleUnavailable}
	}
}

func (p *Pack) incomeTaxEligibility(facts TaxChoiceFacts) (string, []string) {
	if !facts.Resident {
		return TaxOutcomeRefused, []string{ReasonNotResident}
	}
	return TaxOutcomeDirectlyEligible, []string{ReasonResident}
}

func (p *Pack) vatEligibility(facts TaxChoiceFacts) (string, []string) {
	reasons := make([]string, 0, 3)
	failed := false
	if facts.Resident {
		reasons = append(reasons, ReasonResident)
	} else {
		reasons = append(reasons, ReasonNotResident)
		failed = true
	}
	if facts.EconomicActivity {
		reasons = append(reasons, ReasonEconomicActivity)
	} else {
		reasons = append(reasons, ReasonNoEconomicActivity)
		failed = true
	}
	voluntary, band := p.vatBand(facts.AnnualTurnover)
	switch band {
	case vatBandMissing:
		reasons = append(reasons, ReasonAnnualTurnoverMissing)
		failed = true
	case vatBandInvalid:
		reasons = append(reasons, ReasonAnnualTurnoverInvalid)
		failed = true
	case vatBandBelow:
		reasons = append(reasons, ReasonTurnoverBelowVoluntary)
		failed = true
	case vatBandVoluntary:
		reasons = append(reasons, ReasonTurnoverVoluntaryBand, ReasonVoluntaryElectionNeeded)
	case vatBandDirect:
		reasons = append(reasons, ReasonTurnoverDirect)
	}
	if failed {
		return TaxOutcomeRefused, reasons
	}
	if voluntary {
		return TaxOutcomeVoluntaryOnly, reasons
	}
	return TaxOutcomeDirectlyEligible, reasons
}

const (
	vatBandMissing = iota
	vatBandInvalid
	vatBandBelow
	vatBandVoluntary
	vatBandDirect
)

func (p *Pack) vatBand(turnover string) (bool, int) {
	if turnover == "" {
		return false, vatBandMissing
	}
	amount, err := p.Money(turnover)
	if err != nil {
		return false, vatBandInvalid
	}
	voluntary, direct, err := p.vatThresholds()
	if err != nil {
		return false, vatBandInvalid
	}
	directOrder, directErr := amount.Compare(direct)
	voluntaryOrder, voluntaryErr := amount.Compare(voluntary)
	switch {
	case directErr != nil || voluntaryErr != nil:
		return false, vatBandInvalid
	case directOrder >= 0:
		return false, vatBandDirect
	case voluntaryOrder >= 0:
		return true, vatBandVoluntary
	default:
		return false, vatBandBelow
	}
}

func (p *Pack) payeEligibility(facts TaxChoiceFacts) (string, []string) {
	reasons := make([]string, 0, 2)
	failed := false
	if facts.Resident {
		reasons = append(reasons, ReasonResident)
	} else {
		reasons = append(reasons, ReasonNotResident)
		failed = true
	}
	if facts.EmployeeCount > 0 {
		reasons = append(reasons, ReasonEmployeesPresent)
	} else {
		reasons = append(reasons, ReasonNoEmployees)
		failed = true
	}
	if failed {
		return TaxOutcomeRefused, reasons
	}
	return TaxOutcomeDirectlyEligible, reasons
}

// CustomsEligibility evaluates the customs requirements declared by the pack
// guards under the supplied per-evaluation cost limit.
func (p *Pack) CustomsEligibility(facts TaxChoiceFacts, opts ...EvalOption) (string, []string) {
	return p.customsEligibility(facts, newEvalConfig(opts))
}

func (p *Pack) customsEligibility(facts TaxChoiceFacts, cfg evalConfig) (string, []string) {
	vars := map[string]any{
		"economic_activity": facts.EconomicActivity,
		"import_intent":     facts.ImportIntent,
		"export_intent":     facts.ExportIntent,
	}
	results, err := celguard.Evaluate(p.Guards, vars, cfg.guardCostLimit)
	if err != nil {
		return TaxOutcomeRefused, []string{ReasonRuleUnavailable}
	}
	byName := make(map[string]celguard.Result, len(results))
	for _, result := range results {
		byName[result.Name] = result
		if !result.Passed && result.Name != GuardEconomicActivity && result.Name != GuardTradeIntent {
			return TaxOutcomeRefused, []string{ReasonRuleUnavailable}
		}
	}
	economic, hasEconomic := byName[GuardEconomicActivity]
	trade, hasTrade := byName[GuardTradeIntent]
	if !hasEconomic || !hasTrade {
		return TaxOutcomeRefused, []string{ReasonRuleUnavailable}
	}
	reasons := make([]string, 0, 2)
	failed := false
	if economic.Passed {
		reasons = append(reasons, ReasonEconomicActivity)
	} else {
		reasons = append(reasons, ReasonNoEconomicActivity)
		failed = true
	}
	if trade.Passed {
		reasons = append(reasons, ReasonTradeIntent)
	} else {
		reasons = append(reasons, ReasonNoTradeIntent)
		failed = true
	}
	if failed {
		return TaxOutcomeRefused, reasons
	}
	return TaxOutcomeDirectlyEligible, reasons
}

func (p *Pack) taxStartReasons(tax TaxType, start string, facts TaxChoiceFacts, authorized bool) []string {
	if start == ReasonRequestedStartCompletion {
		if !facts.Initial {
			return []string{ReasonOnCompletionNotAllowed}
		}
		if !p.dateWithinValidity(facts.Today) {
			return []string{ReasonOutsidePackValidity}
		}
		return nil
	}
	requested, err := time.Parse(isoDateLayout, start)
	if err != nil || requested.Format(isoDateLayout) != start {
		return []string{ReasonInvalidStartDate}
	}
	today, err := time.Parse(isoDateLayout, facts.Today)
	if err != nil {
		return []string{ReasonInvalidStartDate}
	}
	if tax.StartAlignment == firstOfMonth && requested.Day() != 1 {
		return []string{ReasonStartNotAligned}
	}
	if !authorized && requested.Before(tax.earliestStart(today)) {
		return []string{ReasonBackdatedStart}
	}
	horizon := p.Taxes.StartHorizonDays
	if tax.StartHorizonDays != nil {
		horizon = *tax.StartHorizonDays
	}
	if requested.After(today.AddDate(0, 0, horizon)) {
		return []string{ReasonBeyondStartHorizon}
	}
	if !p.dateWithinValidity(start) {
		return []string{ReasonOutsidePackValidity}
	}
	return nil
}

func (p *Pack) dateWithinValidity(date string) bool {
	return date >= p.ValidFrom && date <= p.ValidUntil
}

func (p *Pack) addTaxEvidence(d *TaxDecision, facts TaxChoiceFacts, channel string) {
	cat, err := p.CurrentEvidenceCatalogue()
	if err != nil {
		return
	}
	kind := PartyKindOrganisation
	if facts.Individual {
		kind = PartyKindIndividual
	}
	for _, rule := range cat.Entries {
		if rule.Action == TypeApplicationAction && *rule.Mandatory && rule.MatchesTaxDecision(*d) && rule.MatchesApplicant(kind, facts.LegalForm, channel) {
			d.RequiredEvidence = append(d.RequiredEvidence, rule.Kinds)
		}
	}
}
