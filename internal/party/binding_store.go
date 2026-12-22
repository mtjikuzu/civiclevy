package party

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/duplicate"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

func lockBindingActor(ctx context.Context, db store.DBTX, actor string) error {
	_, err := db.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1,0))`, "account-binding|"+actor)
	return err
}

func bindingRetry(ctx context.Context, db store.DBTX, actor string, now time.Time, window time.Duration, maximum int) (time.Time, error) {
	var at time.Time
	err := db.QueryRow(ctx, `SELECT recorded_at FROM audit_record
 WHERE actor=$1 AND reason='binding_refused' AND recorded_at>$2
 ORDER BY recorded_at DESC LIMIT 1 OFFSET $3`, actor, now.Add(-window), maximum-1).Scan(&at)
	if errors.Is(err, pgx.ErrNoRows) {
		return time.Time{}, nil
	}
	return at.Add(window), err
}

type bindingTarget struct {
	party, office, identity string
	revision                int
	profile                 Profile
}

func loadBindingTarget(ctx context.Context, db store.DBTX, tin string, key duplicate.Key, birth string) (bindingTarget, error) {
	var b bindingTarget
	var raw []byte
	err := db.QueryRow(ctx, `SELECT p.reference,p.office,p.revision,i.reference,v.profile
 FROM taxpayer t JOIN party p ON p.reference=t.party
 JOIN party_profile_version v ON v.party=p.reference AND v.revision=p.revision
 JOIN identity_record i ON i.party=p.reference AND i.kind=p.kind
 WHERE t.tin=$1 AND t.status='active' AND p.kind='individual' AND p.owner=''
 AND i.state='active' AND i.issuer=$2 AND i.document_kind=$3 AND i.number=$4 AND i.birth_date=$5
 FOR UPDATE OF t,p,i`, tin, key.Issuer, key.DocumentKind, key.Number, birth).Scan(&b.party, &b.office, &b.revision, &b.identity, &raw)
	if errors.Is(err, pgx.ErrNoRows) {
		return bindingTarget{}, nil
	}
	if err != nil {
		return b, err
	}
	err = DecodeProfile(db, raw, &b.profile)
	return b, err
}

func saveBindingCode(ctx context.Context, db store.DBTX, actor string, b bindingTarget, proof string, expires time.Time) error {
	_, err := db.Exec(ctx, `INSERT INTO account_binding_challenge(actor,party,revision,proof,expires_at)
 VALUES($1,$2,$3,$4,$5) ON CONFLICT(actor) DO UPDATE SET
 party=EXCLUDED.party,revision=EXCLUDED.revision,proof=EXCLUDED.proof,expires_at=EXCLUDED.expires_at`, actor, b.party, b.revision, proof, expires)
	return err
}

func claimBinding(ctx context.Context, db store.DBTX, actor string, b bindingTarget, proof string, now time.Time) (bool, error) {
	tag, err := db.Exec(ctx, `DELETE FROM account_binding_challenge
 WHERE actor=$1 AND party=$2 AND revision=$3 AND proof=$4 AND expires_at>$5`, actor, b.party, b.revision, proof, now)
	if err != nil || tag.RowsAffected() != 1 {
		return false, err
	}
	tag, err = db.Exec(ctx, `WITH claimed AS (
 UPDATE party SET owner=$1,revision=revision+1,updated_at=$4
 WHERE reference=$2 AND revision=$3 AND owner='' RETURNING reference,revision)
 INSERT INTO party_profile_version(party,revision,profile,recorded_at)
 SELECT c.reference,c.revision,v.profile,$4 FROM claimed c
 JOIN party_profile_version v ON v.party=c.reference AND v.revision=$3`, actor, b.party, b.revision, now)
	if err == nil && tag.RowsAffected() != 1 {
		return false, errors.New("binding target changed under lock")
	}
	return err == nil, err
}
