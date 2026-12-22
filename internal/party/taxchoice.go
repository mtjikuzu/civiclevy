package party

import (
	"slices"
	"strconv"
	"strings"

	"github.com/mtjikuzu/civiclevy/internal/countrypack"
)

const (
	// SelectionPurposeDetail explains which requests can include tax choices.
	SelectionPurposeDetail        = "use onboarding selections on full registration or dated additions on profile amendments"
	selectionRefusedReason        = "refused"
	selectionInvalidatesReason    = "invalidates_registration"
	selectionVoluntaryPointerPart = "/voluntary"
	selectionPointerPrefix        = "/selections/"
)

// AllowsSelections distinguishes dated additions to an existing registration
// from onboarding selections that start on completion.
func AllowsSelections(purpose string, choices []countrypack.TaxChoice) bool {
	switch purpose {
	case purposeFull, PurposeConversion:
		return true
	case PurposeProfileAmendment:
		return !slices.ContainsFunc(choices, func(c countrypack.TaxChoice) bool {
			return c.RequestedStart == "" || c.RequestedStart == countrypack.ReasonRequestedStartCompletion
		})
	default:
		return false
	}
}

// TaxChoiceFacts maps a profile snapshot onto the section 4 rule inputs. It
// never carries identity or candidate data.
func TaxChoiceFacts(profile Profile, today string, initial, skipStart bool) countrypack.TaxChoiceFacts {
	turnover := ""
	if profile.AnnualTurnover != nil {
		turnover = profile.AnnualTurnover.String()
	}
	employees := 0
	if profile.EmployeeCount != nil {
		employees = *profile.EmployeeCount
	}
	openBranches := make(map[string]bool, len(profile.Branches))
	for _, branch := range profile.Branches {
		openBranches[branch.Reference] = branch.OpeningDate <= today && (branch.ClosingDate == "" || today < branch.ClosingDate)
	}
	return countrypack.TaxChoiceFacts{
		OpenBranches:      openBranches,
		Individual:        profile.GivenNames != nil && profile.LegalForm == nil,
		LegalForm:         profileString(profile.LegalForm),
		SimplifiedVATOnly: profile.SimplifiedVATOnly || profile.DigitalVAT != nil,
		Resident:          profileString(profile.ResidenceStatus) == residenceResident,
		EconomicActivity:  profileFlag(profile.EconomicActivity),
		AnnualTurnover:    turnover,
		EmployeeCount:     employees,
		ImportIntent:      profileFlag(profile.ImportIntent),
		ExportIntent:      profileFlag(profile.ExportIntent),
		Initial:           initial,
		Today:             today,
		SkipStart:         skipStart,
	}
}

func profileString(value *string) string {
	if value == nil {
		return ""
	}
	return *value
}

func profileFlag(value *bool) bool {
	return value != nil && *value
}

// DefaultTaxChoices lists every enabled type for an evaluation that offers the
// eligible choices without a preselected start or voluntary election.
func DefaultTaxChoices(pack *countrypack.Pack) []countrypack.TaxChoice {
	choices := make([]countrypack.TaxChoice, 0, len(pack.Taxes.Types))
	for _, taxType := range pack.Taxes.Types {
		choices = append(choices, countrypack.TaxChoice{Type: taxType.Code})
	}
	return choices
}

// PrepareTaxChoices normalises defaults and rejects unknown, missing or
// duplicate types before rules are evaluated.
func PrepareTaxChoices(choices []countrypack.TaxChoice, pack *countrypack.Pack, initial bool, today string) ([]countrypack.TaxChoice, []FieldIssue) {
	normalized, _, issues := prepareTaxChoices(choices, pack, initial, today)
	return normalized, issues
}

func prepareTaxChoices(choices []countrypack.TaxChoice, pack *countrypack.Pack, initial bool, today string) ([]countrypack.TaxChoice, map[int]bool, []FieldIssue) {
	issues := issueList{}
	bad := map[int]bool{}
	normalized := make([]countrypack.TaxChoice, 0, len(choices))
	seen := map[[2]string]bool{}
	for i, choice := range choices {
		base := selectionPointerPrefix + strconv.Itoa(i)
		code := strings.TrimSpace(choice.Type)
		account := [2]string{code, choice.BranchReference}
		switch {
		case code == "":
			issues.add(base+"/type", "missing", "tax type is required")
			bad[i] = true
		case len(code) > 40:
			issues.add(base+"/type", "too_long", "tax type must be at most 40 characters")
			bad[i] = true
		case !pack.HasTaxType(code):
			issues.add(base+"/type", "unknown_code", "must be an enabled tax type")
			bad[i] = true
		case seen[account]:
			issues.add(base+"/type", "duplicate", "tax type may appear only once per account")
			bad[i] = true
		default:
			seen[account] = true
		}
		if len(choice.RequestedStart) > 40 {
			issues.add(base+"/requested_start", "too_long", "requested start must be at most 40 characters")
			bad[i] = true
		}
		tax, _ := pack.TaxDefinition(code)
		choice.RequestedStart = choice.StartDay(tax, initial, today)
		choice.Type = code
		normalized = append(normalized, choice)
	}
	return normalized, bad, issueSlice(issues)
}

// EvaluateTaxChoices returns the safe explainable decision for each prepared
// choice against profile.
func EvaluateTaxChoices(profile Profile, choices []countrypack.TaxChoice, pack *countrypack.Pack, today string, initial bool, opts ...countrypack.EvalOption) []countrypack.TaxDecision {
	return pack.EvaluateTaxChoices(choices, TaxChoiceFacts(profile, today, initial, false), opts...)
}

