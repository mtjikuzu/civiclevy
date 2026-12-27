// Package calc computes balances from taxpayer lines at a common cutoff.
package calc

import (
	"errors"
	"math/big"

	"github.com/mtjikuzu/civiclevy/internal/domain"
)

// Ledger contains one taxpayer's lines in the pack currency and scale.
// The explicit unit also gives an empty ledger a monetary zero.
type Ledger struct {
	Currency string
	Scale    int
	Lines    []Line
}

// Period identifies a statutory tax period by its start and end days.
// The zero value denotes credit not assigned to a period.
type Period struct {
	Start, End string
}

// Journal sides for positive line amounts.
const (
	Debit  = "debit"
	Credit = "credit"
)

// Line is the taxpayer side of a posting. Mark both sides of movements
// on disputed, suspended or written-off debt as excluded from collection.
// Mark a line on a credit lot with CreditLot so a debit among them spends
// credit the taxpayer holds rather than raising collectable debt.
type Line struct {
	TaxType                string
	Period                 Period
	Side                   string
	Amount                 domain.Money
	ExcludedFromCollection bool
	CreditLot              bool
}

// PeriodBalance (CE-01) returns debits less credits for one tax period.
func (l Ledger) PeriodBalance(taxType string, period Period) (domain.Money, error) {
	return l.balance(func(line Line) bool {
		return line.TaxType == taxType && line.Period == period
	})
}

// TaxTypeBalance (CE-02) includes the net credit without a period.
func (l Ledger) TaxTypeBalance(taxType string) (domain.Money, error) {
	return l.balance(func(line Line) bool { return line.TaxType == taxType })
}

// ConsolidatedBalance (CE-03) nets all tax types for this taxpayer.
func (l Ledger) ConsolidatedBalance() (domain.Money, error) {
	return l.balance(func(Line) bool { return true })
}

func (l Ledger) balance(include func(Line) bool) (domain.Money, error) {
	var total big.Int
	err := l.each(func(line Line, minor int64) {
		if include(line) {
			total.Add(&total, big.NewInt(minor))
		}
	})
	if err != nil {
		return domain.Money{}, err
	}
	return l.money(&total)
}

// ExcludedDebt reports debt kept in the gross balance but held from collection.
func (l Ledger) ExcludedDebt() (domain.Money, error) {
	return l.balance(func(line Line) bool { return line.ExcludedFromCollection })
}

// CollectableArrears (CE-04) sums positive eligible period balances.
// Surplus credit cannot offset debt in another period or tax type.
func (l Ledger) CollectableArrears() (domain.Money, error) {
	return l.collectableDebt(func(Line) bool { return true })
}

// collectableDebt sums positive period balances over the lines selected by
// include. CE-05 leaves credit lots out so the same credit cannot reduce both
// the debt and the credit available to refund.
func (l Ledger) collectableDebt(include func(Line) bool) (domain.Money, error) {
	type key struct {
		taxType string
		period  Period
	}
	balances := make(map[key]*big.Int)
	err := l.each(func(line Line, minor int64) {
		if !include(line) || line.ExcludedFromCollection || line.Period == (Period{}) {
			return
		}
		k := key{line.TaxType, line.Period}
		if balances[k] == nil {
			balances[k] = new(big.Int)
		}
		balances[k].Add(balances[k], big.NewInt(minor))
	})
	if err != nil {
		return domain.Money{}, err
	}
	var arrears big.Int
	for _, balance := range balances {
		if balance.Sign() > 0 {
			arrears.Add(&arrears, balance)
		}
	}
	return l.money(&arrears)
}

// RefundableNetCredit (CE-05) returns eligible unreserved credit across the
// taxpayer's accounts less collectable debt across all of them, never below
// zero. Reserved credit is the total active at the cutoff; eligibility here
// means every credit lot, because which tax types may be refunded is a
// Release 4 rule. A credit held in one tax offsets debt in another. Excluded
// debt never reduces the answer, and a credit lot does not reduce it twice.
func (l Ledger) RefundableNetCredit(reserved domain.Money) (domain.Money, error) {
	zero, err := domain.NewMoney(l.Currency, l.Scale, 0)
	if err != nil {
		return domain.Money{}, err
	}
	if _, err := reserved.Compare(zero); err != nil {
		return domain.Money{}, err
	}
	if reserved.MinorUnits() < 0 {
		return domain.Money{}, errors.New("expected nonnegative reserved credit")
	}
	var signed big.Int
	err = l.each(func(line Line, minor int64) {
		if line.CreditLot {
			signed.Add(&signed, big.NewInt(minor))
		}
	})
	if err != nil {
		return domain.Money{}, err
	}
	// Debits add to signed and credits subtract, so the negation is the
	// credit lots still outstanding. Reservations hold part of it back.
	signed.Neg(&signed)
	signed.Sub(&signed, big.NewInt(reserved.MinorUnits()))
	if signed.Sign() < 0 {
		signed.SetInt64(0)
	}
	arrears, err := l.collectableDebt(func(line Line) bool { return !line.CreditLot })
	if err != nil {
		return domain.Money{}, err
	}
	signed.Sub(&signed, big.NewInt(arrears.MinorUnits()))
	if signed.Sign() < 0 {
		signed.SetInt64(0)
	}
	return l.money(&signed)
}

func (l Ledger) each(visit func(Line, int64)) error {
	zero, err := domain.NewMoney(l.Currency, l.Scale, 0)
	if err != nil {
		return err
	}
	for _, line := range l.Lines {
		if _, err := zero.Compare(line.Amount); err != nil {
			return err
		}
		minor := line.Amount.MinorUnits()
		if minor <= 0 {
			return errors.New("expected positive line amount")
		}
		switch line.Side {
		case Debit:
			visit(line, minor)
		case Credit:
			visit(line, -minor)
		default:
			return errors.New("invalid line side")
		}
	}
	return nil
}

// Check only the final net so cancellation works in any line order.
func (l Ledger) money(total *big.Int) (domain.Money, error) {
	if !total.IsInt64() {
		return domain.Money{}, errors.New("balance out of range")
	}
	return domain.NewMoney(l.Currency, l.Scale, total.Int64())
}
