package registration

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/audit"
	"github.com/mtjikuzu/civiclevy/internal/outbox"
)

// Keep the decision and its notice atomic. Delivery runs separately through
// the notice receiver. Only the public outcome code leaves the history here.
func (s *Service) writeTypeRequestHistory(ctx context.Context, tx pgx.Tx, blockDay string, in historyInput) error {
	if err := s.writeHistory(ctx, tx, in); err != nil {
		return err
	}
	owner, taxType, start, err := typeNoticeDetails(ctx, tx, in.target)
	if err != nil {
		return err
	}

	// Several transitions share a revision. A block is unique per due-work day.
	reference := in.action
	if blockDay != "" {
		reference += ":" + blockDay
	}
	_, err = outbox.AppendOwnerNotice(ctx, tx, outbox.OwnerNotice{
		Request: in.target, Registration: in.target, TargetKind: audit.TargetKindTypeRegistration,
		Kind: in.action + "_notice", Reference: reference, Revision: in.revision,
		Owner: owner, TaxType: taxType, EffectiveDate: start, Reason: in.action,
		PreviousState: in.previous, NextState: in.next, Purpose: in.purpose,
		Actor: string(in.actor), Office: in.office, RequestID: in.requestID, Time: s.clock.Now(),
	})
	return err
}
