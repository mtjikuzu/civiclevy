package payments

import (
	"context"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/audit"
	"github.com/mtjikuzu/civiclevy/internal/delivery"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

type healthInstructionCounts struct {
	undelivered int64
	unanswered  int64
	sent        int64
	refused     int64
}

func loadReferenceLookupRefusals(ctx context.Context, db store.DBTX,
	since time.Time,
) (map[string]int64, error) {
	rows, err := db.Query(ctx, `SELECT reason, count(*)
		FROM core.audit_record
		WHERE target_kind = $1 AND action = $2 AND outcome = $3 AND recorded_at >= $4
		GROUP BY reason ORDER BY reason`,
		paymentReferenceLookupTargetKind, audit.ActionRefusal, audit.OutcomeDenied, since)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	refusals := make(map[string]int64)
	for rows.Next() {
		var reason string
		var count int64
		if err := rows.Scan(&reason, &count); err != nil {
			return nil, err
		}
		refusals[reason] = count
	}
	return refusals, rows.Err()
}

func loadHealthInstructionCounts(ctx context.Context, db store.DBTX,
	cutoff time.Time,
) (healthInstructionCounts, error) {
	var counts healthInstructionCounts
	err := db.QueryRow(ctx, `SELECT
		(SELECT count(*) FROM payments.outbox o
			WHERE NOT EXISTS (SELECT 1 FROM payments.event_delivery d
					WHERE d.event_id = o.event_id AND d.state = $1)
				OR EXISTS (SELECT 1 FROM payments.event_delivery d
					WHERE d.event_id = o.event_id AND d.state <> $1)),
		(SELECT count(*) FROM payments.instruction WHERE state = $2),
		(SELECT count(*) FROM payments.instruction WHERE sent_at >= $3),
		(SELECT count(*) FROM payments.instruction
			WHERE state = $4 AND sent_at >= $3)`,
		delivery.StateAcknowledged, InstructionStateSent, cutoff, InstructionStateRefused,
	).Scan(&counts.undelivered, &counts.unanswered, &counts.sent, &counts.refused)
	return counts, err
}

func loadBankLineCursors(ctx context.Context, db store.DBTX) (map[string]int64, error) {
	rows, err := db.Query(ctx, `SELECT bank_account, max(ledger_line_id)
		FROM payments.bank_line GROUP BY bank_account`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	cursors := make(map[string]int64)
	for rows.Next() {
		var account string
		var cursor int64
		if err := rows.Scan(&account, &cursor); err != nil {
			return nil, err
		}
		cursors[account] = cursor
	}
	return cursors, rows.Err()
}
