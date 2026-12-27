package accounting

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

// AccountSnapshotComponent is one component's gross debit and credit at a cutoff.
type AccountSnapshotComponent struct {
	Component    string `json:"component"`
	DebitMinor   int64  `json:"debit_minor"`
	CreditMinor  int64  `json:"credit_minor"`
	BalanceMinor int64  `json:"balance_minor"`
}

// AccountSnapshot is a complete recorded balance for one account at a cutoff.
type AccountSnapshot struct {
	AccountID               int64                      `json:"account_id"`
	AccountReference        string                     `json:"account_reference"`
	RegistrationReference   string                     `json:"registration_reference"`
	TaxType                 string                     `json:"tax_type"`
	Currency                string                     `json:"currency"`
	Cutoff                  time.Time                  `json:"cutoff"`
	Revision                int                        `json:"revision"`
	DebitMinor              int64                      `json:"debit_minor"`
	CreditMinor             int64                      `json:"credit_minor"`
	NetMinor                int64                      `json:"net_minor"`
	ReservedMinor           int64                      `json:"reserved_minor"`
	AvailableMinor          int64                      `json:"available_minor"`
	CollectableArrearsMinor int64                      `json:"collectable_arrears_minor"`
	Components              []AccountSnapshotComponent `json:"components"`
}

// ReadAccountSnapshot reads one published snapshot at its exact cutoff.
func ReadAccountSnapshot(ctx context.Context, db store.DBTX, account string, cutoff time.Time) (AccountSnapshot, error) {
	var s AccountSnapshot
	var raw []byte
	err := db.QueryRow(ctx, `SELECT a.id,a.account_reference,a.registration_reference,a.tax_type,a.currency,
		s.cutoff,s.revision,s.debit_minor,s.credit_minor,s.net_minor,s.reserved_minor,s.available_minor,
		s.collectable_arrears_minor,s.component_balances
		FROM account_snapshot s JOIN taxpayer_account a ON a.id=s.account_id
		WHERE a.account_reference=$1 AND s.cutoff=$2`,
		account, cutoff.UTC().Truncate(time.Microsecond)).Scan(&s.AccountID, &s.AccountReference,
		&s.RegistrationReference, &s.TaxType, &s.Currency, &s.Cutoff, &s.Revision, &s.DebitMinor,
		&s.CreditMinor, &s.NetMinor, &s.ReservedMinor, &s.AvailableMinor, &s.CollectableArrearsMinor, &raw)
	if errors.Is(err, pgx.ErrNoRows) {
		return AccountSnapshot{}, domain.ErrNotFound
	}
	if err != nil {
		return AccountSnapshot{}, err
	}
	s.Cutoff = s.Cutoff.UTC()
	if err := json.Unmarshal(raw, &s.Components); err != nil {
		return AccountSnapshot{}, err
	}
	return s, nil
}

type snapshotAccount struct {
	ID           int64
	Reference    string
	Registration string
	TaxType      string
	Currency     string
}

func computeAccountSnapshot(ctx context.Context, tx pgx.Tx, pack *countrypack.Pack,
	state balanceSources, account snapshotAccount, cutoff time.Time) (AccountSnapshot, error) {
	b := BalanceSnapshot{Reference: account.Reference, Registration: account.Registration,
		TaxType: account.TaxType, Currency: account.Currency}
	ledger, err := b.read(ctx, tx, pack, cutoff, state)
	if err != nil {
		return AccountSnapshot{}, err
	}
	arrears, err := ledger.CollectableArrears()
	if err != nil {
		return AccountSnapshot{}, err
	}
	components, err := snapshotComponents(ctx, tx, account.Reference, b.Cutoff)
	if err != nil {
		return AccountSnapshot{}, err
	}
	return AccountSnapshot{
		AccountID: account.ID, AccountReference: account.Reference,
		RegistrationReference: account.Registration, TaxType: account.TaxType, Currency: account.Currency,
		Cutoff: b.Cutoff, Revision: b.Revision, DebitMinor: b.debitMinor, CreditMinor: b.creditMinor,
		NetMinor: b.debitMinor - b.creditMinor, ReservedMinor: b.reservedMinor,
		AvailableMinor: b.availableMinor, CollectableArrearsMinor: arrears.MinorUnits(), Components: components,
	}, nil
}

func snapshotComponents(ctx context.Context, tx pgx.Tx, account string, cutoff time.Time) ([]AccountSnapshotComponent, error) {
	rows, err := tx.Query(ctx, `SELECT l.component,
			coalesce(sum(l.amount_minor) FILTER (WHERE l.side='debit'),0)::bigint,
			coalesce(sum(l.amount_minor) FILTER (WHERE l.side='credit'),0)::bigint
		FROM taxpayer_account a JOIN account_chain h ON h.account_id=a.id
		JOIN ledger_journal j ON j.id=h.journal_id
		JOIN ledger_entry e ON e.journal_id=j.id
		JOIN ledger_line l ON l.entry_id=e.id AND l.account_id=a.id
		WHERE a.account_reference=$1 AND j.recorded_at <= $2
		GROUP BY l.component ORDER BY l.component`, account, cutoff)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (AccountSnapshotComponent, error) {
		var c AccountSnapshotComponent
		err := row.Scan(&c.Component, &c.DebitMinor, &c.CreditMinor)
		c.BalanceMinor = c.DebitMinor - c.CreditMinor
		return c, err
	})
}
