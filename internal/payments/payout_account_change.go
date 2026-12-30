package payments

import (
	"context"
	"encoding/json"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/audit"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

const (
	payoutDisputed = "payout_account_disputed"
	payoutLifted   = "payout_account_suspension_lifted"
	coolingField   = "cooling_until"
)

func (s *PayoutAccountService) changePayoutState(ctx context.Context, tx pgx.Tx, row storedPayoutAccount,
	cmd payoutMutation, next payoutTransition, action string, fields []string,
) (PayoutAccount, error) {
	if !next.providerCheck && !payoutAccountMove(row.State, next.state) {
		return PayoutAccount{}, payoutAccountStateConflict()
	}
	after, err := updatePayoutAccountState(ctx, tx, row, next, cmd.at)
	if err != nil {
		return PayoutAccount{}, err
	}
	if next.state == PayoutAccountStateCoolingOff {
		if err := publishPayoutChange(ctx, tx, after); err != nil {
			return PayoutAccount{}, err
		}
	}
	channel := channelForPaymentActor(cmd.actor)
	if cmd.jobRun != "" {
		channel = audit.ChannelService
	}
	err = WriteHistory(ctx, tx, s.writer, HistoryChange{
		Record: audit.HistoryRecord{
			Target: row.Reference, TargetKind: payoutAccountTargetKind,
			TargetRevision: after.Revision, PreviousRevision: row.Revision,
			Action: action, Actor: cmd.actor.ID, Office: string(cmd.actor.Office),
			Outcome: audit.OutcomeSuccess, PreviousState: row.State, NextState: after.State,
			ChangedFields: fields, Purpose: payoutAccountPurpose, BasisReference: s.pack.Edition,
			Channel: channel, CorrelationReference: cmd.requestID,
			TaxpayerReference: row.Taxpayer,
		},
		Before: row, After: after, JobRun: cmd.jobRun,
	})
	return payoutAccountView(after), err
}

func publishPayoutChange(ctx context.Context, tx pgx.Tx, row storedPayoutAccount) error {
	data, err := json.Marshal(PayoutAccountChanged{
		SchemaID: SchemaPayoutAccountChanged, SchemaVersion: 1, AccountReference: row.Reference,
		TaxpayerReference: row.Taxpayer, RegisteredAt: row.CreatedAt,
	})
	if err != nil {
		return err
	}
	return appendPaymentEvent(ctx, tx, Event{
		ID:   PayoutAccountChangedAction + ":" + row.Reference + ":" + strconv.Itoa(row.Revision),
		Type: PayoutAccountChangedType, Subject: row.Reference, Time: row.UpdatedAt, Data: data,
	}, row.Revision)
}

func (s *PayoutAccountService) resolvePayoutChange(ctx context.Context, actor auth.Principal,
	requestID, reference, action string,
) (PayoutAccount, error) {
	if err := s.available(); err != nil {
		return PayoutAccount{}, err
	}
	cmd := payoutMutation{actor: actor, requestID: requestID}
	var result PayoutAccount
	err := s.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		row, err := lockPayoutAccount(ctx, tx, reference)
		if err != nil {
			return err
		}
		cmd.at = s.clock.Now().UTC()
		next, err := s.resolveTransition(ctx, tx, row, cmd, action)
		if err != nil {
			return err
		}
		result, err = s.changePayoutState(ctx, tx, row, cmd, next, action, []string{payoutAccountStateField, coolingField})
		return err
	})
	if err != nil {
		return PayoutAccount{}, s.refusePayoutMutation(ctx, cmd, err)
	}
	return result, nil
}

func (s *PayoutAccountService) resolveTransition(ctx context.Context, tx pgx.Tx,
	row storedPayoutAccount, cmd payoutMutation, action string,
) (payoutTransition, error) {
	if action == payoutDisputed {
		if !cmd.actor.HasRole(auth.RoleApplicant) {
			return payoutTransition{}, domain.NewForbidden(domain.ReasonRoleMissing, "/roles", "An applicant is required.")
		}
		scope, err := s.registry.AccountScope(ctx, row.Taxpayer, cmd.actor.ID)
		if err != nil {
			return payoutTransition{}, err
		}
		if scope.Owner == "" || scope.Owner != cmd.actor.ID {
			return payoutTransition{}, ownerOnlyError()
		}
		if row.State == PayoutAccountStateSuspended {
			return payoutTransition{}, (RefundDestination{State: row.State}).RequireVerified()
		}
		return payoutTransition{state: PayoutAccountStateSuspended, replaces: row.Replaces}, nil
	}
	if !s.canManagePayments(cmd.actor) {
		return payoutTransition{}, domain.NewForbidden(domain.ReasonRoleMissing, "/roles", paymentRoleRequiredDetail)
	}
	if row.State != PayoutAccountStateSuspended || s.pack.Payments.PayoutAccounts.CoolingDays == 0 {
		return payoutTransition{}, payoutAccountStateConflict()
	}
	return s.startReplacement(ctx, tx, row, cmd.at)
}

// Serialize confirmations across accounts, including two concurrent first
// confirmations where there is no verified row yet to lock.
func (s *PayoutAccountService) startReplacement(ctx context.Context, tx pgx.Tx, row storedPayoutAccount, at time.Time) (payoutTransition, error) {
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1,0))`, "payments.payout_account:"+row.Taxpayer); err != nil {
		return payoutTransition{}, err
	}
	var previous string
	var cooling bool
	err := tx.QueryRow(ctx, `SELECT COALESCE((SELECT reference FROM payments.payout_account
		WHERE taxpayer=$1 AND state='verified' ORDER BY updated_at DESC, reference LIMIT 1),''),
		EXISTS (SELECT FROM payments.payout_account WHERE taxpayer=$1 AND state='cooling_off')`, row.Taxpayer).Scan(&previous, &cooling)
	if err != nil {
		return payoutTransition{}, err
	}
	if cooling {
		return payoutTransition{}, (RefundDestination{State: PayoutAccountStateCoolingOff}).RequireVerified()
	}
	if row.Replaces != "" && row.Replaces != previous {
		return payoutTransition{}, payoutAccountStateConflict()
	}
	return replacementTransition(s.pack, at, previous), nil
}
