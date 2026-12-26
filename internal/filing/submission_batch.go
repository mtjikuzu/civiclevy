package filing

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/jobs"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

// Bulk return submission states and reasons fixed by F4d.
const (
	SubmissionBatchJob = "filing_submission_batch"

	SubmissionBatchStatePending    = "pending"
	SubmissionBatchStateProcessing = "processing"
	SubmissionBatchStateCompleted  = "completed"

	SubmissionBatchItemPending  = "pending"
	SubmissionBatchItemAccepted = "accepted"
	SubmissionBatchItemRefused  = "refused"

	reasonBatchEmpty    = "batch_empty"
	reasonBatchTooLarge = "batch_too_large"

	submissionBatchReferencePrefix = "submission-batch-"
	submissionBatchItemsPointer    = "/items"
	submissionBatchPageSize        = 100
	submissionBatchCompletePointer = "/complete"
	submissionBatchCompleteDetail  = "batch items are still being processed"
	submissionBatchRolePointer     = "/roles"
)

// SubmissionBatchInput is the body of POST /api/v1/return-submission-batches.
type SubmissionBatchInput struct {
	Items []SubmissionBatchItemInput `json:"items"`
}

// SubmissionBatchItemInput is one client return payload carried by a batch.
type SubmissionBatchItemInput struct {
	TIN                  string                     `json:"tin"`
	ReturnType           string                     `json:"return_type"`
	PeriodStart          string                     `json:"period_start"`
	Fields               map[string]json.RawMessage `json:"fields"`
	AcknowledgedWarnings []string                   `json:"acknowledged_warnings,omitempty"`
}

// SubmissionBatchView is the served shape of one bulk submission batch.
type SubmissionBatchView struct {
	Reference     string `json:"reference"`
	State         string `json:"state"`
	TotalCount    int    `json:"total_count"`
	AcceptedCount int    `json:"accepted_count"`
	RefusedCount  int    `json:"refused_count"`
	Revision      int    `json:"revision"`
	StatusLink    string `json:"status_link"`
}

// SubmissionBatchItemView is the served shape of one bulk submission batch
// item and its outcome.
type SubmissionBatchItemView struct {
	Position         int              `json:"position"`
	TIN              string           `json:"tin"`
	ReturnType       string           `json:"return_type"`
	PeriodStart      string           `json:"period_start"`
	Outcome          string           `json:"outcome"`
	Reason           string           `json:"reason,omitempty"`
	Issues           []api.FieldError `json:"issues,omitempty"`
	ResultingReturn  string           `json:"resulting_return,omitempty"`
	ResultingVersion int              `json:"resulting_version,omitempty"`
	ResultingReceipt string           `json:"resulting_receipt,omitempty"`
}

// SubmissionBatchService accepts agent batches and runs the claimed job that
// processes each item through the single-return submission path.
type SubmissionBatchService struct {
	store   *store.Store
	pack    *countrypack.Pack
	clock   clock.Clock
	returns *ReturnService
	// afterItem is an internal test hook run after one item commits.
	afterItem func(context.Context, string, int) error
}

// NewSubmissionBatchService builds a batch service over a Filing store. The
// return service options configure the shared submission path the job uses.
func NewSubmissionBatchService(st *store.Store, pack *countrypack.Pack, c clock.Clock,
	opts ...ReturnServiceOption,
) *SubmissionBatchService {
	if c == nil {
		c = clock.RealClock{}
	}
	return &SubmissionBatchService{
		store: st, pack: pack, clock: c,
		returns: NewReturnService(st, pack, c, opts...),
	}
}

func (b *SubmissionBatchService) requireAvailable() error {
	if b == nil || b.store == nil || b.pack == nil || b.returns == nil {
		return errors.New("filing submission batch service unavailable")
	}
	return nil
}

type submissionBatchRecord struct {
	reference     string
	submitter     string
	state         string
	totalCount    int
	acceptedCount int
	refusedCount  int
	revision      int
	createdAt     time.Time
	completedAt   *time.Time
}

