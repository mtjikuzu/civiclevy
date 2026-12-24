package registration

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

// The caller holds the taxpayer lock across comparison, staging and insertion.
func priorCustomsChange(ctx context.Context, tx pgx.Tx, taxpayer string, change customsChange) (customsResult, error) {
	var version int64
	var same bool
	var out customsResult
	err := tx.QueryRow(ctx, `SELECT version,payload=$2::jsonb,coalesce(application,''),coalesce(status_request,'')
 FROM customs_party_change WHERE taxpayer=$1 ORDER BY version DESC LIMIT 1`, taxpayer, change.Party).Scan(&version, &same, &out.Application, &out.StatusRequest)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return customsResult{}, nil
	case err != nil:
		return customsResult{}, err
	case version > change.Version:
		return customsResult{Outcome: "stale"}, nil
	case version < change.Version:
		return customsResult{}, nil
	case !same:
		return customsResult{}, domain.NewConflict(domain.ReasonCustomsPartyStateRefused, "/customs_party", "customs change payload conflicts with the recorded version")
	default:
		out.Outcome = customsDuplicate
		return out, nil
	}
}

func recordCustomsChange(ctx context.Context, tx pgx.Tx, in customsInput, taxpayer string, out customsResult, edition string) error {
	_, err := tx.Exec(ctx, `INSERT INTO customs_party_change
 (taxpayer,version,payload,application,status_request,actor,request_id,instrument,pack_version,received_at,trusted_weight)
 VALUES ($1,$2,$3,NULLIF($4,''),NULLIF($5,''),$6,$7,$8,$9,$10,$11)`, taxpayer, in.change.Version, in.change.Party, out.Application, out.StatusRequest, in.actor.ID, in.requestID, in.grant.Instrument, edition, in.now, in.trustedWeight)
	return err
}

func checkCustomsVersion(ctx context.Context, tx pgx.Tx, reference, office string) error {
	var stale bool
	err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT FROM customs_party_change c
 JOIN customs_party_change newer ON newer.taxpayer=c.taxpayer AND newer.version>c.version
 WHERE c.application=$1 OR c.status_request=$1)`, reference).Scan(&stale)
	if stale {
		return refuse(reference, office, ErrStaleRevision)
	}
	return err
}

func loadTrustedTrader(ctx context.Context, db store.DBTX, party string) (*TrustedTraderRisk, error) {
	var r TrustedTraderRisk
	err := db.QueryRow(ctx, `SELECT c.payload->>'aeo_tier',c.trusted_weight,c.version,c.pack_version,c.received_at
 FROM customs_party_change c JOIN taxpayer t ON t.reference=c.taxpayer
 WHERE t.party=$1 AND c.trusted_weight IS NOT NULL ORDER BY c.version DESC LIMIT 1`, party).Scan(&r.Tier, &r.Weight, &r.Version, &r.PackVersion, &r.AssessedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	return &r, err
}
