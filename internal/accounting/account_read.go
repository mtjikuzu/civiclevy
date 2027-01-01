package accounting

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

type accountReader struct {
	store  *Store
	pack   *countrypack.Pack
	clock  clock.Clock
	lookup ScopeLookup
	office OfficeLookup
}

type accountSummary struct {
	Reference    string `json:"account_reference"`
	Registration string `json:"registration_reference"`
	Taxpayer     string `json:"taxpayer_reference"`
	TaxType      string `json:"tax_type"`
	Currency     string `json:"currency"`
	Revision     int    `json:"revision"`
}

type accountDetail struct {
	accountSummary
	Components         []componentBalance `json:"components"`
	JournalLockHeld    bool               `json:"journal_lock_held"`
	JournalLockRequest string             `json:"journal_lock_request,omitempty"`
}

type componentBalance struct {
	Component string `json:"component"`
	Debit     string `json:"debit"`
	Credit    string `json:"credit"`
	Balance   string `json:"balance"`
}

func (s accountReader) read(ctx context.Context, r AccountRead, registration string) (any, error) {
	if s.store == nil {
		return nil, domain.ErrUnavailable
	}
	officer := hasAccountRole(r.Actor, s.pack.Permissions[readAccount])
	var result any
	var denied *domain.Error
	err := s.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		var visible []accountSummary
		var err error
		visible, denied, err = s.visibleAccounts(ctx, tx, r, registration, officer)
		if err != nil {
			return err
		}
		if denied != nil {
			return r.auditRead(ctx, tx, s.clock, officer, denied)
		}
		result = visible
		if registration == "" {
			components, err := accountComponents(ctx, tx, s.pack, visible[0])
			if err != nil {
				return err
			}
			lockRef, err := openJournalRequest(ctx, tx, visible[0].Taxpayer, 0)
			if err != nil {
				return err
			}
			result = accountDetail{accountSummary: visible[0], Components: components,
				JournalLockHeld: lockRef != "", JournalLockRequest: lockRef}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	if denied != nil {
		return nil, denied
	}
	return result, nil
}

// A registration list includes only accounts the caller may see. Preserve
// the mandate refusal if none of the caller's mandates cover the request.
func (s accountReader) visibleAccounts(ctx context.Context, tx pgx.Tx, r AccountRead, registration string, officer bool) ([]accountSummary, *domain.Error, error) {
	if denial := r.checkRole(officer); denial != nil {
		return nil, denial, nil
	}
	accounts, err := findAccounts(ctx, tx, r.Account, registration)
	if err != nil {
		return nil, nil, err
	}
	denied := domain.ErrNotFound
	var visible []accountSummary
	for _, a := range accounts {
		r.Account, r.Taxpayer, r.TaxType = a.Reference, a.Taxpayer, a.TaxType
		refusal, err := s.scope(ctx, tx, r, officer)
		if err != nil {
			return nil, nil, err
		}
		if refusal == nil {
			visible = append(visible, a)
		} else if refusal.Code() == domain.CodeForbidden {
			denied = refusal
		}
	}
	if len(visible) == 0 {
		return nil, denied, nil
	}
	return visible, nil, nil
}

func (s accountReader) scope(ctx context.Context, tx pgx.Tx, r AccountRead, officer bool) (*domain.Error, error) {
	if !officer {
		if s.lookup == nil {
			return nil, domain.ErrUnavailable
		}
		var err error
		r.Owner, r.Mandates, err = s.lookup(ctx, r.Taxpayer, r.Actor.ID)
		if err != nil {
			return nil, err
		}
		return r.checkScope(false, s.pack, s.clock), nil
	}
	denied, err := r.checkOffice(ctx, tx, s.office)
	if err != nil || denied != nil {
		return denied, err
	}
	return nil, r.auditRead(ctx, tx, s.clock, true, nil)
}

func findAccounts(ctx context.Context, tx pgx.Tx, ref, registration string) ([]accountSummary, error) {
	rows, err := tx.Query(ctx, `SELECT account_reference, registration_reference, taxpayer_reference, tax_type, currency, revision
		FROM taxpayer_account WHERE account_reference=$1 OR registration_reference=$2
		ORDER BY tax_type, currency, account_reference`, ref, registration)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[accountSummary])
}

// Follow the immutable links through the revision already read. A concurrent
// posting cannot move a component past the revision in the response.
func accountComponents(ctx context.Context, tx pgx.Tx, pack *countrypack.Pack, a accountSummary) ([]componentBalance, error) {
	rows, err := tx.Query(ctx, `SELECT l.component,
		  sum(CASE WHEN l.side='debit' THEN l.amount_minor ELSE 0 END)::bigint,
		  sum(CASE WHEN l.side='credit' THEN l.amount_minor ELSE 0 END)::bigint
		FROM taxpayer_account a JOIN account_chain c ON c.account_id=a.id
		JOIN ledger_entry e ON e.journal_id=c.journal_id
		JOIN ledger_line l ON l.entry_id=e.id AND l.account_id=c.account_id
		WHERE a.account_reference=$1 AND c.revision <= $2
		GROUP BY l.component ORDER BY l.component`, a.Reference, a.Revision)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (componentBalance, error) {
		var b componentBalance
		var debit, credit int64
		if err := row.Scan(&b.Component, &debit, &credit); err != nil {
			return b, err
		}
		err := formatLedgerAmounts(pack, ledgerAmount{debit, &b.Debit}, ledgerAmount{credit, &b.Credit}, ledgerAmount{debit - credit, &b.Balance})
		return b, err
	})
}
