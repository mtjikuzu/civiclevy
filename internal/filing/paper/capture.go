package paper

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/filing"
)

// CaptureAttemptsPath is the paper document capture pass route.
const CaptureAttemptsPath = "/api/v1/paper-documents/{document}/capture-attempts"

const (
	captureLockNamespace = "filing_paper_capture"

	pointerCaptureState   = "/state"
	pointerCaptureOfficer = "/officer"
	pointerCapturePass    = "/pass"

	captureStateCaptured = "captured"
)

// CaptureAttemptInput is the optional body of a capture attempt. Omitting
// both fields and schedules opens the next pass and returns a blank workspace.
// Supplying either saves the pass with its checked content.
type CaptureAttemptInput struct {
	Fields    map[string]json.RawMessage `json:"fields,omitempty"`
	Schedules map[string]json.RawMessage `json:"schedules,omitempty"`
}

// CaptureAttemptView is the reply of opening or saving one capture pass. It
// carries only the caller's own pass content and never another pass's values.
type CaptureAttemptView struct {
	Document         string                     `json:"document"`
	PassNo           int                        `json:"pass_no"`
	Officer          string                     `json:"officer"`
	DocumentState    string                     `json:"document_state"`
	Fields           map[string]json.RawMessage `json:"fields"`
	Schedules        map[string]json.RawMessage `json:"schedules,omitempty"`
	Completed        bool                       `json:"completed"`
	CompletedAt      *time.Time                 `json:"completed_at,omitempty"`
	DocumentRevision int                        `json:"document_revision"`
}

// CaptureWorkspace is the blank capture form returned when reading a document
// during capture. It never carries a prior pass's field values.
type CaptureWorkspace struct {
	PassNo    int                        `json:"pass_no"`
	Fields    map[string]json.RawMessage `json:"fields"`
	Schedules map[string]json.RawMessage `json:"schedules,omitempty"`
}

type captureContent struct {
	Fields    map[string]json.RawMessage `json:"fields"`
	Schedules map[string]json.RawMessage `json:"schedules,omitempty"`
}

type captureDocument struct {
	reference             string
	registrationReference string
	returnType            string
	obligation            string
	office                string
	captureMode           string
	state                 string
	batch                 string
	periodStart           string
	segment               string
	viewState             string
	revision              int
}

type captureAttemptRecord struct {
	passNo      int
	officer     string
	content     []byte
	completedAt time.Time
}

// OpenCaptureAttempt opens the next capture pass without saving any content.
// Moving an allocated batch document from batched to in_capture happens here.
func (s *Service) OpenCaptureAttempt(ctx context.Context, actor auth.Principal,
	documentRef string,
) (CaptureAttemptView, error) {
	return s.captureAttempt(ctx, actor, documentRef, nil)
}

// RecordCaptureAttempt validates and saves one capture pass. Matching passes
// of a double-capture document move the document to captured; single capture
// finishes on its one pass.
func (s *Service) RecordCaptureAttempt(ctx context.Context, actor auth.Principal,
	documentRef string, in CaptureAttemptInput,
) (CaptureAttemptView, error) {
	return s.captureAttempt(ctx, actor, documentRef, &in)
}

func (s *Service) captureAttempt(ctx context.Context, actor auth.Principal,
	documentRef string, in *CaptureAttemptInput,
) (CaptureAttemptView, error) {
	if err := s.requireAvailable(); err != nil {
		return CaptureAttemptView{}, err
	}
	if err := requireCaptureAttemptBaseRole(actor); err != nil {
		return CaptureAttemptView{}, err
	}
	if err := requireOfficeAssigned(actor); err != nil {
		return CaptureAttemptView{}, err
	}
	var out CaptureAttemptView
	err := s.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		view, err := s.captureAttemptInTx(ctx, tx, actor, documentRef, in)
		if err != nil {
			return err
		}
		out = view
		return nil
	})
	if err != nil {
		return CaptureAttemptView{}, err
	}
	return out, nil
}

