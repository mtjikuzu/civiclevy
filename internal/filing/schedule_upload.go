package filing

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/filing/formula"
	"github.com/mtjikuzu/civiclevy/internal/jobs"
)

// Schedule upload paths fixed by F4j.
const (
	// ScheduleUploadsPath accepts a schedule file for one return draft.
	ScheduleUploadsPath = "/api/v1/returns/{return}/schedule-uploads"
	// ScheduleUploadPath reads the progress and row issues of one upload.
	ScheduleUploadPath = "/api/v1/schedule-uploads/{upload}"

	// ScheduleUploadJob is the claimed background job that stages and
	// validates one schedule upload.
	ScheduleUploadJob = "filing_schedule_upload"

	// ScheduleUploadStateQueued is an accepted upload waiting for its job.
	ScheduleUploadStateQueued = "queued"
	// ScheduleUploadStateRunning is an upload whose staged pages are in progress.
	ScheduleUploadStateRunning = "running"
	// ScheduleUploadStateComplete is a clean upload whose rows are in the draft.
	ScheduleUploadStateComplete = "complete"
	// ScheduleUploadStateFailed is an upload whose rows hold issues.
	ScheduleUploadStateFailed = "failed"

	scheduleUploadReferencePrefix = "upload-"
	scheduleUploadPageSize        = 100
	scheduleUploadCodeField       = "schedule_code"
	scheduleUploadFileField       = "file"
	scheduleCodePointer           = "/schedule_code"
	scheduleUploadsPointer        = "/schedule_uploads"
)

// ScheduleUploadView is the status of one background schedule upload. A
// failed upload lists every row issue by its schedule row pointer.
type ScheduleUploadView struct {
	Reference     string           `json:"reference"`
	Return        string           `json:"return"`
	ScheduleCode  string           `json:"schedule_code"`
	State         string           `json:"state"`
	TotalRows     int              `json:"total_rows"`
	ProcessedRows int              `json:"processed_rows"`
	IssueCount    int              `json:"issue_count"`
	Issues        []api.FieldError `json:"issues"`
	StatusURL     string           `json:"status_url"`
}

type scheduleUploadInput struct {
	scheduleCode string
	fileName     string
	contentType  string
	content      []byte
	tooLarge     bool
	missingFile  bool
}

type scheduleUploadRecord struct {
	reference         string
	returnRef         string
	returnType        string
	scheduleCode      string
	definitionVersion int
	state             string
	fileFormat        string
	totalRows         int
	processedRows     int
	issueCount        int
	createdBy         string
	createdAt         time.Time
}

type scheduleUploadStagedRow struct {
	rowNo   int
	rowKey  string
	content json.RawMessage
	issues  []api.FieldError
}

type scheduleUploadQueryer interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

func scheduleUploadReference() string {
	return scheduleUploadReferencePrefix + strings.ToLower(rand.Text())
}

func scheduleUploadStatusURL(ref string) string {
	return "/api/v1/schedule-uploads/" + ref
}

func uploadDigest(content []byte) string {
	sum := sha256.Sum256(content)
	return hex.EncodeToString(sum[:])
}

// acceptScheduleUpload validates the request envelope, stores the file and
// starts one queued upload. It does not stage rows or change the draft.
func (s *ReturnService) acceptScheduleUpload(ctx context.Context, actor auth.Principal,
	ref string, input scheduleUploadInput,
) (ScheduleUploadView, error) {
	if err := s.requireAvailable(); err != nil {
		return ScheduleUploadView{}, err
	}
	var view ScheduleUploadView
	err := s.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		view, err = s.acceptScheduleUploadInTx(ctx, tx, actor, ref, input)
		return err
	})
	if err != nil {
		return ScheduleUploadView{}, err
	}
	return view, nil
}

func (s *ReturnService) acceptScheduleUploadInTx(ctx context.Context, tx pgx.Tx,
	actor auth.Principal, ref string, input scheduleUploadInput,
) (ScheduleUploadView, error) {
	record, err := lockReturnForUpdate(ctx, tx, ref)
	if err != nil {
		return ScheduleUploadView{}, err
	}
	if err := s.access(tx).authorizeReturnCommand(ctx, returnCommandAuth{
		viewState: record.viewState, owner: record.owner,
		taxpayerReference: record.taxpayerReference, taxType: record.taxType,
		actor: actor,
	}); err != nil {
		return ScheduleUploadView{}, err
	}
	schedule, format, err := s.prepareScheduleUpload(record, input)
	if err != nil {
		return ScheduleUploadView{}, err
	}
	digest := uploadDigest(input.content)
	existing, found, err := s.loadScheduleUploadByDigest(ctx, tx, ref, schedule.Code, digest)
	if err != nil {
		return ScheduleUploadView{}, err
	}
	if found {
		return s.scheduleUploadView(ctx, tx, existing)
	}
	if err := rejectActiveUpload(ctx, tx, ref); err != nil {
		return ScheduleUploadView{}, err
	}
	rows, err := s.parsedUploadRows(schedule, format, input.content)
	if err != nil {
		return ScheduleUploadView{}, err
	}
	created := s.clock.Now().UTC().Truncate(time.Microsecond)
	upload := scheduleUploadRecord{
		reference: scheduleUploadReference(), returnRef: ref, returnType: record.taxReturn.ReturnType,
		scheduleCode: schedule.Code, definitionVersion: record.draft.DefinitionVersion,
		state: ScheduleUploadStateQueued, fileFormat: format, totalRows: len(rows),
		createdBy: actor.ID.String(), createdAt: created,
	}
	if _, err := tx.Exec(ctx,
		`INSERT INTO schedule_upload
		 (reference, "return", schedule_code, definition_version, state, file_name,
		  content_type, file_format, file_digest, file_bytes, total_rows,
		  processed_rows, issue_count, created_by, created_at)
		 VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,0,0,$12,$13)`,
		upload.reference, upload.returnRef, upload.scheduleCode, upload.definitionVersion,
		upload.state, input.fileName, input.contentType, upload.fileFormat, digest,
		input.content, upload.totalRows, upload.createdBy, upload.createdAt); err != nil {
		return ScheduleUploadView{}, mapUploadInsertError(err, upload)
	}
	return initialScheduleUploadView(upload), nil
}

