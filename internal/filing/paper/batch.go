package paper

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/jobs"
)

// Paper batch paths served by paper.NewHandler.
const (
	PaperBatchesPath                   = "/api/v1/paper-batches"
	PaperBatchPath                     = "/api/v1/paper-batches/{batch}"
	PaperBatchConfirmationPath         = "/api/v1/paper-batches/{batch}/confirmation"
	PaperBatchDispatchPath             = "/api/v1/paper-batches/{batch}/dispatch"
	PaperBatchReceiptPath              = "/api/v1/paper-batches/{batch}/receipt"
	PaperBatchAllocationRejectionsPath = "/api/v1/paper-batches/{batch}/allocation-rejections"
)

// PaperBatchJob is the claimed job that assembles paper batches per office.
const PaperBatchJob = "filing_paper_batches"

// Paper batch states named by the batch transition table.
const (
	BatchStateCreated             = "created"
	BatchStatePrepared            = "prepared"
	BatchStateSent                = "sent"
	BatchStateReceived            = "received"
	BatchStateAllocated           = "allocated"
	BatchStatePendingReallocation = "pending_reallocation"
	BatchStateCompleted           = "completed"
)

const (
	documentStateBatched = "batched"

	pointerBatch         = "/batch"
	pointerBatchState    = "/state"
	pointerPhysicalCount = "/physical_count"
	pointerReceivedBy    = "/received_by"

	reasonCountRequired = "count_required"

	batchReferencePrefix = "paper-batch-"

	claimOnRequestAttempts = 1024
)

// BatchAssemblyInput is the optional body of POST /api/v1/paper-batches. An
// empty office assembles for the caller's active office.
type BatchAssemblyInput struct {
	Office string `json:"office,omitempty"`
}

// BatchCountInput is the body of a paper batch dispatch: the physical count
// the officer verified for the move.
type BatchCountInput struct {
	PhysicalCount *int `json:"physical_count"`
}

// BatchReceiptInput is the body of a paper batch receipt: the physical count
// the receiving officer verified and, when the count is lower than the system
// count, the paper document references absent from the received batch.
type BatchReceiptInput struct {
	PhysicalCount    *int     `json:"physical_count"`
	MissingDocuments []string `json:"missing_documents,omitempty"`
}

// BatchDocumentView is one counter document carried by a paper batch.
type BatchDocumentView struct {
	Reference  string `json:"reference"`
	Receipt    string `json:"receipt"`
	Obligation string `json:"obligation"`
	StampDate  string `json:"stamp_date"`
	State      string `json:"state"`
	Revision   int    `json:"revision"`
}

// BatchView is the served shape of one paper batch with its documents.
type BatchView struct {
	Reference     string              `json:"reference"`
	Office        string              `json:"office"`
	ReturnType    string              `json:"return_type"`
	State         string              `json:"state"`
	SystemCount   int                 `json:"system_count"`
	SentCount     int                 `json:"sent_count"`
	SentBy        string              `json:"sent_by"`
	ReceivedCount int                 `json:"received_count"`
	ReceivedBy    string              `json:"received_by"`
	AllocatedTo   string              `json:"allocated_to"`
	Revision      int                 `json:"revision"`
	Documents     []BatchDocumentView `json:"documents"`
}

// BatchAssemblyView is the reply of POST /api/v1/paper-batches with the
// batches assembled for the office.
type BatchAssemblyView struct {
	Office  string      `json:"office"`
	Batches []BatchView `json:"batches"`
}

// Name implements the scheduler's daily job contract.
func (s *Service) Name() string { return PaperBatchJob }

// RunDaily assembles paper batches for every office holding received single or
// double capture documents. Each office claims its own daily job window.
func (s *Service) RunDaily(ctx context.Context, _ string) error {
	if err := s.requireAvailable(); err != nil {
		return err
	}
	offices, err := s.pendingBatchOffices(ctx)
	if err != nil {
		return err
	}
	for _, office := range offices {
		if err := s.runDailyOffice(ctx, office); err != nil {
			return err
		}
	}
	return nil
}

