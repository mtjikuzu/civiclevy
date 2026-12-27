package accounting

import (
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/paymentcontract"
)

const (
	receiptApplied   = "applied"
	fxDifferenceKind = "fx_difference"
	fxRateMissing    = "fx_rate_missing"
)

type receiptValue struct {
	amount, settled                        domain.Money
	originalCurrency, originalAmount, rate string
	difference                             domain.Money
	loss                                   bool
	reason                                 string
}

// The sender expresses both amounts at pack scale. Only the translated
// amount (or the actual settlement held in suspense) reaches the journal.
func (r PaymentCleared) value(pack *countrypack.Pack) (receiptValue, error) {
	amount, err := pack.Money(r.Amount)
	if err != nil {
		return receiptValue{}, domain.ErrMalformedPayload
	}
	v := receiptValue{amount: amount}
	if r.SettledAmount != nil {
		v.settled, err = pack.Money(*r.SettledAmount)
		if err != nil {
			return receiptValue{}, domain.ErrMalformedPayload
		}
	}
	if r.Currency == pack.Currency {
		return v, nil
	}
	v.originalCurrency, v.originalAmount = r.Currency, r.Amount
	rate, ok := pack.Accounting.FX.Rates[r.Currency][r.ValueDate]
	if !ok {
		v.reason, v.amount = fxRateMissing, v.settled
		return v, nil
	}
	v.rate = rate.String()
	v.amount, err = amount.Multiply(rate, pack.Rounding)
	if err != nil || v.amount.MinorUnits() == 0 {
		return receiptValue{}, domain.ErrMalformedPayload
	}
	if r.SettledAmount != nil {
		err = v.compareSettlement(pack)
	}
	return v, err
}

func (v *receiptValue) compareSettlement(pack *countrypack.Pack) error {
	tolerance, err := pack.MoneyMinor(pack.Accounting.FX.Tolerance.String())
	if err != nil {
		return err
	}
	// Both values are positive, so their distance fits in signed minor units.
	delta := v.settled.MinorUnits() - v.amount.MinorUnits()
	if delta < 0 {
		v.loss = true
		delta = -delta
	}
	if delta > tolerance {
		v.difference, err = domain.NewMoney(pack.Currency, pack.FractionalDigits, delta)
	}
	return err
}

func (v receiptValue) state() string {
	if v.reason != "" {
		return "suspense"
	}
	return receiptApplied
}

func (r PaymentCleared) entries(v receiptValue, part postingPart) []postingEntry {
	entries := []postingEntry{{
		MovementInstruction: MovementInstruction{Kind: paymentKind, Source: paymentcontract.Source},
		BusinessReference:   r.PaymentReference, EffectiveOn: r.ValueDate, Reason: v.reason,
		Parts: []postingPart{part},
	}}
	if v.difference.MinorUnits() > 0 {
		entries = append(entries, postingEntry{
			MovementInstruction: MovementInstruction{Kind: fxDifferenceKind, Source: accountingSource},
			BusinessReference:   r.PaymentReference, EffectiveOn: r.ValueDate,
			Parts: []postingPart{{Amount: v.difference, BankAccount: r.BankAccount, FXLoss: v.loss}},
		})
	}
	return entries
}
