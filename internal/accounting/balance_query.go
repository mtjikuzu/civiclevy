package accounting

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/accounting/calc"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

// Balance refusals distinguish unfinished work from missing or unreadable evidence.
var (
	ErrBalanceIncomplete  = domain.NewError("balance_incomplete", "balance incomplete")
	ErrBalanceUnavailable = errors.New("balance_unavailable")
)

// BalanceQuery publishes the journal balance to other modules.
type BalanceQuery struct {
	Store *Store
	Pack  *countrypack.Pack
}

// BalanceSnapshot carries gross journal movements and an unsigned net.
// Revision is the source revision at Cutoff, even on a historical read.
type BalanceSnapshot struct {
	Reference         string    `json:"account_reference"`
	Registration      string    `json:"registration_reference"`
	TaxType           string    `json:"tax_type"`
	Currency          string    `json:"currency"`
	Revision          int       `json:"revision"`
	Cutoff            time.Time `json:"cutoff"`
	Debit             string    `json:"debit"`
	Credit            string    `json:"credit"`
	ReservedCredit    string    `json:"reserved_credit"`
	AvailableCredit   string    `json:"available_credit"`
	ActivePlan        string    `json:"active_plan,omitempty"`
	Amount            string    `json:"amount"`
	Kind              string    `json:"kind"`
	Unpaid            bool      `json:"unpaid"`
	PaymentNoticeDate string    `json:"payment_notice_date,omitempty"`
	// NotYetDue is the assessed tax posted but not yet effective and not yet
	// settled. It is outside Debit, Amount and Kind until its due date (D6).
	NotYetDue string `json:"not_yet_due"`
	// Office is the registration's service office for account scope. It is not
	// part of a balance response.
	Office string `json:"-"`

	oldestDueDate                                          string `json:"-"`
	debitMinor, creditMinor, reservedMinor, availableMinor int64  `json:"-"`
	notYetDueMinor                                         int64  `json:"-"`
}

// Balance reads a single account at an inclusive recording cutoff. Only an
// existing account with complete evidence may return an explicit zero.
func (q BalanceQuery) Balance(ctx context.Context, key AccountKey, cutoff time.Time) (BalanceSnapshot, error) {
	if q.Store == nil || q.Pack == nil || key.Currency != q.Pack.Currency || cutoff.IsZero() {
		return BalanceSnapshot{}, ErrBalanceUnavailable
	}
	var b BalanceSnapshot
	err := q.Store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, balanceIsolation); err != nil {
			return err
		}
		state, err := readBalanceSources(ctx, tx)
		if err != nil {
			return err
		}
		err = tx.QueryRow(ctx, `SELECT account_reference,registration_reference,tax_type,currency
			FROM taxpayer_account WHERE registration_reference=$1 AND tax_type=$2 AND currency=$3`,
			key.Registration, key.TaxType, key.Currency).Scan(&b.Reference, &b.Registration, &b.TaxType, &b.Currency)
		if err != nil {
			return err
		}
		_, err = b.read(ctx, tx, q.Pack, cutoff, state)
		return err
	})
	if err != nil {
		return BalanceSnapshot{}, balanceFailure(err)
	}
	return b, nil
}

func balanceFailure(err error) error {
	if errors.Is(err, ErrBalanceIncomplete) {
		return ErrBalanceIncomplete
	}
	return fmt.Errorf("%w: %w", ErrBalanceUnavailable, err)
}

func (b *BalanceSnapshot) read(ctx context.Context, tx pgx.Tx, pack *countrypack.Pack, cutoff time.Time, state balanceSources) (calc.Ledger, error) {
	b.Cutoff = cutoff.UTC().Truncate(time.Microsecond)
	day := countrypack.StatutoryDay(pack, b.Cutoff)
	ledger := calc.Ledger{Currency: b.Currency, Scale: pack.FractionalDigits}
	reserved, err := state.account(ctx, tx, b, day)
	if err != nil {
		return ledger, err
	}
	groups, err := balanceMovements(ctx, tx, b.Reference, b.Cutoff, day)
	if err != nil {
		return ledger, err
	}
	var debit, credit, notYetDue int64
	for _, g := range groups {
		b.Revision = max(b.Revision, g.revision)
		if !b.Unpaid && g.due != "" && g.due < day && g.debit > g.credit {
			b.Unpaid = true
			b.oldestDueDate = g.due
			b.PaymentNoticeDate = countrypack.StatutoryDay(pack, g.firstDebit)
		}
		if err := g.appendTo(&ledger, b.TaxType); err != nil {
			return ledger, err
		}
		debit += g.debit
		credit += g.credit
		notYetDue += g.notYetDue
		if debit < 0 || credit < 0 || notYetDue < 0 {
			return ledger, ErrBalanceUnavailable
		}
	}
	b.notYetDueMinor = notYetDue
	return ledger, b.totals(pack, ledger, debit, credit, reserved)
}

func (b *BalanceSnapshot) totals(pack *countrypack.Pack, ledger calc.Ledger, debit, credit, reserved int64) error {
	net, err := ledger.TaxTypeBalance(b.TaxType)
	if err != nil {
		return err
	}
	n := net.MinorUnits()
	b.Kind = "none"
	if n > 0 {
		b.Kind = calc.Debit
	} else if n < 0 {
		b.Kind = calc.Credit
	}
	funds := creditBalance(debit, credit, reserved)
	b.debitMinor, b.creditMinor, b.reservedMinor, b.availableMinor = debit, credit, reserved, funds.AvailableMinor
	return formatLedgerAmounts(pack,
		ledgerAmount{debit, &b.Debit}, ledgerAmount{credit, &b.Credit}, ledgerAmount{max(n, -n), &b.Amount},
		ledgerAmount{funds.ReservedMinor, &b.ReservedCredit}, ledgerAmount{funds.AvailableMinor, &b.AvailableCredit},
		ledgerAmount{b.notYetDueMinor, &b.NotYetDue})
}
