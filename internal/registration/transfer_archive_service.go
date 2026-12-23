package registration

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

func physicalArchiveReceiptReference() string {
	return "archivereceipt-" + strings.ToLower(rand.Text())
}

// RecordArchiveReceipt records an optional physical archive barcode on an
// accepted transfer history. The pack controls whether paper tracking is
// enabled and the accepted barcode format. Recording the same barcode twice is
// idempotent: it returns the stored receipt and writes no extra history row.
func (s *Service) RecordArchiveReceipt(ctx context.Context, actor auth.Principal, requestID,
	reference string, req RecordArchiveReceiptRequest) (PhysicalArchiveReceipt, error) {
	if s.store == nil {
		return PhysicalArchiveReceipt{}, fmt.Errorf("record archive receipt: store unavailable")
	}
	now := s.clock.Now().UTC()
	var out PhysicalArchiveReceipt
	var outcomeErr error
	err := s.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		receipt, err := s.recordArchiveReceiptTx(ctx, tx, actor, requestID, reference, req, now)
		if err == nil {
			out = receipt
			return nil
		}
		return s.recordArchiveRefusal(ctx, tx, actor, requestID, err, &outcomeErr)
	})
	if err != nil {
		return PhysicalArchiveReceipt{}, err
	}
	if outcomeErr != nil {
		return PhysicalArchiveReceipt{}, outcomeErr
	}
	return out, nil
}

func (s *Service) recordArchiveRefusal(ctx context.Context, tx pgx.Tx, actor auth.Principal,
	requestID string, err error, outcomeErr *error) error {
	var ref refusal
	if !errors.As(err, &ref) {
		return err
	}
	if !ref.skipAudit {
		office := ref.office
		if office == "" {
			office = refusalOffice(actor)
		}
		if auditErr := s.recordActionFailed(ctx, tx, actor, actionFailedInput{office: office, requestID: requestID, purpose: purposeTransfer, target: ref.target, reason: refusalReason(ref.cause)}); auditErr != nil {
			return auditErr
		}
	}
	*outcomeErr = ref.cause
	return nil
}

func (s *Service) recordArchiveReceiptTx(ctx context.Context, tx pgx.Tx, actor auth.Principal,
	requestID, reference string, req RecordArchiveReceiptRequest, now time.Time) (PhysicalArchiveReceipt, error) {
	barcode, err := s.validateArchiveBarcode(actor, req)
	if err != nil {
		return PhysicalArchiveReceipt{}, err
	}
	c, err := s.loadArchiveTransferTx(ctx, tx, actor, reference)
	if err != nil {
		return PhysicalArchiveReceipt{}, err
	}
	if c.State != TransferStateAccepted {
		return PhysicalArchiveReceipt{}, refuse(transferTarget, c.FromOffice,
			validationError(issueList{{Pointer: pointerState, Reason: reasonArchiveState,
				Detail: "archive receipt requires an accepted transfer"}}))
	}
	existing, found, err := loadPhysicalArchiveReceipt(ctx, tx, c.Reference, barcode)
	if err != nil {
		return PhysicalArchiveReceipt{}, err
	}
	if found {
		return existing, nil
	}
	return s.storeArchiveReceiptTx(ctx, tx, actor, requestID, c, barcode, now)
}

func (s *Service) validateArchiveBarcode(actor auth.Principal,
	req RecordArchiveReceiptRequest) (string, error) {
	if actor.ID == "" {
		return "", refuse(transferTarget, "", domain.ErrForbidden)
	}
	if !s.pack.PhysicalArchiveEnabled() {
		return "", refuse(transferTarget, string(actor.Office), validationError(issueList{{
			Pointer: physicalArchivePointer, Reason: reasonPhysicalArchiveOff,
			Detail: "physical archive tracking is not enabled by the country pack",
		}}))
	}
	if req.Barcode == nil || strings.TrimSpace(*req.Barcode) == "" {
		return "", refuse(transferTarget, string(actor.Office), validationError(issueList{{
			Pointer: physicalArchivePointer, Reason: reasonMissing, Detail: "barcode is required",
		}}))
	}
	normalized, err := countrypack.NormalizeIdentifier(*req.Barcode)
	if err != nil || !s.pack.PhysicalArchive.Format.Matches(normalized) {
		return "", refuse(transferTarget, string(actor.Office), validationError(issueList{{
			Pointer: physicalArchivePointer, Reason: reasonInvalidFormat,
			Detail: "barcode does not match the configured physical archive format",
		}}))
	}
	return normalized, nil
}

