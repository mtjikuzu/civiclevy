package migration

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/party"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

type storedBatch struct {
	uploader, office, edition string
	digest                    []byte
}

func (b storedBatch) check(c batchCommand, edition string) error {
	if b.office != string(c.actor.Office) {
		return domain.ErrForbidden
	}
	if b.edition != edition {
		return domain.ErrConflict
	}
	return nil
}

func insertBatch(ctx context.Context, db store.DBTX, c batchCommand, digest []byte, edition string) (bool, error) {
	tag, err := db.Exec(ctx, `INSERT INTO migration_batch(source,fingerprint,office,uploader,pack_version)
 VALUES($1,$2,$3,$4,$5) ON CONFLICT(source) DO NOTHING`, c.source, digest, c.actor.Office, c.actor.ID, edition)
	return tag.RowsAffected() == 1, err
}

func loadBatch(ctx context.Context, db store.DBTX, source string) (storedBatch, error) {
	var b storedBatch
	err := db.QueryRow(ctx, `SELECT uploader,office,pack_version,fingerprint FROM migration_batch WHERE source=$1 FOR UPDATE`, source).Scan(&b.uploader, &b.office, &b.edition, &b.digest)
	if errors.Is(err, pgx.ErrNoRows) {
		return b, domain.ErrNotFound
	}
	return b, err
}

type stagedInput struct {
	RowInput
	SealedPhone []byte `json:"sealed_phone,omitempty"`
}

func stageInput(db store.DBTX, row RowInput) (stagedInput, error) {
	input := stagedInput{RowInput: row}
	if row.Phone == nil {
		return input, nil
	}
	input.Phone = nil
	sealed, err := store.ProfileKey(db).Seal([]byte(*row.Phone))
	input.SealedPhone = sealed
	return input, err
}

func insertMembers(ctx context.Context, db store.DBTX, c batchCommand, rows []batchRow, out PreviewResult) error {
	repeated := repeatedIssues(out.Issues)
	for _, row := range rows {
		input, err := stageInput(db, row.RowInput)
		if err != nil {
			return err
		}
		_, err = db.Exec(ctx, `INSERT INTO migration_row(source,row_key,row_no,input,repeated) VALUES($1,$2,$3,$4,COALESCE($5::jsonb,'[]'))`,
			c.source, row.key(), row.Row, input, repeated[row.Row])
		if err != nil {
			return err
		}
	}
	for _, cluster := range out.Clusters {
		_, err := db.Exec(ctx, `INSERT INTO migration_cluster(source,cluster,uploader,members,score) VALUES($1,$2,$3,$4,$5)`, c.source, cluster.ID, c.actor.ID, cluster.Rows, cluster.Score)
		if err != nil {
			return err
		}
	}
	return nil
}

func readClusters(ctx context.Context, db store.DBTX, source string) ([]Cluster, error) {
	rows, err := db.Query(ctx, `SELECT cluster,members,score,decision FROM migration_cluster WHERE source=$1 ORDER BY cluster`, source)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[Cluster])
}

func openForDecision(ctx context.Context, db store.DBTX, r Resolution) (Cluster, error) {
	var c Cluster
	err := db.QueryRow(ctx, `SELECT cluster,members,score,decision FROM migration_cluster WHERE source=$1 AND cluster=$2 AND decision='open'`, r.Source, r.Cluster).Scan(&c.ID, &c.Rows, &c.Score, &c.Status)
	if errors.Is(err, pgx.ErrNoRows) {
		return c, domain.ErrConflict
	}
	return c, err
}

func saveDecision(ctx context.Context, db store.DBTX, c batchCommand, r Resolution, skip []int) error {
	_, err := db.Exec(ctx, `UPDATE migration_cluster SET decision=$3,reason=$4,decided_by=$5 WHERE source=$1 AND cluster=$2 AND decision='open'`, r.Source, r.Cluster, r.Decision, r.Reason, c.actor.ID)
	if err != nil {
		return err
	}
	_, err = db.Exec(ctx, `UPDATE migration_row SET status='skipped' WHERE source=$1 AND row_no=ANY($2) AND status='pending'`, r.Source, skip)
	return err
}

