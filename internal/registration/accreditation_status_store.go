package registration

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

func lockAccreditation(ctx context.Context, db store.DBTX, ref string) (accreditationSnapshot, error) {
	var a accreditationSnapshot
	err := db.QueryRow(ctx, `SELECT a.reference, a.party, a.taxpayer, p.office, `+store.AssignmentSegmentSQL+`, a.subtype, a.exemption_scope, a.state, a.revision,
		to_char(a.valid_start,'YYYY-MM-DD'),to_char(a.valid_end,'YYYY-MM-DD')
		FROM accreditation_exemption a JOIN party p ON p.reference=a.party
		WHERE a.reference=$1 FOR UPDATE OF a,p`, ref).Scan(
		&a.Reference, &a.party, &a.taxpayer, &a.office, &a.segment, &a.Subtype, &a.ExemptionScope,
		&a.State, &a.Revision, &a.ValidStart, &a.ValidEnd)
	if errors.Is(err, pgx.ErrNoRows) {
		return a, domain.ErrNotFound
	}
	return a, err
}

func latestAccreditationChange(ctx context.Context, db store.DBTX, ref, day string) (state, date string, err error) {
	err = db.QueryRow(ctx, `SELECT proposed_state,to_char(effective_date,'YYYY-MM-DD')
		FROM accreditation_status_request WHERE accreditation=$1 AND approved_by IS NOT NULL
		AND effective_date <= $2::date ORDER BY revision DESC LIMIT 1`, ref, day).Scan(&state, &date)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", "", nil
	}
	return state, date, err
}

func insertAccreditationChange(ctx context.Context, db store.DBTX, a accreditationSnapshot, c accreditationChange, now time.Time) error {
	_, err := db.Exec(ctx, `INSERT INTO accreditation_status_request
		(reference,accreditation,revision,proposed_state,effective_date,reason,maker,proposed_at,
		 validity_action,old_end_date,new_end_date)
		VALUES ($1,$2,$3,$4,$5::date,$6,$7,$8,$9,CASE WHEN $9 <> '' THEN $10::date END,NULLIF($11,'')::date)`,
		c.Reference, a.Reference, c.Revision, c.State, c.EffectiveDate, c.Reason, c.maker, now, c.Action, a.ValidEnd, c.NewEnd)
	return err
}

func pendingAccreditationChange(ctx context.Context, db store.DBTX, ref, request string) (accreditationChange, error) {
	c := accreditationChange{Reference: request}
	err := db.QueryRow(ctx, `SELECT revision,CASE WHEN validity_action='' THEN proposed_state ELSE '' END,
		 to_char(effective_date,'YYYY-MM-DD'),reason,maker,validity_action,COALESCE(to_char(new_end_date,'YYYY-MM-DD'),'')
		FROM accreditation_status_request WHERE accreditation=$1 AND reference=$2 AND approved_by IS NULL FOR UPDATE`, ref, request).Scan(
		&c.Revision, &c.State, &c.EffectiveDate, &c.Reason, &c.maker, &c.Action, &c.NewEnd)
	if errors.Is(err, pgx.ErrNoRows) {
		return c, domain.ErrNotFound
	}
	return c, err
}

func approveAccreditationChange(ctx context.Context, db store.DBTX, ref string, c accreditationChange, checker domain.PrincipalID, now time.Time) error {
	tag, err := db.Exec(ctx, `UPDATE accreditation_exemption SET state=$3,revision=revision+1,
		valid_end=COALESCE(NULLIF($5,'')::date,valid_end),
		suspended_at=CASE WHEN $3='suspended' THEN $4::timestamptz END, updated_at=$4
		WHERE reference=$1 AND revision=$2`, ref, c.Revision, c.State, now, c.NewEnd)
	if err != nil {
		return err
	}
	if tag.RowsAffected() != 1 {
		return domain.NewConflict(domain.ReasonStaleRevision, pointerRevision, "accreditation changed concurrently")
	}
	_, err = db.Exec(ctx, `UPDATE accreditation_status_request SET approved_by=$2,approved_at=$3 WHERE reference=$1`, c.Reference, checker, now)
	return err
}

// The first later validity decision retains the end that applied on day.
func accreditationEndOn(ctx context.Context, db store.DBTX, a accreditationSnapshot, day string) (string, error) {
	var end string
	err := db.QueryRow(ctx, `SELECT to_char(old_end_date,'YYYY-MM-DD')
		FROM accreditation_status_request WHERE accreditation=$1 AND approved_by IS NOT NULL
		AND effective_date>$2::date AND old_end_date IS NOT NULL ORDER BY revision LIMIT 1`, a.Reference, day).Scan(&end)
	if errors.Is(err, pgx.ErrNoRows) {
		return a.ValidEnd, nil
	}
	return end, err
}

func listExpiringAccreditations(ctx context.Context, db store.DBTX, office, today string, days int, segments []string) ([]expiringAccreditation, error) {
	// Compare the day difference so a large window cannot overflow date addition.
	rows, err := db.Query(ctx, `SELECT a.reference,a.party,p.display_name,a.subtype,a.exemption_scope,
 to_char(a.valid_end,'YYYY-MM-DD'),a.state
 FROM accreditation_exemption a JOIN party p ON p.reference=a.party
 WHERE p.office=$1 AND `+store.AssignmentSegmentSQL+` = ANY($4) AND a.valid_end > $2::date AND a.valid_end - $2::date <= $3::bigint
 ORDER BY a.valid_end,p.display_name,a.reference`, office, today, days, segments)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[expiringAccreditation])
}
