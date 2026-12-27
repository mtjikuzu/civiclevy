package accounting

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/mtjikuzu/civiclevy/internal/domain"
)

type assessedLiability struct {
	id                    int64
	revision              int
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
		ON CONFLICT DO NOTHING RETURNING id, liability_reference, settlement, revision`,
		accountID, origin, r.ReturnType, r.PeriodStart, r.PeriodEnd, settlement).Scan(&l.id, &l.reference, &l.settlement, &l.revision)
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
	if state != liabilityOpen && state != liabilityVoid {
		return domain.NewConflict(domain.ReasonInvalidState, "/settlement", "A positive assessment requires an open or void liability.")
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
		if entries[i].ReversesEntryID != nil {
			continue
		}
		minor := entries[i].Parts[0].assessmentMinor()
		batch.Queue(`INSERT INTO assessment
			(entry_id,liability_id,return_reference,version_no,amount_minor,filed_on,first_filed_on,filed_at,
			 days_late,late_filings_in_lookback,nil,deemed,cause)
			VALUES ($1,$2,$3,$4,$5,$6::text::date,$7::text::date,$8,$9,$10,$11,$12,$13)
			ON CONFLICT (entry_id) DO NOTHING`, j.EntryIDs[i], l.id, r.ReturnReference, e.VersionNo, minor,
			r.FiledOn, r.FirstFiledOn, r.FiledAt, r.Lateness.DaysLate, r.Lateness.LateFilingsInLookback, r.Lateness.Nil, r.Lateness.Deemed, r.Cause)
	}
	return tx.SendBatch(ctx, &batch).Close()
}

// Each nonzero assessment posts one debit and one credit.
type assessmentAccounts struct {
	debit, credit string
}

func (l assessedLiability) reverseAssessment(ctx context.Context, tx pgx.Tx, accountID int64, ref string, entry *postingEntry) error {
	var id, minor, creditID int64
	var effective time.Time
	var original assessmentAccounts
	err := tx.QueryRow(ctx, `SELECT e.id,e.effective_on,a.amount_minor,
		coalesce(d.ledger_account,''),coalesce(c.ledger_account,''),coalesce(c.credit_id,0)
		FROM ledger_entry e JOIN assessment a ON a.entry_id=e.id
		LEFT JOIN ledger_line d ON d.entry_id=e.id AND d.side='debit'
		LEFT JOIN ledger_line c ON c.entry_id=e.id AND c.side='credit'
		WHERE e.source=$1 AND e.kind=$2 AND e.business_reference=$3 AND a.liability_id=$4`,
		handoffSource, assessmentKind, ref, l.id).Scan(&id, &effective, &minor, &original.debit, &original.credit, &creditID)
	if errors.Is(err, pgx.ErrNoRows) {
		return errReversalTargetNotPosted
	}
	if err != nil {
		return err
	}
	part := &entry.Parts[0]
	if minor != part.assessmentMinor() {
		return ErrBusinessReferenceConflict
	}
	entry.ReversesEntryID, entry.EffectiveOn = &id, effective.Format(time.DateOnly)
	part.original, part.CreditAssessment = &original, false
	if minor < 0 {
		part.Debit = postingTarget{AccountID: accountID, CreditID: creditID}
	} else {
		part.Credit = postingTarget{AccountID: accountID, LiabilityID: l.id}
	}
	return nil
}

// Let business-key replays return their original journal before the unique
// reversal link arbitrates competing attempts under different keys.
func assessmentPostingError(err error) error {
	if pgErr, ok := errors.AsType[*pgconn.PgError](err); ok && pgErr.ConstraintName == "ledger_reversed_once" {
		return errReversalAlreadyApplied
	}
	return err
}

// Read the current revision after the account lock and any new credit allocations.
func (l *assessedLiability) readSettlement(ctx context.Context, tx pgx.Tx) (assessed, open int64, err error) {
	err = tx.QueryRow(ctx, `SELECT l.settlement, l.revision,
		coalesce((SELECT sum(CASE line.side WHEN 'debit' THEN line.amount_minor ELSE -line.amount_minor END)
			FROM ledger_line line JOIN ledger_entry entry ON entry.id=line.entry_id
			WHERE line.liability_id=l.id AND line.component='TAXLB'
			  AND entry.kind IN ('assessment', 'assessment_reversal')), 0)::bigint,
		coalesce((SELECT sum(greatest(debit_minor-credit_minor, 0)) FROM liability_balance
			WHERE liability_id=l.id), 0)::bigint
		FROM liability l WHERE l.id=$1`, l.id).Scan(&l.settlement, &l.revision, &assessed, &open)
	return assessed, open, err
}

func (l assessedLiability) updateSettlement(ctx context.Context, tx pgx.Tx, previous string) error {
	tag, err := tx.Exec(ctx, `UPDATE liability SET settlement=$1, revision=revision+1
		WHERE id=$2 AND revision=$3 AND settlement=$4`, l.settlement, l.id, l.revision, previous)
	if err == nil && tag.RowsAffected() == 0 {
		return domain.NewConflict(domain.ReasonRevisionConflict, "/revision", "The liability changed while posting.")
	}
	return err
}
