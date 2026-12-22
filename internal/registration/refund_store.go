package registration

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/audit"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

func pendingRefund(ctx context.Context, tx pgx.Tx, ref, request string) (refundCertificate, error) {
	r := refundCertificate{Reference: request}
	err := tx.QueryRow(ctx, `SELECT revision,to_char(valid_from,'YYYY-MM-DD'),to_char(valid_until,'YYYY-MM-DD'),signatories,previous_serial,maker,ceiling_period
 FROM refund_certificate_request WHERE accreditation=$1 AND reference=$2 AND credential IS NULL FOR UPDATE`, ref, request).Scan(&r.Revision, &r.From, &r.Until, &r.Signatories, &r.Previous, &r.maker, &r.Period)
	if errors.Is(err, pgx.ErrNoRows) {
		return r, domain.ErrNotFound
	}
	return r, err
}

func insertRefund(ctx context.Context, tx pgx.Tx, ref string, r refundCertificate, now time.Time) error {
	_, err := tx.Exec(ctx, `INSERT INTO refund_certificate_request
 (reference,accreditation,revision,valid_from,valid_until,signatories,previous_serial,maker,proposed_at,ceiling_period)
 VALUES ($1,$2,$3,$4::date,$5::date,$6,$7,$8,$9,$10)`, r.Reference, ref, r.Revision, r.From, r.Until, r.Signatories, r.Previous, r.maker, now, r.Period)
	return err
}

func approveRefund(ctx context.Context, tx pgx.Tx, r refundCertificate, checker domain.PrincipalID, record string, now time.Time) error {
	tag, err := tx.Exec(ctx, `UPDATE refund_certificate_request SET approved_by=$2,credential=$3,approved_at=$4
 WHERE reference=$1 AND revision=$5 AND credential IS NULL`, r.Reference, checker, record, now, r.Revision)
	if err == nil && tag.RowsAffected() != 1 {
		return ErrStateConflict
	}
	return err
}

func currentRefund(ctx context.Context, tx pgx.Tx, ref string) (string, error) {
	var serial string
	err := tx.QueryRow(ctx, `SELECT serial FROM issued_credential WHERE registration_reference=$1 AND kind='vat_refund' AND status='valid' FOR UPDATE`, ref).Scan(&serial)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	return serial, err
}

func revokeRefund(ctx context.Context, db store.DBTX, ref, day string, now time.Time) error {
	var credential string
	err := db.QueryRow(ctx, `UPDATE issued_credential SET status='invalid',invalidated_at=$2,updated_at=$2,invalidation_effective_date=$3::date
 WHERE registration_reference=$1 AND kind='vat_refund' AND status='valid' RETURNING reference`, ref, now, day).Scan(&credential)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	return audit.WriteState(ctx, db, audit.StateChange{Target: credential, Kind: "issued_credential", Action: "credential_invalidated", Before: "valid", After: "invalid", Reason: "refund_revoked", At: now})
}

func refundState(ctx context.Context, tx pgx.Tx, serial, day string) (string, error) {
	var state string
	err := tx.QueryRow(ctx, `SELECT CASE WHEN status='invalid' THEN 'revoked'
 WHEN valid_until < $2::date THEN 'expired' WHEN effective_date > $2::date THEN 'not_started' ELSE 'active' END
 FROM issued_credential WHERE kind='vat_refund' AND serial=$1`, serial, day).Scan(&state)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", domain.ErrNotFound
	}
	return state, err
}
