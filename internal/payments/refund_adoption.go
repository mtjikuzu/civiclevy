package payments

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/audit"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/paymentcontract"
)

const (
	accountReferenceField    = "account_reference"
	refundClaimAdoptedAction = "refund_claim_adopted"
	refundLedgerActive       = "active"
	refundLedgerConsumed     = "consumed"
	refundPayableRaised      = "raised"
)

type adoptedRefundRecord struct {
	claim     RefundClaim
	minor     int64
	setOffMin []int64
}

func (s *SenderFamilyService) adoptRefundInTx(ctx context.Context, tx pgx.Tx,
	actor auth.Principal, requestID, reference string,
) error {
	facts, err := s.refundLedger.RefundLedger(ctx, reference)
	if err != nil {
		return err
	}
	if _, err := loadRefundClaim(ctx, tx, reference); err == nil {
		return nil
	} else if !errors.Is(err, domain.ErrNotFound) {
		return err
	}
	if err := ensureRefundClaimAvailable(ctx, tx, facts.TaxpayerReference); err != nil {
		return err
	}
	now := s.clock.Now().UTC().Truncate(time.Microsecond)
	record, err := buildAdoptedRefundRecord(s.pack, reference, facts, now)
	if err != nil {
		return err
	}
	payout, err := selectAdoptedRefundPayoutAccount(ctx, tx, record.claim.TaxpayerReference)
	if err != nil {
		return err
	}
	record.claim.PayoutAccountReference = payout
	if err := insertAdoptedRefundClaim(ctx, tx, record.claim, record.minor, s.pack, actor); err != nil {
		return err
	}
	if len(record.setOffMin) > 0 {
		if err := recordRefundSetOffs(ctx, tx, record.claim, record.setOffMin); err != nil {
			return err
		}
	}
	return WriteHistory(ctx, tx, s.writer, HistoryChange{
		Record: audit.HistoryRecord{
			Target: record.claim.Reference, TargetKind: refundClaimKind, TargetRevision: 1,
			Action: refundClaimAdoptedAction, TaxpayerReference: record.claim.TaxpayerReference,
			NextState: record.claim.State, Actor: actor.ID, Office: string(actor.Office),
			Outcome: audit.OutcomeSuccess, BasisReference: s.pack.Edition,
			ChangedFields: []string{fieldState, accountReferenceField, "amount",
				"payout_account_reference", "refund_reference"},
			Channel: channelForPaymentActor(actor), CorrelationReference: requestID,
		},
		After: record.claim,
	})
}

func selectAdoptedRefundPayoutAccount(ctx context.Context, tx pgx.Tx, taxpayer string) (string, error) {
	var reference string
	err := tx.QueryRow(ctx, eligiblePayoutAccounts+`
		ORDER BY a.created_at DESC, a.reference LIMIT 1 FOR UPDATE OF a`,
		taxpayer, PayoutAccountStateVerified, PayoutAccountStateCoolingOff).Scan(&reference)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", domain.NewConflict(domain.ReasonPayoutAccountUnverified,
			refundPayoutPointer, "Choose a verified payout account.")
	}
	return reference, err
}

func buildAdoptedRefundRecord(pack *countrypack.Pack, reference string,
	facts RefundLedger, now time.Time,
) (adoptedRefundRecord, error) {
	if !adoptedRefundFactsMatch(pack, reference, facts) {
		return adoptedRefundRecord{}, domain.ErrUnavailable
	}
	amount, err := pack.Money(facts.Reservation.Amount)
	if err != nil || amount.MinorUnits() <= 0 {
		return adoptedRefundRecord{}, domain.ErrUnavailable
	}
	claim := RefundClaim{
		Reference: reference, TaxpayerReference: facts.TaxpayerReference,
		AccountReference: facts.AccountReference, TaxType: facts.TaxType,
		RegistrationReference: facts.RegistrationReference, Currency: pack.Currency,
		Amount: amount.String(), amountMinor: amount.MinorUnits(),
		fractionalDigits: pack.FractionalDigits, Intake: RefundIntakeClaim,
		RefundReference: reference, CreatedAt: now, Revision: 1,
	}
	if facts.Payable == nil && facts.Reservation.State == refundLedgerActive {
		claim.State = refundReserved
		return adoptedRefundRecord{claim: claim, minor: amount.MinorUnits()}, nil
	}
	if facts.Payable == nil || facts.Payable.State != refundPayableRaised ||
		facts.Reservation.State != refundLedgerConsumed || strings.TrimSpace(facts.VoucherNumber) == "" {
		return adoptedRefundRecord{}, domain.ErrUnavailable
	}
	return adoptRaisedRefund(pack, claim, facts)
}