// Assemble claims the paper batch job for the caller's office on request and
// returns the batches created by this run.
func (s *Service) Assemble(ctx context.Context, actor auth.Principal,
	in BatchAssemblyInput,
) (BatchAssemblyView, error) {
	if err := s.requireAvailable(); err != nil {
		return BatchAssemblyView{}, err
	}
	if err := requireDispatchOfficer(actor); err != nil {
		return BatchAssemblyView{}, err
	}
	if err := requireOfficeAssigned(actor); err != nil {
		return BatchAssemblyView{}, err
	}
	office := string(actor.Office)
	if in.Office != "" && in.Office != office {
		return BatchAssemblyView{}, domain.NewForbidden(domain.ReasonOfficeScope,
			pointerOffice, "caller active office does not cover the requested paper batch office")
	}
	now := s.clock.Now().UTC()
	lease, err := s.claimOnRequest(ctx, office, now)
	if err != nil {
		return BatchAssemblyView{}, err
	}
	created := make([]BatchView, 0)
	if lease == nil {
		return BatchAssemblyView{Office: office, Batches: created}, nil
	}
	err = lease.Run(ctx, func(ctx context.Context) error {
		views, err := s.assembleOffice(ctx, lease, office, lease.Cutoff())
		if err != nil {
			return err
		}
		if err := s.allocateOffice(ctx, lease, office); err != nil {
			return err
		}
		created = views
		return nil
	})
	if err != nil {
		return BatchAssemblyView{}, err
	}
	return BatchAssemblyView{Office: office, Batches: created}, nil
}

// GetBatch returns one paper batch with its documents when the caller's active
// office matches the batch office.
func (s *Service) GetBatch(ctx context.Context, actor auth.Principal,
	ref string,
) (BatchView, error) {
	if err := s.requireAvailable(); err != nil {
		return BatchView{}, err
	}
	if err := requirePaperBatchReader(actor); err != nil {
		return BatchView{}, err
	}
	if err := requireOfficeAssigned(actor); err != nil {
		return BatchView{}, err
	}
	view, err := loadBatchView(ctx, s.store, ref, false)
	if err != nil {
		return BatchView{}, err
	}
	if string(actor.Office) != view.Office {
		return BatchView{}, batchOfficeScopeError()
	}
	return view, nil
}

// PrepareBatch confirms a created batch's contents and moves it to prepared.
func (s *Service) PrepareBatch(ctx context.Context, actor auth.Principal,
	ref string,
) (BatchView, error) {
	if err := s.requireAvailable(); err != nil {
		return BatchView{}, err
	}
	if err := requireDispatchOfficer(actor); err != nil {
		return BatchView{}, err
	}
	if err := requireOfficeAssigned(actor); err != nil {
		return BatchView{}, err
	}
	var out BatchView
	err := s.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		view, err := prepareBatchInTx(ctx, tx, actor, ref)
		if err != nil {
			return err
		}
		out = view
		return nil
	})
	if err != nil {
		return BatchView{}, err
	}
	return out, nil
}

// DispatchBatch records the dispatch of a prepared batch with the physical
// count the dispatch officer verified. The count must equal the system count.
func (s *Service) DispatchBatch(ctx context.Context, actor auth.Principal,
	ref string, in BatchCountInput,
) (BatchView, error) {
	return s.moveBatch(ctx, actor, ref, in.PhysicalCount, dispatchBatchInTx)
}

// ReceiptBatch records the receipt of a sent batch with the physical count the
// receiving officer verified. When the count is lower than the system count the
// receiving officer names the missing documents, which move to missing and
// leave the batch while the rest continues. The dispatching officer cannot
// receive it.
func (s *Service) ReceiptBatch(ctx context.Context, actor auth.Principal,
	ref string, in BatchReceiptInput,
) (BatchView, error) {
	return s.moveBatch(ctx, actor, ref, in.PhysicalCount,
		func(ctx context.Context, tx pgx.Tx, actor auth.Principal, ref string,
			count int,
		) (BatchView, error) {
			return receiptBatchInTx(ctx, tx, actor, ref, count,
				in.MissingDocuments, s.clock.Now().UTC())
		})
}

func (s *Service) moveBatch(ctx context.Context, actor auth.Principal,
	ref string, physicalCount *int,
	move func(context.Context, pgx.Tx, auth.Principal, string, int) (BatchView, error),
) (BatchView, error) {
	if err := s.requireAvailable(); err != nil {
		return BatchView{}, err
	}
	if err := requireDispatchOfficer(actor); err != nil {
		return BatchView{}, err
	}
	if err := requireOfficeAssigned(actor); err != nil {
		return BatchView{}, err
	}
	count, err := validateBatchCount(physicalCount)
	if err != nil {
		return BatchView{}, err
	}
	var out BatchView
	err = s.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		view, err := move(ctx, tx, actor, ref, count)
		if err != nil {
			return err
		}
		out = view
		return nil
	})
	if err != nil {
		return BatchView{}, err
	}
	return out, nil
}

