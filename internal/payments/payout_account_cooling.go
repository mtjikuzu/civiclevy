package payments

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

// RefundDestination is the decision for a claim, an open refund clock or a
// batch item. Only a verified account is payable.
type RefundDestination struct {
	State string
}

// RequireVerified refuses an ineligible claim or batch item.
func (d RefundDestination) RequireVerified() error {
	return refundPayoutEligible(d.State)
}

// PauseReason returns the reason to pause an open clock for this account.
func (d RefundDestination) PauseReason() domain.Code {
	if d.State == PayoutAccountStateCoolingOff {
		return domain.ReasonPayoutAccountCoolingOff
	}
	return ""
}

// LockRefundDestination checks ownership and keeps the account stable until
// the caller commits its claim, batch selection or clock update. On conflict
// the destination also supplies the pause reason for an open clock.
func LockRefundDestination(ctx context.Context, tx pgx.Tx, taxpayer, account string) (RefundDestination, error) {
	_, destination, err := lockRefundDestinationAccount(ctx, tx, taxpayer, account)
	return destination, err
}

func lockRefundDestinationAccount(ctx context.Context, tx pgx.Tx,
	taxpayer, account string,
) (storedPayoutAccount, RefundDestination, error) {
	row, err := lockPayoutAccount(ctx, tx, account)
	if err != nil {
		return storedPayoutAccount{}, RefundDestination{}, err
	}
	if taxpayer != row.Taxpayer {
		return storedPayoutAccount{}, RefundDestination{}, domain.ErrNotFound
	}
	destination := RefundDestination{State: row.State}
	if err := destination.RequireVerified(); err != nil {
		return row, destination, err
	}
	return row, destination, nil
}

type payoutTransition struct {
	state, replaces, until string
	providerCheck          bool
}

func replacementTransition(pack *countrypack.Pack, at time.Time, previous string) payoutTransition {
	days := pack.Payments.PayoutAccounts.CoolingDays
	if days == 0 || previous == "" {
		return payoutTransition{state: PayoutAccountStateVerified}
	}
	return payoutTransition{state: PayoutAccountStateCoolingOff, replaces: previous,
		until: countrypack.StatutoryDayPlus(pack, at, days)}
}