func (s *ReturnService) prepareScheduleUpload(record returnRecord,
	input scheduleUploadInput,
) (countrypack.ReturnSchedule, string, error) {
	if input.tooLarge || fileExceedsLimit(s.uploadLimit(), input.content) {
		return countrypack.ReturnSchedule{}, "", &ReturnValidationError{
			Issues: []api.FieldError{{
				Pointer: pointerImportFile, Reason: reasonFileTooLarge,
				Detail: "file exceeds the pack upload limit",
			}}}
	}
	if input.missingFile {
		return countrypack.ReturnSchedule{}, "", &ReturnValidationError{
			Issues: []api.FieldError{fileFormatIssue("file part is required")}}
	}
	code := strings.TrimSpace(input.scheduleCode)
	if code == "" {
		return countrypack.ReturnSchedule{}, "", &ReturnValidationError{
			Issues: []api.FieldError{*newFieldIssue(scheduleCodePointer,
				reasonFieldRequired, "schedule_code is required")}}
	}
	definition, err := pinnedReturnDefinition(s.pack, record)
	if err != nil {
		return countrypack.ReturnSchedule{}, "", err
	}
	schedule, found := findSchedule(definition, code)
	if !found {
		return countrypack.ReturnSchedule{}, "", &ReturnValidationError{
			Issues: []api.FieldError{*newFieldIssue(scheduleCodePointer, reasonFieldUnknown,
				"schedule is not defined by the return definition")}}
	}
	format := draftImportFormat(draftImportInput{
		fileName: input.fileName, contentType: input.contentType,
	})
	if format == "" {
		return countrypack.ReturnSchedule{}, "", &ReturnValidationError{
			Issues: []api.FieldError{fileFormatIssue("only JSON and CSV files are accepted")}}
	}
	return schedule, format, nil
}

func (s *ReturnService) parsedUploadRows(schedule countrypack.ReturnSchedule,
	format string, content []byte,
) ([]json.RawMessage, error) {
	rows, err := parseScheduleUploadRows(schedule, format, content)
	if err != nil {
		return nil, &ReturnValidationError{Issues: []api.FieldError{fileFormatIssue(err.Error())}}
	}
	if limit := scheduleRowLimit(s.pack, schedule); limit > 0 && len(rows) > limit {
		return nil, &ReturnValidationError{Issues: []api.FieldError{
			newScheduleShapeIssue(schedulePointer(schedule.Code), reasonScheduleRowLimit,
				fmt.Sprintf("schedule allows at most %d rows", limit))}}
	}
	return rows, nil
}

func mapUploadInsertError(err error, upload scheduleUploadRecord) error {
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.Code == "23505" {
		return domain.NewConflict(domain.ReasonUploadInProgress, scheduleUploadsPointer,
			"a schedule upload is already running for this return")
	}
	return fmt.Errorf("insert schedule upload for %s: %w", upload.returnRef, err)
}

func initialScheduleUploadView(upload scheduleUploadRecord) ScheduleUploadView {
	return ScheduleUploadView{
		Reference: upload.reference, Return: upload.returnRef,
		ScheduleCode: upload.scheduleCode, State: upload.state,
		TotalRows: upload.totalRows, ProcessedRows: upload.processedRows,
		IssueCount: upload.issueCount, Issues: make([]api.FieldError, 0),
		StatusURL: scheduleUploadStatusURL(upload.reference),
	}
}

func rejectActiveUpload(ctx context.Context, q scheduleUploadQueryer, ref string) error {
	active, err := activeScheduleUpload(ctx, q, ref)
	if err != nil {
		return err
	}
	if active != "" {
		return domain.NewConflict(domain.ReasonUploadInProgress, scheduleUploadsPointer,
			"a schedule upload is already running for this return")
	}
	return nil
}

func activeScheduleUpload(ctx context.Context, q scheduleUploadQueryer,
	returnRef string,
) (string, error) {
	var reference string
	err := q.QueryRow(ctx,
		`SELECT reference FROM schedule_upload
		 WHERE "return" = $1 AND state IN ('queued', 'running') LIMIT 1`,
		returnRef).Scan(&reference)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("find active schedule upload for %s: %w", returnRef, err)
	}
	return reference, nil
}