func adoptedRefundFactsMatch(pack *countrypack.Pack, reference string, facts RefundLedger) bool {
	return pack != nil && facts.RefundReference == reference && facts.Reservation != nil &&
		strings.TrimSpace(facts.TaxpayerReference) != "" && strings.TrimSpace(facts.AccountReference) != "" &&
		strings.TrimSpace(facts.TaxType) != "" && facts.Currency == pack.Currency
}

func adoptRaisedRefund(pack *countrypack.Pack, claim RefundClaim,
	facts RefundLedger,
) (adoptedRefundRecord, error) {
	payable, err := pack.MoneyMinor(facts.Payable.Amount)
	interest, interestErr := pack.MoneyMinor(facts.Payable.Interest)
	if err != nil || interestErr != nil || payable <= interest {
		return adoptedRefundRecord{}, domain.ErrUnavailable
	}
	residual := payable - interest
	if residual <= 0 || residual > claim.amountMinor {
		return adoptedRefundRecord{}, domain.ErrUnavailable
	}
	lines, minors, sum, err := adoptedRefundSetOffs(pack, facts.SetOffs, claim.amountMinor)
	if err != nil || sum+residual != claim.amountMinor {
		return adoptedRefundRecord{}, domain.ErrUnavailable
	}
	claim.State = RefundClaimStateAwaitingFunding
	claim.VoucherNumber = strings.TrimSpace(facts.VoucherNumber)
	claim.residualMinor = &residual
	claim.NetResidual, err = refundNoticeMoney(claim.Currency, claim.fractionalDigits, residual)
	if err != nil {
		return adoptedRefundRecord{}, err
	}
	claim.SetOffs = lines
	return adoptedRefundRecord{claim: claim, minor: claim.amountMinor, setOffMin: minors}, nil
}

func adoptedRefundSetOffs(pack *countrypack.Pack, raw []RefundLedgerSetOff, ceiling int64,
) ([]paymentcontract.LiabilityAmount, []int64, int64, error) {
	lines := make([]paymentcontract.LiabilityAmount, 0, len(raw))
	minors := make([]int64, 0, len(raw))
	seen := make(map[string]bool, len(raw))
	total := int64(0)
	for _, item := range raw {
		reference := strings.TrimSpace(item.LiabilityReference)
		minor, err := pack.MoneyMinor(item.Amount)
		if reference == "" || reference != item.LiabilityReference || seen[reference] ||
			err != nil || minor <= 0 || minor > ceiling-total {
			return nil, nil, 0, domain.ErrUnavailable
		}
		money, err := domain.NewMoney(pack.Currency, pack.FractionalDigits, minor)
		if err != nil {
			return nil, nil, 0, domain.ErrUnavailable
		}
		seen[reference] = true
		total += minor
		minors = append(minors, minor)
		lines = append(lines, paymentcontract.LiabilityAmount{
			LiabilityReference: reference, Amount: money.String(),
		})
	}
	return lines, minors, total, nil
}

func insertAdoptedRefundClaim(ctx context.Context, tx pgx.Tx, claim RefundClaim,
	minor int64, pack *countrypack.Pack, actor auth.Principal,
) error {
	_, err := tx.Exec(ctx, `INSERT INTO payments.refund_claim
		(reference,taxpayer,account_reference,tax_type,payout_account_reference,amount_minor,
		 currency,fractional_digits,intake,state,refund_reference,registration_reference,
		 requested_by,created_at,pack_version,net_residual_minor,voucher_number,revision)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$1,NULLIF($11,''),$12,$13,$14,$15,NULLIF($16,''),1)`,
		claim.Reference, claim.TaxpayerReference, claim.AccountReference, claim.TaxType,
		claim.PayoutAccountReference, minor, claim.Currency, pack.FractionalDigits,
		RefundIntakeClaim, claim.State, claim.RegistrationReference, actor.ID,
		claim.CreatedAt, pack.Edition, claim.residualMinor, claim.VoucherNumber)
	return err
}
