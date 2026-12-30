package payments

import (
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/payments/remittance"
)

// StatementLine carries the booked entry and its remittance details.
type StatementLine struct {
	ID                int64
	EntryReference    string
	ValueOn           string
	AmountMinor       int64
	ReferenceText     string
	CreditorReference string
	Returned          bool
	Batch             bool
}

const (
	bankUnmatched        = "unmatched"
	bankAmountNotAllowed = "amount_not_allowed"
)

type bankLineResult struct {
	outcome string
	reason  string
	payment string
}

func unmatchedLine(reason string) bankLineResult {
	return bankLineResult{outcome: bankUnmatched, reason: reason}
}

// classify only forwards individual credits with a single verified reference.
func (line StatementLine) classify(matcher *remittance.Matcher) (string, bankLineResult) {
	switch {
	case line.AmountMinor < 0 && line.Returned:
		return "", bankLineResult{outcome: "return"}
	case line.AmountMinor < 0:
		return "", bankLineResult{outcome: "ignored"}
	case line.AmountMinor == 0:
		return "", unmatchedLine(bankAmountNotAllowed)
	case line.Batch:
		return "", unmatchedLine("batch_total")
	}
	refs := matcher.Read(line.CreditorReference, line.ReferenceText)
	switch len(refs) {
	case 0:
		return "", unmatchedLine(reasonPaymentReferenceInvalid)
	case 1:
		return refs[0].Value, bankLineResult{}
	default:
		return "", unmatchedLine("ambiguous_reference")
	}
}

func bankOrderRefusal(pack *countrypack.Pack, order storedPaymentOrder, line StatementLine) string {
	switch {
	case order.State != PaymentOrderStateIssued && order.State != PaymentOrderStatePartPaid:
		return string(domain.ReasonOrderClosed)
	case order.ValidUntil != "" && line.ValueOn >= order.ValidUntil:
		return string(domain.ReasonPaymentReferenceExpired)
	case line.ValueOn < order.ValidFrom:
		return "payment_reference_not_yet_valid"
	case order.Currency != pack.Currency:
		return "currency_mismatch"
	}
	rule, _ := paymentReferenceAmountRule(pack, order.Kind)
	if rule == AmountRuleOpen || (rule == AmountRuleExact && line.AmountMinor == order.AmountMinor) ||
		(rule == AmountRulePartialAllowed && line.AmountMinor <= order.AmountMinor) {
		return ""
	}
	return bankAmountNotAllowed
}
