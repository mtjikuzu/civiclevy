package payments

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/audit"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

const (
	touristClaimBatchColumns = `reference, uploader, file_format, file_digest, total_rows,
		processed_rows, accepted_rows, refused_rows, state, pack_version,
		created_at, completed_at, revision`

	touristClaimBatchDigestConstraint = "tourist_claim_batch_file_loaded_once"
	touristClaimBatchLoadedAction     = "tourist_claim_batch_loaded"
	touristClaimBatchLoadedDetail     = "The batch file has already been loaded."
)

// TouristClaimBatchDeps are the dependencies for the claim batch service.
type TouristClaimBatchDeps struct {
	Store    *Store
	Pack     *countrypack.Pack
	Clock    clock.Clock
	Registry RegistryFacts
	Writer   *audit.Writer
}

// TouristClaimBatchService accepts operator claim files and reads their results.
type TouristClaimBatchService struct {
	store    *Store
	pack     *countrypack.Pack
	clock    clock.Clock
	registry RegistryFacts
	writer   *audit.Writer
}

// NewTouristClaimBatchService builds the claim batch service.
func NewTouristClaimBatchService(deps TouristClaimBatchDeps) *TouristClaimBatchService {
	writer := deps.Writer
	if writer == nil && deps.Clock != nil {
		writer = audit.NewWriter(deps.Clock)
	}
	return &TouristClaimBatchService{
		store: deps.Store, pack: deps.Pack, clock: deps.Clock,
		registry: deps.Registry, writer: writer,
	}
}

func (s *TouristClaimBatchService) available() error {
	if s == nil || s.store == nil || s.pack == nil || s.clock == nil ||
		s.registry == nil || s.writer == nil {
		return domain.ErrUnavailable
	}
	return nil
}

type storedTouristClaimBatch struct {
	Reference     string
	Uploader      string
	FileFormat    string
	FileDigest    string
	TotalRows     int
	ProcessedRows int
	AcceptedRows  int
	RefusedRows   int
	State         string
	PackVersion   string
	CreatedAt     time.Time
	CompletedAt   *time.Time
	Revision      int
}

type pendingTouristClaimBatchRow struct {
	ID        int64
	Batch     string
	Uploader  string
	RowNumber int
	Input     []byte
}

func scanTouristClaimBatch(row pgx.Row) (storedTouristClaimBatch, error) {
	var batch storedTouristClaimBatch
	err := row.Scan(&batch.Reference, &batch.Uploader, &batch.FileFormat, &batch.FileDigest,
		&batch.TotalRows, &batch.ProcessedRows, &batch.AcceptedRows, &batch.RefusedRows,
		&batch.State, &batch.PackVersion, &batch.CreatedAt, &batch.CompletedAt, &batch.Revision)
	return batch, err
}

func insertTouristClaimBatch(ctx context.Context, tx pgx.Tx, batch storedTouristClaimBatch) error {
	_, err := tx.Exec(ctx, `INSERT INTO payments.tourist_claim_batch
		(reference, uploader, file_format, file_digest, total_rows, processed_rows,
		 accepted_rows, refused_rows, state, pack_version, created_at, completed_at, revision)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13)`,
		batch.Reference, batch.Uploader, batch.FileFormat, batch.FileDigest, batch.TotalRows,
		batch.ProcessedRows, batch.AcceptedRows, batch.RefusedRows, batch.State,
		batch.PackVersion, batch.CreatedAt, batch.CompletedAt, batch.Revision)
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.ConstraintName == touristClaimBatchDigestConstraint {
		return domain.NewConflict(domain.ReasonBatchAlreadyLoaded,
			touristClaimBatchFilePointer, touristClaimBatchLoadedDetail)
	}
	return err
}

func insertTouristClaimBatchRows(ctx context.Context, tx pgx.Tx, reference string,
	rows []json.RawMessage,
) error {
	for index, row := range rows {
		if _, err := tx.Exec(ctx, `INSERT INTO payments.tourist_claim_batch_row
			(batch, row_number, input) VALUES ($1, $2, $3)`,
			reference, index+1, []byte(row)); err != nil {
			return err
		}
	}
	return nil
}