func validateBatchCount(physicalCount *int) (int, error) {
	if physicalCount == nil {
		return 0, &ValidationError{Issues: []api.FieldError{{
			Pointer: pointerPhysicalCount, Reason: reasonCountRequired,
			Detail: "a physical count is required to record this paper batch move",
		}}}
	}
	if *physicalCount < 0 {
		return 0, &ValidationError{Issues: []api.FieldError{{
			Pointer: pointerPhysicalCount, Reason: reasonInvalidFormat,
			Detail: "physical_count must be a non-negative integer",
		}}}
	}
	return *physicalCount, nil
}

func dispatchBatchInTx(ctx context.Context, tx pgx.Tx, actor auth.Principal,
	ref string, count int,
) (BatchView, error) {
	view, err := loadBatchView(ctx, tx, ref, true)
	if err != nil {
		return BatchView{}, err
	}
	if string(actor.Office) != view.Office {
		return BatchView{}, batchOfficeScopeError()
	}
	if view.State != BatchStatePrepared {
		return BatchView{}, domain.NewConflict(domain.ReasonInvalidState,
			pointerBatchState, "only a prepared paper batch can be dispatched")
	}
	if count != view.SystemCount {
		return BatchView{}, countMismatchError(count, view.SystemCount)
	}
	sentBy := actor.ID.String()
	if err := updateBatchMove(ctx, tx, batchMove{
		ref: ref, state: BatchStateSent, expectState: BatchStatePrepared,
		revision: view.Revision, count: count, officer: sentBy,
	}); err != nil {
		return BatchView{}, err
	}
	view.State = BatchStateSent
	view.SentCount = count
	view.SentBy = sentBy
	view.Revision++
	return view, nil
}

func receiptBatchInTx(ctx context.Context, tx pgx.Tx, actor auth.Principal,
	ref string, count int, missingRefs []string, now time.Time,
) (BatchView, error) {
	view, err := loadBatchView(ctx, tx, ref, true)
	if err != nil {
		return BatchView{}, err
	}
	if string(actor.Office) != view.Office {
		return BatchView{}, batchOfficeScopeError()
	}
	if view.State != BatchStateSent {
		return BatchView{}, domain.NewConflict(domain.ReasonInvalidState,
			pointerBatchState, "only a sent paper batch can be received")
	}
	receivedBy := actor.ID.String()
	if view.SentBy == receivedBy {
		return BatchView{}, domain.NewForbidden(domain.ReasonSeparationOfDuties,
			pointerReceivedBy, "the officer who dispatched the paper batch cannot record its receipt")
	}
	missing, err := validateBatchReceiptMissing(view, count, missingRefs)
	if err != nil {
		return BatchView{}, err
	}
	if len(missing) > 0 {
		if err := splitMissingDocuments(ctx, tx, ref, missing, now); err != nil {
			return BatchView{}, err
		}
	}
	if err := updateBatchMove(ctx, tx, batchMove{
		ref: ref, state: BatchStateReceived, expectState: BatchStateSent,
		revision: view.Revision, count: count, officer: receivedBy,
	}); err != nil {
		return BatchView{}, err
	}
	return loadBatchView(ctx, tx, ref, false)
}

type batchMove struct {
	ref         string
	state       string
	expectState string
	revision    int
	count       int
	officer     string
}

func updateBatchMove(ctx context.Context, tx pgx.Tx, move batchMove) error {
	query := `UPDATE paper_batch
	          SET state = $2, received_count = $4, received_by = $5,
	              revision = revision + 1
	          WHERE reference = $1 AND state = $3 AND revision = $6`
	if move.state == BatchStateSent {
		query = `UPDATE paper_batch
		         SET state = $2, sent_count = $4, sent_by = $5,
		             revision = revision + 1
		         WHERE reference = $1 AND state = $3 AND revision = $6`
	}
	tag, err := tx.Exec(ctx, query,
		move.ref, move.state, move.expectState, move.count, move.officer, move.revision)
	if err != nil {
		return fmt.Errorf("move paper batch %s to %s: %w", move.ref, move.state, err)
	}
	if tag.RowsAffected() != 1 {
		return domain.NewConflict(domain.ReasonInvalidState, pointerBatchState,
			"the paper batch changed while it was being moved")
	}
	return nil
}

func countMismatchError(count, systemCount int) error {
	return domain.NewConflict(domain.ReasonCountMismatch, pointerPhysicalCount,
		fmt.Sprintf("physical count %d does not equal the system count %d", count, systemCount))
}

