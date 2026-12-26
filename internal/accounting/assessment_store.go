package accounting

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/domain"
)

type assessedLiability struct {
	id        int64
	reference string
	created   bool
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
		ON CONFLICT DO NOTHING RETURNING id, liability_reference`,
		accountID, origin, r.ReturnType, r.PeriodStart, r.PeriodEnd, settlement).Scan(&l.id, &l.reference)
	l.created = err == nil
	if errors.Is(err, pgx.ErrNoRows) {
		// Read in a fresh snapshot after waiting on a competing first post.
		err = tx.QueryRow(ctx, `SELECT id, liability_reference FROM liability
			WHERE account_id=$1 AND origin IN ('return','deemed') AND origin_reference=$2
			AND period_start=$3::text::date AND period_end=$4::text::date`,
			accountID, r.ReturnType, r.PeriodStart, r.PeriodEnd).Scan(&l.id, &l.reference)
	}
	return l, err
}

// A replay remains valid after payment. Only check new positive postings,
// using a fresh snapshot after the journal has locked the account.
func requireOpenLiability(ctx context.Context, tx pgx.Tx, id int64) error {
	var state string
	if err := tx.QueryRow(ctx, "SELECT settlement FROM liability WHERE id=$1", id).Scan(&state); err != nil {
		return err
	}
	if state != liabilityOpen {
		return domain.NewConflict(domain.ReasonInvalidState, "/settlement", "A positive assessment requires an open liability.")
	}
	return nil
}

// The business reference identifies the grant across handoff deliveries.
// A replay must still belong to the original obligation and period.
func (l assessedLiability) assessmentCredit(ctx context.Context, tx pgx.Tx, accountID int64, r LiabilityHandoffRequested, ref string) (int64, error) {
	var id int64
	err := tx.QueryRow(ctx, `INSERT INTO credit
		(account_id,origin,origin_reference,effective_on,period_start,period_end)
		VALUES ($1,'assessment',$2,$3::text::date,$4::text::date,$5::text::date)
		ON CONFLICT (origin_reference) WHERE origin='assessment' DO NOTHING RETURNING id`,
		accountID, ref, r.DueDate, r.PeriodStart, r.PeriodEnd).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		err = tx.QueryRow(ctx, `SELECT c.id FROM credit c
			JOIN ledger_entry e ON e.business_reference=c.origin_reference AND e.kind=c.origin
			JOIN assessment a ON a.entry_id=e.id
			WHERE c.origin='assessment' AND c.origin_reference=$1 AND a.liability_id=$2 AND e.source=$3`,
			ref, l.id, handoffSource).Scan(&id)
		if errors.Is(err, pgx.ErrNoRows) {
			return 0, ErrBusinessReferenceConflict
		}
	}
	return id, err
}

func (l assessedLiability) recordAssessment(ctx context.Context, tx pgx.Tx, r LiabilityHandoffRequested, j postedJournal, entries []postingEntry) error {
	var batch pgx.Batch
	// The same business entry can be redelivered under another handoff key.
	for i, e := range r.Entries {
		part := entries[i].Parts[0]
		minor := part.Amount.MinorUnits()
		if part.CreditAssessment {
			minor = -minor
		}
		batch.Queue(`INSERT INTO assessment
			(entry_id,liability_id,return_reference,version_no,amount_minor,filed_on,first_filed_on,filed_at,
			 days_late,late_filings_in_lookback,nil,deemed,cause)
			VALUES ($1,$2,$3,$4,$5,$6::text::date,$7::text::date,$8,$9,$10,$11,$12,$13)
			ON CONFLICT (entry_id) DO NOTHING`, j.EntryIDs[i], l.id, r.ReturnReference, e.VersionNo, minor,
			r.FiledOn, r.FirstFiledOn, r.FiledAt, r.Lateness.DaysLate, r.Lateness.LateFilingsInLookback, r.Lateness.Nil, r.Lateness.Deemed, r.Cause)
	}
	return tx.SendBatch(ctx, &batch).Close()
}
