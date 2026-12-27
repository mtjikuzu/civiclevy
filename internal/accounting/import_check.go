package accounting

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/delivery"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

const importMismatch = "import_mismatch"

// ErrImportMismatch blocks real delivery without issuing a Filing refusal.
var ErrImportMismatch = errors.New(importMismatch)

// CheckImportMismatch keeps a failed comparison closed across restarts.
func CheckImportMismatch(ctx context.Context, db store.DBTX) error {
	return checkImport(ctx, db, false)
}

func checkImport(ctx context.Context, db store.DBTX, requireFinished bool) error {
	var state, reference string
	err := db.QueryRow(ctx, `SELECT state, mismatch_business_reference FROM import_progress
		WHERE singleton FOR SHARE`).Scan(&state, &reference)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return err
	}
	if state == importMismatch {
		return fmt.Errorf("%w: %s", ErrImportMismatch, reference)
	}
	// Only a successful comparison commits finished, in the same transaction
	// as the job. A missing progress row also means the check is outstanding.
	if requireFinished && state != finished {
		return fmt.Errorf("accounting import: %w: %w", delivery.ErrReceiverStarting, domain.ErrUnavailable)
	}
	return nil
}

// ImportReadiness exposes only the public cutover state and cumulative count.
func ImportReadiness(ctx context.Context, db store.DBTX) (string, int64, error) {
	p, err := readImportProgress(ctx, db)
	return p.State, p.HandoffsImported, err
}

// A failed item rolls back. Carry its comparison to the fenced job stop so
// the diagnostic and the failure are committed together.
type failedImportCheck struct {
	report ImportProgress
}

func (e *failedImportCheck) Error() string {
	return importMismatch + ": " + e.report.MismatchBusinessReference
}

func (e *failedImportCheck) Unwrap() error { return ErrImportMismatch }

// Save a clean comparison in the same transaction as the finished job.
// If an acknowledgement became visible after paging, replay it first.
func (r HandoffReceiver) nextImportPage(ctx context.Context, tx pgx.Tx, run JobRun) ([]acknowledgedHandoff, error) {
	for {
		page, err := acknowledgementPage(ctx, tx, run)
		if err != nil || len(page) > 0 {
			return page, err
		}
		report, err := r.compareImport(ctx, tx, run.Cutoff)
		if err != nil {
			return nil, err
		}
		if report.RealHandoffs < report.SimulatedAcknowledgements {
			continue
		}
		if report.MismatchBusinessReference != "" {
			return nil, &failedImportCheck{report}
		}
		return nil, report.saveComparison(ctx, tx)
	}
}

// Compare both sides in one snapshot. A reversal carries the signed amount
// of the assessment it reverses. Count only Filing entries on the imported
// journals, excluding any charges generated during replay. The sequence is
// shared with the live simulation, so never rewind or consume it here.
const importComparison = `
WITH acknowledgements AS (
	SELECT a.handoff_reference, a.business_references->>0 AS business_reference,
		a.journal_reference, i.journal_id, j.id AS matched_id
	FROM handoff_acknowledgement a
	LEFT JOIN instruction i ON i.source=$1 AND i.message=$2 AND i.reference=a.handoff_reference
	LEFT JOIN ledger_journal j ON j.id=i.journal_id AND j.journal_reference=a.journal_reference
		AND i.source=a.source AND i.content_sha256=a.request_digest
	WHERE a.acknowledged_at <= $3
), simulated AS (
	SELECT handoff_reference, source, business_reference,
		CASE kind WHEN 'post' THEN $4::text ELSE $5::text END AS kind,
		amount::numeric * power(10::numeric, $6::integer) AS minor
	FROM journal WHERE recorded_at <= $3
), actual AS (
	SELECT h.handoff_reference, e.source, e.kind, e.business_reference, a.amount_minor
	FROM acknowledgements h JOIN ledger_entry e ON e.journal_id=h.journal_id
	LEFT JOIN assessment a ON a.entry_id=coalesce(e.reverses_entry_id,e.id)
	WHERE e.source=$1
), entries AS (
	SELECT count(DISTINCT s.handoff_reference) AS handoffs,
		count(s.business_reference) AS simulated_count, count(r.business_reference) AS real_count,
		min(s.business_reference) FILTER (WHERE r.amount_minor IS DISTINCT FROM s.minor) AS mismatch,
		min(r.business_reference) FILTER (WHERE s.business_reference IS NULL) AS extra
	FROM simulated s FULL JOIN actual r USING (handoff_reference,source,kind,business_reference)
), replies AS (
	SELECT count(*) AS simulated_count, count(journal_id) AS handoffs, count(matched_id) AS real_count,
		min(coalesce(nullif(business_reference,''),handoff_reference)) FILTER (
			WHERE matched_id IS NULL OR CASE WHEN journal_reference ~ '^JRN-[0-9]+$'
				THEN substring(journal_reference FROM 5)::numeric > coalesce(
					(SELECT last_value FROM pg_sequences WHERE schemaname='accounting'
						AND sequencename='journal_reference_seq'),0)
				ELSE true END) AS mismatch
	FROM acknowledgements
)
SELECT e.handoffs,e.simulated_count,a.simulated_count,a.handoffs,e.real_count,a.real_count,
	coalesce(e.mismatch,a.mismatch,e.extra,'')
FROM entries e CROSS JOIN replies a`

func (r HandoffReceiver) compareImport(ctx context.Context, q store.DBTX, cutoff time.Time) (ImportProgress, error) {
	var p ImportProgress
	err := q.QueryRow(ctx, importComparison, handoffSource, handoffMessage, cutoff,
		assessmentKind, assessmentReversalKind, r.Intake.Pack.FractionalDigits).Scan(
		&p.SimulatedHandoffs, &p.SimulatedEntries, &p.SimulatedAcknowledgements,
		&p.RealHandoffs, &p.RealEntries, &p.RealAcknowledgements, &p.MismatchBusinessReference)
	return p, err
}

func (p ImportProgress) saveComparison(ctx context.Context, tx pgx.Tx) error {
	_, err := tx.Exec(ctx, `UPDATE import_progress SET
		simulated_handoffs=$1, simulated_entries=$2, simulated_acknowledgements=$3,
		real_handoffs=$4, real_entries=$5, real_acknowledgements=$6,
		mismatch_business_reference=$7, state=CASE WHEN $7='' THEN state ELSE $8 END
		WHERE singleton`, p.SimulatedHandoffs, p.SimulatedEntries, p.SimulatedAcknowledgements,
		p.RealHandoffs, p.RealEntries, p.RealAcknowledgements, p.MismatchBusinessReference, importMismatch)
	return err
}
