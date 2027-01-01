package accounting

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/accounting/calc"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

// ConsolidatedBalance gives the signed position, the separate CE-04
// arrears figure and the CE-05 refundable net credit across all accounts at
// one cutoff.
type ConsolidatedBalance struct {
	Taxpayer            string            `json:"taxpayer_reference"`
	Currency            string            `json:"currency"`
	Cutoff              time.Time         `json:"cutoff"`
	Accounts            []BalanceSnapshot `json:"accounts"`
	Balance             string            `json:"balance"`
	CollectableArrears  string            `json:"collectable_arrears"`
	DisputedAmount      string            `json:"disputed_amount"`
	RefundableNetCredit string            `json:"refundable_net_credit"`
	JournalLockHeld     bool              `json:"journal_lock_held"`
	JournalLockRequest  string            `json:"journal_lock_request,omitempty"`
}

func (s accountReader) consolidated(ctx context.Context, r AccountRead, cutoff time.Time) (ConsolidatedBalance, error) {
	if s.store == nil {
		return ConsolidatedBalance{}, ErrBalanceUnavailable
	}
	result := ConsolidatedBalance{Taxpayer: r.Taxpayer, Currency: s.pack.Currency, Cutoff: cutoff}
	officer := hasAccountRole(r.Actor, s.pack.Permissions[readAccount])
	var denied *domain.Error
	err := s.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, balanceIsolation); err != nil {
			return err
		}
		var err error
		denied, err = result.load(ctx, tx, s, r, officer)
		if err != nil {
			return err
		}
		if denied != nil {
			return r.auditRead(ctx, tx, s.clock, officer, denied)
		}
		if officer {
			return result.audit(ctx, tx, s, r)
		}
		return nil
	})
	if err != nil {
		return ConsolidatedBalance{}, err
	}
	if denied != nil {
		return ConsolidatedBalance{}, denied
	}
	return result, nil
}

func (b *ConsolidatedBalance) load(ctx context.Context, tx pgx.Tx, s accountReader, r AccountRead, officer bool) (*domain.Error, error) {
	if denied := r.checkRole(officer); denied != nil {
		return denied, nil
	}
	var err error
	b.Accounts, err = balanceAccounts(ctx, tx, r.Taxpayer, b.Currency)
	if err != nil {
		return nil, err
	}
	if denied, err := s.authorize(ctx, tx, r, officer, b.Accounts); denied != nil || err != nil {
		return denied, err
	}
	err = b.calculate(ctx, tx, s)
	if errors.Is(err, ErrBalanceIncomplete) {
		return ErrBalanceIncomplete, nil
	}
	if err != nil {
		return nil, err
	}
	lockRef, err := openJournalRequest(ctx, tx, b.Taxpayer, 0)
	if err != nil {
		return nil, err
	}
	b.JournalLockHeld, b.JournalLockRequest = lockRef != "", lockRef
	return nil, nil
}

func (b *ConsolidatedBalance) audit(ctx context.Context, tx pgx.Tx, s accountReader, r AccountRead) error {
	for _, account := range b.Accounts {
		r.Account = account.Reference
		if err := r.auditRead(ctx, tx, s.clock, true, nil); err != nil {
			return err
		}
	}
	return nil
}

func balanceAccounts(ctx context.Context, tx pgx.Tx, taxpayer, currency string) ([]BalanceSnapshot, error) {
	rows, err := tx.Query(ctx, `SELECT a.account_reference,a.registration_reference,a.tax_type,a.currency,
		coalesce(v.office,'')
		FROM taxpayer_account a
		LEFT JOIN registration_view v ON v.registration_reference=a.registration_reference
			AND v.taxpayer_reference=a.taxpayer_reference AND v.tax_type=a.tax_type
		WHERE a.taxpayer_reference=$1 AND a.currency=$2 ORDER BY a.tax_type,a.account_reference`, taxpayer, currency)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (BalanceSnapshot, error) {
		var b BalanceSnapshot
		err := row.Scan(&b.Reference, &b.Registration, &b.TaxType, &b.Currency, &b.Office)
		return b, err
	})
}

// A partial account list could understate the debt. Check every account
// before releasing any of the total, even for a historical cutoff.
func (s accountReader) authorize(ctx context.Context, tx pgx.Tx, r AccountRead, officer bool, accounts []BalanceSnapshot) (*domain.Error, error) {
	if len(accounts) == 0 {
		return domain.ErrNotFound, nil
	}
	if !officer {
		if s.lookup == nil {
			return nil, ErrBalanceUnavailable
		}
		var err error
		r.Owner, r.Mandates, err = s.lookup(ctx, r.Taxpayer, r.Actor.ID)
		if err != nil {
			return nil, err
		}
	}
	for _, b := range accounts {
		r.Account, r.TaxType = b.Reference, b.TaxType
		if denied := r.checkScope(officer, s.pack, s.clock); denied != nil {
			return denied, nil
		}
		if officer {
			if denied, err := r.checkOffice(ctx, tx, s.office); denied != nil || err != nil {
				return denied, err
			}
		}
	}
	return nil, nil
}

func (b *ConsolidatedBalance) calculate(ctx context.Context, tx pgx.Tx, s accountReader) error {
	sources, err := readBalanceSources(ctx, tx)
	if err != nil {
		return err
	}
	return b.calculateWith(ctx, tx, s.pack, sources)
}

// calculateWith nets the accounts at one cutoff. Callers supply complete
// evidence sources for the same transaction.
func (b *ConsolidatedBalance) calculateWith(ctx context.Context, tx pgx.Tx, pack *countrypack.Pack, sources balanceSources) error {
	ledger := calc.Ledger{Currency: b.Currency, Scale: pack.FractionalDigits}
	for i := range b.Accounts {
		account, err := b.Accounts[i].read(ctx, tx, pack, b.Cutoff, sources)
		if err != nil {
			return err
		}
		ledger.Lines = append(ledger.Lines, account.Lines...)
	}
	disputed, err := ledger.ExcludedDebt()
	if err != nil {
		return err
	}
	b.DisputedAmount = disputed.String()
	net, err := ledger.ConsolidatedBalance()
	if err != nil {
		return err
	}
	arrears, err := ledger.CollectableArrears()
	if err != nil {
		return err
	}
	reservedMinor, err := taxpayerReserved(ctx, tx, b.Taxpayer, b.Currency, b.Cutoff)
	if err != nil {
		return err
	}
	reserved, err := domain.NewMoney(b.Currency, pack.FractionalDigits, reservedMinor)
	if err != nil {
		return err
	}
	refundable, err := ledger.RefundableNetCredit(reserved)
	if err != nil {
		return err
	}
	b.Balance, b.CollectableArrears, b.RefundableNetCredit = net.String(), arrears.String(), refundable.String()
	return nil
}

// taxpayerReserved totals reservations active at the cutoff across every
// account of the taxpayer.
func taxpayerReserved(ctx context.Context, tx pgx.Tx, taxpayer, currency string, cutoff time.Time) (int64, error) {
	var reserved int64
	err := tx.QueryRow(ctx, `SELECT coalesce(sum(r.amount_minor),0)::bigint
		FROM taxpayer_account a JOIN credit c ON c.account_id=a.id
		JOIN credit_reservation r ON r.credit_id=c.id
		WHERE a.taxpayer_reference=$1 AND a.currency=$2
			AND r.reserved_at <= $3 AND (r.ended_at IS NULL OR r.ended_at > $3)`,
		taxpayer, currency, cutoff).Scan(&reserved)
	return reserved, err
}
