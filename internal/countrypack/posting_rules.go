package countrypack

import (
	"cmp"
	"fmt"
	"slices"
)

const assessmentKind = "assessment"
const fxKind = "fx_difference"

// Roadmap section 4.3 defines the required vocabulary independently of the
// rules supplied by a pack. Sources and handlers belong to Accounting.
var movementKinds = []string{
	assessmentKind, "assessment_reversal",
	"payment", "payment_reversal",
	"allocation", "allocation_reversal",
	"reallocation", "reallocation_reversal",
	"interest", "interest_reversal",
	"late_payment_penalty", "late_payment_penalty_reversal",
	"late_filing_penalty", "late_filing_penalty_reversal",
	"penalty", "penalty_reversal",
	"waiver", "waiver_reversal",
	"adjustment", "adjustment_reversal",
	"write_off", "write_off_reinstatement",
	"suspense_clearance", "suspense_clearance_reversal",
	"dishonour_penalty", "dishonour_penalty_reversal",
	"set_off", "set_off_reversal",
	"refund", "refund_reversal",
	"refund_interest", "refund_interest_reversal",
	"tourist_refund", "tourist_refund_reversal",
	"verification_deposit", "verification_deposit_reversal",
	"plan_capital", "plan_capital_reversal",
	"plan_interest", "plan_interest_reversal",
	"plan_interest_recognition", "plan_interest_recognition_reversal",
	"ledger_voucher", "ledger_voucher_reversal",
	fxKind, "fx_difference_reversal",
	"impairment", "impairment_reversal",
	"closing",
}

// PostingKey describes a movement. Empty string selectors match any value.
// Credit assessments and exchange losses have their own rule sets.
type PostingKey struct {
	Kind             string `json:"kind"`
	TaxType          string `json:"taxType,omitempty"`
	Component        string `json:"component,omitempty"`
	BankAccount      string `json:"bankAccount,omitempty"`
	FXLoss           bool   `json:"fxLoss,omitempty"`
	CreditAssessment bool   `json:"creditAssessment,omitempty"`
}

// PostingRule selects the two chart leaves from From (inclusive) to Until
// (exclusive). Omitted bounds cover the corresponding end of the edition.
type PostingRule struct {
	PostingKey
	ID     string `json:"id"`
	From   string `json:"from,omitempty"`
	Until  string `json:"until,omitempty"`
	Debit  string `json:"debit"`
	Credit string `json:"credit"`
}

// ResolvePostingRule returns the unique most specific rule on the supplied day.
// Each matching nonempty selector adds one to specificity, independent of order.
func (p *Pack) ResolvePostingRule(key PostingKey, day string) (PostingRule, error) {
	if !validDay(day) || !p.dateWithinValidity(day) || !p.validPostingKey(key) {
		return PostingRule{}, ErrMissingPolicy
	}
	return resolvePostingRule(p.Accounting.PostingRules, key, day)
}

func (p *Pack) validPostingKey(key PostingKey) bool {
	return slices.Contains(movementKinds, key.Kind) && (!key.CreditAssessment || key.Kind == assessmentKind) &&
		(!key.FXLoss || key.Kind == fxKind) &&
		(key.TaxType == "" || p.HasTaxType(key.TaxType)) && validComponent(key.Component) &&
		(key.BankAccount == "" || slices.ContainsFunc(p.Accounting.BankAccounts, func(b BankAccount) bool {
			return b.Code == key.BankAccount
		}))
}

func (r PostingRule) specificity(key PostingKey, day string) int {
	if r.Kind != key.Kind || r.FXLoss != key.FXLoss || r.CreditAssessment != key.CreditAssessment || day < r.From || (r.Until != "" && day >= r.Until) {
		return -1
	}
	score := 0
	for _, pair := range [][2]string{{r.TaxType, key.TaxType}, {r.Component, key.Component}, {r.BankAccount, key.BankAccount}} {
		if pair[0] == "" {
			continue
		}
		if pair[0] != pair[1] {
			return -1
		}
		score++
	}
	return score
}