func prepareBatchInTx(ctx context.Context, tx pgx.Tx, actor auth.Principal,
	ref string,
) (BatchView, error) {
	view, err := loadBatchView(ctx, tx, ref, true)
	if err != nil {
		return BatchView{}, err
	}
	if string(actor.Office) != view.Office {
		return BatchView{}, batchOfficeScopeError()
	}
	if view.State != BatchStateCreated {
		return BatchView{}, domain.NewConflict(domain.ReasonInvalidState,
			pointerBatchState, "only a created paper batch can be confirmed")
	}
	tag, err := tx.Exec(ctx,
		`UPDATE paper_batch
		 SET state = $2, revision = revision + 1
		 WHERE reference = $1 AND state = $3 AND revision = $4`,
		ref, BatchStatePrepared, BatchStateCreated, view.Revision)
	if err != nil {
		return BatchView{}, fmt.Errorf("confirm paper batch %s: %w", ref, err)
	}
	if tag.RowsAffected() != 1 {
		return BatchView{}, domain.NewConflict(domain.ReasonInvalidState,
			pointerBatchState, "the paper batch changed while it was being confirmed")
	}
	view.State = BatchStatePrepared
	view.Revision++
	return view, nil
}

func requireDispatchOfficer(actor auth.Principal) error {
	if actor.ID == "" || !actor.HasRole(auth.Role(RoleDispatchOfficer)) {
		return domain.NewForbidden(domain.ReasonRoleMissing, pointerRoles,
			"caller lacks the dispatch_officer role")
	}
	return nil
}

func requirePaperBatchReader(actor auth.Principal) error {
	if actor.ID == "" || !actor.HasAnyRole(paperPrintRoles...) {
		return domain.NewForbidden(domain.ReasonRoleMissing, pointerRoles,
			"caller lacks a role that may read paper batches")
	}
	return nil
}

func batchOfficeScopeError() error {
	return domain.NewForbidden(domain.ReasonOfficeScope, pointerOffice,
		"caller office does not cover this paper batch")
}

func (s *Service) pendingBatchOffices(ctx context.Context) ([]string, error) {
	rows, err := s.store.Query(ctx,
		`SELECT office FROM (
		   SELECT DISTINCT office FROM paper_document
		   WHERE state = $1 AND batch = '' AND capture_mode IN ($2, $3)
		   UNION
		   SELECT DISTINCT office FROM paper_batch
		   WHERE state IN ($4, $5)
		 ) offices
		 ORDER BY office`,
		DocumentStateReceived, countrypack.CaptureModeSingle,
		countrypack.CaptureModeDouble, BatchStateReceived,
		BatchStatePendingReallocation)
	if err != nil {
		return nil, fmt.Errorf("list paper batch offices: %w", err)
	}
	defer rows.Close()
	var offices []string
	for rows.Next() {
		var office string
		if err := rows.Scan(&office); err != nil {
			return nil, fmt.Errorf("scan paper batch office: %w", err)
		}
		offices = append(offices, office)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate paper batch offices: %w", err)
	}
	return offices, nil
}

func (s *Service) runDailyOffice(ctx context.Context, office string) error {
	now := s.clock.Now().UTC()
	day, err := s.pack.LocalDay(now)
	if err != nil {
		return fmt.Errorf("paper batch local day: %w", err)
	}
	window, _, err := s.pack.LocalDayBounds(day)
	if err != nil {
		return fmt.Errorf("paper batch local day window: %w", err)
	}
	key := jobs.Key{Job: PaperBatchJob, Scope: office, Window: window}
	lease, err := jobs.Claim(ctx, s.store, s.clock, key, now)
	if err != nil {
		return fmt.Errorf("claim %s for office %s: %w", PaperBatchJob, office, err)
	}
	if lease == nil {
		return nil
	}
	return lease.Run(ctx, func(ctx context.Context) error {
		if _, err := s.assembleOffice(ctx, lease, office, lease.Cutoff()); err != nil {
			return err
		}
		return s.allocateOffice(ctx, lease, office)
	})
}

