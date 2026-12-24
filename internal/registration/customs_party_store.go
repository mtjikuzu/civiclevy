package registration

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/countrypack"
)

// Serialize publications for a trader before loading the approved projection.
func lockCustomsTrader(ctx context.Context, tx pgx.Tx, reference string) (string, error) {
	var tin string
	err := tx.QueryRow(ctx, `SELECT t.tin FROM taxpayer t
 WHERE t.reference=$1 AND EXISTS (SELECT 1 FROM type_registration r
 WHERE r.taxpayer=t.reference AND r.type=$2 AND r.effective_start IS NOT NULL)
 FOR NO KEY UPDATE`, reference, countrypack.TaxTypeCustomsExcise).Scan(&tin)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	return tin, err
}

func customsMembershipStatus(ctx context.Context, tx pgx.Tx, taxpayer string, now time.Time,
	packs ...*countrypack.Pack) (string, error) {
	var pack *countrypack.Pack
	if len(packs) > 0 {
		pack = packs[0]
	}
	var state string
	err := tx.QueryRow(ctx, `SELECT state FROM type_registration
 WHERE taxpayer=$1 AND type=$2 AND effective_start <= $3 AND state IN ('active','suspended','closed')
 ORDER BY effective_start DESC, requested_at DESC LIMIT 1`, taxpayer, countrypack.TaxTypeCustomsExcise, localDay(pack, now)).Scan(&state)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	return state, err
}

func receiveCustomsParty(ctx context.Context, tx pgx.Tx, taxpayer string, payload CustomsParty, grant, edition string, now time.Time) error {
	_, err := tx.Exec(ctx, `WITH last AS (
 SELECT revision,payload FROM customs_party_receipt WHERE taxpayer=$1 ORDER BY revision DESC LIMIT 1
 )
 INSERT INTO customs_party_receipt(taxpayer,revision,payload,instrument,pack_version,received_at)
 SELECT $1,COALESCE((SELECT revision FROM last),0)+1,$2::jsonb,$3,$4,$5
 WHERE (SELECT payload FROM last) IS DISTINCT FROM $2::jsonb`, taxpayer, payload, grant, edition, now)
	return err
}

// Mirror the live taxpayer and role binding required by lockDelegation.
func loadBrokerMandates(ctx context.Context, tx pgx.Tx, client, kind string) ([]RepresentativeMandate, error) {
	rows, err := tx.Query(ctx, mandateSelect+`
 WHERE m.client=$1 AND m.kind=$2 AND m.state=$3
 AND rt.status=$4 AND ra.taxpayer=rt.reference AND ra.kind=m.kind
 ORDER BY m.reference`, client, kind, MandateStateAccepted, TaxpayerStatusActive)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (RepresentativeMandate, error) { return scanMandate(r) })
}