func (s *Service) captureAttemptInTx(ctx context.Context, tx pgx.Tx,
	actor auth.Principal, documentRef string, in *CaptureAttemptInput,
) (CaptureAttemptView, error) {
	locked, err := captureLock(ctx, tx, documentRef)
	if err != nil {
		return CaptureAttemptView{}, err
	}
	if !locked {
		return CaptureAttemptView{}, domain.NewConflict(domain.ReasonCapturePassTaken,
			pointerCapturePass, "another capture pass is already open for this paper document")
	}
	doc, err := loadCaptureDocument(ctx, tx, documentRef, true)
	if err != nil {
		return CaptureAttemptView{}, err
	}
	if err := s.authorizeCaptureAttempt(actor, doc); err != nil {
		return CaptureAttemptView{}, err
	}
	attempts, err := loadCaptureAttempts(ctx, tx, doc.reference)
	if err != nil {
		return CaptureAttemptView{}, err
	}
	nextPass, err := s.checkCaptureState(ctx, tx, actor, doc, attempts)
	if err != nil {
		return CaptureAttemptView{}, err
	}
	if in == nil {
		return openCapturePass(ctx, tx, actor, doc, nextPass)
	}
	return s.saveCapturePass(ctx, tx, actor, doc, attempts, nextPass, *in)
}

func openCapturePass(ctx context.Context, tx pgx.Tx, actor auth.Principal,
	doc captureDocument, nextPass int,
) (CaptureAttemptView, error) {
	doc, err := openCaptureDocument(ctx, tx, doc)
	if err != nil {
		return CaptureAttemptView{}, err
	}
	return CaptureAttemptView{
		Document: doc.reference, PassNo: nextPass,
		Officer: actor.ID.String(), DocumentState: doc.state,
		Fields:           map[string]json.RawMessage{},
		DocumentRevision: doc.revision,
	}, nil
}

func requireCaptureAttemptBaseRole(actor auth.Principal) error {
	if actor.ID == "" || !actor.HasAnyRole(auth.Role(RoleCaptureOfficer), auth.Role(RoleIntakeOfficer)) {
		return domain.NewForbidden(domain.ReasonRoleMissing, pointerRoles,
			"caller lacks a role that may capture paper documents")
	}
	return nil
}

func captureLock(ctx context.Context, tx pgx.Tx, documentRef string) (bool, error) {
	var locked bool
	if err := tx.QueryRow(ctx,
		`SELECT pg_try_advisory_xact_lock(hashtext($1), hashtext($2))`,
		captureLockNamespace, documentRef).Scan(&locked); err != nil {
		return false, fmt.Errorf("lock paper capture %s: %w", documentRef, err)
	}
	return locked, nil
}

func loadCaptureDocument(ctx context.Context, q paperDocumentQueryer, ref string,
	forUpdate bool,
) (captureDocument, error) {
	query := `SELECT d.reference, d.registration_reference, d.return_type, d.obligation,
	        d.office, d.capture_mode, d.state, d.batch, d.revision,
	        o.period_start, COALESCE(rv.segment, ''), COALESCE(rv.view_state, '')
	 FROM paper_document d
	 JOIN obligation o ON o.reference = d.obligation
	 LEFT JOIN registration_view rv
	   ON rv.registration_reference = d.registration_reference
	 WHERE d.reference = $1`
	if forUpdate {
		query += ` FOR UPDATE OF d`
	}
	var doc captureDocument
	err := q.QueryRow(ctx, query, ref).Scan(
		&doc.reference, &doc.registrationReference, &doc.returnType, &doc.obligation,
		&doc.office, &doc.captureMode, &doc.state, &doc.batch, &doc.revision,
		&doc.periodStart, &doc.segment, &doc.viewState)
	if errors.Is(err, pgx.ErrNoRows) {
		return captureDocument{}, domain.ErrNotFound
	}
	if err != nil {
		return captureDocument{}, fmt.Errorf("load capture document %s: %w", ref, err)
	}
	return doc, nil
}

