package accounting

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/accounting/calc"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

type balanceMovement struct {
	period        calc.Period
	revision      int
	debit, credit int64
	creditLot     bool
	disputed      int64
	due           string
	firstDebit    time.Time
}

// Keep liability boundaries until the oldest open debt has been identified.
// The recording cutoff selects revisions. Only effective lines move amounts.
// Period credit participates in CE-04, unassigned credit only in the net.
// A credit lot is marked so CE-05 separates held credit from debt.
func balanceMovements(ctx context.Context, tx pgx.Tx, account string, cutoff time.Time, day string) ([]balanceMovement, error) {
	rows, err := tx.Query(ctx, `WITH movements AS (
		SELECT l.liability_id, l.credit_id IS NOT NULL AS credit_lot,
			coalesce(d.period_start,c.period_start) AS starts,
			coalesce(d.period_end,c.period_end) AS ends, max(h.revision) AS revision,
			coalesce(sum(l.amount_minor) FILTER (WHERE l.side='debit' AND e.effective_on <= $3::text::date),0)::bigint AS debit,
			coalesce(sum(l.amount_minor) FILTER (WHERE l.side='credit' AND e.effective_on <= $3::text::date),0)::bigint AS credit,
			min(j.recorded_at) FILTER (WHERE l.side='debit' AND e.effective_on <= $3::text::date) AS raised
		FROM taxpayer_account a JOIN account_chain h ON h.account_id=a.id
		JOIN ledger_journal j ON j.id=h.journal_id
		JOIN ledger_entry e ON e.journal_id=j.id
		JOIN ledger_line l ON l.entry_id=e.id AND l.account_id=a.id
		LEFT JOIN liability d ON d.id=l.liability_id
		LEFT JOIN credit c ON c.id=l.credit_id
		WHERE a.account_reference=$1 AND j.recorded_at <= $2
		GROUP BY l.liability_id, l.credit_id IS NOT NULL,
			coalesce(d.period_start,c.period_start), coalesce(d.period_end,c.period_end)
	)
	SELECT coalesce(starts::text,''), coalesce(ends::text,''), revision, debit, credit, credit_lot,
		coalesce((SELECT due_on::text FROM liability_due_date WHERE liability_id=m.liability_id
			AND recorded_at <= $2 ORDER BY recorded_at DESC,id DESC LIMIT 1),'') AS due,
		coalesce(raised,$2),
		coalesce((SELECT least(greatest(m.debit-m.credit,0),sum(h.amount_minor))::bigint
			FROM accounting.hold h
			JOIN core.history_record p ON p.target_kind='hold' AND p.target=h.hold_reference
				AND p.actor=h.source AND p.action='hold_placed' AND p.recorded_at <= $2
			WHERE h.liability_id=m.liability_id AND h.kind='dispute' AND h.stops_collection
				AND h.effective_from <= $2 AND (h.effective_to IS NULL OR h.effective_to > $2 OR
					(h.state='lifted' AND NOT EXISTS (SELECT FROM core.history_record r
						WHERE r.target_kind='hold' AND r.target=h.hold_reference AND r.actor=h.source
							AND r.action='hold_lifted' AND r.recorded_at <= $2)))
			GROUP BY h.liability_id),0)
	FROM movements m ORDER BY due,raised`, account, cutoff, day)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (balanceMovement, error) {
		var g balanceMovement
		err := row.Scan(&g.period.Start, &g.period.End, &g.revision, &g.debit, &g.credit, &g.creditLot, &g.due, &g.firstDebit, &g.disputed)
		return g, err
	})
}

func (g balanceMovement) appendTo(ledger *calc.Ledger, taxType string) error {
	for _, side := range []struct {
		name     string
		minor    int64
		excluded bool
	}{{calc.Debit, g.debit - g.disputed, false}, {calc.Debit, g.disputed, true}, {calc.Credit, g.credit, false}} {
		if side.minor == 0 {
			continue
		}
		amount, err := domain.NewMoney(ledger.Currency, ledger.Scale, side.minor)
		if err != nil {
			return err
		}
		ledger.Lines = append(ledger.Lines, calc.Line{TaxType: taxType, Period: g.period, Side: side.name, Amount: amount, CreditLot: g.creditLot, ExcludedFromCollection: side.excluded})
	}
	return nil
}

// The import, recalculation and plan writers arrive in separate
// migrations. Discover their evidence once per read. A failed lookup must
// never be treated as an empty result.
type balanceSources struct {
	recalculations, plans bool
}

const balanceIsolation = "SET TRANSACTION ISOLATION LEVEL REPEATABLE READ"

func readBalanceSources(ctx context.Context, tx pgx.Tx) (balanceSources, error) {
	var s balanceSources
	var progress bool
	err := tx.QueryRow(ctx, `SELECT to_regclass('accounting.import_progress') IS NOT NULL,
		to_regclass('accounting.recalculation') IS NOT NULL,
		to_regclass('accounting.plan_marker') IS NOT NULL`).Scan(&progress, &s.recalculations, &s.plans)
	if err != nil {
		return s, err
	}
	var complete bool
	if progress {
		err = tx.QueryRow(ctx, `SELECT coalesce(bool_and(state='finished'),false) FROM import_progress`).Scan(&complete)
	} else {
		// Before the importer is installed, only a fresh ledger has no
		// outstanding simulated acknowledgements.
		err = tx.QueryRow(ctx, `SELECT NOT EXISTS (SELECT FROM handoff_acknowledgement)`).Scan(&complete)
	}
	if err == nil && !complete {
		return s, ErrBalanceIncomplete
	}
	return s, err
}

func (s balanceSources) account(ctx context.Context, tx pgx.Tx, b *BalanceSnapshot, day string) (int64, error) {
	var unreconciled bool
	err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT FROM accounting.reconciliation_difference d
		JOIN accounting.taxpayer_account a ON a.id=d.account_id
		WHERE a.account_reference=$1 AND d.state=$2)`, b.Reference, differenceOpen).Scan(&unreconciled)
	if err != nil {
		return 0, err
	}
	if unreconciled {
		return 0, ErrBalanceIncomplete
	}
	if s.recalculations {
		var pending bool
		err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT FROM recalculation r
			JOIN liability d ON d.id=r.liability_id JOIN taxpayer_account a ON a.id=d.account_id
			WHERE a.account_reference=$1 AND r.queued_at <= $2 AND (r.done_at IS NULL OR r.done_at > $2))`,
			b.Reference, b.Cutoff).Scan(&pending)
		if err != nil {
			return 0, err
		}
		if pending {
			return 0, ErrBalanceIncomplete
		}
	}
	if s.plans {
		err = tx.QueryRow(ctx, `SELECT coalesce((SELECT p.plan_reference FROM plan_marker p
			JOIN taxpayer_account a ON a.id=p.account_id
			WHERE a.account_reference=$1 AND p.state='active' AND p.activated_on <= $2::text::date),'')`,
			b.Reference, day).Scan(&b.ActivePlan)
		if err != nil {
			return 0, err
		}
	}
	var reserved int64
	err = tx.QueryRow(ctx, `SELECT coalesce(sum(r.amount_minor),0)::bigint
		FROM taxpayer_account a JOIN credit c ON c.account_id=a.id
		JOIN credit_reservation r ON r.credit_id=c.id
		WHERE a.account_reference=$1 AND r.reserved_at <= $2 AND (r.ended_at IS NULL OR r.ended_at > $2)`,
		b.Reference, b.Cutoff).Scan(&reserved)
	return reserved, err
}