func loadTouristClaimBatch(ctx context.Context, q store.DBTX,
	reference string,
) (storedTouristClaimBatch, bool, error) {
	batch, err := scanTouristClaimBatch(q.QueryRow(ctx,
		`SELECT `+touristClaimBatchColumns+` FROM payments.tourist_claim_batch WHERE reference = $1`,
		reference))
	if errors.Is(err, pgx.ErrNoRows) {
		return storedTouristClaimBatch{}, false, nil
	}
	if err != nil {
		return storedTouristClaimBatch{}, false, err
	}
	batch.CreatedAt = batch.CreatedAt.UTC()
	return batch, true, nil
}

func loadTouristClaimBatchRows(ctx context.Context, q store.DBTX,
	reference string,
) ([]TouristClaimBatchRow, error) {
	rows, err := q.Query(ctx, `SELECT row_number, outcome, claim, issues
		FROM payments.tourist_claim_batch_row
		WHERE batch = $1 ORDER BY row_number`, reference)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (TouristClaimBatchRow, error) {
		var item TouristClaimBatchRow
		var rawIssues []byte
		if err := row.Scan(&item.Row, &item.Outcome, &item.ClaimReference, &rawIssues); err != nil {
			return item, err
		}
		if len(rawIssues) > 0 {
			if err := json.Unmarshal(rawIssues, &item.Issues); err != nil {
				return item, err
			}
		}
		if len(item.Issues) == 0 {
			item.Issues = nil
		}
		return item, nil
	})
}

func touristClaimBatchView(batch storedTouristClaimBatch,
	rows []TouristClaimBatchRow,
) TouristClaimBatch {
	if rows == nil {
		rows = []TouristClaimBatchRow{}
	}
	return TouristClaimBatch{
		Reference: batch.Reference, State: batch.State,
		TotalRows: batch.TotalRows, ProcessedRows: batch.ProcessedRows,
		AcceptedRows: batch.AcceptedRows, RefusedRows: batch.RefusedRows,
		Revision: batch.Revision, CreatedAt: batch.CreatedAt,
		StatusLink: touristClaimBatchStatusLink(batch.Reference), Rows: rows,
	}
}

func readTouristClaimBatch(ctx context.Context, q store.DBTX,
	reference string,
) (TouristClaimBatch, error) {
	batch, found, err := loadTouristClaimBatch(ctx, q, reference)
	if err != nil {
		return TouristClaimBatch{}, err
	}
	if !found {
		return TouristClaimBatch{}, domain.ErrNotFound
	}
	rows, err := loadTouristClaimBatchRows(ctx, q, reference)
	if err != nil {
		return TouristClaimBatch{}, err
	}
	return touristClaimBatchView(batch, rows), nil
}

// Accept validates the uploaded file shape, stores its rows and returns the
// queued batch. The same file digest can be stored only once.
func (s *TouristClaimBatchService) Accept(ctx context.Context, actor auth.Principal,
	requestID string, upload TouristClaimBatchUpload,
) (TouristClaimBatch, error) {
	if err := s.available(); err != nil {
		return TouristClaimBatch{}, err
	}
	if actor.ID == "" {
		return TouristClaimBatch{}, domain.ErrForbidden
	}
	if err := refuseExpiredOperatorForPrincipal(ctx, s.store, s.pack, s.clock.Now(), actor.ID); err != nil {
		return TouristClaimBatch{}, err
	}
	format, rows, err := parseTouristClaimBatchFile(upload.FileName, upload.ContentType, upload.Content)
	if err != nil {
		return TouristClaimBatch{}, touristClaimBatchFileIssue()
	}
	now := s.clock.Now().UTC().Truncate(time.Microsecond)
	batch := storedTouristClaimBatch{
		Reference: touristClaimBatchReferenceTag + newBatchToken(), Uploader: string(actor.ID),
		FileFormat: format, FileDigest: touristClaimBatchDigest(upload.Content),
		TotalRows: len(rows), State: TouristClaimBatchStateQueued,
		PackVersion: s.pack.Edition, CreatedAt: now, Revision: 1,
	}
	err = s.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		if err := insertTouristClaimBatch(ctx, tx, batch); err != nil {
			return err
		}
		if err := insertTouristClaimBatchRows(ctx, tx, batch.Reference, rows); err != nil {
			return err
		}
		return WriteHistory(ctx, tx, s.writer, HistoryChange{
			Record: audit.HistoryRecord{
				Target: batch.Reference, TargetKind: touristClaimBatchKind, TargetRevision: batch.Revision,
				Action: touristClaimBatchLoadedAction, Actor: actor.ID, Office: string(actor.Office),
				Outcome: audit.OutcomeSuccess, NextState: batch.State,
				ChangedFields: []string{fieldState, "file_format", "total_rows"},
				Purpose:       touristClaimBatchKind, BasisReference: s.pack.Edition,
				Channel: channelForPaymentActor(actor), CorrelationReference: requestID,
			}, After: batch,
		})
	})
	if err != nil {
		return TouristClaimBatch{}, err
	}
	return readTouristClaimBatch(ctx, s.store, batch.Reference)
}

