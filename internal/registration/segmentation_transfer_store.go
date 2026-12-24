package registration

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/outbound"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

type segmentRecommendation struct {
	Taxpayer, Boundary, Target, Size, Source string
}

func assignedBoundary(ctx context.Context, db store.DBTX, ref string) (string, error) {
	var boundary string
	err := db.QueryRow(ctx, `SELECT COALESCE(NULLIF(p.service_group,''),CASE WHEN d.service_group='hnwi' THEN d.service_group ELSE d.size END)
 FROM party p JOIN segmentation_decision d ON p.reference=d.party
 WHERE p.reference=$1 AND d.size<>'' ORDER BY d.profile_revision LIMIT 1`, ref).Scan(&boundary)
	return boundary, err
}

func assignedBoundaryOrEmpty(ctx context.Context, db store.DBTX, ref string) (string, error) {
	boundary, err := assignedBoundary(ctx, db, ref)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	return boundary, err
}

func assignmentBoundary(decision countrypack.SegmentationDecision) string {
	if decision.ServiceGroup == countrypack.ServiceGroupHNWI {
		return decision.ServiceGroup
	}
	return decision.Size
}

func saveSegmentRecommendation(ctx context.Context, db store.DBTX, r segmentRecommendation) error {
	_, err := db.Exec(ctx, `INSERT INTO segmentation_transfer(taxpayer,boundary,target,size,source_key)
 VALUES ($1,$2,$3,$4,$5) ON CONFLICT (taxpayer) DO UPDATE SET boundary=excluded.boundary,
 target=excluded.target,size=excluded.size,source_key=excluded.source_key`, r.Taxpayer, r.Boundary, r.Target, r.Size, r.Source)
	return err
}

func clearSegmentRecommendation(ctx context.Context, db store.DBTX, taxpayer string) error {
	_, err := db.Exec(ctx, `DELETE FROM segmentation_transfer WHERE taxpayer=$1`, taxpayer)
	return err
}

func pendingSegmentRecommendations(ctx context.Context, db store.DBTX) ([]segmentRecommendation, error) {
	rows, err := db.Query(ctx, `SELECT taxpayer,boundary,target,size,source_key FROM segmentation_transfer ORDER BY taxpayer FOR UPDATE`)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[segmentRecommendation])
}

func pendingSectorPromotions(ctx context.Context, db store.DBTX) ([]outbound.Request, error) {
	rows, err := db.Query(ctx, `SELECT o.taxpayer,o.request_key,o.payload FROM outbound_request o
 WHERE o.kind=$1 AND o.taxpayer<>''
 AND NOT EXISTS (SELECT 1 FROM transfer_case c WHERE c.source_key=o.request_key)
 ORDER BY o.taxpayer,o.id DESC`, outbound.KindSectorTransfer)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (outbound.Request, error) {
		var req outbound.Request
		if err := row.Scan(&req.Taxpayer, &req.Key, &req.PayloadSchema); err != nil {
			return outbound.Request{}, err
		}
		return req, req.ValidateSchema()
	})
}
