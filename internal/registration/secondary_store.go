package registration

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

func secondaryHolder(ctx context.Context, db store.DBTX, key secondaryKey) (string, error) {
	var tin string
	err := db.QueryRow(ctx, `SELECT t.tin FROM secondary_identifier i JOIN taxpayer t ON t.reference=i.taxpayer
 WHERE i.kind=$1 AND i.value=$2 AND i.state='active'`, key.Kind, key.Value).Scan(&tin)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", domain.ErrNotFound
	}
	return tin, err
}

func secondaryHistory(ctx context.Context, db store.DBTX, taxpayer string) ([]secondaryEntry, error) {
	rows, err := db.Query(ctx, `SELECT kind,value,reference,state,revision,pack_version,created_at
 FROM secondary_identifier WHERE taxpayer=$1 ORDER BY created_at,reference`, taxpayer)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (secondaryEntry, error) {
		var e secondaryEntry
		err := row.Scan(&e.Kind, &e.Value, &e.Reference, &e.State, &e.Revision, &e.PackVersion, &e.CreatedAt)
		return e, err
	})
}

func canChangeSecondary(ctx context.Context, db store.DBTX, taxpayer string, p secondaryProposal) (bool, error) {
	var allowed bool
	err := db.QueryRow(ctx, `SELECT CASE WHEN $4='active' THEN
 NOT EXISTS (SELECT 1 FROM secondary_identifier WHERE kind=$2 AND (value=$3 OR (taxpayer=$1 AND state='active')))
 ELSE EXISTS (SELECT 1 FROM secondary_identifier WHERE taxpayer=$1 AND kind=$2 AND value=$3 AND state='active') END`,
		taxpayer, p.Kind, p.Value, p.State).Scan(&allowed)
	return allowed, err
}

func insertSecondaryChange(ctx context.Context, db store.DBTX, taxpayer string, c secondaryChangeRecord) error {
	_, err := db.Exec(ctx, `INSERT INTO secondary_change(reference,taxpayer,kind,value,proposed,reason,pack_version,maker)
 VALUES($1,$2,$3,$4,$5,$6,$7,$8)`, c.Reference, taxpayer, c.Kind, c.Value, c.State, c.Reason, c.PackVersion, c.Maker)
	return err
}

func pendingSecondaryChange(ctx context.Context, db store.DBTX, taxpayer, ref string) (secondaryChangeRecord, error) {
	c := secondaryChangeRecord{Reference: ref, Decision: secondaryPending}
	err := db.QueryRow(ctx, `SELECT kind,value,proposed,reason,pack_version,maker,revision FROM secondary_change
 WHERE reference=$1 AND taxpayer=$2 AND decision='pending' FOR UPDATE`, ref, taxpayer).
		Scan(&c.Kind, &c.Value, &c.State, &c.Reason, &c.PackVersion, &c.Maker, &c.Revision)
	return c, err
}

func decideSecondaryChange(ctx context.Context, db store.DBTX, c secondaryChangeRecord, checker domain.PrincipalID) error {
	tag, err := db.Exec(ctx, `UPDATE secondary_change SET decision=$2,decided_by=$3,revision=revision+1
 WHERE reference=$1 AND revision=$4 AND decision='pending'`, c.Reference, c.Decision, checker, c.Revision)
	if err == nil && tag.RowsAffected() != 1 {
		return ErrStaleRevision
	}
	return err
}

func saveSecondary(ctx context.Context, db store.DBTX, taxpayer string, e *secondaryEntry) error {
	if e.State == secondaryActive {
		return db.QueryRow(ctx, `INSERT INTO secondary_identifier(reference,taxpayer,kind,value,state,pack_version,created_at)
 VALUES($1,$2,$3,$4,'active',$5,$6) ON CONFLICT DO NOTHING RETURNING revision`,
			e.Reference, taxpayer, e.Kind, e.Value, e.PackVersion, e.CreatedAt).Scan(&e.Revision)
	}
	return db.QueryRow(ctx, `UPDATE secondary_identifier SET state=$4,revision=revision+1
 WHERE taxpayer=$1 AND kind=$2 AND value=$3 AND state='active' AND revision=1
 RETURNING reference,revision`, taxpayer, e.Kind, e.Value, e.State).Scan(&e.Reference, &e.Revision)
}

func nextSecondarySerial(ctx context.Context, db store.DBTX, taxpayer, kind string) (int64, error) {
	var serial int64
	err := db.QueryRow(ctx, `INSERT INTO secondary_sequence(kind,last_value)
 SELECT $2,1 WHERE NOT EXISTS(SELECT 1 FROM secondary_identifier WHERE taxpayer=$1 AND kind=$2 AND state='active')
 ON CONFLICT(kind) DO UPDATE SET last_value=secondary_sequence.last_value+1 RETURNING last_value`, taxpayer, kind).Scan(&serial)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, nil
	}
	return serial, err
}

func listPendingSecondary(ctx context.Context, db store.DBTX, taxpayer string) ([]secondaryChangeRecord, error) {
	rows, err := db.Query(ctx, `SELECT reference,kind,value,proposed,reason,pack_version,maker,revision
 FROM secondary_change WHERE taxpayer=$1 AND decision='pending' ORDER BY reference`, taxpayer)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (secondaryChangeRecord, error) {
		c := secondaryChangeRecord{Decision: secondaryPending}
		err := row.Scan(&c.Reference, &c.Kind, &c.Value, &c.State, &c.Reason, &c.PackVersion, &c.Maker, &c.Revision)
		return c, err
	})
}
