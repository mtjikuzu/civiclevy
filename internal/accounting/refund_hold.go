package accounting

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/paymentcontract"
)

// Only a new journal reaches this step. Replaying a handoff after release
// must never put the same credit back under verification.
func (p journalPoster) placeRefundHolds(ctx context.Context, tx pgx.Tx, req journalRequest, j postedJournal) error {
	for _, entry := range req.Entries {
		if entry.Assessment == nil || !entry.Assessment.RefundVerifyHold {
			continue
		}
		creditID := entry.Parts[0].Credit.CreditID
		if creditID == 0 {
			continue
		}
		row, err := scanHold(p.pack, tx.QueryRow(ctx, `INSERT INTO accounting.hold
			(source, hold_reference, kind, account_id, credit_id, stops_interest,
			 stops_penalty, stops_collection, effective_from, state)
			SELECT $1, credit_reference, 'refund_verify', account_id, id, false, false, false, $2, 'active'
			FROM credit WHERE id=$3 RETURNING `+holdColumns, handoffSource, j.RecordedAt, creditID))
		if err != nil {
			return err
		}
		if err := row.record(ctx, tx, p.pack, handoffSource, req.Correlation, j.RecordedAt); err != nil {
			return err
		}
	}
	return nil
}

// ReleaseRefund applies a validated Payments release. The credit reference
// identifies the original Filing hold across distinct delivery attempts.
func (h Holds) ReleaseRefund(ctx context.Context, eventID, creditReference string) error {
	if h.Store == nil || h.Pack == nil || h.Clock == nil || h.PublishApplied == nil {
		return domain.ErrUnavailable
	}
	if eventID == "" || creditReference == "" {
		return domain.ErrMalformedPayload
	}
	return h.Store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		row, err := scanHold(h.Pack, tx.QueryRow(ctx, "SELECT "+holdColumns+` FROM accounting.hold
			WHERE source=$1 AND credit_id=(SELECT id FROM credit WHERE credit_reference=$2)
			FOR UPDATE`, handoffSource, creditReference))
		if err != nil {
			return err
		}
		if row.State == holdStateLifted {
			return nil
		}
		at := h.Clock.Now()
		if _, err := row.lift(ctx, tx, h.Pack, at, paymentcontract.Source, eventID, at); err != nil {
			return err
		}
		applied, err := BuildInstructionApplied("refund_hold_released", creditReference, creditReference)
		if err != nil {
			return err
		}
		return h.PublishApplied(ctx, tx, at, applied)
	})
}
