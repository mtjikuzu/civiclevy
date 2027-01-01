package payments

import (
	"context"
	"errors"
	"strconv"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

// PayoutAccountCooling activates due replacements one taxpayer at a time.
type PayoutAccountCooling struct {
	Store *Store
	Pack  *countrypack.Pack
	Clock clock.Clock
}

// Name identifies the daily job in Payments history.
func (PayoutAccountCooling) Name() string { return JobPayoutAccountCooling }

// RunDaily catches up all undisputed changes due by the current local day.
func (j PayoutAccountCooling) RunDaily(ctx context.Context, _ string) error {
	if j.Store == nil || j.Clock == nil || j.Pack == nil {
		return domain.ErrUnavailable
	}
	svc := NewPayoutAccountService(PayoutAccountDeps{Store: j.Store, Clock: j.Clock, Pack: j.Pack})
	return runDailyItems(ctx, j.Store, j.Clock, j.Name(), svc.activateReplacement)
}

func (s *PayoutAccountService) activateReplacement(ctx context.Context, tx pgx.Tx, run JobRun) (string, error) {
	day := countrypack.StatutoryDay(s.pack, run.Cutoff)
	// Lock the replacement first so an owner dispute and expiry cannot both win.
	next, err := scanPayoutAccount(tx.QueryRow(ctx, `SELECT `+payoutAccountColumns+` FROM payments.payout_account
		WHERE state='cooling_off' AND cooling_until <= $1::text::date AND reference > $2
		ORDER BY reference LIMIT 1 FOR UPDATE`, day, run.Checkpoint))
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	old, err := lockPayoutAccount(ctx, tx, next.Replaces)
	if err != nil {
		return "", err
	}
	if old.Taxpayer != next.Taxpayer || old.State != PayoutAccountStateVerified {
		return "", payoutAccountStateConflict()
	}
	id := strconv.FormatInt(run.ID, 10)
	cmd := payoutMutation{actor: auth.Principal{ID: Source}, requestID: "payments-job-" + id, jobRun: id, at: s.clock.Now().UTC()}
	if _, err := s.changePayoutState(ctx, tx, old, cmd, payoutTransition{state: PayoutAccountStateSuperseded},
		"payout_account_superseded", []string{payoutAccountStateField}); err != nil {
		return "", err
	}
	if _, err = s.changePayoutState(ctx, tx, next, cmd, payoutTransition{state: PayoutAccountStateVerified},
		"payout_account_activated", []string{payoutAccountStateField, coolingField, "replaces"}); err != nil {
		return "", err
	}
	return next.Reference, s.closeCoolingPauses(ctx, tx, next.Reference, run, cmd.at)
}
