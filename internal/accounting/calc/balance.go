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
type Line struct {
	TaxType                string
	Period                 Period
	Side                   string
	Amount                 domain.Money
	ExcludedFromCollection bool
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

// CollectableArrears (CE-04) sums positive eligible period balances.
// Surplus credit cannot offset debt in another period or tax type.
func (l Ledger) CollectableArrears() (domain.Money, error) {
	type key struct {
		taxType string
		period  Period
	}
	balances := make(map[key]*big.Int)
	err := l.each(func(line Line, minor int64) {
		if line.ExcludedFromCollection || line.Period == (Period{}) {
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