func (s *ReturnService) loadScheduleUploadByDigest(ctx context.Context, q scheduleUploadQueryer,
	returnRef, code, digest string,
) (scheduleUploadRecord, bool, error) {
	row := q.QueryRow(ctx,
		`SELECT su.reference, su."return", tr.return_type, su.schedule_code,
		        su.definition_version, su.state, su.file_format, su.total_rows,
		        su.processed_rows, su.issue_count, su.created_by, su.created_at
		 FROM schedule_upload su
		 JOIN tax_return tr ON tr.reference = su."return"
		 WHERE su."return" = $1 AND su.schedule_code = $2 AND su.file_digest = $3`,
		returnRef, code, digest)
	upload, err := scanScheduleUploadRecord(row)
	if errors.Is(err, pgx.ErrNoRows) {
		return scheduleUploadRecord{}, false, nil
	}
	if err != nil {
		return scheduleUploadRecord{}, false, fmt.Errorf("load schedule upload by digest: %w", err)
	}
	return upload, true, nil
}

func scanScheduleUploadRecord(row pgx.Row) (scheduleUploadRecord, error) {
	var upload scheduleUploadRecord
	err := row.Scan(&upload.reference, &upload.returnRef, &upload.returnType,
		&upload.scheduleCode, &upload.definitionVersion, &upload.state,
		&upload.fileFormat, &upload.totalRows, &upload.processedRows,
		&upload.issueCount, &upload.createdBy, &upload.createdAt)
	return upload, err
}

func (s *ReturnService) loadScheduleUploadRecord(ctx context.Context,
	q scheduleUploadQueryer, ref string,
) (scheduleUploadRecord, error) {
	row := q.QueryRow(ctx,
		`SELECT su.reference, su."return", tr.return_type, su.schedule_code,
		        su.definition_version, su.state, su.file_format, su.total_rows,
		        su.processed_rows, su.issue_count, su.created_by, su.created_at
		 FROM schedule_upload su
		 JOIN tax_return tr ON tr.reference = su."return"
		 WHERE su.reference = $1`, ref)
	upload, err := scanScheduleUploadRecord(row)
	if errors.Is(err, pgx.ErrNoRows) {
		return scheduleUploadRecord{}, domain.ErrNotFound
	}
	if err != nil {
		return scheduleUploadRecord{}, fmt.Errorf("load schedule upload %s: %w", ref, err)
	}
	return upload, nil
}

func (s *ReturnService) loadUploadFile(ctx context.Context, q scheduleUploadQueryer,
	ref string,
) ([]byte, error) {
	var content []byte
	if err := q.QueryRow(ctx,
		`SELECT file_bytes FROM schedule_upload WHERE reference = $1`, ref).
		Scan(&content); err != nil {
		return nil, fmt.Errorf("load schedule upload file %s: %w", ref, err)
	}
	return content, nil
}

func (s *ReturnService) scheduleUploadView(ctx context.Context, q scheduleUploadQueryer,
	upload scheduleUploadRecord,
) (ScheduleUploadView, error) {
	issues, err := loadScheduleUploadIssues(ctx, q, upload.reference)
	if err != nil {
		return ScheduleUploadView{}, err
	}
	view := initialScheduleUploadView(upload)
	view.Issues = issues
	return view, nil
}

func loadScheduleUploadIssues(ctx context.Context, q scheduleUploadQueryer,
	ref string,
) ([]api.FieldError, error) {
	rows, err := q.Query(ctx,
		`SELECT issues FROM schedule_upload_row
		 WHERE upload = $1 AND jsonb_array_length(issues) > 0
		 ORDER BY row_no`, ref)
	if err != nil {
		return nil, fmt.Errorf("load schedule upload issues %s: %w", ref, err)
	}
	defer rows.Close()
	issues := make([]api.FieldError, 0)
	for rows.Next() {
		var raw []byte
		if err := rows.Scan(&raw); err != nil {
			return nil, fmt.Errorf("scan schedule upload issues %s: %w", ref, err)
		}
		var rowIssues []api.FieldError
		if err := json.Unmarshal(raw, &rowIssues); err != nil {
			return nil, fmt.Errorf("decode schedule upload issues %s: %w", ref, err)
		}
		issues = append(issues, rowIssues...)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate schedule upload issues %s: %w", ref, err)
	}
	return issues, nil
}

// GetScheduleUpload reads one upload status when actor may read the return.
func (s *ReturnService) GetScheduleUpload(ctx context.Context, actor auth.Principal,
	ref string,
) (ScheduleUploadView, error) {
	if err := s.requireAvailable(); err != nil {
		return ScheduleUploadView{}, err
	}
	view, record, err := s.loadScheduleUploadAccess(ctx, s.store, ref)
	if err != nil {
		return ScheduleUploadView{}, err
	}
	if err := s.access(s.store).authorizeReturnRead(ctx, actor, record); err != nil {
		return ScheduleUploadView{}, err
	}
	if record.viewState == ViewBootstrapping {
		return ScheduleUploadView{}, registrationViewNotReady()
	}
	issues, err := loadScheduleUploadIssues(ctx, s.store, ref)
	if err != nil {
		return ScheduleUploadView{}, err
	}
	view.Issues = issues
	return view, nil
}

