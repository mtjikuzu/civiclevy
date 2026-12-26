package paper

import (
	"context"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/jobs"
)

const (
	pointerAllocatedTo = "/allocated_to"
	pointerReason      = "/reason"

	allocationReasonRequired = "reason_required"
	allocationReasonTooLong  = "too_long"
	allocationReasonMax      = 500

	allocationLockNamespace = "filing_paper_allocation"
)

// AllocationRejectionInput is the body of
// POST /api/v1/paper-batches/{batch}/allocation-rejections.
type AllocationRejectionInput struct {
	Reason string `json:"reason"`
}

// RejectAllocation records that the allocated capture officer rejects a
// batch, moves it to pending_reallocation and writes the officer's permanent
// exclusion from that batch.
func (s *Service) RejectAllocation(ctx context.Context, actor auth.Principal,
	ref string, in AllocationRejectionInput,
) (BatchView, error) {
	if err := s.requireAvailable(); err != nil {
		return BatchView{}, err
	}
	if err := requireCaptureOfficer(actor); err != nil {
		return BatchView{}, err
	}
	if err := requireOfficeAssigned(actor); err != nil {
		return BatchView{}, err
	}
	reason, err := validateAllocationRejection(in.Reason)
	if err != nil {
		return BatchView{}, err
	}
	var out BatchView
	err = s.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		view, err := rejectAllocationInTx(ctx, tx, actor, ref, reason)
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

func requireCaptureOfficer(actor auth.Principal) error {
	if actor.ID == "" || !actor.HasRole(auth.Role(RoleCaptureOfficer)) {
		return domain.NewForbidden(domain.ReasonRoleMissing, pointerRoles,
			"caller lacks the capture_officer role")
	}
	return nil
}

func validateAllocationRejection(reason string) (string, error) {
	trimmed := strings.TrimSpace(reason)
	if trimmed == "" {
		return "", &ValidationError{Issues: []api.FieldError{{
			Pointer: pointerReason, Reason: allocationReasonRequired,
			Detail: "a reason is required to reject a paper batch allocation",
		}}}
	}
	if len(trimmed) > allocationReasonMax {
		return "", &ValidationError{Issues: []api.FieldError{{
			Pointer: pointerReason, Reason: allocationReasonTooLong,
			Detail: "reason must be at most 500 characters",
		}}}
	}
	return trimmed, nil
}

func rejectAllocationInTx(ctx context.Context, tx pgx.Tx, actor auth.Principal,
	ref, reason string,
) (BatchView, error) {
	view, err := loadBatchView(ctx, tx, ref, true)
	if err != nil {
		return BatchView{}, err
	}
	if string(actor.Office) != view.Office {
		return BatchView{}, batchOfficeScopeError()
	}
	if view.State != BatchStateAllocated {
		return BatchView{}, domain.NewConflict(domain.ReasonInvalidState,
			pointerBatchState, "only an allocated paper batch can be rejected")
	}
	officer := actor.ID.String()
	if view.AllocatedTo != officer {
		return BatchView{}, domain.NewConflict(domain.ReasonInvalidState,
			pointerAllocatedTo, "only the allocated capture officer may reject this paper batch")
	}
	if _, err := tx.Exec(ctx,
		`INSERT INTO paper_batch_exclusion (batch, officer, reason)
		 VALUES ($1, $2, $3)`,
		ref, officer, reason); err != nil {
		return BatchView{}, fmt.Errorf("record exclusion for paper batch %s: %w", ref, err)
	}
	tag, err := tx.Exec(ctx,
		`UPDATE paper_batch
		 SET state = $2, allocated_to = '', revision = revision + 1
		 WHERE reference = $1 AND state = $3 AND allocated_to = $4 AND revision = $5`,
		ref, BatchStatePendingReallocation, BatchStateAllocated, officer, view.Revision)
	if err != nil {
		return BatchView{}, fmt.Errorf("reject paper batch allocation %s: %w", ref, err)
	}
	if tag.RowsAffected() != 1 {
		return BatchView{}, domain.NewConflict(domain.ReasonInvalidState,
			pointerBatchState, "the paper batch changed while its allocation was being rejected")
	}
	view.State = BatchStatePendingReallocation
	view.AllocatedTo = ""
	view.Revision++
	return view, nil
}

type allocatableBatch struct {
	reference string
	state     string
	revision  int
}

// allocateOffice assigns every received or pending_reallocation batch in the
// office to the eligible capture officer with the fewest open documents. Ties
// go to the lower officer id, and an excluded officer is never chosen for that
// batch. Batches with no eligible officer keep their current state.
func (s *Service) allocateOffice(ctx context.Context, lease *jobs.Lease,
	office string,
) error {
	return s.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx,
			`SELECT pg_advisory_xact_lock(hashtext($1), hashtext($2))`,
			allocationLockNamespace, office); err != nil {
			return fmt.Errorf("lock paper batch allocation for office %s: %w", office, err)
		}
		batches, err := lockAllocatableBatches(ctx, tx, office)
		if err != nil {
			return err
		}
		if len(batches) == 0 {
			return nil
		}
		if err := lease.Advance(ctx, tx); err != nil {
			return err
		}
		for _, batch := range batches {
			if err := s.allocateBatch(ctx, tx, batch, office); err != nil {
				return err
			}
		}
		return nil
	})
}

