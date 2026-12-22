package countrypack

import (
	"strings"

	"github.com/mtjikuzu/civiclevy/internal/domain"
)

func parseMoneyMinor(s string, fracDigits int) (int64, error) {
	_, minor, err := domain.ParseMoneyInput(strings.TrimSpace(s), fracDigits)
	return minor, err
}

// Money parses a nonnegative amount in the pack's currency and scale.
func (p *Pack) Money(input string) (domain.Money, error) {
	minor, err := p.MoneyMinor(input)
	if err != nil {
		return domain.Money{}, err
	}
	return domain.NewMoney(p.Currency, p.FractionalDigits, minor)
}

// vatThresholds validates the pair both at load time and before evaluation.
func (p *Pack) vatThresholds() (domain.Money, domain.Money, error) {
	voluntary, err := p.Money(p.Taxes.VAT.VoluntaryFrom)
	if err != nil {
		return domain.Money{}, domain.Money{}, invalid("taxes.vat.voluntaryFrom", reasonInvalidThreshold)
	}
	direct, err := p.Money(p.Taxes.VAT.DirectFrom)
	if err != nil {
		return domain.Money{}, domain.Money{}, invalid("taxes.vat.directFrom", reasonInvalidThreshold)
	}
	if order, err := voluntary.Compare(direct); err != nil || order >= 0 {
		return domain.Money{}, domain.Money{}, invalid("taxes.vat", reasonUnorderedThresholds)
	}
	return voluntary, direct, nil
}
