package accounting

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/accounting/allocation"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
)

const (
	earmarkApplied  = "earmark_applied"
	earmarkNotFound = "earmark_not_found"
	earmarkDisabled = "earmarking_disabled"
)

type earmarkDecision struct {
	target *allocation.Earmark
	plan   string
	result string
}

func paymentTargetEarmarks(t *PaymentTarget) bool {
	return t != nil && (t.LiabilityReference != "" || t.PeriodStart != "" || t.PeriodEnd != "")
}

// A payment for a plan is directed whatever the pack says about earmarking: it
// is part of the plan. A plan that is not active on the account is treated as
// an unknown target.
func resolvePlanEarmark(ctx context.Context, tx pgx.Tx, accountID int64, plan string) (earmarkDecision, error) {
	found, err := activePlan(ctx, tx, accountID, plan)
	switch {
	case err != nil:
		return earmarkDecision{}, err
	case !found:
		return earmarkDecision{result: earmarkNotFound}, nil
	}
	return earmarkDecision{plan: plan, result: earmarkApplied}, nil
}

// An unknown target and a pack without earmarking both fall back to the
// ordinary policy; the receipt records why.
func (r *receiptPosting) resolveEarmark(ctx context.Context, tx pgx.Tx, pack *countrypack.Pack, accountID int64) (earmarkDecision, error) {
	t := r.Target
	if t != nil && t.PlanReference != "" {
		return resolvePlanEarmark(ctx, tx, accountID, t.PlanReference)
	}
	if !paymentTargetEarmarks(t) {
		return earmarkDecision{}, nil
	}
	if !pack.Accounting.Allocation.Earmarking {
		return earmarkDecision{result: earmarkDisabled}, nil
	}
	if t.LiabilityReference != "" {
		var found bool
		err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT FROM liability
			WHERE account_id=$1 AND liability_reference=$2)`, accountID, t.LiabilityReference).Scan(&found)
		if err != nil || !found {
			return earmarkDecision{result: earmarkNotFound}, err
		}
		return earmarkDecision{
			target: &allocation.Earmark{LiabilityReference: t.LiabilityReference},
			result: earmarkApplied,
		}, nil
	}
	var found bool
	err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT FROM liability
		WHERE account_id=$1 AND period_start=$2::date AND period_end=$3::date)`,
		accountID, t.PeriodStart, t.PeriodEnd).Scan(&found)
	if err != nil || !found {
		return earmarkDecision{result: earmarkNotFound}, err
	}
	return earmarkDecision{
		target: &allocation.Earmark{PeriodStart: t.PeriodStart, PeriodEnd: t.PeriodEnd},
		result: earmarkApplied,
	}, nil
}
