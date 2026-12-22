package party

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/store"
)

func insertCompanyAttempt(ctx context.Context, db store.DBTX, d *Draft, a companyAttempt, edition string, sealed []byte, now time.Time, retry *time.Time) error {
	_, err := db.Exec(ctx, `INSERT INTO company_entry_attempt
 (application,revision,attempt,correlation,actor,pack_version,outcome,sealed_facts,recorded_at,retry_at)
 VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10)`, d.Reference, d.Revision, a.attempt, a.correlation, a.actor, edition, d.CompanyCheck.Outcome, sealed, now, retry)
	return err
}

func dueCompanyAttempt(ctx context.Context, db store.DBTX, now time.Time) (string, int, companyAttempt, error) {
	var ref string
	var rev int
	var a companyAttempt
	err := db.QueryRow(ctx, `SELECT c.application,c.revision,c.actor,c.correlation,c.attempt+1
 FROM company_entry_attempt c JOIN party_application p
 ON p.reference=c.application AND p.revision=c.revision AND p.state='draft'
 WHERE c.retry_at <= $1 AND NOT EXISTS (
 SELECT 1 FROM company_entry_attempt n WHERE n.application=c.application
 AND n.revision=c.revision AND n.attempt>c.attempt)
 ORDER BY c.retry_at,c.application LIMIT 1 FOR UPDATE OF c SKIP LOCKED`, now).Scan(&ref, &rev, &a.actor, &a.correlation, &a.attempt)
	return ref, rev, a, err
}

func (s *Service) readCompanyCheck(ctx context.Context, db store.DBTX, d *Draft) error {
	if d.Profile.CompanyNumber == nil {
		return nil
	}
	var c CompanyCheck
	var sealed []byte
	err := db.QueryRow(ctx, `SELECT correlation,outcome,sealed_facts FROM company_entry_attempt
 WHERE application=$1 AND revision=$2 ORDER BY attempt DESC LIMIT 1`, d.Reference, d.Revision).Scan(&c.Correlation, &c.Outcome, &sealed)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	d.CompanyCheck = &c
	if sealed == nil {
		return nil
	}
	raw, err := s.ownershipKey.Open(sealed)
	if err != nil {
		return err
	}
	return json.Unmarshal(raw, &c.Facts)
}
