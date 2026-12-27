package wiring

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/accounting"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

const latestPushedSnapshotsSQL = `SELECT DISTINCT ON (registration, tax_type, currency)
	registration, tax_type, currency, cutoff, source_revision,
	debit_minor, credit_minor, reserved_credit_minor, not_yet_due_minor, active_plan, unpaid,
	COALESCE(to_char(payment_notice_date, 'YYYY-MM-DD'), ''), received_at
FROM registration_balance_snapshot
ORDER BY registration, tax_type, currency, id DESC`

// pushedSnapshotArchive implements Accounting's SnapshotArchive port over the
// registry's pushed balance snapshots.
type pushedSnapshotArchive struct {
	store *store.Store
}

// NewPushedSnapshotArchive reads the registry's latest pushed balance snapshot
// for each registration, tax type and currency.
func NewPushedSnapshotArchive(st *store.Store) accounting.SnapshotArchive {
	return &pushedSnapshotArchive{store: st}
}

func (a *pushedSnapshotArchive) LatestPushedSnapshots(ctx context.Context) ([]accounting.PushedSnapshot, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if a == nil || a.store == nil {
		return nil, errors.New("pushed snapshot archive: store unavailable")
	}
	rows, err := a.store.Query(ctx, latestPushedSnapshotsSQL)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (accounting.PushedSnapshot, error) {
		var snapshot accounting.PushedSnapshot
		err := row.Scan(&snapshot.Registration, &snapshot.TaxType, &snapshot.Currency, &snapshot.Cutoff,
			&snapshot.SourceRevision, &snapshot.DebitMinor, &snapshot.CreditMinor, &snapshot.ReservedMinor,
			&snapshot.NotYetDueMinor, &snapshot.ActivePlan, &snapshot.Unpaid, &snapshot.PaymentNoticeDate, &snapshot.ReceivedAt)
		if err != nil {
			return accounting.PushedSnapshot{}, err
		}
		snapshot.Cutoff = snapshot.Cutoff.UTC()
		snapshot.ReceivedAt = snapshot.ReceivedAt.UTC()
		return snapshot, nil
	})
}