func (r submissionBatchRecord) view() SubmissionBatchView {
	return SubmissionBatchView{
		Reference:     r.reference,
		State:         r.state,
		TotalCount:    r.totalCount,
		AcceptedCount: r.acceptedCount,
		RefusedCount:  r.refusedCount,
		Revision:      r.revision,
		StatusLink:    submissionBatchLocation(r.reference),
	}
}

type submissionBatchItemRecord struct {
	batch                string
	position             int
	clientTIN            string
	returnType           string
	periodStart          string
	content              json.RawMessage
	acknowledgedWarnings []string
	idempotencyKey       string
	outcome              string
}

type submissionBatchItemRefusal struct {
	reason string
	issues []api.FieldError
}

func submissionBatchLocation(reference string) string {
	return ReturnSubmissionBatchesPath + "/" + reference
}

func submissionBatchItemKey(reference string, position int) string {
	return fmt.Sprintf("submission-batch:%s:item:%d", reference, position)
}

func submissionBatchItemPointer(position int) string {
	return fmt.Sprintf("%s/%d", submissionBatchItemsPointer, position)
}

func batchSubmitterActor(submitter string) auth.Principal {
	return auth.Principal{
		ID:    domain.PrincipalID(submitter),
		Roles: []auth.Role{auth.RoleApplicant},
	}
}

// SubmitBatch validates the batch-level shape, stores the immutable item
// payloads with their derived idempotency keys and returns the pending batch.
func (b *SubmissionBatchService) SubmitBatch(ctx context.Context, actor auth.Principal,
	input SubmissionBatchInput,
) (SubmissionBatchView, error) {
	if err := b.requireAvailable(); err != nil {
		return SubmissionBatchView{}, err
	}
	if !applicantPrincipal(actor) {
		return SubmissionBatchView{}, domain.NewForbidden(domain.ReasonRoleMissing,
			submissionBatchRolePointer, "caller lacks a role that may submit return batches")
	}
	if err := b.validateBatchInput(input); err != nil {
		return SubmissionBatchView{}, err
	}
	now := b.clock.Now().UTC()
	var view SubmissionBatchView
	err := b.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		reference := submissionBatchReferencePrefix + strings.ToLower(rand.Text())
		if _, err := tx.Exec(ctx,
			`INSERT INTO submission_batch
			 (reference, submitter, state, total_count, created_at)
			 VALUES ($1, $2, $3, $4, $5)`,
			reference, actor.ID.String(), SubmissionBatchStatePending,
			len(input.Items), now); err != nil {
			return fmt.Errorf("insert submission batch %s: %w", reference, err)
		}
		for position, item := range input.Items {
			if err := insertSubmissionBatchItem(ctx, tx, reference, position, item); err != nil {
				return err
			}
		}
		view = SubmissionBatchView{
			Reference: reference, State: SubmissionBatchStatePending,
			TotalCount: len(input.Items), Revision: 1,
			StatusLink: submissionBatchLocation(reference),
		}
		return nil
	})
	if err != nil {
		return SubmissionBatchView{}, err
	}
	return view, nil
}

func (b *SubmissionBatchService) validateBatchInput(input SubmissionBatchInput) error {
	if len(input.Items) == 0 {
		return &ReturnValidationError{Issues: []api.FieldError{{
			Pointer: submissionBatchItemsPointer, Reason: reasonBatchEmpty,
			Detail: "the batch must contain at least one item",
		}}}
	}
	limit := b.pack.Filing.Bulk.MaxItems
	if len(input.Items) > limit {
		return &ReturnValidationError{Issues: []api.FieldError{{
			Pointer: submissionBatchItemsPointer, Reason: reasonBatchTooLarge,
			Detail: "the batch exceeds the pack item limit",
		}}}
	}
	return nil
}

