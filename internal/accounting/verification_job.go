package accounting

import (
	"context"
	"errors"
	"strconv"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/domain"
)

const verificationKind = "chain_verification"

// ChainVerification checks changed accounts daily and every account on the
// first run of each local month. All closed months are checked on every run.
type ChainVerification ProjectionReconciliation

// Name identifies the verification run in the scheduler and job history.
func (ChainVerification) Name() string { return verificationKind }

// RunDaily finishes any interrupted run before checking the current day.
func (v ChainVerification) RunDaily(ctx context.Context, _ string) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	day, err := v.Pack.LocalDay(v.Clock.Now())
	if err != nil {
		return err
	}
	w, err := NewJobWorker(ctx, v.Store, v.Clock)
	if err != nil {
		return err
	}
	for {
		run, err := v.verificationRun(ctx, w.db, day)
		if err != nil || run.State == finished {
			return err
		}
		if err := w.Run(ctx, v.Name(), run.ID, verifyNext); err != nil {
			return err
		}
		if run.AsOf == day {
			return nil
		}
	}
}

// Resume before replacing any targets. Capture revisions in one statement so
// a posting that commits later will be picked up even with an older timestamp.
func (v ChainVerification) verificationRun(ctx context.Context, db *Store, day string) (JobRun, error) {
	var run JobRun
	err := db.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended('accounting.chain_verification',0))`); err != nil {
			return err
		}
		last, err := scanJob(tx.QueryRow(ctx, "SELECT "+jobColumns+" FROM accounting.job_run WHERE kind=$1 ORDER BY id DESC LIMIT 1", v.Name()))
		if err != nil && !errors.Is(err, domain.ErrNotFound) {
			return err
		}
		if last.ID != 0 && (last.State != finished || last.AsOf == day) {
			run = last
			return nil
		}
		run, err = insertJob(ctx, tx, v.Name(), day, v.Pack.Edition, v.Clock.Now(), nil)
		if err != nil {
			return err
		}
		all := last.ID == 0 || last.AsOf[:7] != day[:7]
		_, err = tx.Exec(ctx, freezeVerificationTargets, run.ID, all)
		return err
	})
	return run, err
}

const freezeVerificationTargets = `WITH heads AS (
	SELECT account_reference AS subject,id,revision FROM taxpayer_account
	UNION ALL
	SELECT 'general',0,max(revision) FROM account_chain WHERE account_id=0 HAVING count(*)>0
)
INSERT INTO verification_target(subject,run_id,account_id,revision)
SELECT h.subject,$1::bigint,h.id,h.revision FROM heads h
LEFT JOIN verification_target t USING(subject)
WHERE $2 OR h.revision IS DISTINCT FROM t.revision
UNION ALL
SELECT period,$1::bigint,NULL,NULL FROM accounting_period WHERE state='closed'
ON CONFLICT(subject) DO UPDATE SET run_id=excluded.run_id,revision=excluded.revision`

func verifyNext(ctx context.Context, tx pgx.Tx, run JobRun) (string, error) {
	if _, err := tx.Exec(ctx, balanceIsolation); err != nil {
		return "", err
	}
	var key string
	var id int64
	var revision *int
	err := tx.QueryRow(ctx, `SELECT subject,coalesce(account_id,0),revision FROM verification_target
	WHERE run_id=$1 AND subject>$2 ORDER BY subject LIMIT 1`, run.ID, run.Checkpoint).Scan(&key, &id, &revision)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	if revision == nil {
		intact, err := verifySeal(ctx, tx, key)
		if err != nil || intact {
			return key, err
		}
		return key, recordIntegrityFailure(ctx, tx, run.ID, "period_seal", key, 0)
	}
	result, err := verifyChain(ctx, tx, id, *revision)
	if err != nil || result.Intact {
		return key, err
	}
	subject := key + "/" + strconv.Itoa(result.Broken)
	return key, recordIntegrityFailure(ctx, tx, run.ID, chainKind, subject, id)
}

func recordIntegrityFailure(ctx context.Context, tx pgx.Tx, run int64, stream, subject string, id int64) error {
	_, err := tx.Exec(ctx, `INSERT INTO reconciliation_difference(run_id,stream,subject,account_id)
		VALUES($1,$2,$3,nullif($4::bigint,0))`, run, stream, subject, id)
	return err
}
