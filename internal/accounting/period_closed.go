package accounting

import (
	"context"
	"encoding/hex"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/domain"
)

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
	var code string
	var dr, cr int64
	_, err = pgx.ForEachRow(rows, []any{&code, &dr, &cr}, func() error {
		var amounts TreasuryTotal
		err := formatLedgerAmounts(s.pack, ledgerAmount{dr, &amounts.Debit}, ledgerAmount{cr, &amounts.Credit})
		data.Totals[code] = amounts
		return err
	})
	if err != nil {
		return err
	}
	var sequence int
	if err := tx.QueryRow(ctx, `SELECT nextval('outbox_sequence_seq')`).Scan(&sequence); err != nil {
		return err
	}
	event := accountingEvent[PeriodClosed]{
		SpecVersion: cloudEventsVersion, ID: "period-closed:" + month, Source: accountingSource,
		Type: "io.civiclevy.accounting.period_closed", Subject: month, Revision: revision, Sequence: sequence,
		Time: s.clock.Now().UTC(), Data: data,
	}
	return appendPostingEvents(ctx, tx, []accountingEvent[PeriodClosed]{event})
}