func (s *Service) claimOnRequest(ctx context.Context, office string,
	now time.Time,
) (*jobs.Lease, error) {
	for attempt := range claimOnRequestAttempts {
		window := now.Add(time.Duration(attempt) * time.Microsecond)
		key := jobs.Key{Job: PaperBatchJob, Scope: office, Window: window}
		lease, err := jobs.Claim(ctx, s.store, s.clock, key, now)
		if err != nil {
			return nil, fmt.Errorf("claim %s for office %s: %w", PaperBatchJob, office, err)
		}
		if lease != nil {
			return lease, nil
		}
	}
	return nil, fmt.Errorf("claim %s for office %s: no free window", PaperBatchJob, office)
}

type batchableDocument struct {
	reference  string
	receipt    string
	obligation string
	stampDate  string
	revision   int
}

func (s *Service) assembleOffice(ctx context.Context, lease *jobs.Lease,
	office string, cutoff time.Time,
) ([]BatchView, error) {
	returnTypes, err := s.batchReturnTypes(ctx, office, cutoff)
	if err != nil {
		return nil, err
	}
	created := make([]BatchView, 0)
	for _, returnType := range returnTypes {
		views, err := s.assembleGroup(ctx, lease, office, returnType, cutoff)
		if err != nil {
			return nil, err
		}
		created = append(created, views...)
	}
	return created, nil
}

func (s *Service) batchReturnTypes(ctx context.Context, office string,
	cutoff time.Time,
) ([]string, error) {
	rows, err := s.store.Query(ctx,
		`SELECT DISTINCT d.return_type
		 FROM paper_document d
		 JOIN filing_receipt r ON r.reference = d.receipt
		 WHERE d.office = $1 AND d.state = $2 AND d.batch = ''
		   AND d.capture_mode IN ($3, $4) AND r.issued_at <= $5
		 ORDER BY d.return_type`,
		office, DocumentStateReceived, countrypack.CaptureModeSingle,
		countrypack.CaptureModeDouble, cutoff)
	if err != nil {
		return nil, fmt.Errorf("list paper batch return types for office %s: %w", office, err)
	}
	defer rows.Close()
	var types []string
	for rows.Next() {
		var returnType string
		if err := rows.Scan(&returnType); err != nil {
			return nil, fmt.Errorf("scan paper batch return type: %w", err)
		}
		types = append(types, returnType)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate paper batch return types: %w", err)
	}
	return types, nil
}

func (s *Service) assembleGroup(ctx context.Context, lease *jobs.Lease,
	office, returnType string, cutoff time.Time,
) ([]BatchView, error) {
	created := make([]BatchView, 0)
	err := s.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		documents, err := lockBatchableDocuments(ctx, tx, office, returnType, cutoff)
		if err != nil {
			return err
		}
		if err := lease.Advance(ctx, tx); err != nil {
			return err
		}
		views, err := s.createBatchChunks(ctx, tx, office, returnType, documents)
		if err != nil {
			return err
		}
		created = views
		return nil
	})
	if err != nil {
		return nil, err
	}
	return created, nil
}

func lockBatchableDocuments(ctx context.Context, tx pgx.Tx, office, returnType string,
	cutoff time.Time,
) ([]batchableDocument, error) {
	rows, err := tx.Query(ctx,
		`SELECT d.reference, d.receipt, d.obligation, d.stamp_date, d.revision
		 FROM paper_document d
		 JOIN filing_receipt r ON r.reference = d.receipt
		 WHERE d.office = $1 AND d.return_type = $2 AND d.state = $3
		   AND d.batch = '' AND d.capture_mode IN ($4, $5) AND r.issued_at <= $6
		 ORDER BY r.issued_at, d.stamp_date, d.reference
		 FOR UPDATE OF d`,
		office, returnType, DocumentStateReceived,
		countrypack.CaptureModeSingle, countrypack.CaptureModeDouble, cutoff)
	if err != nil {
		return nil, fmt.Errorf("lock batchable documents for office %s: %w", office, err)
	}
	defer rows.Close()
	var documents []batchableDocument
	for rows.Next() {
		var document batchableDocument
		if err := rows.Scan(&document.reference, &document.receipt, &document.obligation,
			&document.stampDate, &document.revision); err != nil {
			return nil, fmt.Errorf("scan batchable document: %w", err)
		}
		documents = append(documents, document)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate batchable documents: %w", err)
	}
	return documents, nil
}

func (s *Service) createBatchChunks(ctx context.Context, tx pgx.Tx, office, returnType string,
	documents []batchableDocument,
) ([]BatchView, error) {
	size := s.pack.Filing.Paper.MaxBatchSize
	views := make([]BatchView, 0, len(documents)/size+1)
	for start := 0; start < len(documents); start += size {
		end := min(start+size, len(documents))
		view, err := createBatchChunk(ctx, tx, office, returnType, documents[start:end])
		if err != nil {
			return nil, err
		}
		views = append(views, view)
	}
	return views, nil
}