func insertSubmissionBatchItem(ctx context.Context, tx pgx.Tx, reference string,
	position int, item SubmissionBatchItemInput,
) error {
	fields := item.Fields
	if fields == nil {
		fields = map[string]json.RawMessage{}
	}
	content, err := json.Marshal(ReturnDraftContent{Fields: fields})
	if err != nil {
		return fmt.Errorf("encode batch item %s/%d content: %w", reference, position, err)
	}
	acknowledged := item.AcknowledgedWarnings
	if acknowledged == nil {
		acknowledged = []string{}
	}
	acknowledgedJSON, err := json.Marshal(acknowledged)
	if err != nil {
		return fmt.Errorf("encode batch item %s/%d warnings: %w", reference, position, err)
	}
	_, err = tx.Exec(ctx,
		`INSERT INTO submission_batch_item
		 (batch, position, client_tin, return_type, period_start, content,
		  acknowledged_warnings, idempotency_key)
		 VALUES ($1, $2, $3, $4, $5, $6, $7, $8)`,
		reference, position, item.TIN, item.ReturnType, item.PeriodStart,
		content, acknowledgedJSON, submissionBatchItemKey(reference, position))
	if err != nil {
		return fmt.Errorf("insert submission batch item %s/%d: %w", reference, position, err)
	}
	return nil
}

// GetBatch returns one batch's state, counts and status link to its submitter.
func (b *SubmissionBatchService) GetBatch(ctx context.Context, actor auth.Principal,
	reference string,
) (SubmissionBatchView, error) {
	if err := b.requireAvailable(); err != nil {
		return SubmissionBatchView{}, err
	}
	if !applicantPrincipal(actor) {
		return SubmissionBatchView{}, domain.NewForbidden(domain.ReasonRoleMissing,
			submissionBatchRolePointer, "caller lacks a role that may read return batches")
	}
	record, found, err := loadSubmissionBatch(ctx, b.store, reference)
	if err != nil {
		return SubmissionBatchView{}, err
	}
	if !found || record.submitter != actor.ID.String() {
		return SubmissionBatchView{}, domain.ErrNotFound
	}
	return record.view(), nil
}

// ListItems returns one batch's items in position order to its submitter.
// When a complete result is required, any pending item answers a conflict.
func (b *SubmissionBatchService) ListItems(ctx context.Context, actor auth.Principal,
	reference string, completeRequired bool,
) ([]SubmissionBatchItemView, error) {
	if err := b.requireAvailable(); err != nil {
		return nil, err
	}
	if !applicantPrincipal(actor) {
		return nil, domain.NewForbidden(domain.ReasonRoleMissing,
			submissionBatchRolePointer, "caller lacks a role that may read return batches")
	}
	record, found, err := loadSubmissionBatch(ctx, b.store, reference)
	if err != nil {
		return nil, err
	}
	if !found || record.submitter != actor.ID.String() {
		return nil, domain.ErrNotFound
	}
	if completeRequired {
		pending, err := hasPendingSubmissionBatchItem(ctx, b.store, reference)
		if err != nil {
			return nil, err
		}
		if pending {
			return nil, domain.NewConflict(domain.ReasonBatchNotComplete,
				submissionBatchItemsPointer, submissionBatchCompleteDetail)
		}
	}
	return loadSubmissionBatchItems(ctx, b.store, reference)
}

func hasPendingSubmissionBatchItem(ctx context.Context, q interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}, reference string,
) (bool, error) {
	var pending bool
	err := q.QueryRow(ctx,
		`SELECT EXISTS (SELECT 1 FROM submission_batch_item
		 WHERE batch = $1 AND outcome = $2)`,
		reference, SubmissionBatchItemPending).Scan(&pending)
	if err != nil {
		return false, fmt.Errorf("check pending submission batch items %s: %w", reference, err)
	}
	return pending, nil
}

func loadSubmissionBatchItems(ctx context.Context, q interface {
	Query(context.Context, string, ...any) (pgx.Rows, error)
}, reference string,
) ([]SubmissionBatchItemView, error) {
	rows, err := q.Query(ctx,
		`SELECT position, client_tin, return_type, period_start, outcome, reason,
		        issues, resulting_return, resulting_version, resulting_receipt
		 FROM submission_batch_item WHERE batch = $1 ORDER BY position`, reference)
	if err != nil {
		return nil, fmt.Errorf("list submission batch items %s: %w", reference, err)
	}
	defer rows.Close()
	items := make([]SubmissionBatchItemView, 0)
	for rows.Next() {
		var item SubmissionBatchItemView
		var rawIssues []byte
		if err := rows.Scan(&item.Position, &item.TIN, &item.ReturnType,
			&item.PeriodStart, &item.Outcome, &item.Reason, &rawIssues,
			&item.ResultingReturn, &item.ResultingVersion,
			&item.ResultingReceipt); err != nil {
			return nil, fmt.Errorf("scan submission batch item %s: %w", reference, err)
		}
		issues, err := decodeSubmissionBatchItemIssues(rawIssues)
		if err != nil {
			return nil, fmt.Errorf("decode submission batch item %s/position %d issues: %w",
				reference, item.Position, err)
		}
		item.Issues = issues
		items = append(items, item)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate submission batch items %s: %w", reference, err)
	}
	return items, nil
}

