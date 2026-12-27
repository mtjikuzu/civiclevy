package accounting

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/accounting/calc"
	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

// ConsolidatedStatementPath serves a taxpayer's consolidated statement of account.
const ConsolidatedStatementPath = "/api/v1/taxpayers/{taxpayer_reference}/account-statement"

// ConsolidatedStatement is a taxpayer's statement of account across every
// account for a range, effective day cap and recording cutoff.
type ConsolidatedStatement struct {
	Taxpayer            string                         `json:"taxpayer_reference"`
	Currency            string                         `json:"currency"`
	From                string                         `json:"from"`
	To                  string                         `json:"to"`
	AsOf                string                         `json:"as_of,omitempty"`
	RecordedBefore      *time.Time                     `json:"recorded_before,omitempty"`
	Accounts            []ConsolidatedStatementAccount `json:"accounts"`
	TotalOpeningBalance string                         `json:"total_opening_balance"`
	TotalDebit          string                         `json:"total_debit"`
	TotalCredit         string                         `json:"total_credit"`
	TotalClosingBalance string                         `json:"total_closing_balance"`
	CollectableArrears  string                         `json:"collectable_arrears"`
	HeldAmounts         string                         `json:"held_amounts"`
	Credit              string                         `json:"credit"`
	WrittenOff          []StatementWriteOff            `json:"written_off,omitempty"`
}

// ConsolidatedStatementAccount is one account's section of the statement.
type ConsolidatedStatementAccount struct {
	Account        string                 `json:"account_reference"`
	Registration   string                 `json:"registration_reference"`
	TaxType        string                 `json:"tax_type"`
	OpeningBalance string                 `json:"opening_balance"`
	Lines          []AccountStatementLine `json:"lines"`
	ClosingBalance string                 `json:"closing_balance"`
}

type statementFigures struct {
	opening, debit, credit, closing, available int64
}

func (s accountReader) readConsolidatedStatement(ctx context.Context, r AccountRead, values url.Values) (ConsolidatedStatement, error) {
	if s.store == nil {
		return ConsolidatedStatement{}, domain.ErrUnavailable
	}
	officer := hasAccountRole(r.Actor, s.pack.Permissions[readAccount])
	var result ConsolidatedStatement
	var denied *domain.Error
	err := s.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		denied, err = s.loadConsolidatedStatement(ctx, tx, r, officer, values, &result)
		return err
	})
	if err != nil {
		var input *statementInputError
		if errors.As(err, &input) {
			return ConsolidatedStatement{}, input
		}
		return ConsolidatedStatement{}, err
	}
	if denied != nil {
		return ConsolidatedStatement{}, denied
	}
	return result, nil
}

func (s accountReader) loadConsolidatedStatement(ctx context.Context, tx pgx.Tx, r AccountRead, officer bool, values url.Values, result *ConsolidatedStatement) (*domain.Error, error) {
	if refusal := r.checkRole(officer); refusal != nil {
		return refusal, r.auditRead(ctx, tx, s.clock, officer, refusal)
	}
	accounts, err := balanceAccounts(ctx, tx, r.Taxpayer, s.pack.Currency)
	if err != nil {
		return nil, err
	}
	if len(accounts) == 0 {
		denied := domain.ErrNotFound
		return denied, r.auditRead(ctx, tx, s.clock, officer, denied)
	}
	if !officer && s.lookup == nil {
		return nil, domain.ErrUnavailable
	}
	denied, err := s.authorize(ctx, tx, r, officer, accounts)
	if err != nil {
		return nil, err
	}
	if denied != nil {
		return denied, r.auditRead(ctx, tx, s.clock, officer, denied)
	}
	query, err := parseStatementQuery(values, s.clock.Now())
	if err != nil {
		return nil, err
	}
	built, err := s.buildConsolidatedStatement(ctx, tx, r, accounts, query)
	if err != nil {
		return nil, err
	}
	*result = built
	if officer {
		return nil, auditConsolidatedRead(ctx, tx, r, accounts, s)
	}
	return nil, nil
}