// ValidateTaxChoices checks a batch together and returns the normalised batch,
// every decision and per-choice validation issues. One invalid choice rejects
// the whole batch through the returned issues.
func ValidateTaxChoices(profile Profile, choices []countrypack.TaxChoice, pack *countrypack.Pack, today string, initial bool, opts ...countrypack.EvalOption) ([]countrypack.TaxChoice, []countrypack.TaxDecision, []FieldIssue) {
	normalized, bad, issues := prepareTaxChoices(choices, pack, initial, today)
	issues = append(issues, taxDetailIssues(profile, normalized, pack)...)
	facts := TaxChoiceFacts(profile, today, initial, false)
	decisions := pack.EvaluateTaxChoices(normalized, facts, opts...)
	for i, choice := range normalized {
		decision := decisions[i]
		if bad[i] {
			continue
		}
		base := selectionPointerPrefix + strconv.Itoa(i)
		switch {
		case decision.Outcome == countrypack.TaxOutcomeRefused:
			issues = append(issues, FieldIssue{
				Pointer: base,
				Reason:  selectionReason(decision, pack),
				Detail:  "selection is refused: " + strings.Join(decision.Reasons, ", "),
			})
		case decision.Outcome == countrypack.TaxOutcomeVoluntaryOnly && !choice.Voluntary:
			issues = append(issues, FieldIssue{
				Pointer: base + selectionVoluntaryPointerPart,
				Reason:  countrypack.ReasonVoluntaryElectionNeeded,
				Detail:  "voluntary election is required for this turnover band",
			})
		}
	}
	return normalized, decisions, issueSlice(issues)
}

// ValidateCompulsoryTaxChoices validates a compulsory request's selection
// batch against eligibility rules while applying the statutory start date
// instead of the ordinary backdating limits.
func ValidateCompulsoryTaxChoices(profile Profile, choices []countrypack.TaxChoice, pack *countrypack.Pack,
	statutoryStart, today string, opts ...countrypack.EvalOption) ([]countrypack.TaxChoice, []countrypack.TaxDecision, []FieldIssue) {
	normalized, bad, issues := prepareTaxChoices(choices, pack, false, today)
	issues = append(issues, taxDetailIssues(profile, normalized, pack)...)
	facts := TaxChoiceFacts(profile, today, false, true)
	decisions := pack.EvaluateTaxChoices(normalized, facts, opts...)
	for i := range normalized {
		normalized[i].RequestedStart = statutoryStart
		normalized[i].Voluntary = false
		decisions[i].RequestedStart = statutoryStart
		decision := decisions[i]
		if bad[i] {
			continue
		}
		if decision.Outcome == countrypack.TaxOutcomeRefused {
			issues = append(issues, FieldIssue{
				Pointer: selectionPointerPrefix + strconv.Itoa(i),
				Reason:  selectionReason(decision, pack),
				Detail:  "selection is refused: " + strings.Join(decision.Reasons, ", "),
			})
		}
		if decision.Outcome == countrypack.TaxOutcomeVoluntaryOnly {
			issues = append(issues, FieldIssue{
				Pointer: selectionPointerPrefix + strconv.Itoa(i),
				Reason:  selectionRefusedReason,
				Detail:  "selection is refused: compulsory registration requires proven liability above the voluntary band",
			})
		}
	}
	return normalized, decisions, issues
}

// RecheckTaxChoices re-evaluates existing selections against an amended
// profile without reapplying their original start date. Any invalidated
// selection blocks the amendment.
func RecheckTaxChoices(profile Profile, choices []countrypack.TaxChoice, pack *countrypack.Pack, today string, opts ...countrypack.EvalOption) []FieldIssue {
	if len(choices) == 0 {
		return []FieldIssue{}
	}
	facts := TaxChoiceFacts(profile, today, true, true)
	issues := taxDetailIssues(profile, choices, pack)
	for i, decision := range pack.EvaluateTaxChoices(choices, facts, opts...) {
		choice := choices[i]
		if decision.Outcome == countrypack.TaxOutcomeRefused {
			issues = append(issues, FieldIssue{
				Pointer: "/profile",
				Reason:  selectionInvalidatesReason,
				Detail:  "amended profile invalidates existing tax selection " + choice.Type + ": " + strings.Join(decision.Reasons, ", "),
			})
		}
		if decision.Outcome == countrypack.TaxOutcomeVoluntaryOnly && !choice.Voluntary {
			issues = append(issues, FieldIssue{
				Pointer: "/profile",
				Reason:  selectionInvalidatesReason,
				Detail:  "amended profile invalidates existing tax selection " + choice.Type + ": " + countrypack.ReasonVoluntaryElectionNeeded,
			})
		}
	}
	return issueSlice(issues)
}

func selectionReason(d countrypack.TaxDecision, pack *countrypack.Pack) string {
	if slices.Contains(d.Reasons, countrypack.ReasonStartNotAligned) {
		return countrypack.ReasonStartNotAligned
	}
	// Preserve the existing generic refusal for the shared horizon.
	if tax, _ := pack.TaxDefinition(d.Type); tax.StartHorizonDays != nil && slices.Contains(d.Reasons, countrypack.ReasonBeyondStartHorizon) {
		return countrypack.ReasonBeyondStartHorizon
	}
	if len(d.Reasons) > 0 && d.Reasons[0] == countrypack.ReasonPrerequisiteMissing {
		return countrypack.ReasonPrerequisiteMissing
	}
	return selectionRefusedReason
}