func decodeSubmissionBatchItemIssues(raw []byte) ([]api.FieldError, error) {
	if len(raw) == 0 {
		return []api.FieldError{}, nil
	}
	var issues []api.FieldError
	if err := json.Unmarshal(raw, &issues); err != nil {
		return nil, err
	}
	if issues == nil {
		issues = []api.FieldError{}
	}
	return issues, nil
}

func loadSubmissionBatch(ctx context.Context, q interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}, reference string,
) (submissionBatchRecord, bool, error) {
	var record submissionBatchRecord
	err := q.QueryRow(ctx,
		`SELECT reference, submitter, state, total_count, accepted_count,
		        refused_count, revision, created_at, completed_at
		 FROM submission_batch WHERE reference = $1`, reference).
		Scan(&record.reference, &record.submitter, &record.state, &record.totalCount,
			&record.acceptedCount, &record.refusedCount, &record.revision,
			&record.createdAt, &record.completedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return submissionBatchRecord{}, false, nil
	}
	if err != nil {
		return submissionBatchRecord{}, false, fmt.Errorf("load submission batch %s: %w", reference, err)
	}
	record.createdAt = record.createdAt.UTC()
	return record, true, nil
}

// RunBatch claims and processes one batch's pending items in position order.
func (b *SubmissionBatchService) RunBatch(ctx context.Context, reference string) error {
	if err := b.requireAvailable(); err != nil {
		return err
	}
	record, found, err := loadSubmissionBatch(ctx, b.store, reference)
	if err != nil {
		return err
	}
	if !found {
		return domain.ErrNotFound
	}
	if record.state == SubmissionBatchStateCompleted && record.completedAt != nil {
		return nil
	}
	now := b.clock.Now().UTC()
	key := jobs.Key{Job: SubmissionBatchJob, Scope: reference, Window: record.createdAt}
	lease, err := jobs.Claim(ctx, b.store, b.clock, key, now)
	if err != nil {
		return fmt.Errorf("claim %s: %w", SubmissionBatchJob, err)
	}
	if lease == nil {
		return nil
	}
	return lease.Run(ctx, func(ctx context.Context) error {
		return b.processBatch(ctx, lease, reference)
	})
}

// RunPending claims and processes every pending or interrupted batch once.
func (b *SubmissionBatchService) RunPending(ctx context.Context) error {
	if err := b.requireAvailable(); err != nil {
		return err
	}
	after := ""
	var errs []error
	for {
		references, err := b.pendingBatchReferences(ctx, after)
		if err != nil {
			return err
		}
		if len(references) == 0 {
			break
		}
		for _, reference := range references {
			if err := ctx.Err(); err != nil {
				return errors.Join(append(errs, err)...)
			}
			if err := b.RunBatch(ctx, reference); err != nil {
				errs = append(errs, err)
			}
			after = reference
		}
	}
	return errors.Join(errs...)
}

func (b *SubmissionBatchService) pendingBatchReferences(ctx context.Context,
	after string,
) ([]string, error) {
	rows, err := b.store.Query(ctx,
		`SELECT reference FROM submission_batch
		 WHERE state IN ($2, $3) AND reference > $1
		 ORDER BY reference LIMIT $4`,
		after, SubmissionBatchStatePending, SubmissionBatchStateProcessing,
		submissionBatchPageSize)
	if err != nil {
		return nil, fmt.Errorf("list pending submission batches: %w", err)
	}
	defer rows.Close()
	references := make([]string, 0)
	for rows.Next() {
		var reference string
		if err := rows.Scan(&reference); err != nil {
			return nil, fmt.Errorf("scan pending submission batch: %w", err)
		}
		references = append(references, reference)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate pending submission batches: %w", err)
	}
	return references, nil
}