func lockAllocatableBatches(ctx context.Context, tx pgx.Tx,
	office string,
) ([]allocatableBatch, error) {
	rows, err := tx.Query(ctx,
		`SELECT reference, state, revision
		 FROM paper_batch
		 WHERE office = $1 AND state IN ($2, $3)
		 ORDER BY reference
		 FOR UPDATE`,
		office, BatchStateReceived, BatchStatePendingReallocation)
	if err != nil {
		return nil, fmt.Errorf("lock allocatable paper batches for office %s: %w", office, err)
	}
	defer rows.Close()
	var batches []allocatableBatch
	for rows.Next() {
		var batch allocatableBatch
		if err := rows.Scan(&batch.reference, &batch.state, &batch.revision); err != nil {
			return nil, fmt.Errorf("scan allocatable paper batch: %w", err)
		}
		batches = append(batches, batch)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate allocatable paper batches: %w", err)
	}
	return batches, nil
}

func (s *Service) allocateBatch(ctx context.Context, tx pgx.Tx,
	batch allocatableBatch, office string,
) error {
	officer, found, err := s.chooseCaptureOfficer(ctx, tx, batch.reference, office)
	if err != nil {
		return err
	}
	if !found {
		return nil
	}
	tag, err := tx.Exec(ctx,
		`UPDATE paper_batch
		 SET state = $2, allocated_to = $3, revision = revision + 1
		 WHERE reference = $1 AND state = $4 AND revision = $5`,
		batch.reference, BatchStateAllocated, officer, batch.state, batch.revision)
	if err != nil {
		return fmt.Errorf("allocate paper batch %s: %w", batch.reference, err)
	}
	if tag.RowsAffected() != 1 {
		return domain.NewConflict(domain.ReasonInvalidState, pointerBatchState,
			"the paper batch changed while it was being allocated")
	}
	return nil
}

func (s *Service) chooseCaptureOfficer(ctx context.Context, tx pgx.Tx,
	batch, office string,
) (string, bool, error) {
	excluded, err := loadBatchExclusions(ctx, tx, batch)
	if err != nil {
		return "", false, err
	}
	loads, err := loadOfficerOpenDocuments(ctx, tx, office)
	if err != nil {
		return "", false, err
	}
	bestID := ""
	bestLoad := 0
	found := false
	seen := make(map[string]bool)
	for _, officer := range s.officers {
		id, ok := eligibleCaptureOfficer(officer, office)
		if !ok || excluded[id] || seen[id] {
			continue
		}
		seen[id] = true
		load := loads[id]
		if !found || load < bestLoad || (load == bestLoad && id < bestID) {
			bestID, bestLoad, found = id, load, true
		}
	}
	return bestID, found, nil
}

func eligibleCaptureOfficer(officer auth.Principal, office string) (string, bool) {
	if officer.ID == "" || !officer.HasRole(auth.Role(RoleCaptureOfficer)) {
		return "", false
	}
	if officer.Office == "" || string(officer.Office) != office ||
		!officer.OfficeScoped(officer.Office) {
		return "", false
	}
	return officer.ID.String(), true
}

func loadBatchExclusions(ctx context.Context, tx pgx.Tx,
	batch string,
) (map[string]bool, error) {
	rows, err := tx.Query(ctx,
		`SELECT officer FROM paper_batch_exclusion WHERE batch = $1`, batch)
	if err != nil {
		return nil, fmt.Errorf("load exclusions for paper batch %s: %w", batch, err)
	}
	defer rows.Close()
	excluded := make(map[string]bool)
	for rows.Next() {
		var officer string
		if err := rows.Scan(&officer); err != nil {
			return nil, fmt.Errorf("scan exclusion for paper batch %s: %w", batch, err)
		}
		excluded[officer] = true
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate exclusions for paper batch %s: %w", batch, err)
	}
	return excluded, nil
}

func loadOfficerOpenDocuments(ctx context.Context, tx pgx.Tx,
	office string,
) (map[string]int, error) {
	rows, err := tx.Query(ctx,
		`SELECT b.allocated_to, count(d.reference)
		 FROM paper_batch b
		 JOIN paper_document d ON d.batch = b.reference
		 WHERE b.office = $1 AND b.state = $2 AND b.allocated_to <> ''
		   AND d.state IN ($3, $4)
		 GROUP BY b.allocated_to`,
		office, BatchStateAllocated, documentStateBatched, DocumentStateInCapture)
	if err != nil {
		return nil, fmt.Errorf("load open paper documents for office %s: %w", office, err)
	}
	defer rows.Close()
	loads := make(map[string]int)
	for rows.Next() {
		var officer string
		var count int
		if err := rows.Scan(&officer, &count); err != nil {
			return nil, fmt.Errorf("scan open paper document count: %w", err)
		}
		loads[officer] = count
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate open paper document counts: %w", err)
	}
	return loads, nil
}
