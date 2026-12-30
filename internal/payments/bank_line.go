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

// Provider reports identify individual credits by entry reference. The
// remittance may still supply an order, but only when it is unambiguous.
func (line StatementLine) classify(matcher *remittance.Matcher, report bool) (string, bankLineResult) {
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
	switch {
	case len(refs) == 1:
		return refs[0].Value, bankLineResult{}
	case report:
		return "", bankLineResult{}
	case len(refs) == 0:
		return "", unmatchedLine(reasonPaymentReferenceInvalid)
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

func settlementValue(pack *countrypack.Pack, channel countrypack.PaymentChannel, line StatementLine, ref string) paymentValue {
	return paymentValue{
		Channel: channel.Code, BankAccount: channel.BankAccount, ValueOn: line.ValueOn,
		PaymentReference: ref, PayerReference: line.EntryReference, Currency: pack.Currency,
		PackVersion: pack.Edition, AmountMinor: line.AmountMinor, FractionalDigits: pack.FractionalDigits,
		Identity: paymentIdentity{
			Kind: paymentIdentityProvider, Provider: channel.Provider, ProviderReference: line.EntryReference,
		},
	}
}

// A booked credit confirms a callback even when the bank's value day or
// remittance differs. Preserve the original payment and its order allocation.
func (cmd paymentCommand) matchesExisting(row storedPayment) bool {
	if !cmd.settlement {
		return row.matches(cmd.value)
	}
	return row.Part.matches(cmd.value.Identity) && row.Channel == cmd.value.Channel &&
		row.BankAccount == cmd.value.BankAccount && row.AmountMinor == cmd.value.AmountMinor &&
		row.Currency == cmd.value.Currency && row.FractionalDigits == cmd.value.FractionalDigits
}
