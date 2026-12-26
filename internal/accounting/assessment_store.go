package accounting

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"
)

type assessedLiability struct {
	id                    int64
	reference, settlement string
	created               bool
}

func findOrCreateLiability(ctx context.Context, tx pgx.Tx, accountID int64, r LiabilityHandoffRequested, settlement string) (assessedLiability, error) {
	origin := "return"
	if r.Lateness.Deemed {
		origin = "deemed"
	}
	var l assessedLiability
	err := tx.QueryRow(ctx, `INSERT INTO liability
		(account_id, origin, origin_reference, period_start, period_end, settlement)
		VALUES ($1,$2,$3,$4::text::date,$5::text::date,$6)
		ON CONFLICT DO NOTHING RETURNING id, liability_reference, settlement`,
		accountID, origin, r.ReturnType, r.PeriodStart, r.PeriodEnd, settlement).Scan(&l.id, &l.reference, &l.settlement)
	l.created = err == nil
	if errors.Is(err, pgx.ErrNoRows) {
		// Read in a fresh snapshot after waiting on a competing first post.
		err = tx.QueryRow(ctx, `SELECT id, liability_reference, settlement FROM liability
			WHERE account_id=$1 AND origin IN ('return','deemed') AND origin_reference=$2
			AND period_start=$3::text::date AND period_end=$4::text::date`,
			accountID, r.ReturnType, r.PeriodStart, r.PeriodEnd).Scan(&l.id, &l.reference, &l.settlement)
	}
	return l, err
}

func (l assessedLiability) recordAssessment(ctx context.Context, tx pgx.Tx, r LiabilityHandoffRequested, j postedJournal, entries []postingEntry) error {
	var batch pgx.Batch
	if l.created {
		batch.Queue(`INSERT INTO liability_due_date (liability_id,due_on,statutory_due_on,cause,recorded_at)
			VALUES ($1,$2::text::date,$3::text::date,$4,$5)`, l.id, r.DueDate, r.StatutoryDueDate, r.Cause, j.RecordedAt)
	}
	// The same business entry can be redelivered under another handoff key.
	for i, e := range r.Entries {
		batch.Queue(`INSERT INTO assessment
			(entry_id,liability_id,return_reference,version_no,amount_minor,filed_on,first_filed_on,filed_at,
			 days_late,late_filings_in_lookback,nil,deemed,cause)
			VALUES ($1,$2,$3,$4,$5,$6::text::date,$7::text::date,$8,$9,$10,$11,$12,$13)
			ON CONFLICT (entry_id) DO NOTHING`, j.EntryIDs[i], l.id, r.ReturnReference, e.VersionNo, entries[i].Parts[0].Amount.MinorUnits(),
			r.FiledOn, r.FirstFiledOn, r.FiledAt, r.Lateness.DaysLate, r.Lateness.LateFilingsInLookback, r.Lateness.Nil, r.Lateness.Deemed, r.Cause)
	}
	return tx.SendBatch(ctx, &batch).Close()
}
