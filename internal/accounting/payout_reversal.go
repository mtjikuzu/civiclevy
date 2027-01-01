package accounting

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/paymentcontract"
)

// Posting kinds for reversals of bank credits.
const (
	TouristReversalKind = "tourist_refund_reversal"
	DepositReversalKind = "verification_deposit_reversal"
)

// PayoutReversalHandlers reverse only a matched Payments credit. The caller
// cannot supply chart accounts or pick a different paying bank.
func PayoutReversalHandlers(st *Store, c clock.Clock, pack *countrypack.Pack, publish publishRefusal, applied publishInstructionApplied) []MovementHandler {
	handler := func(kind, original, message string) MovementHandler {
		return MovementHandler{Kind: kind, Handle: func(ctx context.Context, in MovementInstruction) error {
			r, minor, err := reversalPayment(in, pack.FractionalDigits)
			if err != nil {
				return err
			}
			post := generalPosting{kind: kind, message: message, reference: r.PaymentReference, eventID: in.EventID, minor: minor}
			return st.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
				now := c.Now()
				err := post.matchCredit(ctx, tx, original, pack.Currency)
				if errors.Is(err, pgx.ErrNoRows) {
					return post.refuse(ctx, tx, now, "payout_credit_mismatch", publish)
				}
				if err != nil {
					return err
				}
				return post.apply(ctx, tx, pack, now, publish, applied)
			})
		}}
	}
	return []MovementHandler{
		handler(TouristReversalKind, TouristRefundKind, paymentcontract.TouristReversalAction),
		handler(DepositReversalKind, VerificationDepositKind, paymentcontract.DepositReversalAction),
	}
}

func reversalPayment(in MovementInstruction, digits int) (*paymentcontract.PayoutReversal, int64, error) {
	r, ok := in.Payment.(*paymentcontract.PayoutReversal)
	if !ok || r == nil || in.EventID == "" || !paymentcontract.Valid(r) {
		return nil, 0, domain.ErrMalformedPayload
	}
	_, minor, err := domain.ParseMoneyInput(r.Amount, digits)
	if err != nil || minor <= 0 {
		return nil, 0, domain.ErrMalformedPayload
	}
	return r, minor, nil
}

func (p *generalPosting) matchCredit(ctx context.Context, tx pgx.Tx, original, currency string) error {
	var debit, credit string
	err := tx.QueryRow(ctx, `SELECT e.id, c.bank_account, c.ledger_account, d.ledger_account
		FROM ledger_entry e
		JOIN ledger_line c ON c.entry_id=e.id AND c.side='credit' AND c.bank_account<>''
		JOIN ledger_line d ON d.entry_id=e.id AND d.side='debit' AND d.bank_account=''
		WHERE e.source=$1 AND e.kind=$2 AND e.business_reference=$3 AND e.currency=$4
		AND c.amount_minor=$5 AND d.amount_minor=$5 AND (SELECT count(*) FROM ledger_line WHERE entry_id=e.id)=2`,
		paymentcontract.Source, original, p.reference, currency, p.minor).Scan(&p.reverses, &p.bank, &debit, &credit)
	if err != nil {
		return err
	}
	p.digest = paidRefundDigest(p.reference, currency, p.minor, p.bank)
	p.resolve = func(pack *countrypack.Pack, day string) (countrypack.PostingRule, string, error) {
		rule, err := pack.ResolvePostingRule(countrypack.PostingKey{Kind: p.kind, BankAccount: p.bank}, day)
		if err == nil && (rule.Debit != debit || rule.Credit != credit) {
			return rule, "payout_reversal_mismatch", nil
		}
		return rule, "", err
	}
	return nil
}
