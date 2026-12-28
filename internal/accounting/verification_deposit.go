package accounting

import (
	"context"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/paymentcontract"
)

// VerificationDepositKind books a small deposit paid to verify a payout account.
const VerificationDepositKind = "verification_deposit"

const (
	verificationDepositReversalKind = "verification_deposit_reversal"
	verificationDepositPaid         = paymentcontract.VerificationDepositAction
	// VerificationDepositAmountExceedsLimit is the refusal reason above the pack maximum.
	VerificationDepositAmountExceedsLimit = "amount_exceeds_limit"
)

// VerificationDepositHandler consumes paid verification deposits from Payments.
// The instruction supplies no value date, so use the recording day in the pack's zone.
func VerificationDepositHandler(st *Store, c clock.Clock, pack *countrypack.Pack, publish publishRefusal,
	publishApplied publishInstructionApplied,
) MovementHandler {
	return MovementHandler{Kind: VerificationDepositKind, Handle: func(ctx context.Context, in MovementInstruction) error {
		paid, ok := in.Payment.(*paymentcontract.VerificationDepositPaid)
		if !ok || paid == nil || in.EventID == "" || !paymentcontract.Valid(paid) {
			return domain.ErrMalformedPayload
		}
		_, minor, err := domain.ParseMoneyInput(paid.Amount, pack.FractionalDigits)
		if err != nil || minor <= 0 {
			return domain.ErrMalformedPayload
		}
		post := generalPosting{
			kind: VerificationDepositKind, message: verificationDepositPaid, reference: paid.DepositReference,
			bank: paid.BankAccount, minor: minor, eventID: in.EventID,
			digest: paidRefundDigest(paid.DepositReference, pack.Currency, minor, paid.BankAccount),
			resolve: func(pack *countrypack.Pack, day string) (countrypack.PostingRule, string, error) {
				return resolveVerificationDeposit(pack, paid.BankAccount, minor, day)
			},
		}
		return st.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
			return post.apply(ctx, tx, pack, c.Now(), publish, publishApplied)
		})
	}}
}

func resolveVerificationDeposit(pack *countrypack.Pack, bank string, minor int64, day string) (countrypack.PostingRule, string, error) {
	limit, err := pack.VerificationDepositMaxMinor()
	if err != nil {
		return countrypack.PostingRule{}, "", err
	}
	if minor > limit {
		return countrypack.PostingRule{}, VerificationDepositAmountExceedsLimit, nil
	}
	rule, err := pack.ResolvePostingRule(countrypack.PostingKey{Kind: VerificationDepositKind, BankAccount: bank}, day)
	if err != nil {
		return rule, "", err
	}
	if !verificationDepositRuleMatches(pack, bank, rule) {
		return rule, "", countrypack.ErrMissingPolicy
	}
	return rule, "", nil
}

func verificationDepositRuleMatches(pack *countrypack.Pack, bankCode string, rule countrypack.PostingRule) bool {
	paidFrom := slices.ContainsFunc(pack.Accounting.BankAccounts, func(bank countrypack.BankAccount) bool {
		return bank.Code == bankCode && bank.ChartAccount == rule.Credit
	})
	expense := slices.ContainsFunc(pack.Accounting.Chart, func(account countrypack.ChartAccount) bool {
		return account.Code == rule.Debit && account.Class == "expense"
	})
	return paidFrom && expense
}