func (b *SubmissionBatchService) processBatch(ctx context.Context, lease *jobs.Lease,
	reference string,
) error {
	afterPosition := -1
	for {
		positions, err := b.pendingItemPositions(ctx, reference, afterPosition)
		if err != nil {
			return err
		}
		if len(positions) == 0 {
			return nil
		}
		afterPosition, err = b.processBatchPage(ctx, lease, reference, positions)
		if err != nil {
			return err
		}
	}
}

func (b *SubmissionBatchService) processBatchPage(ctx context.Context, lease *jobs.Lease,
	reference string, positions []int,
) (int, error) {
	for _, position := range positions {
		if err := b.processBatchPosition(ctx, lease, reference, position); err != nil {
			return 0, err
		}
	}
	return positions[len(positions)-1], nil
}

func (b *SubmissionBatchService) processBatchPosition(ctx context.Context, lease *jobs.Lease,
	reference string, position int,
) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	processed, err := b.processBatchItem(ctx, lease, reference, position)
	if err != nil {
		return err
	}
	if !processed || b.afterItem == nil {
		return nil
	}
	return b.afterItem(ctx, reference, position)
}

func (b *SubmissionBatchService) pendingItemPositions(ctx context.Context, reference string,
	afterPosition int,
) ([]int, error) {
	rows, err := b.store.Query(ctx,
		`SELECT position FROM submission_batch_item
		 WHERE batch = $1 AND outcome = $2 AND position > $3
		 ORDER BY position LIMIT $4`,
		reference, SubmissionBatchItemPending, afterPosition, submissionBatchPageSize)
	if err != nil {
		return nil, fmt.Errorf("list pending submission batch items: %w", err)
	}
	defer rows.Close()
	positions := make([]int, 0)
	for rows.Next() {
		var position int
		if err := rows.Scan(&position); err != nil {
			return nil, fmt.Errorf("scan pending submission batch item: %w", err)
		}
		positions = append(positions, position)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate pending submission batch items: %w", err)
	}
	return positions, nil
}

func (b *SubmissionBatchService) processBatchItem(ctx context.Context, lease *jobs.Lease,
	reference string, position int,
) (bool, error) {
	accepted, processed, err := b.commitBatchItem(ctx, lease, reference, position)
	if err != nil {
		return false, err
	}
	if accepted != nil && b.returns.assessment != nil {
		b.returns.assessment.AfterSubmission(ctx, accepted.Return, accepted.Version)
	}
	return processed, nil
}

func (b *SubmissionBatchService) commitBatchItem(ctx context.Context, lease *jobs.Lease,
	reference string, position int,
) (*ReturnVersionView, bool, error) {
	var accepted *ReturnVersionView
	processed := false
	err := b.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		batch, found, err := lockSubmissionBatch(ctx, tx, reference)
		if err != nil {
			return err
		}
		if !found || batch.createdAt.After(lease.Cutoff()) {
			return nil
		}
		accepted, processed, err = b.processLockedBatchItem(ctx, tx, lease, batch, position)
		return err
	})
	if err != nil {
		return nil, false, err
	}
	return accepted, processed, nil
}

func (b *SubmissionBatchService) processLockedBatchItem(ctx context.Context, tx pgx.Tx,
	lease *jobs.Lease, batch submissionBatchRecord, position int,
) (*ReturnVersionView, bool, error) {
	item, found, err := lockSubmissionBatchItem(ctx, tx, batch.reference, position)
	if err != nil {
		return nil, false, err
	}
	if !found || item.outcome != SubmissionBatchItemPending {
		return nil, false, nil
	}
	result, refusal, err := b.submitBatchItemInTx(ctx, tx, batch, item)
	if err != nil {
		return nil, false, err
	}
	if err := recordSubmissionBatchItemOutcome(ctx, tx, batch.reference, position,
		result, refusal, b.clock.Now().UTC()); err != nil {
		return nil, false, err
	}
	if err := lease.Advance(ctx, tx); err != nil {
		return nil, false, err
	}
	return result, true, nil
}

