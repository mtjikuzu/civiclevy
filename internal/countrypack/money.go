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

// VATThresholds holds the two eligibility boundaries in pack currency.
type VATThresholds struct {
	VoluntaryFrom string `json:"voluntaryFrom"`
	DirectFrom    string `json:"directFrom"`
}

func (p *Pack) vatRows() DatedTable[VATThresholds] {
	vat := p.Taxes.VAT
	if vat.Thresholds != nil {
		return vat.Thresholds
	}
	// Preserve the legacy JSON and checksum by projecting the pair only on read.
	return DatedTable[VATThresholds]{{ID: vat.Edition, From: p.ValidFrom, Value: VATThresholds{VoluntaryFrom: vat.VoluntaryFrom, DirectFrom: vat.DirectFrom}}}
}

func (p *Pack) checkVATRows() error {
	vat := p.Taxes.VAT
	if vat.Thresholds != nil && (vat.VoluntaryFrom != "" || vat.DirectFrom != "") {
		return invalid("taxes.vat", "cannot combine dated and undated thresholds")
	}
	rows := p.vatRows()
	if err := rows.validate(p, "taxes.vat.thresholds"); err != nil {
		return err
	}
	for _, row := range rows {
		if _, _, err := p.vatThresholds(row.Value); err != nil {
			return err
		}
	}
	return nil
}

func (p *Pack) vatThresholds(pair VATThresholds) (domain.Money, domain.Money, error) {
	voluntary, err := p.Money(pair.VoluntaryFrom)
	if err != nil {
		return domain.Money{}, domain.Money{}, invalid("taxes.vat.voluntaryFrom", reasonInvalidThreshold)
	}
	direct, err := p.Money(pair.DirectFrom)
	if err != nil {
		return domain.Money{}, domain.Money{}, invalid("taxes.vat.directFrom", reasonInvalidThreshold)
	}
	if order, err := voluntary.Compare(direct); err != nil || order >= 0 {
		return domain.Money{}, domain.Money{}, invalid("taxes.vat", reasonUnorderedThresholds)
	}
	return voluntary, direct, nil
}
