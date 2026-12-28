package accounting

import (
	"context"
	"encoding/hex"
	"strconv"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/domain"
)

const periodClosedEventType = "io.civiclevy.accounting.period_closed"

// PeriodClosed identifies the immutable seal and the month's movement by GFS code.
type PeriodClosed struct {
	domain.PayloadSchema
	Period     string                   `json:"period"`
	SealSHA256 string                   `json:"seal_sha256"`
	Currency   string                   `json:"currency"`
	Totals     map[string]TreasuryTotal `json:"totals_by_treasury_code"`
}

// TreasuryTotal keeps the two sides separate at the pack scale.
type TreasuryTotal struct {
	Debit  string `json:"debit"`
	Credit string `json:"credit"`
}

// Schema identifies the outbox payload.
func (p PeriodClosed) Schema() domain.PayloadSchema { return p.PayloadSchema }

func (s *Requests) publishPeriodClosed(ctx context.Context, tx pgx.Tx, month string, revision int, seal []byte) error {
	data := PeriodClosed{PayloadSchema: domain.VersionOne("PeriodClosed"), Period: month,
		SealSHA256: hex.EncodeToString(seal), Currency: s.pack.Currency, Totals: make(map[string]TreasuryTotal)}
	rows, err := tx.Query(ctx, `SELECT a.gfs_code,sum(t.debit_minor),sum(t.credit_minor)
	FROM period_total t JOIN ledger_account a ON a.code=t.ledger_account WHERE t.period=$1 GROUP BY a.gfs_code`, month)
	if err != nil {
		return err
	}
	return s.publishSeal(ctx, tx, rows, data.Totals, accountingEvent[any]{
		ID: "period-closed:" + month, Type: periodClosedEventType, Subject: month, Revision: revision, Data: data,
	})
}

// FiscalYearClosed reports the sealed year's movement including its closing journal.
type FiscalYearClosed struct {
	domain.PayloadSchema
	FiscalYear int                      `json:"fiscal_year"`
	SealSHA256 string                   `json:"seal_sha256"`
	Currency   string                   `json:"currency"`
	Totals     map[string]TreasuryTotal `json:"totals_by_treasury_code"`
}

// Schema identifies the outbox payload.
func (y FiscalYearClosed) Schema() domain.PayloadSchema { return y.PayloadSchema }

func (s *Requests) publishYearClosed(ctx context.Context, tx pgx.Tx, year, revision int, journal int64, seal []byte) error {
	data := FiscalYearClosed{PayloadSchema: domain.VersionOne("FiscalYearClosed"), FiscalYear: year,
		SealSHA256: hex.EncodeToString(seal), Currency: s.pack.Currency, Totals: make(map[string]TreasuryTotal)}
	// The totals job is current up to the vote. Only this transaction can
	// see the closing journal, so include its lines without advancing the job.
	rows, err := tx.Query(ctx, `WITH movement AS (
	SELECT ledger_account,debit_minor,credit_minor FROM period_total JOIN accounting_period USING(period) WHERE fiscal_year=$1
	UNION ALL
	SELECT l.ledger_account,CASE WHEN l.side='debit' THEN l.amount_minor ELSE 0 END,
	CASE WHEN l.side='credit' THEN l.amount_minor ELSE 0 END
	FROM ledger_entry e JOIN ledger_line l ON l.entry_id=e.id WHERE e.journal_id=$2
	)
	SELECT a.gfs_code,sum(m.debit_minor),sum(m.credit_minor)
	FROM movement m JOIN ledger_account a ON a.code=m.ledger_account GROUP BY a.gfs_code`, year, journal)
	if err != nil {
		return err
	}
	subject := strconv.Itoa(year)
	return s.publishSeal(ctx, tx, rows, data.Totals, accountingEvent[any]{
		ID: "fiscal-year-closed:" + subject, Type: "io.civiclevy.accounting.fiscal_year_closed", Subject: subject, Revision: revision, Data: data,
	})
}

func (s *Requests) publishSeal(ctx context.Context, tx pgx.Tx, rows pgx.Rows, totals map[string]TreasuryTotal, event accountingEvent[any]) error {
	var code string
	var dr, cr int64
	_, err := pgx.ForEachRow(rows, []any{&code, &dr, &cr}, func() error {
		var amounts TreasuryTotal
		err := formatLedgerAmounts(s.pack, ledgerAmount{dr, &amounts.Debit}, ledgerAmount{cr, &amounts.Credit})
		totals[code] = amounts
		return err
	})
	if err != nil {
		return err
	}
	var sequence int
	if err := tx.QueryRow(ctx, `SELECT nextval('outbox_sequence_seq')`).Scan(&sequence); err != nil {
		return err
	}
	event.SpecVersion = cloudEventsVersion
	event.Source = accountingSource
	event.Sequence = sequence
	event.Time = s.clock.Now().UTC()
	return appendPostingEvents(ctx, tx, []accountingEvent[any]{event})
}
