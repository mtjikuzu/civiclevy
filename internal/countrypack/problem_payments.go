package countrypack

import (
	"math/big"

	"github.com/mtjikuzu/civiclevy/internal/domain"
)

// DishonourBand applies to the entire payment from this inclusive lower
// bound up to the next band. The floor cannot raise the fee above the payment.
type DishonourBand struct {
	From  string         `json:"from"`
	Rate  domain.Decimal `json:"rate"`
	Floor string         `json:"floor"`
}

const problemPaymentsSetting = "accounting.problemPayments"

func (p *Pack) checkProblemPayments() error {
	rows := p.Accounting.ProblemPayments
	if err := rows.validate(p, problemPaymentsSetting); err != nil {
		return err
	}
	for _, row := range rows {
		if len(row.Value) == 0 {
			return invalid(problemPaymentsSetting, reasonMissingCode)
		}
		if err := p.validateDishonourBands(row.Value); err != nil {
			return err
		}
	}
	return nil
}

func (p *Pack) validateDishonourBands(bands []DishonourBand) error {
	previous := int64(-1)
	for i, band := range bands {
		from, err := p.MoneyMinor(band.From)
		if err != nil || (i == 0 && from != 0) || from <= previous {
			return invalid(problemPaymentsSetting, reasonInvalidThreshold)
		}
		previous = from
		if _, err := p.MoneyMinor(band.Floor); err != nil {
			return invalid(problemPaymentsSetting, reasonInvalidThreshold)
		}
		rate, ok := new(big.Rat).SetString(band.Rate.String())
		if !ok || rate.Cmp(big.NewRat(1, 1)) > 0 {
			return invalid(problemPaymentsSetting, reasonImpossibleRange)
		}
	}
	return nil
}

// DishonourPenalty returns the fee and the dated rule used on the reversal day.
func (p *Pack) DishonourPenalty(day string, minor int64) (domain.Money, string, error) {
	row, err := p.Accounting.ProblemPayments.Lookup(p, day)
	if err != nil {
		return domain.Money{}, "", err
	}
	for i := len(row.Value) - 1; i >= 0; i-- {
		band := row.Value[i]
		from, err := p.MoneyMinor(band.From)
		if err != nil {
			return domain.Money{}, "", err
		}
		if minor >= from {
			fee, err := band.fee(p, minor)
			return fee, row.ID, err
		}
	}
	return domain.Money{}, "", ErrMissingPolicy
}

func (b DishonourBand) fee(p *Pack, minor int64) (domain.Money, error) {
	amount, err := domain.NewMoney(p.Currency, p.FractionalDigits, minor)
	if err != nil {
		return domain.Money{}, err
	}
	proportional, err := amount.Multiply(b.Rate, p.Rounding)
	if err != nil {
		return domain.Money{}, err
	}
	floor, err := p.MoneyMinor(b.Floor)
	if err != nil {
		return domain.Money{}, err
	}
	return domain.NewMoney(p.Currency, p.FractionalDigits, min(minor, max(floor, proportional.MinorUnits())))
}
