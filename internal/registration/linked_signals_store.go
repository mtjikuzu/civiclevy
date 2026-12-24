package registration

import (
	"context"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

// Compare only current active profiles, excluding effective declared links
// in either direction. No matching address, party or TIN leaves the query.
func recordAddressReuse(ctx context.Context, db store.DBTX, app Application, taxpayer string, now time.Time,
	packs ...*countrypack.Pack) error {
	var pack *countrypack.Pack
	if len(packs) > 0 {
		pack = packs[0]
	}
	_, err := db.Exec(ctx, `INSERT INTO risk_signal
 (reference,application,application_revision,party,taxpayer,signal_type,severity,state,created_at,updated_at)
 SELECT $1,$2,$3,$4,$5,'shared_physical_address','advisory','queued',$6,$6
 WHERE EXISTS (
     SELECT 1 FROM party_application_version a
     JOIN party_profile_version v ON physical_address_key(v.profile) = physical_address_key(a.profile)
     JOIN party p ON p.reference = v.party AND p.revision = v.revision
     JOIN taxpayer t ON t.party = p.reference AND t.status = 'active'
     LEFT JOIN taxpayer self ON self.party = $4
     WHERE a.application = $2 AND a.revision = $3 AND p.reference <> $4
       AND NOT EXISTS (
           SELECT 1 FROM (VALUES (a.profile, t.tin), (v.profile, self.tin)) AS link(profile, tin)
           CROSS JOIN LATERAL jsonb_array_elements(link.profile->'relationships') r
           WHERE r->>'country' = 'HOME' AND r->>'tin' = link.tin
             AND r->>'effective_start' <= $7
             AND (coalesce(r->>'effective_end','') = '' OR r->>'effective_end' > $7)
       )
 )
 ON CONFLICT (application,application_revision,signal_type) DO NOTHING`,
		generatedAuthorityReference(riskSignalReferencePrefix), app.Reference, app.Revision, app.Party, taxpayer, now, localDay(pack, now))
	return err
}

func bindRegistrationSignals(ctx context.Context, db store.DBTX, app Application) error {
	_, err := db.Exec(ctx, `UPDATE risk_signal SET party=$3,taxpayer=$4
 WHERE application=$1 AND application_revision=$2 AND signal_type IN ('shared_bank_reference','shared_physical_address')`,
		app.Reference, app.Revision, app.Party, app.TaxpayerRef)
	return err
}
