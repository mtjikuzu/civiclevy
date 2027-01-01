package payments

import (
	"strings"

	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/payments/remittance"
)

// StatementLine carries a reported entry and its remittance details.
type StatementLine struct {
	ID                        int64
	Kind                      string
	EntryReference            string
	ValueOn                   string
	AmountMinor               int64
	ReferenceText             string
	CreditorReference         string
	ReturnReasonCode          string
	OriginalEntryReference    string
	OriginalEndToEndReference string
	Returned                  bool
	Batch                     bool
}

const (
	bankMatched              = "matched"
	bankAmountDiffers        = "amount_differs"
	bankUnmatched            = "unmatched"
	bankAmountNotAllowed     = "amount_not_allowed"
	bankReturnOutcome        = "return"
	bankReferenceMissing     = "payment_reference_missing"
	bankChannelNotInEffect   = "channel_not_in_effect"
	bankAmbiguousReference   = "ambiguous_reference"
	bankBatchTotal           = "batch_total"
	bankOrderNotFound        = "order_not_found"
	bankUnmatchedPayer       = "bank credit"
	bankReferenceNotYetValid = "payment_reference_not_yet_valid"
	bankCurrencyMismatch     = "currency_mismatch"
)

type bankLineResult struct {
	outcome     string
	reason      string
	payment     string
	returnClaim string
}

func unmatchedLine(reason string) bankLineResult {
	return bankLineResult{outcome: bankUnmatched, reason: reason}
}

func (line StatementLine) reportKind() string {
	// Older readers only supplied statements.
	if line.Kind == "" {
		return countrypack.BankReportStatement
	}
	return line.Kind
}

// Only individual credits can create or confirm a payment.
func (line StatementLine) classify() bankLineResult {
	switch {
	case line.AmountMinor < 0 && line.Returned:
		return bankLineResult{outcome: bankReturnOutcome}
	case line.AmountMinor < 0:
		return bankLineResult{outcome: "ignored"}
	case line.AmountMinor == 0:
		return unmatchedLine(bankAmountNotAllowed)
	case line.Batch:
		return unmatchedLine(bankBatchTotal)
	}
	return bankLineResult{}
}

// Provider reports identify individual credits by entry reference. Only an
// unambiguous remittance supplies an optional order for these credits.
func (line StatementLine) reference(matcher *remittance.Matcher, report bool) (string, bankLineResult) {
	refs := matcher.Read(line.CreditorReference, line.ReferenceText)
	switch {
	case len(refs) == 1:
		return refs[0].Value, bankLineResult{}
	case report:
		return "", bankLineResult{}
	case len(refs) == 0 && matcher.HasCandidate(line.CreditorReference, line.ReferenceText):
		return "", unmatchedLine(reasonPaymentReferenceInvalid)
	case len(refs) == 0:
		return "", unmatchedLine(bankReferenceMissing)
	default:
		return "", unmatchedLine(bankAmbiguousReference)
	}
}

// A later report confirms the original match even when it omits the
// remittance or the order has since closed.
func (line StatementLine) confirm(row storedPayment, clears bool) (bankLineResult, bool) {
	matched := bankLineResult{outcome: bankMatched, payment: row.Reference}
	switch {
	case row.State == PaymentStateCleared:
		return matched, false
	case row.State != PaymentStateReceived:
		return unmatchedLine(string(domain.ReasonInvalidState)), false
	case clears && line.AmountMinor != row.AmountMinor:
		return unmatchedLine(bankAmountDiffers), false
	case line.AmountMinor != row.AmountMinor:
		return unmatchedLine(string(domain.ReasonPaymentReferenceConflict)), false
	default:
		return matched, clears
	}
}

func bankOrderRefusal(pack *countrypack.Pack, order storedPaymentOrder, line StatementLine) string {
	switch {
	case order.State == PaymentOrderStateExpired:
		return string(domain.ReasonPaymentReferenceExpired)
	case order.State != PaymentOrderStateIssued && order.State != PaymentOrderStatePartPaid:
		return string(domain.ReasonOrderClosed)
	case order.ValidUntil != "" && line.ValueOn >= order.ValidUntil:
		return string(domain.ReasonPaymentReferenceExpired)
	case line.ValueOn < order.ValidFrom:
		return bankReferenceNotYetValid
	case order.Currency != pack.Currency:
		return bankCurrencyMismatch
	}
	rule, _ := paymentReferenceAmountRule(pack, order.Kind)
	// A liability order may be overpaid; the extra amount is named to the account on clearance.
	if rule == AmountRuleOpen || (rule == AmountRuleExact && line.AmountMinor == order.AmountMinor) ||
		(rule == AmountRulePartialAllowed &&
			(order.Kind == PaymentOrderKindLiability || line.AmountMinor <= order.AmountMinor)) {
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

func unmatchedPayerReference(ref, entry string) string {
	if strings.TrimSpace(ref) != "" {
		return ref
	}
	if strings.TrimSpace(entry) != "" {
		return entry
	}
	return bankUnmatchedPayer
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