func (s *Service) authorizeCaptureAttempt(actor auth.Principal, doc captureDocument) error {
	if !rolesAllowCapture(actor, doc.captureMode) {
		return domain.NewForbidden(domain.ReasonRoleMissing, pointerRoles,
			"caller lacks a role that may capture this paper document")
	}
	if doc.viewState != filing.ViewReady {
		return registrationViewNotReady()
	}
	assignment := filing.Assignment{Office: doc.office, Segment: doc.segment}
	if !filing.StaffScopeAllows(actor, assignment, s.pack) {
		return domain.NewForbidden(domain.ReasonOfficeScope, pointerOffice,
			"caller office or segment scope does not cover this paper document")
	}
	return nil
}

func rolesAllowCapture(actor auth.Principal, captureMode string) bool {
	if actor.HasRole(auth.Role(RoleCaptureOfficer)) {
		return true
	}
	return captureMode == countrypack.CaptureModeFront && actor.HasRole(auth.Role(RoleIntakeOfficer))
}

func captureMaxPasses(captureMode string) int {
	if captureMode == countrypack.CaptureModeDouble {
		return 2
	}
	return 1
}

func (s *Service) checkCaptureState(ctx context.Context, tx pgx.Tx,
	actor auth.Principal, doc captureDocument, attempts []captureAttemptRecord,
) (int, error) {
	if doc.state == captureStateCaptured {
		return 0, captureAlreadyComplete()
	}
	if !captureModeSupported(doc.captureMode) {
		return 0, domain.NewConflict(domain.ReasonInvalidState, pointerCaptureState,
			"this paper document does not use manual capture")
	}
	if doc.state != documentStateBatched && doc.state != DocumentStateInCapture {
		if doc.state == DocumentStateReceived && doc.captureMode != countrypack.CaptureModeFront {
			return 0, captureNotAllocated()
		}
		return 0, domain.NewConflict(domain.ReasonInvalidState, pointerCaptureState,
			"the paper document is not ready for capture")
	}
	if len(attempts) >= captureMaxPasses(doc.captureMode) {
		return 0, captureAlreadyComplete()
	}
	if doc.captureMode == countrypack.CaptureModeFront {
		if doc.state != DocumentStateInCapture {
			return 0, captureNotAllocated()
		}
	} else if err := requireCaptureAllocation(ctx, tx, doc); err != nil {
		return 0, err
	}
	return checkCaptureSeparation(actor, doc.captureMode, attempts)
}

func captureModeSupported(mode string) bool {
	return mode == countrypack.CaptureModeFront || mode == countrypack.CaptureModeSingle || mode == countrypack.CaptureModeDouble
}

func requireCaptureAllocation(ctx context.Context, tx pgx.Tx, doc captureDocument) error {
	if doc.batch == "" {
		return captureNotAllocated()
	}
	var state, allocatedTo string
	err := tx.QueryRow(ctx,
		`SELECT state, allocated_to FROM paper_batch WHERE reference = $1`,
		doc.batch).Scan(&state, &allocatedTo)
	if errors.Is(err, pgx.ErrNoRows) {
		return captureNotAllocated()
	}
	if err != nil {
		return fmt.Errorf("load paper batch %s for capture: %w", doc.batch, err)
	}
	if state != BatchStateAllocated || allocatedTo == "" {
		return captureNotAllocated()
	}
	return nil
}

func checkCaptureSeparation(actor auth.Principal, captureMode string,
	attempts []captureAttemptRecord,
) (int, error) {
	nextPass := len(attempts) + 1
	if captureMode == countrypack.CaptureModeDouble && nextPass == 2 &&
		attempts[0].officer == actor.ID.String() {
		return 0, domain.NewForbidden(domain.ReasonSeparationOfDuties, pointerCaptureOfficer,
			"the officer who keyed the first capture pass cannot key the second pass")
	}
	return nextPass, nil
}