func (s *Service) loadArchiveTransferTx(ctx context.Context, tx pgx.Tx, actor auth.Principal,
	reference string) (TransferCase, error) {
	c, found, err := loadTransferCase(ctx, tx, reference, true)
	if err != nil {
		return TransferCase{}, err
	}
	if !found {
		return TransferCase{}, refuse(transferTarget, refusalOffice(actor), domain.ErrNotFound)
	}
	if err := s.authorizeArchiveRecorder(actor, c); err != nil {
		return TransferCase{}, refuse(transferTarget, c.FromOffice, err)
	}
	return c, nil
}

func (s *Service) authorizeArchiveRecorder(actor auth.Principal, c TransferCase) error {
	if actor.ID == "" || !actor.HasRole(auth.RoleSupervisor) || !s.validStaffOffice(actor) {
		return domain.ErrForbidden
	}
	if string(actor.Office) != c.ToOffice {
		return domain.ErrNotFound
	}
	return nil
}

func (s *Service) storeArchiveReceiptTx(ctx context.Context, tx pgx.Tx, actor auth.Principal,
	requestID string, c TransferCase, barcode string, now time.Time) (PhysicalArchiveReceipt, error) {
	receipt := PhysicalArchiveReceipt{
		Reference: physicalArchiveReceiptReference(), Transfer: c.Reference, Taxpayer: c.Taxpayer,
		Barcode: barcode, Office: c.ToOffice, ReceivedBy: string(actor.ID),
		PackVersion: s.pack.Edition, ReceivedAt: now,
	}
	inserted, err := insertPhysicalArchiveReceipt(ctx, tx, receipt)
	if err != nil {
		return PhysicalArchiveReceipt{}, err
	}
	if !inserted {
		existing, found, loadErr := loadPhysicalArchiveReceipt(ctx, tx, c.Reference, barcode)
		if loadErr != nil {
			return PhysicalArchiveReceipt{}, loadErr
		}
		if found {
			return existing, nil
		}
		return PhysicalArchiveReceipt{}, fmt.Errorf("physical archive receipt conflict without stored receipt")
	}
	if err := s.writeHistoryMetadata(ctx, tx, historyInput{target: c.Reference, revision: c.Revision, action: ActionArchiveReceiptRecorded, actor: actor.ID, office: c.ToOffice, previous: TransferStateAccepted, next: TransferStateAccepted, changed: []string{"archive_barcode", "archive_receipt"}, reason: "physical_archive_receipt", purpose: purposeTransfer, channel: channelForActor(actor), requestID: requestID, metadata: map[string]any{"barcode": barcode, "archive_receipt": receipt.Reference}}); err != nil {
		return PhysicalArchiveReceipt{}, err
	}
	return receipt, nil
}

func insertPhysicalArchiveReceipt(ctx context.Context, db store.DBTX, r PhysicalArchiveReceipt) (bool, error) {
	tag, err := db.Exec(ctx,
		`INSERT INTO physical_archive_receipt
		 (reference, transfer, taxpayer, barcode, office, received_by, pack_version, received_at)
		 VALUES ($1, $2, $3, $4, $5, $6, $7, $8)
		 ON CONFLICT (transfer, barcode) DO NOTHING`,
		r.Reference, r.Transfer, r.Taxpayer, r.Barcode, r.Office, r.ReceivedBy,
		r.PackVersion, r.ReceivedAt.UTC(),
	)
	if err != nil {
		return false, fmt.Errorf("insert physical archive receipt: %w", err)
	}
	return tag.RowsAffected() == 1, nil
}

func loadPhysicalArchiveReceipt(ctx context.Context, db store.DBTX, transfer, barcode string) (PhysicalArchiveReceipt, bool, error) {
	var r PhysicalArchiveReceipt
	err := db.QueryRow(ctx,
		`SELECT reference, transfer, taxpayer, barcode, office, received_by, pack_version, received_at
		 FROM physical_archive_receipt
		 WHERE transfer = $1 AND barcode = $2`, transfer, barcode,
	).Scan(&r.Reference, &r.Transfer, &r.Taxpayer, &r.Barcode, &r.Office, &r.ReceivedBy,
		&r.PackVersion, &r.ReceivedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return PhysicalArchiveReceipt{}, false, nil
	}
	if err != nil {
		return PhysicalArchiveReceipt{}, false, fmt.Errorf("load physical archive receipt: %w", err)
	}
	r.ReceivedAt = r.ReceivedAt.UTC()
	return r, true, nil
}