func recordSubmissionBatchItemOutcome(ctx context.Context, tx pgx.Tx, reference string,
	position int, result *ReturnVersionView, refusal *submissionBatchItemRefusal,
	now time.Time,
) error {
	if refusal != nil {
		if err := recordSubmissionBatchItemRefusal(ctx, tx, reference, position, refusal); err != nil {
			return err
		}
		return bumpSubmissionBatchCounts(ctx, tx, reference, 0, 1, now)
	}
	if err := recordSubmissionBatchItemAcceptance(ctx, tx, reference, position, *result); err != nil {
		return err
	}
	return bumpSubmissionBatchCounts(ctx, tx, reference, 1, 0, now)
}

func lockSubmissionBatch(ctx context.Context, tx pgx.Tx,
	reference string,
) (submissionBatchRecord, bool, error) {
	var record submissionBatchRecord
	err := tx.QueryRow(ctx,
		`SELECT reference, submitter, state, total_count, accepted_count,
		        refused_count, revision, created_at, completed_at
		 FROM submission_batch WHERE reference = $1 FOR UPDATE`, reference).
		Scan(&record.reference, &record.submitter, &record.state, &record.totalCount,
			&record.acceptedCount, &record.refusedCount, &record.revision,
			&record.createdAt, &record.completedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return submissionBatchRecord{}, false, nil
	}
	if err != nil {
		return submissionBatchRecord{}, false, fmt.Errorf("lock submission batch %s: %w", reference, err)
	}
	record.createdAt = record.createdAt.UTC()
	return record, true, nil
}

func lockSubmissionBatchItem(ctx context.Context, tx pgx.Tx, reference string,
	position int,
) (submissionBatchItemRecord, bool, error) {
	var item submissionBatchItemRecord
	var acknowledged json.RawMessage
	err := tx.QueryRow(ctx,
		`SELECT batch, position, client_tin, return_type, period_start, content,
		        acknowledged_warnings, idempotency_key, outcome
		 FROM submission_batch_item
		 WHERE batch = $1 AND position = $2 FOR UPDATE`, reference, position).
		Scan(&item.batch, &item.position, &item.clientTIN, &item.returnType,
			&item.periodStart, &item.content, &acknowledged,
			&item.idempotencyKey, &item.outcome)
	if errors.Is(err, pgx.ErrNoRows) {
		return submissionBatchItemRecord{}, false, nil
	}
	if err != nil {
		return submissionBatchItemRecord{}, false,
			fmt.Errorf("lock submission batch item %s/%d: %w", reference, position, err)
	}
	if err := json.Unmarshal(acknowledged, &item.acknowledgedWarnings); err != nil {
		return submissionBatchItemRecord{}, false,
			fmt.Errorf("decode batch item %s/%d warnings: %w", reference, position, err)
	}
	if item.idempotencyKey != submissionBatchItemKey(reference, position) {
		return submissionBatchItemRecord{}, false,
			fmt.Errorf("submission batch item %s/%d has unexpected idempotency key", reference, position)
	}
	return item, true, nil
}

func (b *SubmissionBatchService) submitBatchItemInTx(ctx context.Context, tx pgx.Tx,
	batch submissionBatchRecord, item submissionBatchItemRecord,
) (*ReturnVersionView, *submissionBatchItemRefusal, error) {
	if refusal := validateSubmissionBatchItemFields(item); refusal != nil {
		return nil, refusal, nil
	}
	obligationRef, found, err := findSubmissionBatchObligation(ctx, tx,
		item.clientTIN, item.returnType, item.periodStart)
	if err != nil {
		return nil, nil, err
	}
	if !found {
		return nil, &submissionBatchItemRefusal{reason: "not_found"}, nil
	}
	content, err := decodeReturnDraftContent(item.content)
	if err != nil {
		return nil, nil, fmt.Errorf("decode submission batch item %s/%d: %w",
			item.batch, item.position, err)
	}
	nested, err := tx.Begin(ctx)
	if err != nil {
		return nil, nil, fmt.Errorf("begin submission batch item savepoint: %w", err)
	}
	view, err := b.submitItemInTx(ctx, nested, batch, item, obligationRef, content)
	if err != nil {
		_ = nested.Rollback(ctx)
		if refusal, ok := classifySubmissionBatchRefusal(err, item.position); ok {
			return nil, refusal, nil
		}
		return nil, nil, err
	}
	if err := nested.Commit(ctx); err != nil {
		return nil, nil, fmt.Errorf("commit submission batch item savepoint: %w", err)
	}
	return &view, nil, nil
}

