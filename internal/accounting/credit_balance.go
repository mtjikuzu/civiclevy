package accounting

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

// CreditBalance is the credit portion of the registration balance answer.
type CreditBalance struct {
	ReservedMinor, AvailableMinor int64
}

func creditBalance(debit, credit, reserved int64) CreditBalance {
	return CreditBalance{ReservedMinor: reserved, AvailableMinor: max(max(credit-debit, 0)-reserved, 0)}
}

// ReadCreditBalance applies one recording cutoff to both the journal and
// reservation lifetimes. Joining them directly would multiply the amounts.
func ReadCreditBalance(ctx context.Context, db store.DBTX, key AccountKey, cutoff time.Time) (CreditBalance, error) {
	var debit, credit, reserved int64
	err := db.QueryRow(ctx, `SELECT
		coalesce(sum(l.amount_minor) FILTER (WHERE l.side='debit'),0)::bigint,
		coalesce(sum(l.amount_minor) FILTER (WHERE l.side='credit'),0)::bigint,
		(SELECT coalesce(sum(r.amount_minor),0)::bigint FROM credit c JOIN credit_reservation r ON r.credit_id=c.id
		 WHERE c.account_id=a.id AND r.reserved_at <= $4 AND (r.ended_at IS NULL OR r.ended_at > $4))
		FROM taxpayer_account a LEFT JOIN account_chain h ON h.account_id=a.id
		LEFT JOIN ledger_journal j ON j.id=h.journal_id AND j.recorded_at <= $4
		LEFT JOIN ledger_entry e ON e.journal_id=j.id
		LEFT JOIN ledger_line l ON l.entry_id=e.id AND l.account_id=a.id
		WHERE a.registration_reference=$1 AND a.tax_type=$2 AND a.currency=$3 GROUP BY a.id`,
		key.Registration, key.TaxType, key.Currency, cutoff).Scan(&debit, &credit, &reserved)
	if errors.Is(err, pgx.ErrNoRows) {
		return CreditBalance{}, domain.ErrNotFound
	}
	return creditBalance(debit, credit, reserved), err
}

// SpendableCredit bounds an allocation against one credit.
type SpendableCredit struct {
	ID        int64
	Available domain.Money
}

// SpendableCredits locks the account and excludes reserved or earmarked funds
// from the inputs to allocation, sweep and reallocation in this transaction.
func SpendableCredits(ctx context.Context, tx pgx.Tx, accountID int64, pack *countrypack.Pack) ([]SpendableCredit, error) {
	if err := lockPostingAccounts(ctx, tx, []int64{accountID}, pack.Currency); err != nil {
		return nil, err
	}
	return spendableCredits(ctx, tx, accountID, pack)
}

func spendableCredits(ctx context.Context, tx pgx.Tx, accountID int64, pack *countrypack.Pack) ([]SpendableCredit, error) {
	rows, err := tx.Query(ctx, `SELECT c.id,b.available_minor FROM credit c JOIN credit_balance b ON b.credit_id=c.id
		WHERE c.account_id=$1 AND c.earmark IS NULL AND b.available_minor>0
		AND (NOT $2 OR NOT c.swept)
		ORDER BY c.effective_on,c.id`, accountID, pack.Accounting.Allocation.Sweep.ExcludeGenerated)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (SpendableCredit, error) {
		var c SpendableCredit
		var minor int64
		if err := row.Scan(&c.ID, &minor); err != nil {
			return c, err
		}
		m, err := domain.NewMoney(pack.Currency, pack.FractionalDigits, minor)
		c.Available = m
		return c, err
	})
}