func resolvePostingRule(rules []PostingRule, key PostingKey, day string) (PostingRule, error) {
	var best PostingRule
	highest, tied := -1, ""
	for _, r := range rules {
		score := r.specificity(key, day)
		if score > highest {
			best, highest, tied = r, score, ""
		} else if score >= 0 && score == highest {
			tied = r.ID
		}
	}
	if highest < 0 {
		return PostingRule{}, ErrMissingPolicy
	}
	if tied != "" {
		return PostingRule{}, fmt.Errorf("ambiguous posting rules %q and %q", best.ID, tied)
	}
	return best, nil
}

func (p *Pack) checkPostingRules(accounts map[string]*ChartAccount) error {
	rules := p.Accounting.PostingRules
	if err := unique(rulesSetting, rules, func(r PostingRule) string { return r.ID }); err != nil {
		return err
	}
	byKind := make(map[string][]PostingRule)
	for _, r := range rules {
		if err := p.checkPostingRule(r, accounts); err != nil {
			return err
		}
		byKind[r.Kind] = append(byKind[r.Kind], r)
	}
	for _, kind := range movementKinds {
		if err := p.checkRuleCoverage(PostingKey{Kind: kind}, byKind[kind]); err != nil {
			return err
		}
	}
	if err := p.checkRuleCoverage(PostingKey{Kind: assessmentKind, CreditAssessment: true}, byKind[assessmentKind]); err != nil {
		return err
	}
	return p.checkRuleCoverage(PostingKey{Kind: fxKind, FXLoss: true}, byKind[fxKind])
}

func (p *Pack) checkPostingRule(r PostingRule, accounts map[string]*ChartAccount) error {
	if !validDetailCode(r.ID) || !p.validPostingKey(r.PostingKey) {
		return invalid(rulesSetting, fmt.Sprintf("invalid selector or ID for rule %q", r.ID))
	}
	interval := DatedRow[PostingKey]{From: cmp.Or(r.From, p.ValidFrom), Until: r.Until}
	if !interval.validInterval() || !p.dateWithinValidity(interval.From) {
		return invalid(rulesSetting, reasonInvalidDate)
	}
	for _, code := range []string{r.Debit, r.Credit} {
		if !accounts[code].postable() {
			return invalid(rulesSetting, fmt.Sprintf("rule %q requires an active leaf for account %q", r.ID, code))
		}
	}
	return nil
}

// Matching can change only at rule boundaries. Unmentioned component and bank
// values match exactly the same rules as an empty selector.
func (p *Pack) checkRuleCoverage(key PostingKey, rules []PostingRule) error {
	days := []string{p.ValidFrom}
	components, banks := []string{""}, []string{""}
	for _, r := range rules {
		components = append(components, r.Component)
		banks = append(banks, r.BankAccount)
		days = append(days, r.From, r.Until)
	}
	components, banks = distinctValues(components), distinctValues(banks)
	for _, day := range distinctValues(days) {
		if p.dateWithinValidity(day) {
			if err := p.checkSelectors(key, rules, day, components, banks); err != nil {
				return err
			}
		}
	}
	return nil
}

func distinctValues(values []string) []string {
	slices.Sort(values)
	return slices.Compact(values)
}

func (p *Pack) checkSelectors(key PostingKey, rules []PostingRule, day string, components, banks []string) error {
	for _, tax := range p.Taxes.Types {
		for _, component := range components {
			for _, bank := range banks {
				key.TaxType, key.Component, key.BankAccount = tax.Code, component, bank
				if _, err := resolvePostingRule(rules, key, day); err != nil {
					return fmt.Errorf("pack %s: %s for %s on %s: %w", rulesSetting, key.Kind, tax.Code, day, err)
				}
			}
		}
	}
	return nil
}
