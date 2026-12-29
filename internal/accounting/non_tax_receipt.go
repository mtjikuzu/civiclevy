package accounting

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/paymentcontract"
)

// NonTaxReceiptKind books cleared non-tax revenue entirely on the general ledger.
const NonTaxReceiptKind = "non_tax_receipt"

const (
	nonTaxReceiptReversalKind = "non_tax_receipt_reversal"
	// RevenueCodeUnknown is the refusal reason for a revenue code absent from the pack.
	RevenueCodeUnknown = "revenue_code_unknown"
)

func (p journalPoster) applyNonTaxReceipt(ctx context.Context, tx pgx.Tx, in MovementInstruction,
	publish publishRefusal, publishApplied publishInstructionApplied,
) error {
	r := in.receipt
	if r == nil || r.Target == nil || r.Target.Purpose != paymentcontract.PurposeNonTax {
		return domain.ErrMalformedPayload
	}
	key := instructionKey{in.Source, paymentcontract.ActionPaymentCleared, r.PaymentReference}
	prior, err := key.lookup(ctx, tx)
	if err != nil || prior.digest == r.digest {
		return err
	}
	if prior.digest != "" {
		return key.refuse(ctx, tx, in.EventID, "instruction_reference_conflict", NonTaxReceiptKind, p.clock.Now(), publish)
	}
	if _, ok := p.pack.RevenueAccount(r.Target.RevenueCode); !ok {
		return key.refuse(ctx, tx, in.EventID, RevenueCodeUnknown, NonTaxReceiptKind, p.clock.Now(), publish)
	}
	v, err := r.value(p.pack)
	if err != nil {
		return err
	}
	if v.reason != "" {
		return key.refuse(ctx, tx, in.EventID, v.reason, NonTaxReceiptKind, p.clock.Now(), publish)
	}
	j, err := p.postJournal(ctx, tx, journalRequest{
		Actor: paymentcontract.Source, Correlation: r.PaymentReference,
		Entries: []postingEntry{{
			MovementInstruction: MovementInstruction{Kind: NonTaxReceiptKind, Source: paymentcontract.Source},
			BusinessReference:   r.PaymentReference, EffectiveOn: r.ValueDate,
			RevenueCode: r.Target.RevenueCode,
			Parts: []postingPart{{
				Amount: v.amount, BankAccount: r.BankAccount, RevenueCode: r.Target.RevenueCode,
			}},
		}},
	})
	if err != nil {
		return err
	}
	if err := p.recordBankEntryReference(ctx, tx, j.EntryIDs[0], r); err != nil {
		return err
	}
	if err := key.recordApplied(ctx, tx, r.digest, j.ID, j.RecordedAt); err != nil {
		return err
	}
	applied, err := BuildInstructionApplied(paymentcontract.ActionPaymentCleared, r.PaymentReference, r.PaymentReference)
	if err != nil {
		return err
	}
	return publishApplied(ctx, tx, j.RecordedAt, applied)
}

func (p journalPoster) nonTaxReceiptRule(part postingPart) (countrypack.PostingRule, error) {
	bank, ok := bankLedgerAccount(p.pack, part.BankAccount)
	if !ok {
		return countrypack.PostingRule{}, countrypack.ErrMissingPolicy
	}
	revenue, ok := p.pack.RevenueAccount(part.RevenueCode)
	if !ok {
		return countrypack.PostingRule{}, countrypack.ErrMissingPolicy
	}
	return countrypack.PostingRule{
		ID: "non_tax_receipt",
		PostingKey: countrypack.PostingKey{
			Kind: NonTaxReceiptKind, BankAccount: part.BankAccount,
		},
		Debit: bank, Credit: revenue,
	}, nil
}
