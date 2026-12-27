package accounting

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

// ReconciliationRun pairs one reconciliation job run with the differences it recorded.
type ReconciliationRun struct {
	JobRun
	Differences []ReconciliationDifference `json:"differences"`
}

// ReconciliationDifference is one recorded mismatch between expected and found figures.
type ReconciliationDifference struct {
	ID       int64  `json:"id"`
	Stream   string `json:"stream"`
	Subject  string `json:"subject"`
	Side     string `json:"side"`
	Expected string `json:"expected"`
	Found    string `json:"found"`
	State    string `json:"state"`
}

func isReconciliationKind(kind string) bool {
	return kind == projectionReconciliationKind || kind == fourStreamKind || kind == verificationKind
}

func readReconciliationRun(ctx context.Context, tx pgx.Tx, pack *countrypack.Pack, id int64) (ReconciliationRun, error) {
	run, err := loadJob(ctx, tx, id)
	if err != nil {
		return ReconciliationRun{}, err
	}
	if !isReconciliationKind(run.Kind) {
		return ReconciliationRun{}, domain.ErrNotFound
	}
	rows, err := tx.Query(ctx, `SELECT id,stream,subject,side,expected_minor,found_minor,state
		FROM accounting.reconciliation_difference WHERE run_id=$1 ORDER BY id`, id)
	if err != nil {
		return ReconciliationRun{}, err
	}
	differences, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (ReconciliationDifference, error) {
		var d ReconciliationDifference
		var expected, found *int64
		if err := row.Scan(&d.ID, &d.Stream, &d.Subject, &d.Side, &expected, &found, &d.State); err != nil {
			return d, err
		}
		if expected == nil || found == nil {
			d.Expected, d.Found = "intact", "broken"
			return d, nil
		}
		err := formatLedgerAmounts(pack,
			ledgerAmount{*expected, &d.Expected}, ledgerAmount{*found, &d.Found})
		return d, err
	})
	if err != nil {
		return ReconciliationRun{}, err
	}
	return ReconciliationRun{JobRun: run, Differences: differences}, nil
}