func eligibleRows(ctx context.Context, db store.DBTX, in ImportRequest) ([]ImportRow, error) {
	var blocked bool
	err := db.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM migration_cluster WHERE source=$1 AND decision='open')`, in.Source).Scan(&blocked)
	if err != nil {
		return nil, err
	}
	if blocked {
		return nil, domain.ErrConflict
	}
	status := pending
	if in.FailedOnly {
		status = StatusFailed
	}
	rows, err := db.Query(ctx, `SELECT row_no,row_key,status,attempts,reference,issues FROM migration_row
 WHERE source=$1 AND status=$2 ORDER BY row_no LIMIT NULLIF($3::bigint,0)`, in.Source, status, in.Limit)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[ImportRow])
}

func importRows(ctx context.Context, db store.DBTX, source string) ([]ImportRow, error) {
	rows, err := db.Query(ctx, `SELECT row_no,row_key,status,attempts,reference,issues FROM migration_row WHERE source=$1 ORDER BY row_no`, source)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[ImportRow])
}

func loadAttempt(ctx context.Context, db store.DBTX, source string, item ImportRow) (batchRow, []PreviewIssue, bool, error) {
	row := batchRow{Row: item.Row}
	var input stagedInput
	var repeated []PreviewIssue
	err := db.QueryRow(ctx, `SELECT input,repeated FROM migration_row WHERE source=$1 AND row_key=$2 AND status=$3 AND attempts=$4 FOR UPDATE`, source, item.Key, item.Status, item.Attempts).Scan(&input, &repeated)
	if errors.Is(err, pgx.ErrNoRows) {
		return row, nil, false, nil
	}
	row.RowInput = input.RowInput
	if err == nil && len(input.SealedPhone) > 0 {
		raw, openErr := store.ProfileKey(db).Open(input.SealedPhone)
		if openErr != nil {
			return row, nil, false, openErr
		}
		phone := string(raw)
		row.Phone = &phone
	}
	return row, repeated, err == nil, err
}

func saveAttempt(ctx context.Context, db store.DBTX, source string, item ImportRow) error {
	tag, err := db.Exec(ctx, `UPDATE migration_row SET status=$3,reference=$4,issues=COALESCE($5::jsonb,'[]'),attempts=attempts+1
 WHERE source=$1 AND row_key=$2 AND attempts=$6`, source, item.Key, item.Status, item.Reference, item.Issues, item.Attempts)
	if err == nil && tag.RowsAffected() != 1 {
		return errors.New("migration attempt changed under lock")
	}
	return err
}

func completeParty(ctx context.Context, db store.DBTX, draft party.Draft, ref, taxpayer, name string) error {
	_, err := db.Exec(ctx, `INSERT INTO party(reference,application,kind,office,pack_version,revision,display_name,created_at,updated_at)
 VALUES($1,$2,$3,$4,$5,1,$6,$7,$7)`, ref, draft.Reference, draft.Kind, draft.Office, draft.PackVersion, name, draft.CreatedAt)
	if err != nil {
		return err
	}
	encoded, err := draft.Profile.DatabaseJSON(db)
	if err != nil {
		return err
	}
	_, err = db.Exec(ctx, `INSERT INTO party_profile_version(party,revision,profile,recorded_at) VALUES($1,1,$2,$3)`, ref, encoded, draft.CreatedAt)
	if err != nil {
		return err
	}
	tag, err := db.Exec(ctx, `UPDATE party_application SET state='completed',party_ref=$2,taxpayer_ref=$3,completed_at=$4 WHERE reference=$1 AND state='draft' AND revision=1`, draft.Reference, ref, taxpayer, draft.CreatedAt)
	if err == nil && tag.RowsAffected() != 1 {
		return errors.New("migration draft changed under lock")
	}
	return err
}

// Read all outcomes and evidence in one statement snapshot under the batch lock.
// The cluster stores the decision, but only history identifies the selected subset.
func reconciliationRows(ctx context.Context, db store.DBTX, source string) ([]reconciliationRow, error) {
	rows, err := db.Query(ctx, `
 WITH skips AS (
 SELECT DISTINCT n.row_no
 FROM migration_cluster c
 JOIN history_record h ON h.target='migration-' || c.source
 AND h.action='migration_cluster_resolved' AND h.actor=c.decided_by
 AND h.metadata->>'cluster'=c.cluster::text AND h.metadata->>'decision'=c.decision
 CROSS JOIN LATERAL unnest(c.members) n(row_no)
 WHERE c.source=$1 AND c.decision IN ('exclude','keep_one')
 AND h.metadata->'skipped' @> jsonb_build_array(n.row_no)
 )
 SELECT r.row_key,r.status,r.reference,
 r.reference<>'' AND count(*) OVER (PARTITION BY r.reference)>1,
 COALESCE(r.input->>'tin',''),COALESCE(t.tin,''),
 q.reference IS NOT NULL, s.row_no IS NOT NULL
 FROM migration_row r
 JOIN migration_batch b USING(source)
 LEFT JOIN taxpayer t ON t.reference=r.reference
 LEFT JOIN quarantine_record q ON q.reference=r.reference AND q.source=r.source
 AND q.source_row=r.row_no AND q.office=b.office
 LEFT JOIN skips s ON s.row_no=r.row_no
 WHERE r.source=$1 ORDER BY r.row_no`, source)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[reconciliationRow])
}
