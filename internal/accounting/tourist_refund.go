package accounting

import (
	"context"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/paymentcontract"
)

// TouristRefundKind books a paid claim entirely on the general ledger.
const TouristRefundKind = "tourist_refund"

const touristRefundPaid = "tourist_refund_paid"

type publishRefusal func(context.Context, pgx.Tx, string, time.Time, InstructionRefused) error

// TouristRefundHandler consumes paid evidence from Payments. The instruction
// supplies no value date, so use the recording day in the pack's zone.
func TouristRefundHandler(st *Store, c clock.Clock, pack *countrypack.Pack, publish publishRefusal,
	publishApplied publishInstructionApplied,
) MovementHandler {
	return MovementHandler{Kind: TouristRefundKind, Handle: func(ctx context.Context, in MovementInstruction) error {
		paid, ok := in.Payment.(*paymentcontract.TouristRefundPaid)
		if !ok || paid == nil || in.EventID == "" || !paymentcontract.Valid(paid) {
			return domain.ErrMalformedPayload
		}
		_, minor, err := domain.ParseMoneyInput(paid.Amount, pack.FractionalDigits)
		if err != nil {
			return domain.ErrMalformedPayload
		}
		ref := paymentcontract.TouristPaymentReference(paid.ClaimReference, paid.Attempt)
		claim := generalPosting{
			kind: TouristRefundKind, message: touristRefundPaid, reference: ref,
			bank: paid.BankAccount, minor: minor, eventID: in.EventID,
			digest: paidRefundDigest(ref, pack.Currency, minor, paid.BankAccount),
			resolve: func(pack *countrypack.Pack, day string) (countrypack.PostingRule, string, error) {
				rule, err := pack.ResolvePostingRule(countrypack.PostingKey{Kind: TouristRefundKind, BankAccount: paid.BankAccount}, day)
				if err == nil && !refundBankMatches(pack, paid.BankAccount, rule.Credit) {
					return rule, "", countrypack.ErrMissingPolicy
				}
				return rule, "", err
			},
		}
		return st.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
			return claim.apply(ctx, tx, pack, c.Now(), publish, publishApplied)
		})
	}}
}

func refundBankMatches(pack *countrypack.Pack, code, cash string) bool {
	return slices.ContainsFunc(pack.Accounting.BankAccounts, func(bank countrypack.BankAccount) bool {
		return bank.Code == code && bank.Purpose == refundKind && bank.ChartAccount == cash
	})
}