func captureAlreadyComplete() error {
	return domain.NewConflict(domain.ReasonCaptureAlreadyComplete, pointerCaptureState,
		"the capture passes for this paper document are already complete")
}

func captureNotAllocated() error {
	return domain.NewConflict(domain.ReasonCaptureNotAllocated, pointerBatch,
		"the paper document is not in an allocated paper batch")
}

func openCaptureDocument(ctx context.Context, tx pgx.Tx, doc captureDocument,
) (captureDocument, error) {
	if doc.state != documentStateBatched {
		return doc, nil
	}
	return moveCaptureDocument(ctx, tx, doc, DocumentStateInCapture)
}

func (s *Service) saveCapturePass(ctx context.Context, tx pgx.Tx,
	actor auth.Principal, doc captureDocument, attempts []captureAttemptRecord,
	nextPass int, in CaptureAttemptInput,
) (CaptureAttemptView, error) {
	definition, ok := s.pack.ReturnDefinition(doc.returnType, doc.periodStart)
	if !ok {
		return CaptureAttemptView{}, fmt.Errorf(
			"return type %s has no definition for %s", doc.returnType, doc.periodStart)
	}
	fields := in.Fields
	if fields == nil {
		fields = map[string]json.RawMessage{}
	}
	normalized, issues := filing.NormalizeImportedFields(definition, s.pack, fields)
	if len(issues) > 0 {
		return CaptureAttemptView{}, &ValidationError{Issues: issues}
	}
	content, err := json.Marshal(captureContent{Fields: normalized, Schedules: in.Schedules})
	if err != nil {
		return CaptureAttemptView{}, fmt.Errorf("encode capture pass content: %w", err)
	}
	doc, err = openCaptureDocument(ctx, tx, doc)
	if err != nil {
		return CaptureAttemptView{}, err
	}
	now := s.clock.Now().UTC()
	if err := insertCaptureAttempt(ctx, tx, captureAttemptRecord{
		passNo: nextPass, officer: actor.ID.String(), content: content,
		completedAt: now,
	}, doc.reference); err != nil {
		return CaptureAttemptView{}, err
	}
	if capturePassesComplete(doc.captureMode, nextPass, attempts, content) {
		doc, err = moveCaptureDocument(ctx, tx, doc, captureStateCaptured)
		if err != nil {
			return CaptureAttemptView{}, err
		}
	}
	completedAt := now.UTC()
	return CaptureAttemptView{
		Document: doc.reference, PassNo: nextPass, Officer: actor.ID.String(),
		DocumentState: doc.state, Fields: normalized, Schedules: in.Schedules,
		Completed: true, CompletedAt: &completedAt, DocumentRevision: doc.revision,
	}, nil
}

func capturePassesComplete(captureMode string, nextPass int,
	attempts []captureAttemptRecord, content []byte,
) bool {
	if captureMode != countrypack.CaptureModeDouble {
		return true
	}
	if nextPass < 2 || len(attempts) == 0 {
		return false
	}
	first, okFirst := canonicalCaptureJSON(attempts[0].content)
	second, okSecond := canonicalCaptureJSON(content)
	return okFirst && okSecond && bytes.Equal(first, second)
}

func canonicalCaptureJSON(raw []byte) ([]byte, bool) {
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	var value any
	if err := decoder.Decode(&value); err != nil {
		return nil, false
	}
	encoded, err := json.Marshal(value)
	if err != nil {
		return nil, false
	}
	return encoded, true
}

func insertCaptureAttempt(ctx context.Context, tx pgx.Tx, attempt captureAttemptRecord,
	documentRef string,
) error {
	_, err := tx.Exec(ctx,
		`INSERT INTO capture_attempt
		 (document, pass_no, officer, content, completed_at)
		 VALUES ($1, $2, $3, $4, $5)`,
		documentRef, attempt.passNo, attempt.officer, attempt.content,
		attempt.completedAt.UTC())
	if err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "23505" {
			return domain.NewConflict(domain.ReasonCapturePassTaken, pointerCapturePass,
				"this capture pass or officer is already recorded for the paper document")
		}
		return fmt.Errorf("insert capture attempt %d for %s: %w",
			attempt.passNo, documentRef, err)
	}
	return nil
}