func auditConsolidatedRead(ctx context.Context, tx pgx.Tx, r AccountRead, accounts []BalanceSnapshot, s accountReader) error {
	for _, account := range accounts {
		r.Account = account.Reference
		if err := r.auditRead(ctx, tx, s.clock, true, nil); err != nil {
			return err
		}
	}
	return nil
}

func (s accountReader) buildConsolidatedStatement(ctx context.Context, tx pgx.Tx, r AccountRead, accounts []BalanceSnapshot, q statementQuery) (ConsolidatedStatement, error) {
	out := ConsolidatedStatement{
		Taxpayer: r.Taxpayer, Currency: s.pack.Currency,
		From: q.from, To: q.to, RecordedBefore: q.recordedBefore,
		Accounts: make([]ConsolidatedStatementAccount, 0, len(accounts)),
	}
	if q.asOf != nil {
		out.AsOf = *q.asOf
	}
	day, cutoff := statementClosing(q, s.clock.Now())
	ledger := calc.Ledger{Currency: s.pack.Currency, Scale: s.pack.FractionalDigits}
	var opening, debit, credit, closing, available int64
	for _, a := range accounts {
		section, figures, err := s.statementAccountSection(ctx, tx, a, q, day, cutoff, &ledger)
		if err != nil {
			return ConsolidatedStatement{}, err
		}
		out.Accounts = append(out.Accounts, section)
		opening += figures.opening
		debit += figures.debit
		credit += figures.credit
		closing += figures.closing
		available += figures.available
	}
	arrears, err := ledger.CollectableArrears()
	if err != nil {
		return ConsolidatedStatement{}, err
	}
	held, err := heldAmounts(ctx, tx, r.Taxpayer, s.pack.Currency, cutoff, day, s.pack.Timezone)
	if err != nil {
		return ConsolidatedStatement{}, err
	}
	writtenOff, err := s.taxpayerStatementWriteOffs(ctx, tx, r.Taxpayer, s.pack.Currency, day, cutoff)
	if err != nil {
		return ConsolidatedStatement{}, err
	}
	out.WrittenOff = writtenOff
	if err := formatLedgerAmounts(s.pack,
		ledgerAmount{opening, &out.TotalOpeningBalance},
		ledgerAmount{debit, &out.TotalDebit},
		ledgerAmount{credit, &out.TotalCredit},
		ledgerAmount{closing, &out.TotalClosingBalance},
		ledgerAmount{arrears.MinorUnits(), &out.CollectableArrears},
		ledgerAmount{held, &out.HeldAmounts},
		ledgerAmount{available, &out.Credit}); err != nil {
		return ConsolidatedStatement{}, err
	}
	return out, nil
}

func statementClosing(q statementQuery, now time.Time) (string, time.Time) {
	day := q.to
	if q.asOf != nil && *q.asOf < day {
		day = *q.asOf
	}
	cutoff := now.UTC().Truncate(time.Microsecond)
	if q.recordedBefore != nil {
		cutoff = *q.recordedBefore
	}
	return day, cutoff
}

func (s accountReader) statementAccountSection(ctx context.Context, tx pgx.Tx, a BalanceSnapshot, q statementQuery, day string, cutoff time.Time, ledger *calc.Ledger) (ConsolidatedStatementAccount, statementFigures, error) {
	opening, err := statementOpening(ctx, tx, a.Reference, q)
	if err != nil {
		return ConsolidatedStatementAccount{}, statementFigures{}, err
	}
	lines, debit, credit, err := s.statementLines(ctx, tx, a.Reference, q)
	if err != nil {
		return ConsolidatedStatementAccount{}, statementFigures{}, err
	}
	closing := opening + debit - credit
	section := ConsolidatedStatementAccount{
		Account: a.Reference, Registration: a.Registration, TaxType: a.TaxType, Lines: lines,
	}
	if err := formatLedgerAmounts(s.pack,
		ledgerAmount{opening, &section.OpeningBalance},
		ledgerAmount{closing, &section.ClosingBalance}); err != nil {
		return ConsolidatedStatementAccount{}, statementFigures{}, err
	}
	movements, err := balanceMovements(ctx, tx, a.Reference, cutoff, day)
	if err != nil {
		return ConsolidatedStatementAccount{}, statementFigures{}, err
	}
	var accountDebit, accountCredit int64
	for _, movement := range movements {
		if err := movement.appendTo(ledger, a.TaxType); err != nil {
			return ConsolidatedStatementAccount{}, statementFigures{}, err
		}
		accountDebit += movement.debit
		accountCredit += movement.credit
	}
	reserved, err := reservedCredit(ctx, tx, a.Reference, cutoff)
	if err != nil {
		return ConsolidatedStatementAccount{}, statementFigures{}, err
	}
	available := creditBalance(accountDebit, accountCredit, reserved).AvailableMinor
	figures := statementFigures{opening: opening, debit: debit, credit: credit, closing: closing, available: available}
	return section, figures, nil
}