func (s *ReturnService) loadScheduleUploadAccess(ctx context.Context, q scheduleUploadQueryer,
	ref string,
) (ScheduleUploadView, returnRecord, error) {
	var view ScheduleUploadView
	var record returnRecord
	err := q.QueryRow(ctx,
		`SELECT su.reference, su."return", su.schedule_code, su.state,
		        su.total_rows, su.processed_rows, su.issue_count,
		        COALESCE(rv.owner_principal, ''), COALESCE(rv.office, ''),
		        COALESCE(rv.segment, ''), COALESCE(rv.view_state, ''),
		        COALESCE(rv.taxpayer_reference, ''), COALESCE(rv.tax_type, '')
		 FROM schedule_upload su
		 JOIN tax_return tr ON tr.reference = su."return"
		 LEFT JOIN registration_view rv
		   ON rv.registration_reference = tr.registration_reference
		 WHERE su.reference = $1`, ref).
		Scan(&view.Reference, &view.Return, &view.ScheduleCode, &view.State,
			&view.TotalRows, &view.ProcessedRows, &view.IssueCount,
			&record.owner, &record.office, &record.segment, &record.viewState,
			&record.taxpayerReference, &record.taxType)
	if errors.Is(err, pgx.ErrNoRows) {
		return ScheduleUploadView{}, returnRecord{}, domain.ErrNotFound
	}
	if err != nil {
		return ScheduleUploadView{}, returnRecord{}, fmt.Errorf("load schedule upload access %s: %w", ref, err)
	}
	view.Issues = make([]api.FieldError, 0)
	view.StatusURL = scheduleUploadStatusURL(view.Reference)
	return view, record, nil
}

// ProcessScheduleUpload claims and advances the per-upload job. Staged pages
// commit with progress, so a released or crashed run resumes at the next row
// without inserting a row twice.
func (s *ReturnService) ProcessScheduleUpload(ctx context.Context,
	ref string,
) (ScheduleUploadView, error) {
	if err := s.requireAvailable(); err != nil {
		return ScheduleUploadView{}, err
	}
	upload, err := s.loadScheduleUploadRecord(ctx, s.store, ref)
	if err != nil {
		return ScheduleUploadView{}, err
	}
	now := s.clock.Now().UTC()
	key := jobs.Key{
		Job: ScheduleUploadJob, Scope: upload.reference,
		Window: upload.createdAt.UTC().Truncate(time.Microsecond),
	}
	lease, err := jobs.Claim(ctx, s.store, s.clock, key, now)
	if err != nil {
		return ScheduleUploadView{}, fmt.Errorf("claim %s: %w", ScheduleUploadJob, err)
	}
	if lease != nil {
		if err := lease.Run(ctx, func(ctx context.Context) error {
			return s.processScheduleUpload(ctx, lease, upload.reference, nil)
		}); err != nil {
			return ScheduleUploadView{}, err
		}
	}
	return s.readScheduleUploadView(ctx, ref)
}

func (s *ReturnService) readScheduleUploadView(ctx context.Context,
	ref string,
) (ScheduleUploadView, error) {
	view, _, err := s.loadScheduleUploadAccess(ctx, s.store, ref)
	if err != nil {
		return ScheduleUploadView{}, err
	}
	issues, err := loadScheduleUploadIssues(ctx, s.store, ref)
	if err != nil {
		return ScheduleUploadView{}, err
	}
	view.Issues = issues
	return view, nil
}

// ProcessPendingScheduleUploads runs every queued or interrupted upload. It
// is the recovery sweep for work accepted before a restart.
func (s *ReturnService) ProcessPendingScheduleUploads(ctx context.Context) error {
	if err := s.requireAvailable(); err != nil {
		return err
	}
	rows, err := s.store.Query(ctx,
		`SELECT reference FROM schedule_upload
		 WHERE state IN ('queued', 'running')
		 ORDER BY created_at, reference`)
	if err != nil {
		return fmt.Errorf("list pending schedule uploads: %w", err)
	}
	var refs []string
	for rows.Next() {
		var ref string
		if err := rows.Scan(&ref); err != nil {
			rows.Close()
			return fmt.Errorf("scan pending schedule upload: %w", err)
		}
		refs = append(refs, ref)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return fmt.Errorf("iterate pending schedule uploads: %w", err)
	}
	rows.Close()
	var errs []error
	for _, ref := range refs {
		if _, err := s.ProcessScheduleUpload(ctx, ref); err != nil {
			errs = append(errs, fmt.Errorf("process schedule upload %s: %w", ref, err))
		}
	}
	return errors.Join(errs...)
}

type scheduleUploadWork struct {
	definition countrypack.ReturnDefinition
	schedule   countrypack.ReturnSchedule
	rows       []json.RawMessage
}

func (s *ReturnService) processScheduleUpload(ctx context.Context, lease *jobs.Lease,
	ref string, onPage func(int) error,
) error {
	upload, err := s.loadScheduleUploadRecord(ctx, s.store, ref)
	if err != nil {
		return err
	}
	if upload.state == ScheduleUploadStateComplete || upload.state == ScheduleUploadStateFailed {
		return nil
	}
	work, err := s.loadUploadWork(ctx, upload)
	if err != nil {
		return err
	}
	lastRow, issueCount, seenKeys, err := loadUploadProgress(ctx, s.store, ref)
	if err != nil {
		return err
	}
	issueCount, err = s.stageUploadPages(ctx, lease, upload, work, uploadPageState{
		start: lastRow, issueCount: issueCount, seenKeys: seenKeys,
	}, onPage)
	if err != nil {
		return err
	}
	return s.finishScheduleUpload(ctx, lease, upload, work.schedule, issueCount)
}

