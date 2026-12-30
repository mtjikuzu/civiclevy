package payments

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

type storedAgencyClaim struct {
	Reference              string
	Agency                 string
	Taxpayer               string
	AmountOutstandingMinor int64
	Basis                  string
	EvidenceSHA256         string
	State                  string
	Maker                  domain.PrincipalID
	DecidedBy              domain.PrincipalID
	WithdrawalRequestedBy  domain.PrincipalID
	PackVersion            string
	Revision               int
	CreatedAt              time.Time
	UpdatedAt              time.Time
}

const agencyClaimColumns = `reference, agency, taxpayer, amount_outstanding_minor,
	basis, evidence_sha256, state, maker, decided_by, withdrawal_requested_by,
	pack_version, revision, created_at, updated_at`

func scanAgencyClaim(row pgx.Row) (storedAgencyClaim, error) {
	var claim storedAgencyClaim
	err := row.Scan(
		&claim.Reference, &claim.Agency, &claim.Taxpayer, &claim.AmountOutstandingMinor,
		&claim.Basis, &claim.EvidenceSHA256, &claim.State, &claim.Maker,
		&claim.DecidedBy, &claim.WithdrawalRequestedBy, &claim.PackVersion,
		&claim.Revision, &claim.CreatedAt, &claim.UpdatedAt,
	)
	return claim, err
}

func insertAgencyClaim(ctx context.Context, db store.DBTX, claim storedAgencyClaim) error {
	_, err := db.Exec(ctx, `INSERT INTO payments.agency_claim
		(reference, agency, taxpayer, amount_outstanding_minor, basis,
		 evidence_sha256, state, maker, decided_by, withdrawal_requested_by,
		 pack_version, revision, created_at, updated_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14)`,
		claim.Reference, claim.Agency, claim.Taxpayer, claim.AmountOutstandingMinor,
		claim.Basis, claim.EvidenceSHA256, claim.State, claim.Maker, claim.DecidedBy,
		claim.WithdrawalRequestedBy, claim.PackVersion, claim.Revision,
		claim.CreatedAt, claim.UpdatedAt)
	return err
}

func loadAgencyClaim(ctx context.Context, db store.DBTX, reference string) (storedAgencyClaim, bool, error) {
	claim, err := scanAgencyClaim(db.QueryRow(ctx, `SELECT `+agencyClaimColumns+`
		FROM payments.agency_claim WHERE reference = $1`, reference))
	if errors.Is(err, pgx.ErrNoRows) {
		return storedAgencyClaim{}, false, nil
	}
	if err != nil {
		return storedAgencyClaim{}, false, err
	}
	return claim, true, nil
}

func loadAgencyClaimForUpdate(ctx context.Context, tx pgx.Tx,
	reference string,
) (storedAgencyClaim, bool, error) {
	claim, err := scanAgencyClaim(tx.QueryRow(ctx, `SELECT `+agencyClaimColumns+`
		FROM payments.agency_claim WHERE reference = $1 FOR UPDATE`, reference))
	if errors.Is(err, pgx.ErrNoRows) {
		return storedAgencyClaim{}, false, nil
	}
	if err != nil {
		return storedAgencyClaim{}, false, err
	}
	return claim, true, nil
}

func updateAgencyClaim(ctx context.Context, tx pgx.Tx, claim storedAgencyClaim) error {
	tag, err := tx.Exec(ctx, `UPDATE payments.agency_claim
		SET state = $3, decided_by = $4, withdrawal_requested_by = $5,
		    revision = revision + 1, updated_at = $6, amount_outstanding_minor = $7
		WHERE reference = $1 AND revision = $2`,
		claim.Reference, claim.Revision-1, claim.State, claim.DecidedBy,
		claim.WithdrawalRequestedBy, claim.UpdatedAt, claim.AmountOutstandingMinor)
	if err == nil && tag.RowsAffected() != 1 {
		return domain.NewConflict(domain.ReasonRevisionConflict,
			agencyClaimRevisionPointer, "The agency claim changed.")
	}
	return err
}