func createBatchChunk(ctx context.Context, tx pgx.Tx, office, returnType string,
	chunk []batchableDocument,
) (BatchView, error) {
	reference := batchReferencePrefix + strings.ToLower(rand.Text())
	_, err := tx.Exec(ctx,
		`INSERT INTO paper_batch
		 (reference, office, return_type, state, system_count, revision)
		 VALUES ($1, $2, $3, $4, $5, 1)`,
		reference, office, returnType, BatchStateCreated, len(chunk))
	if err != nil {
		return BatchView{}, fmt.Errorf("insert paper batch %s: %w", reference, err)
	}
	refs := make([]string, len(chunk))
	for i, document := range chunk {
		refs[i] = document.reference
	}
	tag, err := tx.Exec(ctx,
		`UPDATE paper_document
		 SET state = $2, batch = $3, revision = revision + 1
		 WHERE reference = ANY($4) AND state = $1 AND batch = ''`,
		DocumentStateReceived, documentStateBatched, reference, refs)
	if err != nil {
		return BatchView{}, fmt.Errorf("assign documents to paper batch %s: %w", reference, err)
	}
	if tag.RowsAffected() != int64(len(refs)) {
		return BatchView{}, domain.NewConflict(domain.ReasonInvalidState,
			pointerBatch, "a document changed while it was being batched")
	}
	return batchViewFromDocuments(reference, office, returnType, chunk), nil
}

func batchViewFromDocuments(reference, office, returnType string,
	chunk []batchableDocument,
) BatchView {
	documents := make([]BatchDocumentView, len(chunk))
	for i, document := range chunk {
		documents[i] = BatchDocumentView{
			Reference:  document.reference,
			Receipt:    document.receipt,
			Obligation: document.obligation,
			StampDate:  document.stampDate,
			State:      documentStateBatched,
			Revision:   document.revision + 1,
		}
	}
	return BatchView{
		Reference:   reference,
		Office:      office,
		ReturnType:  returnType,
		State:       BatchStateCreated,
		SystemCount: len(chunk),
		Revision:    1,
		Documents:   documents,
	}
}

func loadBatchView(ctx context.Context, q paperDocumentQueryer, ref string,
	forUpdate bool,
) (BatchView, error) {
	query := `SELECT reference, office, return_type, state, system_count,
	                 sent_count, sent_by, received_count, received_by,
	                 allocated_to, revision
	          FROM paper_batch WHERE reference = $1`
	if forUpdate {
		query += ` FOR UPDATE`
	}
	var view BatchView
	err := q.QueryRow(ctx, query, ref).Scan(
		&view.Reference, &view.Office, &view.ReturnType, &view.State,
		&view.SystemCount, &view.SentCount, &view.SentBy,
		&view.ReceivedCount, &view.ReceivedBy,
		&view.AllocatedTo, &view.Revision)
	if errors.Is(err, pgx.ErrNoRows) {
		return BatchView{}, domain.ErrNotFound
	}
	if err != nil {
		return BatchView{}, fmt.Errorf("load paper batch %s: %w", ref, err)
	}
	documents, err := loadBatchDocuments(ctx, q, ref)
	if err != nil {
		return BatchView{}, err
	}
	view.Documents = documents
	return view, nil
}

func loadBatchDocuments(ctx context.Context, q paperDocumentQueryer,
	ref string,
) ([]BatchDocumentView, error) {
	rows, err := q.Query(ctx,
		`SELECT d.reference, d.receipt, d.obligation, d.stamp_date, d.state, d.revision
		 FROM paper_document d
		 JOIN filing_receipt r ON r.reference = d.receipt
		 WHERE d.batch = $1
		 ORDER BY r.issued_at, d.stamp_date, d.reference`, ref)
	if err != nil {
		return nil, fmt.Errorf("load paper batch documents %s: %w", ref, err)
	}
	defer rows.Close()
	documents := make([]BatchDocumentView, 0)
	for rows.Next() {
		var document BatchDocumentView
		if err := rows.Scan(&document.Reference, &document.Receipt,
			&document.Obligation, &document.StampDate, &document.State,
			&document.Revision); err != nil {
			return nil, fmt.Errorf("scan paper batch document %s: %w", ref, err)
		}
		documents = append(documents, document)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate paper batch documents %s: %w", ref, err)
	}
	return documents, nil
}