func (b *SubmissionBatchService) submitItemInTx(ctx context.Context, tx pgx.Tx,
	batch submissionBatchRecord, item submissionBatchItemRecord, obligationRef string,
	content ReturnDraftContent,
) (ReturnVersionView, error) {
	actor := batchSubmitterActor(batch.submitter)
	opened, err := b.returns.openInTx(ctx, tx, actor, obligationRef)
	if err != nil {
		return ReturnVersionView{}, err
	}
	if _, err := b.returns.saveDraftInTx(ctx, tx, actor, opened.Reference, saveDraftInput{
		revision: opened.Revision, fields: content.Fields,
	}); err != nil {
		return ReturnVersionView{}, err
	}
	now := b.clock.Now().UTC()
	day, err := b.pack.LocalDay(now)
	if err != nil {
		return ReturnVersionView{}, fmt.Errorf("submission batch local day: %w", err)
	}
	return b.returns.submitInTx(ctx, tx, actor, returnSubmissionCommand{
		ref: opened.Reference, channel: ReturnChannelBulk,
		input: ReturnSubmissionInput{AcknowledgedWarnings: item.acknowledgedWarnings},
		now:   now, day: day,
	})
}

func validateSubmissionBatchItemFields(item submissionBatchItemRecord) *submissionBatchItemRefusal {
	issues := make([]api.FieldError, 0, 3)
	base := submissionBatchItemPointer(item.position)
	if strings.TrimSpace(item.clientTIN) == "" {
		issues = append(issues, api.FieldError{
			Pointer: base + "/tin", Reason: reasonFieldRequired, Detail: "tin is required",
		})
	}
	if strings.TrimSpace(item.returnType) == "" {
		issues = append(issues, api.FieldError{
			Pointer: base + "/return_type", Reason: reasonFieldRequired,
			Detail: "return_type is required",
		})
	}
	switch {
	case strings.TrimSpace(item.periodStart) == "":
		issues = append(issues, api.FieldError{
			Pointer: base + "/period_start", Reason: reasonFieldRequired,
			Detail: "period_start is required",
		})
	default:
		if _, err := time.Parse(time.DateOnly, item.periodStart); err != nil {
			issues = append(issues, api.FieldError{
				Pointer: base + "/period_start", Reason: reasonFieldWrongType,
				Detail: "period_start must be a date",
			})
		}
	}
	if len(issues) == 0 {
		return nil
	}
	return &submissionBatchItemRefusal{reason: issues[0].Reason, issues: issues}
}

func findSubmissionBatchObligation(ctx context.Context, tx pgx.Tx,
	tin, returnType, periodStart string,
) (string, bool, error) {
	var reference string
	err := tx.QueryRow(ctx,
		`SELECT o.reference
		 FROM obligation o
		 JOIN registration_view rv
		   ON rv.registration_reference = o.registration_reference
		 WHERE rv.tin = $1 AND o.return_type = $2 AND o.period_start = $3
		 ORDER BY o.reference LIMIT 1`,
		tin, returnType, periodStart).Scan(&reference)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", false, nil
	}
	if err != nil {
		return "", false, fmt.Errorf("find obligation for batch item: %w", err)
	}
	return reference, true, nil
}

func classifySubmissionBatchRefusal(err error, position int) (*submissionBatchItemRefusal, bool) {
	var validation *ReturnValidationError
	if errors.As(err, &validation) {
		issues := prefixSubmissionBatchIssues(validation.Issues, position)
		reason := "invalid"
		if len(issues) > 0 && issues[0].Reason != "" {
			reason = issues[0].Reason
		}
		return &submissionBatchItemRefusal{reason: reason, issues: issues}, true
	}
	var conflict domain.ConflictError
	if errors.As(err, &conflict) {
		info := conflict.Conflict()
		if info.Reason != "" {
			return &submissionBatchItemRefusal{
				reason: string(info.Reason),
				issues: []api.FieldError{{
					Pointer: info.Pointer, Reason: string(info.Reason), Detail: info.Detail,
				}},
			}, true
		}
	}
	var domainErr *domain.Error
	if errors.As(err, &domainErr) {
		return &submissionBatchItemRefusal{reason: string(domainErr.Reason())}, true
	}
	return nil, false
}

