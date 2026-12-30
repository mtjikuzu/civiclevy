package payments

import (
	"time"

	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

const refundClaimListReadReason = "refund_claims_listed"

// RefundClaimSetOff is one liability the ledger cleared for a refund claim.
type RefundClaimSetOff struct {
	LiabilityReference string `json:"liability_reference"`
	TaxType            string `json:"tax_type"`
	Amount             string `json:"amount"`
}

// RefundClaimPayout is the residual payable the ledger raised for a claim.
type RefundClaimPayout struct {
	AccountReference string `json:"account_reference"`
	Amount           string `json:"amount"`
	State            string `json:"state"`
}

// RefundClaimSummary is one claim in a taxpayer's refund claim list with the
// ledger set-offs, net residual, delay interest, payout and age in days.
type RefundClaimSummary struct {
	Reference              string              `json:"reference"`
	TaxpayerReference      string              `json:"taxpayer_reference"`
	AccountReference       string              `json:"account_reference"`
	TaxType                string              `json:"tax_type"`
	PayoutAccountReference string              `json:"payout_account_reference"`
	Amount                 string              `json:"amount"`
	Currency               string              `json:"currency"`
	State                  string              `json:"state"`
	SetOffs                []RefundClaimSetOff `json:"set_offs"`
	Residual               string              `json:"residual"`
	Interest               string              `json:"interest"`
	Payout                 *RefundClaimPayout  `json:"payout,omitempty"`
	AgeDays                int                 `json:"age_days"`
	CreatedAt              time.Time           `json:"created_at"`
	Revision               int                 `json:"revision"`
}

type refundClaimSummaryInput struct {
	Claim  storedRefundClaim
	Ledger RefundLedger
	Pack   *countrypack.Pack
	Now    time.Time
}

func buildRefundClaimSummary(in refundClaimSummaryInput) (RefundClaimSummary, error) {
	claim, pack := in.Claim, in.Pack
	if pack == nil || claim.Currency != pack.Currency || claim.FractionalDigits != pack.FractionalDigits {
		return RefundClaimSummary{}, domain.ErrUnavailable
	}
	amount, err := domain.NewMoney(claim.Currency, claim.FractionalDigits, claim.AmountMinor)
	if err != nil {
		return RefundClaimSummary{}, domain.ErrUnavailable
	}
	setOffs, total, err := refundClaimSetOffs(in.Ledger.SetOffs, pack)
	if err != nil {
		return RefundClaimSummary{}, err
	}
	residual, err := amount.Sub(total)
	if err != nil || residual.MinorUnits() < 0 {
		return RefundClaimSummary{}, domain.ErrUnavailable
	}
	// The confirmed payable also reflects agency deductions, which are
	// separate from the ledger's tax liability lines.
	if claim.ResidualMinor != nil {
		residual, err = domain.NewMoney(claim.Currency, claim.FractionalDigits, *claim.ResidualMinor)
		if err != nil {
			return RefundClaimSummary{}, err
		}
	}
	interest, err := refundClaimInterest(in.Ledger.Payable, pack)
	if err != nil {
		return RefundClaimSummary{}, err
	}
	payout, err := refundClaimPayout(claim.PayoutAccountReference, in.Ledger.Payable, pack)
	if err != nil {
		return RefundClaimSummary{}, err
	}
	return RefundClaimSummary{
		Reference: claim.Reference, TaxpayerReference: claim.Taxpayer,
		AccountReference: claim.AccountReference, TaxType: claim.TaxType,
		PayoutAccountReference: claim.PayoutAccountReference, Amount: amount.String(),
		Currency: claim.Currency, State: claim.State, SetOffs: setOffs, Residual: residual.String(),
		Interest: interest, Payout: payout, AgeDays: refundClaimAgeDays(pack, claim.CreatedAt, in.Now),
		CreatedAt: claim.CreatedAt.UTC(), Revision: claim.Revision,
	}, nil
}

func refundClaimSetOffs(raw []RefundLedgerSetOff, pack *countrypack.Pack) ([]RefundClaimSetOff, domain.Money, error) {
	total, err := domain.NewMoney(pack.Currency, pack.FractionalDigits, 0)
	if err != nil {
		return nil, domain.Money{}, domain.ErrUnavailable
	}
	out := make([]RefundClaimSetOff, 0, len(raw))
	for _, item := range raw {
		minor, err := pack.MoneyMinor(item.Amount)
		if err != nil || minor <= 0 {
			return nil, domain.Money{}, domain.ErrUnavailable
		}
		amount, err := domain.NewMoney(pack.Currency, pack.FractionalDigits, minor)
		if err != nil {
			return nil, domain.Money{}, domain.ErrUnavailable
		}
		total, err = total.Add(amount)
		if err != nil {
			return nil, domain.Money{}, domain.ErrUnavailable
		}
		out = append(out, RefundClaimSetOff{
			LiabilityReference: item.LiabilityReference, TaxType: item.TaxType, Amount: amount.String(),
		})
	}
	return out, total, nil
}

func refundClaimInterest(payable *RefundLedgerPayable, pack *countrypack.Pack) (string, error) {
	minor := int64(0)
	if payable != nil {
		var err error
		minor, err = pack.MoneyMinor(payable.Interest)
		if err != nil {
			return "", domain.ErrUnavailable
		}
	}
	interest, err := domain.NewMoney(pack.Currency, pack.FractionalDigits, minor)
	if err != nil {
		return "", domain.ErrUnavailable
	}
	return interest.String(), nil
}

func refundClaimPayout(account string, payable *RefundLedgerPayable, pack *countrypack.Pack) (*RefundClaimPayout, error) {
	if payable == nil {
		return nil, nil
	}
	minor, err := pack.MoneyMinor(payable.Amount)
	if err != nil || payable.State == "" {
		return nil, domain.ErrUnavailable
	}
	amount, err := domain.NewMoney(pack.Currency, pack.FractionalDigits, minor)
	if err != nil {
		return nil, domain.ErrUnavailable
	}
	return &RefundClaimPayout{AccountReference: account, Amount: amount.String(), State: payable.State}, nil
}

func refundClaimAgeDays(pack *countrypack.Pack, createdAt, now time.Time) int {
	from, _ := time.Parse(time.DateOnly, countrypack.StatutoryDay(pack, createdAt))
	to, _ := time.Parse(time.DateOnly, countrypack.StatutoryDay(pack, now))
	if to.Before(from) {
		return 0
	}
	return int(to.Sub(from) / (24 * time.Hour))
}