func (s *ReturnService) loadUploadWork(ctx context.Context,
	upload scheduleUploadRecord,
) (scheduleUploadWork, error) {
	definition, found := returnDefinitionVersion(s.pack, upload.returnType, upload.definitionVersion)
	if !found {
		return scheduleUploadWork{}, fmt.Errorf("schedule upload %s pins missing %s definition version %d",
			upload.reference, upload.returnType, upload.definitionVersion)
	}
	schedule, found := findSchedule(definition, upload.scheduleCode)
	if !found {
		return scheduleUploadWork{}, fmt.Errorf("schedule upload %s names missing schedule %s",
			upload.reference, upload.scheduleCode)
	}
	content, err := s.loadUploadFile(ctx, s.store, upload.reference)
	if err != nil {
		return scheduleUploadWork{}, err
	}
	rows, err := parseScheduleUploadRows(schedule, upload.fileFormat, content)
	if err != nil {
		return scheduleUploadWork{}, fmt.Errorf("parse stored schedule upload %s: %w",
			upload.reference, err)
	}
	if len(rows) != upload.totalRows {
		return scheduleUploadWork{}, fmt.Errorf("schedule upload %s holds %d rows, counted %d",
			upload.reference, len(rows), upload.totalRows)
	}
	return scheduleUploadWork{definition: definition, schedule: schedule, rows: rows}, nil
}

type uploadPageState struct {
	start      int
	issueCount int
	seenKeys   map[string]int
}

func (s *ReturnService) stageUploadPages(ctx context.Context, lease *jobs.Lease,
	upload scheduleUploadRecord, work scheduleUploadWork, state uploadPageState,
	onPage func(int) error,
) (int, error) {
	for state.start < len(work.rows) {
		end := state.start + scheduleUploadPageSize
		if end > len(work.rows) {
			end = len(work.rows)
		}
		staged, pageIssues, err := stageUploadRows(work.definition, work.schedule, s.pack,
			work.rows[state.start:end], state.start+1, state.seenKeys)
		if err != nil {
			return state.issueCount, err
		}
		if err := s.commitUploadPage(ctx, lease, upload.reference, staged,
			end, state.issueCount+pageIssues); err != nil {
			return state.issueCount, err
		}
		state.issueCount += pageIssues
		if onPage != nil {
			if err := onPage(end); err != nil {
				return state.issueCount, err
			}
		}
		state.start = end
	}
	return state.issueCount, nil
}

func loadUploadProgress(ctx context.Context, q scheduleUploadQueryer,
	ref string,
) (int, int, map[string]int, error) {
	var lastRow, issueCount int
	if err := q.QueryRow(ctx,
		`SELECT COALESCE(MAX(row_no), 0),
		        COALESCE(SUM(jsonb_array_length(issues)), 0)
		 FROM schedule_upload_row WHERE upload = $1`, ref).
		Scan(&lastRow, &issueCount); err != nil {
		return 0, 0, nil, fmt.Errorf("read schedule upload progress %s: %w", ref, err)
	}
	rows, err := q.Query(ctx,
		`SELECT row_no, row_key FROM schedule_upload_row
		 WHERE upload = $1 AND row_key <> '' ORDER BY row_no`, ref)
	if err != nil {
		return 0, 0, nil, fmt.Errorf("read schedule upload keys %s: %w", ref, err)
	}
	defer rows.Close()
	seen := make(map[string]int)
	for rows.Next() {
		var rowNo int
		var key string
		if err := rows.Scan(&rowNo, &key); err != nil {
			return 0, 0, nil, fmt.Errorf("scan schedule upload key %s: %w", ref, err)
		}
		if _, exists := seen[key]; !exists {
			seen[key] = rowNo
		}
	}
	if err := rows.Err(); err != nil {
		return 0, 0, nil, fmt.Errorf("iterate schedule upload keys %s: %w", ref, err)
	}
	return lastRow, issueCount, seen, nil
}

func (s *ReturnService) commitUploadPage(ctx context.Context, lease *jobs.Lease,
	ref string, staged []scheduleUploadStagedRow, processed, issueCount int,
) error {
	return s.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		state, err := lockScheduleUploadState(ctx, tx, ref)
		if err != nil {
			return err
		}
		if state == ScheduleUploadStateComplete || state == ScheduleUploadStateFailed {
			return nil
		}
		if err := insertStagedUploadRows(ctx, tx, ref, staged); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx,
			`UPDATE schedule_upload
			 SET state = $2, processed_rows = $3, issue_count = $4
			 WHERE reference = $1`,
			ref, ScheduleUploadStateRunning, processed, issueCount); err != nil {
			return fmt.Errorf("update schedule upload progress %s: %w", ref, err)
		}
		return lease.Advance(ctx, tx)
	})
}