func prefixSubmissionBatchIssues(issues []api.FieldError, position int) []api.FieldError {
	if len(issues) == 0 {
		return []api.FieldError{}
	}
	prefix := submissionBatchItemPointer(position)
	out := make([]api.FieldError, len(issues))
	for i, issue := range issues {
		pointer := issue.Pointer
		switch {
		case pointer == "" || pointer == "/":
			pointer = prefix
		case strings.HasPrefix(pointer, "/"):
			pointer = prefix + pointer
		default:
			pointer = prefix + "/" + pointer
		}
		out[i] = api.FieldError{Pointer: pointer, Reason: issue.Reason, Detail: issue.Detail}
	}
	return out
}

func recordSubmissionBatchItemAcceptance(ctx context.Context, tx pgx.Tx,
	reference string, position int, view ReturnVersionView,
) error {
	receipt := ""
	if view.Receipt != nil {
		receipt = view.Receipt.Reference
	}
	tag, err := tx.Exec(ctx,
		`UPDATE submission_batch_item
		 SET outcome = $3, reason = '', issues = '[]'::jsonb,
		     resulting_return = $4, resulting_version = $5, resulting_receipt = $6
		 WHERE batch = $1 AND position = $2 AND outcome = $7`,
		reference, position, SubmissionBatchItemAccepted, view.Return,
		view.Version, receipt, SubmissionBatchItemPending)
	if err != nil {
		return fmt.Errorf("record accepted submission batch item %s/%d: %w", reference, position, err)
	}
	if tag.RowsAffected() != 1 {
		return fmt.Errorf("record accepted submission batch item %s/%d: item changed", reference, position)
	}
	return nil
}

func recordSubmissionBatchItemRefusal(ctx context.Context, tx pgx.Tx,
	reference string, position int, refusal *submissionBatchItemRefusal,
) error {
	issues := refusal.issues
	if issues == nil {
		issues = []api.FieldError{}
	}
	encodedIssues, err := json.Marshal(issues)
	if err != nil {
		return fmt.Errorf("encode submission batch item %s/%d issues: %w", reference, position, err)
	}
	tag, err := tx.Exec(ctx,
		`UPDATE submission_batch_item
		 SET outcome = $3, reason = $4, issues = $5,
		     resulting_return = '', resulting_version = 0, resulting_receipt = ''
		 WHERE batch = $1 AND position = $2 AND outcome = $6`,
		reference, position, SubmissionBatchItemRefused, refusal.reason,
		encodedIssues, SubmissionBatchItemPending)
	if err != nil {
		return fmt.Errorf("record refused submission batch item %s/%d: %w", reference, position, err)
	}
	if tag.RowsAffected() != 1 {
		return fmt.Errorf("record refused submission batch item %s/%d: item changed", reference, position)
	}
	return nil
}

func bumpSubmissionBatchCounts(ctx context.Context, tx pgx.Tx,
	reference string, accepted, refused int, now time.Time,
) error {
	tag, err := tx.Exec(ctx,
		`UPDATE submission_batch SET
		   accepted_count = accepted_count + $2,
		   refused_count = refused_count + $3,
		   state = CASE
		     WHEN accepted_count + refused_count + $2 + $3 >= total_count
		     THEN $4 ELSE $5 END,
		   completed_at = CASE
		     WHEN accepted_count + refused_count + $2 + $3 >= total_count
		     THEN $6 ELSE completed_at END,
		   revision = revision + 1
		 WHERE reference = $1`,
		reference, accepted, refused, SubmissionBatchStateCompleted,
		SubmissionBatchStateProcessing, now)
	if err != nil {
		return fmt.Errorf("update submission batch %s counts: %w", reference, err)
	}
	if tag.RowsAffected() != 1 {
		return fmt.Errorf("update submission batch %s counts: missing batch", reference)
	}
	return nil
}
