package registration

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

type annualCandidate struct {
	Taxpayer, Party, Kind, Office, Boundary            string
	Revision, FirstYear, PreviousYears, PreviousPeriod int
	PreviousBoundary                                   string
}

// The daily run lock serializes writers. Start at domestic classification
// (temporary customs parties have no size), or resume after the last review.
func annualCandidates(ctx context.Context, db store.DBTX, day time.Time) ([]annualCandidate, error) {
	rows, err := db.Query(ctx, `
        SELECT t.reference, p.reference, p.kind, p.office,
               COALESCE(NULLIF(p.service_group, ''), initial.boundary), p.revision,
               COALESCE(last.review_year + 1, GREATEST(initial.first_year, extract(year FROM t.registered_on)::int)),
               COALESCE(last.years_below, 0), COALESCE(last.hysteresis_years, 0), COALESCE(last.boundary, '')
        FROM taxpayer t JOIN party p ON p.reference = t.party
        LEFT JOIN LATERAL (
            SELECT review_year, years_below, hysteresis_years, boundary
            FROM annual_segmentation WHERE taxpayer = t.reference ORDER BY review_year DESC LIMIT 1
        ) last ON true
        JOIN LATERAL (
            SELECT CASE WHEN service_group = 'hnwi' THEN service_group ELSE size END AS boundary,
                   extract(year FROM recorded_at AT TIME ZONE 'UTC')::int AS first_year
            FROM segmentation_decision WHERE party = p.reference AND size <> ''
            ORDER BY profile_revision LIMIT 1
        ) initial ON true
        WHERE t.status IN ('active', 'dormant', 'suspended') AND t.registered_on <= $1
          AND (last.review_year IS NULL OR last.review_year < $2)
        ORDER BY p.reference FOR SHARE OF p`, day, day.Year())
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[annualCandidate])
}

func historicalSegmentation(ctx context.Context, db store.DBTX, ref string, year int) (SegmentationRecord, error) {
	end := time.Date(year+1, time.January, 1, 0, 0, 0, 0, time.UTC)
	return scanSegmentationRecord(db.QueryRow(ctx, segmentationSelect+`
        WHERE party = $1 AND recorded_at < $2 ORDER BY profile_revision DESC LIMIT 1`, ref, end))
}

func insertAnnualReview(ctx context.Context, db store.DBTX, taxpayer string, year int, record SegmentationRecord, r countrypack.AnnualReview, now time.Time) error {
	_, err := db.Exec(ctx, `INSERT INTO annual_segmentation
        (taxpayer, review_year, party, profile_revision, boundary, decision,
         years_below, hysteresis_years, recommend_demotion, recorded_at)
 VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10)`, taxpayer, year, record.Party, record.ProfileRevision, r.Boundary, record.SegmentationDecision, r.YearsBelow, r.HysteresisYears, r.RecommendDemotion, now)
	return err
}
