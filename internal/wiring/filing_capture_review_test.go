package wiring

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/audit"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/filing/paper"
)

func TestF7kCaptureReviewAudit(t *testing.T) {
	t.Parallel()
	_, _, st := openModuleStores(t)
	write := captureReviewAudit(audit.NewWriter(clock.NewFixedClock(filingInboxInstant)))
	actor := DemoPrincipals()["capture-supervisor-a"]
	err := st.WithTx(t.Context(), func(ctx context.Context, tx pgx.Tx) error {
		for _, event := range []paper.CaptureReviewEvent{
			{Actor: actor, Read: true, Document: "paper-a"},
			{Actor: actor, Read: true, Refusal: "office_scope"},
			{Actor: actor, Refusal: "stale_revision"},
			{Actor: actor, Document: "paper-a", Discrepancy: "difference-a", Pointer: "/fields/total", Revision: 2, DocumentState: "captured"},
		} {
			if err := write(ctx, tx, event); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	var reads, denials, failures, decisions int
	err = st.QueryRow(t.Context(), `SELECT
        count(*) FILTER (WHERE action='protected_read' AND outcome='success'),
        count(*) FILTER (WHERE outcome='denied' AND reason='office_scope'),
        count(*) FILTER (WHERE outcome='failed' AND reason='stale_revision'),
        count(*) FILTER (WHERE target='difference-a' AND action='capture_resolved' AND target_revision=2)
        FROM core.history_record WHERE target_kind='capture_discrepancy' AND actor=$1`, actor.ID).Scan(&reads, &denials, &failures, &decisions)
	if err != nil || reads != 1 || denials != 1 || failures != 1 || decisions != 1 {
		t.Fatalf("review audit reads=%d denials=%d failures=%d decisions=%d err=%v", reads, denials, failures, decisions, err)
	}
}
