package registration

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/audit"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/outbox"
	"github.com/mtjikuzu/civiclevy/internal/party"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

// A change alert must not follow a profile edit made after the replacement
// was registered. Other notices continue to use the current profile.
func loadTaxpayerNoticeOwner(ctx context.Context, db store.DBTX, taxpayer string, cutoff *time.Time) (noticeOwner, error) {
	var o noticeOwner
	var raw []byte
	err := db.QueryRow(ctx, `SELECT p.owner,p.office,t.tin,v.profile
 FROM taxpayer t JOIN party p ON p.reference=t.party
 JOIN party_profile_version v ON v.party=p.reference
 WHERE t.reference=$1 AND (($2::timestamptz IS NULL AND v.revision=p.revision)
    OR v.recorded_at <= $2)
 ORDER BY v.recorded_at DESC, v.revision DESC LIMIT 1`, taxpayer, cutoff).Scan(&o.owner, &o.office, &o.tin, &raw)
	if err == nil {
		err = party.DecodeProfile(db, raw, &o.profile)
	}
	return o, err
}

// Resolve through the exact application or registration, since a principal
// can represent more than one taxpayer. Rejections can precede party creation.
func loadNoticeOwner(ctx context.Context, db store.DBTX, d outbox.TransitionData) (noticeOwner, error) {
	var o noticeOwner
	var raw []byte
	var err error
	switch d.Action {
	case ActionCompleted, ActionRejected:
		err = db.QueryRow(ctx, `SELECT a.owner, COALESCE(p.office,a.office), COALESCE(t.tin,''), COALESCE(pv.profile,v.profile)
        FROM party_application a
        JOIN party_application_version v ON v.application=a.reference AND v.revision=$2
        LEFT JOIN taxpayer t ON t.reference=a.taxpayer_ref
        LEFT JOIN party p ON p.reference=a.party_ref
        LEFT JOIN party_profile_version pv ON pv.party=p.reference AND pv.revision=p.revision
        WHERE a.reference=$1`, d.Target, d.Revision).Scan(&o.owner, &o.office, &o.tin, &raw)
	case countrypack.CertificateExpiry, countrypack.IdentityExpiry:
		err = db.QueryRow(ctx, `SELECT p.owner,p.office,v.profile
 FROM party p JOIN party_profile_version v ON v.party=p.reference AND v.revision=p.revision
 WHERE p.reference=CASE WHEN $2 THEN (SELECT t.party FROM taxpayer t JOIN issued_credential c
 ON c.taxpayer=t.reference WHERE c.serial=$1 AND c.credential<>'') ELSE $1 END`, d.Target, d.Action == countrypack.CertificateExpiry).Scan(&o.owner, &o.office, &raw)
	default:
		err = db.QueryRow(ctx, `SELECT p.owner,p.office,t.tin,v.profile
        FROM taxpayer t JOIN party p ON p.reference=t.party
        JOIN party_profile_version v ON v.party=p.reference AND v.revision=p.revision
        WHERE t.reference=CASE WHEN $1::text<>'' THEN
            (SELECT taxpayer FROM type_registration WHERE reference=$1)
            ELSE (SELECT taxpayer FROM taxpayer_status_request WHERE reference=$2) END`,
			d.RegistrationReference, d.Target).Scan(&o.owner, &o.office, &o.tin, &raw)
	}
	if err == nil {
		err = party.DecodeProfile(db, raw, &o.profile)
	}
	return o, err
}

func saveOwnerNotice(ctx context.Context, db store.DBTX, input noticeInput, pack *countrypack.Pack, batch noticeBatch, n renderedNotice) error {
	language, office := batch.language, batch.office
	var state string
	var id int64
	err := db.QueryRow(ctx, `INSERT INTO owner_notice
        (event_id,family,pack_version,language,channel,recipient,template_version,body,state,reason,office,notice_number)
        VALUES ($1,$2,$3,$4,NULLIF($5,''),NULLIF($6,''),NULLIF($7,0),NULLIF($8,''),
            CASE WHEN $5='portal' THEN 'delivered' WHEN $9::text='' THEN 'pending' ELSE 'unsendable' END,NULLIF($9,''),$10,NULLIF($11,''))
        ON CONFLICT (event_id,family,channel) DO NOTHING RETURNING id,state`,
		input.id, input.family, pack.Edition, language, n.channel, n.recipient, n.version, n.body, n.reason, office, input.noticeNumber).Scan(&id, &state)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	err = audit.WriteState(ctx, db, audit.StateChange{Target: fmt.Sprint(id), Kind: noticeTarget, Action: "notice_created", After: state, Correlation: input.id, At: batch.recordedAt})
	if err != nil || n.channel != letterChannel {
		return err
	}
	pdf := n.attachment
	if len(pdf) == 0 {
		pdf, err = letterPDF(language, n.recipient, n.body, pack.Credential.Issuer)
		if err != nil {
			return err
		}
	}
	sealed, err := store.ProfileKey(db).Seal(pdf)
	if err != nil {
		return err
	}
	_, err = db.Exec(ctx, `INSERT INTO letter_print_queue (notice_id,office,sealed_pdf) VALUES ($1,$2,$3)`, id, office, sealed)
	return err
}
