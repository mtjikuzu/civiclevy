package payments

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/audit"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/paymentcontract"
)

type verificationChange struct {
	actor      domain.PrincipalID
	event, job string
	fields     []string
}

func (s refundClaims) saveVerification(ctx context.Context, tx pgx.Tx, before refundVerification, after *refundVerification, change verificationChange) error {
	var err error
	var old any
	if before.Reference == "" {
		err = insertVerification(ctx, tx, after)
	} else {
		old = before
		err = updateVerification(ctx, tx, *after)
	}
	if err != nil {
		return err
	}
	record := audit.HistoryRecord{
		TargetKind: verificationKind, Target: after.Reference, TargetRevision: after.Revision, PreviousRevision: before.Revision,
		Actor: change.actor, Channel: audit.ChannelService, CorrelationReference: change.event,
		Action: verificationKind + "_" + after.State, PreviousState: before.State, NextState: after.State, ChangedFields: change.fields,
	}
	if actor, ok := auth.PrincipalFrom(ctx); ok && record.Actor == "" {
		record.Actor, record.Channel = actor.ID, channelForPaymentActor(actor)
	}
	return WriteHistory(ctx, tx, s.writer, HistoryChange{Before: old, After: after, Record: record, JobRun: change.job})
}

// ReceiveRefundFlag joins a Filing flag to the ledger lot, or retains the
// return version until Accounting has received the handoff.
func ReceiveRefundFlag(ctx context.Context, db *Store, c clock.Clock, ledger LedgerFacts, flag RefundFlag) error {
	if db == nil || c == nil || ledger == nil {
		return domain.ErrUnavailable
	}
	s := refundClaims{db: db, clock: c, writer: audit.NewWriter(c), ledger: ledger}
	return db.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		if err := lockReturnVersion(ctx, tx, flag.ReturnReference, flag.Version); err != nil {
			return err
		}
		key := refundVerification{ReturnReference: flag.ReturnReference, Version: flag.Version, FlagEventID: flag.EventID}
		if err := s.lookupCredit(ctx, &key); err != nil {
			return err
		}
		before, err := findVerification(ctx, tx, key)
		if err != nil || before.FlagEventID != "" {
			return err
		}
		v := before
		if before.Reference == "" {
			v = key
			v.State, v.OpenedAt = verificationOpen, c.Now().UTC()
			if v.CreditReference == "" {
				v.State = awaitingCredit
			}
		}
		v.ReturnReference, v.Version, v.FlagEventID, v.FlaggedAmount = flag.ReturnReference, flag.Version, flag.EventID, flag.Amount
		v.Revision++
		return s.saveVerification(ctx, tx, before, &v, verificationChange{actor: Source, event: flag.EventID, fields: []string{"return_reference", "version", "flagged_amount", instructionStateField}})
	})
}

func (s refundClaims) lookupCredit(ctx context.Context, v *refundVerification) error {
	result, err := s.ledger.ReturnCredit(ctx, v.ReturnReference, v.Version)
	if errors.Is(err, domain.ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	if result.ReturnReference != v.ReturnReference || result.Version != v.Version || strings.TrimSpace(result.CreditReference) == "" {
		return domain.ErrUnavailable
	}
	v.CreditReference = result.CreditReference
	if v.State == awaitingCredit {
		v.State = verificationOpen
	}
	return nil
}

func (s refundClaims) resolveHold(ctx context.Context, tx pgx.Tx, run JobRun) (string, error) {
	before, err := nextUnposted(ctx, tx, run)
	if errors.Is(err, domain.ErrNotFound) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	v := before
	if err := s.lookupCredit(ctx, &v); err != nil || v.CreditReference == "" {
		return v.Reference, err
	}
	v.Revision++
	change := verificationChange{actor: Source, job: strconv.FormatInt(run.ID, 10), fields: []string{"credit_reference", instructionStateField}}
	return v.Reference, s.saveVerification(ctx, tx, before, &v, change)
}

func (s refundClaims) waitForVerification(ctx context.Context, tx pgx.Tx, c *RefundClaim, at time.Time, event string) error {
	key := refundVerification{CreditReference: c.CreditReference, ReturnReference: c.heldReturn, Version: c.heldVersion}
	if err := lockReturnVersion(ctx, tx, key.ReturnReference, key.Version); err != nil {
		return err
	}
	before, err := findVerification(ctx, tx, key)
	if err != nil {
		return err
	}
	if before.State == verificationDeclined || before.State == verificationReleased {
		return c.CheckDecision()
	}
	v := before
	if v.Reference == "" {
		v = key
		v.State, v.OpenedAt = verificationOpen, at
	}
	if v.State == awaitingCredit {
		v.State = verificationOpen
	}
	if err := v.pauseClaim(ctx, tx, c, at, event); err != nil {
		return err
	}
	v.CreditReference, v.ClaimReference, v.RefusalEventID = c.CreditReference, c.Reference, event
	v.Revision++
	change := verificationChange{event: event, fields: []string{"claim_reference", "credit_reference", "paused_at", "pause_reason"}}
	if event != "" {
		change.actor = accountingActor
	}
	if err := s.saveVerification(ctx, tx, before, &v, change); err != nil {
		return err
	}
	c.VerificationReference, c.PauseReason = v.Reference, filingHold
	return nil
}

func (s refundClaims) review(ctx context.Context, actor auth.Principal, ref string, req *verificationDecision) (refundVerification, error) {
	var v refundVerification
	err := s.db.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		if !s.officer(actor) {
			return domain.NewForbidden(domain.ReasonRoleMissing, "/roles", verificationAccess.Description)
		}
		before, err := loadVerification(ctx, tx, ref)
		if err != nil {
			return err
		}
		if req == nil {
			v = before
			event := refundEvent(ctx, actor)
			event.TargetKind, event.Target, event.Reason = verificationKind, ref, "refund_verification_read"
			return s.writer.RecordRead(ctx, tx, event)
		}
		v, err = before.decide(*req, actor.ID)
		if err != nil {
			return err
		}
		if err := s.applyDecision(ctx, tx, &v, actor); err != nil {
			return err
		}
		fields := []string{instructionStateField, "maker", verificationDecisionField, "evidence_sha256"}
		if v.ApprovedBy != "" {
			fields = []string{instructionStateField, "approved_by"}
		}
		return s.saveVerification(ctx, tx, before, &v, verificationChange{fields: fields})
	})
	return v, err
}

