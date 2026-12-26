package wiring

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/audit"
	"github.com/mtjikuzu/civiclevy/internal/filing/paper"
)

// Keep the shared writer's registry outbox dependency outside Filing.
func captureReviewAudit(writer *audit.Writer) paper.CaptureReviewAudit {
	const kind = "capture_discrepancy"
	return func(ctx context.Context, tx pgx.Tx, e paper.CaptureReviewEvent) error {
		event := audit.Event{
			Actor: e.Actor.ID, Office: string(e.Actor.Office), Channel: audit.ChannelStaff,
			Correlation: api.RequestID(ctx), TargetKind: kind, Target: kind, Reason: e.Refusal,
		}
		if e.Read {
			event.Purpose = audit.PurposeReadDetail
			if e.Refusal != "" {
				return writer.RecordReadDenied(ctx, tx, event)
			}
			event.Target = e.Document
			return writer.RecordRead(ctx, tx, event)
		}
		if e.Refusal != "" {
			return writer.RecordActionFailed(ctx, tx, event)
		}
		return writer.WriteHistory(ctx, tx, audit.HistoryRecord{
			Target: e.Discrepancy, TargetKind: kind, TargetRevision: e.Revision, PreviousRevision: e.Revision - 1,
			Actor: event.Actor, Office: event.Office, Channel: event.Channel, CorrelationReference: event.Correlation,
			Action: "capture_resolved", Outcome: audit.OutcomeSuccess, ChangedFields: []string{e.Pointer},
			Metadata: map[string]any{"document": e.Document, "document_state": e.DocumentState},
		})
	}
}