// reservedCredit sums the active reservations at one recording cutoff.
func reservedCredit(ctx context.Context, tx pgx.Tx, account string, cutoff time.Time) (int64, error) {
	var reserved int64
	err := tx.QueryRow(ctx, `SELECT coalesce(sum(r.amount_minor),0)::bigint
		FROM taxpayer_account a JOIN credit c ON c.account_id=a.id
		JOIN credit_reservation r ON r.credit_id=c.id
		WHERE a.account_reference=$1 AND r.reserved_at <= $2 AND (r.ended_at IS NULL OR r.ended_at > $2)`,
		account, cutoff).Scan(&reserved)
	return reserved, err
}

// heldAmounts sums active holds on open liabilities at the closing day and
// cutoff. The hold table arrives with the hold items; until then it is absent.
func heldAmounts(ctx context.Context, tx pgx.Tx, taxpayer, currency string, cutoff time.Time, day, zone string) (int64, error) {
	var exists bool
	if err := tx.QueryRow(ctx, `SELECT to_regclass('accounting.hold') IS NOT NULL`).Scan(&exists); err != nil {
		return 0, err
	}
	if !exists {
		return 0, nil
	}
	var held int64
	err := tx.QueryRow(ctx, `WITH opens AS (
			SELECT l.id,
				greatest(coalesce(sum(CASE WHEN e.id IS NOT NULL AND j.id IS NOT NULL
					THEN CASE ll.side WHEN 'debit' THEN ll.amount_minor ELSE -ll.amount_minor END
					ELSE 0 END),0),0)::bigint AS open
			FROM liability l
			JOIN taxpayer_account a ON a.id=l.account_id
			LEFT JOIN ledger_line ll ON ll.liability_id=l.id
			LEFT JOIN ledger_entry e ON e.id=ll.entry_id AND e.effective_on <= $3::date
			LEFT JOIN ledger_journal j ON j.id=e.journal_id AND j.recorded_at <= $2
			WHERE a.taxpayer_reference=$1 AND a.currency=$4
			GROUP BY l.id
		), holds AS (
			SELECT h.liability_id,
				bool_or(h.amount_minor IS NULL) AS full,
				coalesce(sum(h.amount_minor),0)::bigint AS amount
			FROM accounting.hold h
			WHERE h.state='active' AND h.liability_id IS NOT NULL
				AND (h.effective_from AT TIME ZONE coalesce(nullif($5::text,''),'UTC'))::date <= $3::date
				AND (h.effective_to IS NULL
					OR (h.effective_to AT TIME ZONE coalesce(nullif($5::text,''),'UTC'))::date >= $3::date)
			GROUP BY h.liability_id
		)
		SELECT coalesce(sum(CASE WHEN h.full THEN o.open ELSE least(h.amount, o.open) END),0)::bigint
		FROM opens o JOIN holds h ON h.liability_id=o.id
		WHERE o.open > 0`, taxpayer, cutoff, day, currency, zone).Scan(&held)
	return held, err
}

func (s accountReader) serveConsolidatedStatement(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	w.Header().Set("Cache-Control", "no-store")
	if !statementGET(w, r) {
		return
	}
	actor, _ := auth.PrincipalFrom(ctx)
	result, err := s.readConsolidatedStatement(ctx,
		AccountRead{Actor: actor, RequestID: api.RequestID(ctx), Taxpayer: r.PathValue("taxpayer_reference")},
		r.URL.Query())
	writeStatementResult(w, r, result, err)
}
