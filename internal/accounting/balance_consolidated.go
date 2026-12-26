package accounting

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/accounting/calc"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

// ConsolidatedBalance gives the signed position and the separate CE-04
// arrears figure across all accounts at one cutoff.
type ConsolidatedBalance struct {
	Taxpayer           string            `json:"taxpayer_reference"`
	Currency           string            `json:"currency"`
	Cutoff             time.Time         `json:"cutoff"`
	Accounts           []BalanceSnapshot `json:"accounts"`
	Balance            string            `json:"balance"`
	CollectableArrears string            `json:"collectable_arrears"`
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
	return nil, err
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
	rows, err := tx.Query(ctx, `SELECT account_reference,registration_reference,tax_type,currency FROM taxpayer_account
		WHERE taxpayer_reference=$1 AND currency=$2 ORDER BY tax_type,account_reference`, taxpayer, currency)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (BalanceSnapshot, error) {
		var b BalanceSnapshot
		err := row.Scan(&b.Reference, &b.Registration, &b.TaxType, &b.Currency)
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
			if denied, err := r.checkOffice(ctx, tx); denied != nil || err != nil {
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
	ledger := calc.Ledger{Currency: b.Currency, Scale: s.pack.FractionalDigits}
	for i := range b.Accounts {
		account, err := b.Accounts[i].read(ctx, tx, s.pack, b.Cutoff, sources)
		if err != nil {
			return err
		}
		ledger.Lines = append(ledger.Lines, account.Lines...)
	}
	net, err := ledger.ConsolidatedBalance()
	if err != nil {
		return err
	}
	arrears, err := ledger.CollectableArrears()
	if err != nil {
		return err
	}
	b.Balance, b.CollectableArrears = net.String(), arrears.String()
	return nil
}
