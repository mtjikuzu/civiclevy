package registration

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

type controlVersion struct {
	Party     string
	Threshold int
	Payload   []byte
}

func matchingOwnership(ctx context.Context, db store.DBTX, exclude string, keys []string) ([]controlVersion, error) {
	rows, err := db.Query(ctx, `SELECT v.party,v.threshold_percent,v.payload_ciphertext
 FROM ownership_version v JOIN taxpayer t ON t.reference=v.taxpayer
 WHERE v.party<>$1 AND t.status='active'
 AND (v.person_keys IS NULL OR v.person_keys && $2)
 AND NOT EXISTS (SELECT 1 FROM ownership_version newer
 WHERE newer.taxpayer=v.taxpayer AND newer.version>v.version)`, exclude, keys)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[controlVersion])
}

// Only a verified agent binding identifies the person. Evidence references
// and the assisted capture operator are not person identifiers.
func walkInPerson(ctx context.Context, db store.DBTX, app Application) (string, error) {
	var id string
	err := db.QueryRow(ctx, `SELECT coalesce((SELECT i.number FROM walk_in_authority w
 JOIN representative_agent a ON a.reference=w.representative AND a.state='verified'
 JOIN taxpayer t ON t.reference=a.taxpayer AND t.status='active'
 JOIN identity_record i ON i.party=t.party AND i.state='active' AND i.kind='individual'
 WHERE w.application=$1 AND w.application_revision=$2 AND w.digital_bank_authority),'')`, app.Reference, app.Revision).Scan(&id)
	return id, err
}

func matchMandates(ctx context.Context, db store.DBTX, exclude string, ids []string, now time.Time,
	roles sharedRoles, packs ...*countrypack.Pack) error {
	var pack *countrypack.Pack
	if len(packs) > 0 {
		pack = packs[0]
	}
	rows, err := db.Query(ctx, `SELECT DISTINCT c.party,m.kind FROM representative_mandate m
 JOIN taxpayer c ON c.reference=m.client AND c.status='active'
 JOIN taxpayer r ON r.reference=m.representative AND r.status='active'
 JOIN representative_agent a ON a.reference=m.representative_agent AND a.state='verified' AND a.taxpayer=r.reference
 JOIN identity_record i ON i.party=r.party AND i.state='active' AND i.kind='individual'
 WHERE c.party<>$1 AND i.number=ANY($2) AND m.state='accepted' AND m.accepted_at<=$3
 AND m.valid_from<=$4 AND m.valid_until>$4`, exclude, ids, now, localDay(pack, now))
	if err != nil {
		return err
	}
	var party, kind string
	_, err = pgx.ForEachRow(rows, []any{&party, &kind}, func() error {
		roles[party] = append(roles[party], kind)
		return nil
	})
	return err
}

func storeSharedControl(ctx context.Context, db store.DBTX, app Application, related []RelatedParty, now time.Time) error {
	if len(related) == 0 {
		_, err := db.Exec(ctx, `UPDATE risk_signal SET state='cleared',updated_at=$3
 WHERE application=$1 AND application_revision=$2 AND signal_type='shared_control' AND state='queued'`, app.Reference, app.Revision, now)
		return err
	}
	_, err := db.Exec(ctx, `INSERT INTO risk_signal
 (reference,application,application_revision,party,signal_type,severity,state,related_parties,created_at,updated_at)
 VALUES ($1,$2,$3,$4,'shared_control','advisory','queued',$5,$6,$6)
 ON CONFLICT (application,application_revision,signal_type) DO UPDATE
 SET related_parties=excluded.related_parties,state='queued',updated_at=excluded.updated_at`,
		generatedAuthorityReference(riskSignalReferencePrefix), app.Reference, app.Revision, app.Party, related, now)
	return err
}

func loadReviewSignals(ctx context.Context, db store.DBTX, app Application) ([]ReviewSignal, error) {
	rows, err := db.Query(ctx, `SELECT signal_type,severity,related_parties FROM risk_signal
 WHERE application=$1 AND application_revision=$2 AND state='queued' ORDER BY signal_type`, app.Reference, app.Revision)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[ReviewSignal])
}