func moveCaptureDocument(ctx context.Context, tx pgx.Tx, doc captureDocument,
	to string,
) (captureDocument, error) {
	if doc.state == to {
		return doc, nil
	}
	tag, err := tx.Exec(ctx,
		`UPDATE paper_document
		 SET state = $2, revision = revision + 1
		 WHERE reference = $1 AND state = $3 AND revision = $4`,
		doc.reference, to, doc.state, doc.revision)
	if err != nil {
		return captureDocument{}, fmt.Errorf("move paper document %s to %s: %w",
			doc.reference, to, err)
	}
	if tag.RowsAffected() != 1 {
		return captureDocument{}, domain.NewConflict(domain.ReasonInvalidState, pointerCaptureState,
			"the paper document changed while capture was being recorded")
	}
	doc.state = to
	doc.revision++
	return doc, nil
}

func loadCaptureAttempts(ctx context.Context, q paperDocumentQueryer,
	documentRef string,
) ([]captureAttemptRecord, error) {
	rows, err := q.Query(ctx,
		`SELECT pass_no, officer, content, completed_at
		 FROM capture_attempt WHERE document = $1 ORDER BY pass_no`, documentRef)
	if err != nil {
		return nil, fmt.Errorf("load capture attempts for %s: %w", documentRef, err)
	}
	defer rows.Close()
	attempts := make([]captureAttemptRecord, 0, 2)
	for rows.Next() {
		var attempt captureAttemptRecord
		if err := rows.Scan(&attempt.passNo, &attempt.officer, &attempt.content,
			&attempt.completedAt); err != nil {
			return nil, fmt.Errorf("scan capture attempt for %s: %w", documentRef, err)
		}
		attempts = append(attempts, attempt)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate capture attempts for %s: %w", documentRef, err)
	}
	return attempts, nil
}

func (s *Service) captureWorkspace(ctx context.Context, actor auth.Principal,
	record paperDocumentRecord,
) (*CaptureWorkspace, error) {
	doc := captureDocument{
		reference: record.view.Reference, captureMode: record.view.CaptureMode,
		state: record.view.State, batch: record.view.Batch,
	}
	if !captureDocumentOpenForWorkspace(doc) {
		return nil, nil
	}
	if doc.captureMode != countrypack.CaptureModeFront {
		allocated, err := s.batchAllocatedForWorkspace(ctx, doc.batch)
		if err != nil {
			return nil, err
		}
		if !allocated {
			return nil, nil
		}
	}
	attempts, err := loadCaptureAttempts(ctx, s.store, doc.reference)
	if err != nil {
		return nil, err
	}
	if len(attempts) >= captureMaxPasses(doc.captureMode) {
		return nil, nil
	}
	passNo, err := checkCaptureSeparation(actor, doc.captureMode, attempts)
	if err != nil {
		return nil, err
	}
	return &CaptureWorkspace{
		PassNo: passNo, Fields: map[string]json.RawMessage{},
	}, nil
}

func captureDocumentOpenForWorkspace(doc captureDocument) bool {
	if doc.state != documentStateBatched && doc.state != DocumentStateInCapture {
		return false
	}
	return captureModeSupported(doc.captureMode)
}

func (s *Service) batchAllocatedForWorkspace(ctx context.Context,
	batch string,
) (bool, error) {
	if batch == "" {
		return false, nil
	}
	var state, allocatedTo string
	err := s.store.QueryRow(ctx,
		`SELECT state, allocated_to FROM paper_batch WHERE reference = $1`,
		batch).Scan(&state, &allocatedTo)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("load paper batch %s for capture workspace: %w", batch, err)
	}
	return state == BatchStateAllocated && allocatedTo != "", nil
}