func insertStagedUploadRows(ctx context.Context, tx pgx.Tx, ref string,
	staged []scheduleUploadStagedRow,
) error {
	if len(staged) == 0 {
		return nil
	}
	var query strings.Builder
	query.WriteString("INSERT INTO schedule_upload_row (upload, row_no, row_key, content, issues) VALUES ")
	args := make([]any, 0, len(staged)*5)
	for i, row := range staged {
		issuesJSON, err := encodeUploadRowIssues(row.issues)
		if err != nil {
			return err
		}
		if i > 0 {
			query.WriteString(", ")
		}
		base := len(args) + 1
		fmt.Fprintf(&query, "($%d, $%d, $%d, $%d, $%d)", base, base+1, base+2, base+3, base+4)
		args = append(args, ref, row.rowNo, row.rowKey, row.content, issuesJSON)
	}
	query.WriteString(" ON CONFLICT (upload, row_no) DO NOTHING")
	if _, err := tx.Exec(ctx, query.String(), args...); err != nil {
		return fmt.Errorf("insert schedule upload rows %s: %w", ref, err)
	}
	return nil
}

func encodeUploadRowIssues(issues []api.FieldError) ([]byte, error) {
	if len(issues) == 0 {
		return []byte("[]"), nil
	}
	encoded, err := json.Marshal(issues)
	if err != nil {
		return nil, fmt.Errorf("encode upload row issues: %w", err)
	}
	return encoded, nil
}

func lockScheduleUploadState(ctx context.Context, tx pgx.Tx, ref string) (string, error) {
	var state string
	if err := tx.QueryRow(ctx,
		`SELECT state FROM schedule_upload WHERE reference = $1 FOR UPDATE`, ref).
		Scan(&state); err != nil {
		return "", fmt.Errorf("lock schedule upload %s: %w", ref, err)
	}
	return state, nil
}

func (s *ReturnService) finishScheduleUpload(ctx context.Context, lease *jobs.Lease,
	upload scheduleUploadRecord, schedule countrypack.ReturnSchedule, issueCount int,
) error {
	now := s.clock.Now().UTC()
	return s.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		state, err := lockScheduleUploadState(ctx, tx, upload.reference)
		if err != nil {
			return err
		}
		if state == ScheduleUploadStateComplete || state == ScheduleUploadStateFailed {
			return nil
		}
		if issueCount > 0 {
			if _, err := tx.Exec(ctx,
				`UPDATE schedule_upload
				 SET state = $2, processed_rows = $3, issue_count = $4, completed_at = $5
				 WHERE reference = $1`,
				upload.reference, ScheduleUploadStateFailed, upload.totalRows, issueCount, now); err != nil {
				return fmt.Errorf("fail schedule upload %s: %w", upload.reference, err)
			}
			return lease.Advance(ctx, tx)
		}
		if err := s.attachUploadedSchedule(ctx, tx, upload, schedule); err != nil {
			return err
		}
		return lease.Advance(ctx, tx)
	})
}

func (s *ReturnService) attachUploadedSchedule(ctx context.Context, tx pgx.Tx,
	upload scheduleUploadRecord, schedule countrypack.ReturnSchedule,
) error {
	record, err := lockReturnForUpdate(ctx, tx, upload.returnRef)
	if err != nil {
		return err
	}
	content, err := decodeReturnDraftContent(record.draft.Content)
	if err != nil {
		return err
	}
	rows, err := loadStagedUploadRows(ctx, tx, upload.reference)
	if err != nil {
		return err
	}
	if content.Schedules == nil {
		content.Schedules = make(map[string][]map[string]json.RawMessage)
	}
	content.Schedules[schedule.Code] = rows
	actor := auth.Principal{ID: domain.PrincipalID(upload.createdBy)}
	nextRevision := record.draft.Revision + 1
	if err := updateReturnDraft(ctx, tx, upload.returnRef, actor, content,
		record.draft.Revision, nextRevision); err != nil {
		return err
	}
	now := s.clock.Now().UTC()
	if _, err := tx.Exec(ctx,
		`UPDATE schedule_upload
		 SET state = $2, processed_rows = total_rows, issue_count = 0, completed_at = $3
		 WHERE reference = $1`,
		upload.reference, ScheduleUploadStateComplete, now); err != nil {
		return fmt.Errorf("complete schedule upload %s: %w", upload.reference, err)
	}
	return nil
}

func loadStagedUploadRows(ctx context.Context, q scheduleUploadQueryer,
	ref string,
) ([]map[string]json.RawMessage, error) {
	rows, err := q.Query(ctx,
		`SELECT content FROM schedule_upload_row
		 WHERE upload = $1 ORDER BY row_no`, ref)
	if err != nil {
		return nil, fmt.Errorf("load staged upload rows %s: %w", ref, err)
	}
	defer rows.Close()
	out := make([]map[string]json.RawMessage, 0)
	for rows.Next() {
		var raw []byte
		if err := rows.Scan(&raw); err != nil {
			return nil, fmt.Errorf("scan staged upload row %s: %w", ref, err)
		}
		row := make(map[string]json.RawMessage)
		if err := json.Unmarshal(raw, &row); err != nil {
			return nil, fmt.Errorf("decode staged upload row %s: %w", ref, err)
		}
		out = append(out, row)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate staged upload rows %s: %w", ref, err)
	}
	return out, nil
}

