package registration

import (
	"context"

	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

func recordConfirmingOfficer(ctx context.Context, db store.DBTX, r TaxpayerStatusRequest, officer domain.PrincipalID) error {
	tag, err := db.Exec(ctx, `UPDATE taxpayer_status_request
        SET confirming_officers = array_append(array_remove(confirming_officers, $2::text), $2)
        WHERE reference = $1 AND target_revision = $3 AND decision_state = 'pending' AND channel = 'owner'`, r.Reference, officer, r.TargetRevision)
	if err != nil {
		return err
	}
	if tag.RowsAffected() != 1 {
		return domain.NewConflict(domain.ReasonStaleRevision, pointerRevision, "closure request state changed")
	}
	return nil
}

func loadOwnerClosures(ctx context.Context, db store.DBTX, taxpayer string, owner domain.PrincipalID, reference string) ([]OwnerClosure, error) {
	rows, err := db.Query(ctx, `SELECT r.reference, r.channel, v.ground, to_char(r.event_date, 'YYYY-MM-DD'), r.decision_state
        FROM taxpayer_status_request r
        JOIN deregistration_ground_verification v ON v.case_reference = r.reference
        WHERE r.taxpayer = $1 AND r.maker = $2 AND r.channel = 'owner' AND ($3 = '' OR r.reference = $3)
        ORDER BY r.created_at, r.reference`, taxpayer, owner, reference)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return collectRows(rows, func(row rowScanner) (OwnerClosure, error) {
		var view OwnerClosure
		err := row.Scan(&view.Reference, &view.Channel, &view.Ground, &view.EventDate, &view.DecisionState)
		return view, err
	}, "scan owner closure", "iterate owner closures")
}
