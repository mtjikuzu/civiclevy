package payments

import (
	"context"
	"errors"
	"strconv"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/audit"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

// RefundRiskScoring retries risk scoring for claims left reserved when the
// filing facts needed by the ratio rule were unavailable.
type RefundRiskScoring struct {
	Store    *Store
	Pack     *countrypack.Pack
	Clock    clock.Clock
	Ledger   LedgerFacts
	Registry RegistryFacts
	Filing   FilingFacts
}

// Name identifies the job in the scheduler and the Payments job history.
func (RefundRiskScoring) Name() string { return JobRefundRiskScoring }

// RunDaily scores reserved claims that have no recorded risk score yet.
func (j RefundRiskScoring) RunDaily(ctx context.Context, _ string) error {
	if j.Store == nil || j.Pack == nil || j.Clock == nil {
		return domain.ErrUnavailable
	}
	claims := refundClaims{
		pack: j.Pack, ledger: j.Ledger, registry: j.Registry,
		filing: j.Filing, writer: audit.NewWriter(j.Clock),
	}
	return runDailyItems(ctx, j.Store, j.Clock, j.Name(), claims.retryReserved)
}

func (s refundClaims) retryReserved(ctx context.Context, tx pgx.Tx,
	run JobRun,
) (string, error) {
	reference, found, err := nextUnscoredReservedClaim(ctx, tx, run.Checkpoint)
	if err != nil || !found {
		return "", err
	}
	claim, err := lockRefundClaim(ctx, tx, reference)
	if err != nil {
		if errors.Is(err, domain.ErrNotFound) {
			return reference, nil
		}
		return "", err
	}
	if claim.State != refundReserved {
		return reference, nil
	}
	if err := s.assessReserved(ctx, tx, claim,
		"payments-job-"+strconv.FormatInt(run.ID, 10), run.Cutoff); err != nil {
		return "", err
	}
	return reference, nil
}

func nextUnscoredReservedClaim(ctx context.Context, tx pgx.Tx,
	after string,
) (string, bool, error) {
	var reference string
	err := tx.QueryRow(ctx, `SELECT c.reference FROM payments.refund_claim c
		WHERE c.state='reserved' AND c.reference > $1
		  AND NOT EXISTS (SELECT 1 FROM payments.risk_score s WHERE s.claim_reference=c.reference)
		ORDER BY c.reference LIMIT 1 FOR UPDATE`, after).Scan(&reference)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	return reference, true, nil
}