func stageUploadRows(definition countrypack.ReturnDefinition, schedule countrypack.ReturnSchedule,
	pack *countrypack.Pack, rawRows []json.RawMessage, firstRowNo int, seenKeys map[string]int,
) ([]scheduleUploadStagedRow, int, error) {
	staged := make([]scheduleUploadStagedRow, 0, len(rawRows))
	cleanNos := make([]int, 0, len(rawRows))
	typedRows := make([]map[string]any, 0, len(rawRows))
	for i, raw := range rawRows {
		rowNo := firstRowNo + i
		row, typed, err := validateUploadRow(schedule, pack, rowNo, raw, seenKeys)
		if err != nil {
			return nil, 0, err
		}
		staged = append(staged, row)
		if len(row.issues) == 0 {
			cleanNos = append(cleanNos, rowNo)
			typedRows = append(typedRows, typed)
		}
	}
	ruleIssues, err := uploadPageRowRuleIssues(definition, pack, schedule.Code, cleanNos, typedRows)
	if err != nil {
		return nil, 0, err
	}
	issueCount := 0
	for i := range staged {
		if extra := ruleIssues[staged[i].rowNo]; len(extra) > 0 {
			staged[i].issues = append(staged[i].issues, extra...)
		}
		issueCount += len(staged[i].issues)
	}
	return staged, issueCount, nil
}

func validateUploadRow(schedule countrypack.ReturnSchedule,
	pack *countrypack.Pack, rowNo int, raw json.RawMessage, seenKeys map[string]int,
) (scheduleUploadStagedRow, map[string]any, error) {
	row := scheduleUploadStagedRow{rowNo: rowNo, content: json.RawMessage(`{}`),
		issues: make([]api.FieldError, 0)}
	var fields map[string]json.RawMessage
	if !decodeUploadRowObject(raw, &fields) {
		row.issues = append(row.issues, *newFieldIssue(scheduleRowPointer(schedule.Code, rowNo, ""),
			reasonFieldWrongType, "schedule row must be an object"))
		return row, nil, nil
	}
	known := make(map[string]bool, len(schedule.Columns))
	for _, column := range schedule.Columns {
		known[column.ID] = true
	}
	for _, id := range sortedJSONKeys(fields) {
		if !known[id] {
			row.issues = append(row.issues, *newFieldIssue(
				scheduleRowPointer(schedule.Code, rowNo, id), reasonFieldUnknown,
				"column is not defined by the schedule"))
		}
	}
	typed, cellIssues, _, err := scheduleFormulaRow(schedule, pack, fields, rowNo, seenKeys)
	if err != nil {
		return scheduleUploadStagedRow{}, nil, err
	}
	row.issues = append(row.issues, cellIssues...)
	normalized, _ := validateDraftScheduleRow(schedule, pack, rowNo, raw)
	encoded, err := json.Marshal(normalized)
	if err != nil {
		return scheduleUploadStagedRow{}, nil, fmt.Errorf("encode schedule upload row %d: %w", rowNo, err)
	}
	row.content = encoded
	row.rowKey = uploadRowKey(schedule, pack, normalized)
	return row, typed, nil
}

func decodeUploadRowObject(raw json.RawMessage, fields *map[string]json.RawMessage) bool {
	if err := json.Unmarshal(raw, fields); err != nil {
		return false
	}
	return *fields != nil
}

func uploadRowKey(schedule countrypack.ReturnSchedule, pack *countrypack.Pack,
	normalized map[string]json.RawMessage,
) string {
	keyColumn, found := scheduleKeyColumn(schedule)
	if !found {
		return ""
	}
	raw, present := normalized[keyColumn.ID]
	if !present {
		return ""
	}
	wire, reason, _ := decodeReturnField(columnField(keyColumn), pack, raw)
	if reason != "" {
		return ""
	}
	key, err := scheduleKeyValue(wire)
	if err != nil {
		return ""
	}
	return key
}

func uploadPageRowRuleIssues(definition countrypack.ReturnDefinition, pack *countrypack.Pack,
	code string, cleanNos []int, typedRows []map[string]any,
) (map[int][]api.FieldError, error) {
	if len(cleanNos) == 0 {
		return nil, nil
	}
	issues, err := formula.ValidateAvailable(FormulaDefinition(definition), nil, nil,
		map[string][]map[string]any{code: typedRows}, formulaPolicy(pack))
	if err != nil {
		return nil, formulaError(err)
	}
	prefix := schedulePointer(code) + scheduleRowsPointerPart
	out := make(map[int][]api.FieldError)
	for _, issue := range issues {
		if issue.Tier != formula.TierBlocking {
			continue
		}
		pointer, rowNo, ok := remapUploadRowPointer(prefix, issue.Pointer, cleanNos)
		if !ok {
			continue
		}
		detail := issue.Detail
		if detail == "" {
			detail = "validation rule " + issue.Reason + " failed"
		}
		out[rowNo] = append(out[rowNo], api.FieldError{
			Pointer: pointer, Reason: issue.Reason, Detail: detail,
		})
	}
	return out, nil
}

func remapUploadRowPointer(prefix, pointer string, cleanNos []int) (string, int, bool) {
	rest, ok := strings.CutPrefix(pointer, prefix)
	if !ok {
		return "", 0, false
	}
	indexText, tail, _ := strings.Cut(rest, "/")
	index, err := strconv.Atoi(indexText)
	if err != nil || index < 1 || index > len(cleanNos) {
		return "", 0, false
	}
	rowNo := cleanNos[index-1]
	mapped := prefix + strconv.Itoa(rowNo)
	if tail != "" {
		mapped += "/" + tail
	}
	return mapped, rowNo, true
}