func (s refundClaims) applyDecision(ctx context.Context, tx pgx.Tx, v *refundVerification, actor auth.Principal) error {
	now := s.clock.Now().UTC()
	switch v.State {
	case verificationReleasing:
		release := &paymentcontract.RefundHoldReleased{CreditReference: v.CreditReference}
		*release.Marker() = domain.VersionOne("RefundHoldReleased")
		_, err := AppendInstruction(ctx, tx, now, InstructionRequest{Message: holdReleased, Reference: v.CreditReference, Payload: release})
		return err
	case verificationDeclined:
		if v.ClaimReference == "" {
			return nil
		}
		before, err := waitingRefund(ctx, tx, v.CreditReference)
		if err != nil {
			return err
		}
		if before.Reference != v.ClaimReference {
			return domain.ErrConflict
		}
		if err := v.closePause(ctx, tx, now, ""); err != nil {
			return err
		}
		after := before
		after.State, after.RefusalReason = refundRefused, "verification_declined"
		after.CreditReference, after.PauseReason, after.VerificationReference = "", "", ""
		after.Revision++
		return s.saveClaimTransition(ctx, tx, before, after, audit.HistoryRecord{Actor: actor.ID, Channel: channelForPaymentActor(actor), Reason: after.RefusalReason})
	}
	return nil
}

// A filing hold is a system pause. Its lifetime follows the credit decision,
// independent of any deadline for information requested from the claimant.
func (v *refundVerification) pauseClaim(ctx context.Context, tx pgx.Tx, c *RefundClaim, at time.Time, event string) error {
	saved, err := saveRefundClockPause(ctx, tx, validatedPause{claimReference: c.Reference, reason: filingHold, openedAt: at})
	if err != nil {
		return err
	}
	v.PauseID, v.PausedAt = saved.id, &saved.pause.OpenedAt
	c.Pauses = []RefundClockPause{saved.pause}
	if !saved.inserted {
		return nil
	}
	return writeRefundClockPauseHistory(ctx, tx, refundClockHistoryChange{
		claim: c.Reference, action: refundClockPauseOpenedAction, pause: saved.pause, at: at, correlation: event,
	})
}

func (v *refundVerification) closePause(ctx context.Context, tx pgx.Tx, at time.Time, event string) error {
	pause, closed, err := closeRefundClockPause(ctx, tx, v.PauseID, at)
	if err != nil {
		return err
	}
	if !closed {
		return domain.ErrConflict
	}
	v.ResumedAt = pause.ClosedAt
	before := RefundClockPause{Reason: filingHold, OpenedAt: pause.OpenedAt}
	return writeRefundClockPauseHistory(ctx, tx, refundClockHistoryChange{
		claim: v.ClaimReference, action: refundClockPauseClosedAction, pause: pause, previous: &before, at: at, correlation: event,
	})
}