// Get returns one batch with its per-row outcomes and field-named issues.
func (s *TouristClaimBatchService) Get(ctx context.Context, actor auth.Principal,
	reference string,
) (TouristClaimBatch, error) {
	if err := s.available(); err != nil {
		return TouristClaimBatch{}, err
	}
	if actor.ID == "" {
		return TouristClaimBatch{}, domain.ErrForbidden
	}
	return readTouristClaimBatch(ctx, s.store, reference)
}

func nextPendingTouristClaimBatchRow(ctx context.Context, tx pgx.Tx,
	afterID int64,
) (pendingTouristClaimBatchRow, bool, error) {
	var row pendingTouristClaimBatchRow
	err := tx.QueryRow(ctx, `SELECT r.id, r.batch, b.uploader, r.row_number, r.input
		FROM payments.tourist_claim_batch_row r
		JOIN payments.tourist_claim_batch b ON b.reference = r.batch
		WHERE r.outcome = 'pending' AND r.id > $1
		ORDER BY r.id LIMIT 1 FOR UPDATE OF r`, afterID).
		Scan(&row.ID, &row.Batch, &row.Uploader, &row.RowNumber, &row.Input)
	if errors.Is(err, pgx.ErrNoRows) {
		return pendingTouristClaimBatchRow{}, false, nil
	}
	if err != nil {
		return pendingTouristClaimBatchRow{}, false, err
	}
	return row, true, nil
}

func completeTouristClaimBatchRow(ctx context.Context, tx pgx.Tx, row pendingTouristClaimBatchRow,
	accepted bool, claimReference string, issues []api.FieldError, at time.Time,
) error {
	outcome := TouristClaimBatchRowRefused
	acceptedIncrement, refusedIncrement := 0, 1
	if accepted {
		outcome = TouristClaimBatchRowAccepted
		acceptedIncrement, refusedIncrement = 1, 0
	}
	encodedIssues, err := json.Marshal(nonNilIssues(issues))
	if err != nil {
		return err
	}
	tag, err := tx.Exec(ctx, `UPDATE payments.tourist_claim_batch_row
		SET outcome = $2, claim = $3, issues = $4
		WHERE id = $1 AND outcome = 'pending'`,
		row.ID, outcome, claimReference, encodedIssues)
	if err != nil {
		return err
	}
	if tag.RowsAffected() != 1 {
		return domain.ErrConflict
	}
	tag, err = tx.Exec(ctx, `UPDATE payments.tourist_claim_batch
		SET state = CASE WHEN processed_rows + 1 >= total_rows THEN 'complete' ELSE 'running' END,
		    processed_rows = processed_rows + 1,
		    accepted_rows = accepted_rows + $2,
		    refused_rows = refused_rows + $3,
		    completed_at = CASE WHEN processed_rows + 1 >= total_rows THEN $4::timestamptz ELSE NULL END,
		    revision = revision + 1
		WHERE reference = $1 AND state <> 'complete'`,
		row.Batch, acceptedIncrement, refusedIncrement, at)
	if err != nil {
		return err
	}
	if tag.RowsAffected() != 1 {
		return domain.ErrConflict
	}
	return nil
}

func nonNilIssues(issues []api.FieldError) []api.FieldError {
	if issues == nil {
		return []api.FieldError{}
	}
	return issues
}

func hasPendingTouristClaimBatchRow(ctx context.Context, db store.DBTX) (bool, error) {
	var pending bool
	err := db.QueryRow(ctx, `SELECT EXISTS (
		SELECT 1 FROM payments.tourist_claim_batch_row WHERE outcome = 'pending')`).Scan(&pending)
	return pending, err
}

func hasActiveTouristClaimBatchRun(ctx context.Context, db store.DBTX, kind string) (bool, error) {
	var active bool
	err := db.QueryRow(ctx, `SELECT EXISTS (
		SELECT 1 FROM payments.job_run WHERE kind = $1 AND state IN ('claimed', 'running'))`,
		kind).Scan(&active)
	return active, err
}
