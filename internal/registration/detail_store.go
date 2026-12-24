package registration

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

// The caller holds the registration lock, including when there is no pending row.
func latestDetails(ctx context.Context, tx pgx.Tx, reg TypeRegistration) (detailVersion, error) {
	var v detailVersion
	err := tx.QueryRow(ctx, `SELECT version,COALESCE(to_char(effective_start,'YYYY-MM-DD'),$2),
 details,COALESCE(maker,''),version > 1 AND approved_by IS NULL,revision
 FROM type_registration_details WHERE registration=$1 ORDER BY version DESC LIMIT 1 FOR UPDATE`,
		reg.Reference, reg.EffectiveStart).Scan(&v.Version, &v.Start, &v.Details, &v.maker, &v.Pending, &v.revision)
	return v, err
}

func insertDetailProposal(ctx context.Context, tx pgx.Tx, ref string, v detailVersion) error {
	_, err := tx.Exec(ctx, `INSERT INTO type_registration_details(registration,version,effective_start,details,maker)
 VALUES ($1,$2,$3,$4,$5)`, ref, v.Version, v.Start, v.Details, v.maker)
	return err
}

func approveDetails(ctx context.Context, tx pgx.Tx, reg TypeRegistration, v detailVersion, checker domain.PrincipalID) error {
	tag, err := tx.Exec(ctx, `UPDATE type_registration_details SET effective_end=$3::date-1, revision=revision+1
 WHERE registration=$1 AND version=$2 AND effective_end IS NULL AND (version=1 OR approved_by IS NOT NULL)`,
		reg.Reference, v.Version-1, v.Start)
	if err != nil {
		return err
	}
	if tag.RowsAffected() != 1 {
		return domain.NewConflict(domain.ReasonStaleRevision, pointerRevision, "type details version changed concurrently")
	}
	tag, err = tx.Exec(ctx, `UPDATE type_registration_details SET approved_by=$4,revision=revision+1,
 provisional=$5,dormant=$6,exempt=$7
 WHERE registration=$1 AND version=$2 AND revision=$3 AND approved_by IS NULL AND maker<>$4`,
		reg.Reference, v.Version, v.revision, checker, reg.Provisional, reg.Dormant, reg.Exempt)
	if err != nil {
		return err
	}
	if tag.RowsAffected() != 1 {
		return domain.NewConflict(domain.ReasonStaleRevision, pointerRevision, "type details version changed concurrently")
	}
	return nil
}

func projectDetails(ctx context.Context, db store.DBTX, reg *TypeRegistration, day string) error {
	return projectDetailsAt(ctx, db, reg, day, nil)
}

func projectDetailsAt(ctx context.Context, db store.DBTX, reg *TypeRegistration, day string, cutoff *time.Time) error {
	if reg.EffectiveStart == "" {
		return nil
	}
	err := db.QueryRow(ctx, `WITH known AS (
 SELECT *, lead(effective_start) OVER (ORDER BY version)-1 AS known_end
 FROM type_registration_details d WHERE registration=$1 AND (version=1 OR
 (approved_by IS NOT NULL AND ($7::timestamptz IS NULL OR EXISTS (
 SELECT 1 FROM history_record h WHERE h.target=d.registration AND h.action='details_approved'
 AND h.metadata->>'details_version'=d.version::text AND h.recorded_at <= $7))))
 )
 SELECT version,details,COALESCE(to_char(effective_start,'YYYY-MM-DD'),$3),
 COALESCE(to_char(known_end,'YYYY-MM-DD'),''),COALESCE(provisional,$4),COALESCE(dormant,$5),COALESCE(exempt,$6)
 FROM known WHERE (effective_start IS NULL OR effective_start<=$2)
 -- Never substitute an older declaration for a known but unavailable approval.
 AND ($7::timestamptz IS NULL OR version=COALESCE((
 SELECT (metadata->>'details_version')::int FROM history_record
 WHERE target=$1 AND action='details_approved' AND recorded_at <= $7
 AND (metadata->>'effective_start')::date <= $2 ORDER BY id DESC LIMIT 1),1))
 ORDER BY version DESC LIMIT 1`,
		reg.Reference, day, reg.EffectiveStart, reg.Provisional, reg.Dormant, reg.Exempt, cutoff).Scan(&reg.DetailsVersion, &reg.Details, &reg.DetailsStart, &reg.DetailsEnd, &reg.Provisional, &reg.Dormant, &reg.Exempt)
	if errors.Is(err, pgx.ErrNoRows) {
		reg.Details, reg.DetailsVersion = nil, 0
		return nil
	}
	return err
}

func hydrateDatedRegistration(ctx context.Context, db store.DBTX, reg *TypeRegistration, day string, packs ...*countrypack.Pack) error {
	if err := projectDetails(ctx, db, reg, day); err != nil {
		return err
	}
	return hydrateTypeRegistration(ctx, db, reg, packs...)
}