// parseScheduleUploadRows parses a CSV header and data rows or a JSON array of
// row objects into raw row objects keyed by column id.
func parseScheduleUploadRows(schedule countrypack.ReturnSchedule, format string,
	data []byte,
) ([]json.RawMessage, error) {
	switch format {
	case draftImportFormatJSON:
		return parseScheduleUploadJSON(data)
	case draftImportFormatCSV:
		return parseScheduleUploadCSV(schedule, data)
	default:
		return nil, errors.New("only JSON and CSV files are accepted")
	}
}

func parseScheduleUploadJSON(data []byte) ([]json.RawMessage, error) {
	trimmed := bytes.TrimPrefix(bytes.TrimSpace(data), []byte("\xef\xbb\xbf"))
	var rows []json.RawMessage
	if err := json.Unmarshal(trimmed, &rows); err != nil || rows == nil {
		return nil, errors.New("JSON file must be an array of row objects")
	}
	if len(rows) == 0 {
		return nil, errors.New("JSON file must contain at least one row")
	}
	return rows, nil
}

func parseScheduleUploadCSV(schedule countrypack.ReturnSchedule,
	data []byte,
) ([]json.RawMessage, error) {
	records, issue := readImportCSV(data)
	if issue != nil {
		return nil, errors.New(issue.Detail)
	}
	header, err := parseUploadCSVHeader(schedule, records[0])
	if err != nil {
		return nil, err
	}
	if len(records) < csvDataRow {
		return nil, errors.New("CSV file must contain a header row and at least one data row")
	}
	rows := make([]json.RawMessage, 0, len(records)-1)
	for index, record := range records[1:] {
		if len(record) != len(header) {
			return nil, fmt.Errorf("CSV row %d has a different number of columns than the header", index+2)
		}
		rows = append(rows, uploadCSVRow(header, record))
	}
	return rows, nil
}

func parseUploadCSVHeader(schedule countrypack.ReturnSchedule,
	raw []string,
) ([]countrypack.ReturnColumn, error) {
	columns := make(map[string]countrypack.ReturnColumn, len(schedule.Columns))
	for _, column := range schedule.Columns {
		columns[column.ID] = column
	}
	header := make([]countrypack.ReturnColumn, len(raw))
	seen := make(map[string]bool, len(raw))
	for i, cell := range raw {
		name := strings.TrimSpace(cell)
		column, known := columns[name]
		if name == "" || !known {
			return nil, fmt.Errorf("CSV header names unknown column %q", name)
		}
		if seen[name] {
			return nil, fmt.Errorf("CSV header repeats column %q", name)
		}
		seen[name] = true
		header[i] = column
	}
	for _, column := range schedule.Columns {
		if column.Required && !seen[column.ID] {
			return nil, fmt.Errorf("CSV header is missing required column %q", column.ID)
		}
	}
	return header, nil
}

func uploadCSVRow(header []countrypack.ReturnColumn, record []string) json.RawMessage {
	fields := make(map[string]json.RawMessage, len(header))
	for i, column := range header {
		fields[column.ID] = importCSVCellRaw(column.Type, record[i])
	}
	encoded, _ := json.Marshal(fields)
	return encoded
}

// handleScheduleUpload serves POST /api/v1/returns/{return}/schedule-uploads.
func (h returnHandler) handleScheduleUpload(w http.ResponseWriter, r *http.Request) {
	if !requireReturnMethod(w, r, http.MethodPost, http.MethodPost) {
		return
	}
	actor, ok := obligationPrincipal(w, r)
	if !ok {
		return
	}
	input, err := readScheduleUploadRequest(w, r, h.service.uploadLimit())
	if err != nil {
		writeReturnResult(w, r, http.StatusAccepted, nil, err)
		return
	}
	view, err := h.service.acceptScheduleUpload(r.Context(), actor,
		r.PathValue("return"), input)
	if err != nil {
		writeReturnResult(w, r, http.StatusAccepted, nil, err)
		return
	}
	w.Header().Set("Location", view.StatusURL)
	writeJSON(w, http.StatusAccepted, view)
	if view.State == ScheduleUploadStateQueued || view.State == ScheduleUploadStateRunning {
		ctx := context.WithoutCancel(r.Context())
		go func() { _, _ = h.service.ProcessScheduleUpload(ctx, view.Reference) }()
	}
}

// handleScheduleUploadStatus serves GET /api/v1/schedule-uploads/{upload}.
func (h returnHandler) handleScheduleUploadStatus(w http.ResponseWriter, r *http.Request) {
	if !requireReturnMethod(w, r, http.MethodGet, http.MethodGet) {
		return
	}
	actor, ok := obligationPrincipal(w, r)
	if !ok {
		return
	}
	view, err := h.service.GetScheduleUpload(r.Context(), actor, r.PathValue("upload"))
	writeReturnResult(w, r, http.StatusOK, view, err)
}

func readScheduleUploadRequest(w http.ResponseWriter, r *http.Request,
	limit int64,
) (scheduleUploadInput, error) {
	upload, err := readMultipartUpload(w, r, limit, scheduleUploadCodeField)
	if err != nil {
		return scheduleUploadInput{}, err
	}
	return scheduleUploadInput{
		scheduleCode: upload.fields[scheduleUploadCodeField], fileName: upload.fileName,
		contentType: upload.contentType, content: upload.content, tooLarge: upload.tooLarge,
		missingFile: upload.missingFile,
	}, nil
}
