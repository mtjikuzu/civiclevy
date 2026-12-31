package payments

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/audit"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

func (s refundClaims) startAgencyOffsets(ctx context.Context, tx pgx.Tx, c *RefundClaim) error {
	if c.State != RefundClaimStateAwaitingFunding || !s.pack.AgencyOffsetsEnabled() {
		return nil
	}
	claims, err := lockActiveAgencyClaims(ctx, tx, *c, s.pack.AgencyOffsetOrder())
	if err != nil {
		return err
	}
	for _, line := range allocateAgencyOffsets(claims, *c.residualMinor) {
		request, err := line.instruction(*c)
		if err != nil {
			return err
		}
		sent, err := AppendInstruction(ctx, tx, s.clock.Now(), request)
		if err != nil {
			return err
		}
		if err := insertAgencyOffset(ctx, tx, c.Reference, sent.ID, line); err != nil {
			return err
		}
		c.State = RefundClaimStateOffsetting
	}
	return nil
}

func (s refundClaims) answerAgencyOffset(ctx context.Context, tx pgx.Tx, a InstructionAnswer) error {
	if a.Outcome == InstructionStateRefused {
		// A refusal is visible on the instruction. It never releases funds.
		return nil
	}
	if len(a.Offsets) == 0 {
		return domain.ErrMalformedPayload
	}
	before, err := lockRefundClaim(ctx, tx, a.Reference)
	if errors.Is(err, domain.ErrNotFound) {
		return nil
	}
	if err != nil || before.State != RefundClaimStateOffsetting {
		return err
	}
	plan, err := loadAgencyOffsets(ctx, tx, a.Reference)
	if err != nil {
		return err
	}
	if len(a.Offsets) <= len(plan) && plan[len(a.Offsets)-1].applied {
		return nil
	}
	after, notice, err := reconcileAgencyOffsets(s.pack, before, plan, a)
	if err != nil {
		return err
	}
	if err := s.applyConfirmedOffsets(ctx, tx, a, plan[:len(a.Offsets)]); err != nil {
		return err
	}
	return s.saveAgencyOffsets(ctx, tx, a, before, after, notice)
}

func (s refundClaims) applyConfirmedOffsets(ctx context.Context, tx pgx.Tx, a InstructionAnswer, confirmed []agencyAllocation) error {
	now := s.clock.Now().UTC()
	for _, line := range confirmed {
		if line.applied {
			continue
		}
		if err := s.applyAgencyOffset(ctx, tx, a, line, now); err != nil {
			return err
		}
	}
	return nil
}

func (s refundClaims) saveAgencyOffsets(ctx context.Context, tx pgx.Tx, a InstructionAnswer,
	before, after RefundClaim, notice []AgencyOffset,
) error {
	lines, err := loadRefundSetOffs(ctx, tx, before)
	if err != nil {
		return err
	}
	before.SetOffs, after.SetOffs = lines, lines
	if err := s.saveAnswer(ctx, tx, a, before, after); err != nil || after.State == RefundClaimStateOffsetting {
		return err
	}
	return s.notifyRefundSetOff(ctx, tx, after, notice, s.clock.Now().UTC())
}

func (s refundClaims) applyAgencyOffset(ctx context.Context, tx pgx.Tx, a InstructionAnswer, line agencyAllocation, at time.Time) error {
	record, found, err := lockInstruction(ctx, tx, Source, a.Message, line.key)
	if err != nil {
		return err
	}
	if !found || record.State != InstructionStateSent {
		return domain.ErrConflict
	}
	if err := recordInstructionAnswer(ctx, tx, record, a, at); err != nil {
		return err
	}
	if err := markAgencyOffset(ctx, tx, record.ID, at); err != nil {
		return err
	}
	return s.reduceAgencyClaim(ctx, tx, line, at, a.EventID)
}

func (s refundClaims) reduceAgencyClaim(ctx context.Context, tx pgx.Tx, line agencyAllocation, at time.Time, eventID string) error {
	row, found, err := loadAgencyClaimForUpdate(ctx, tx, line.claim)
	if err != nil {
		return err
	}
	if !found || row.State != AgencyClaimStateActive || row.AmountOutstandingMinor < line.minor {
		return domain.ErrConflict
	}
	before, err := agencyClaimView(row, s.pack)
	if err != nil {
		return err
	}
	row.AmountOutstandingMinor -= line.minor
	row.Revision++
	row.UpdatedAt = at
	fields := []string{"amount_outstanding", agencyClaimRevisionField}
	if row.AmountOutstandingMinor == 0 {
		row.State = AgencyClaimStateSatisfied
		fields = append(fields, instructionStateField)
		if row.WithdrawalRequestedBy != "" {
			row.WithdrawalRequestedBy = ""
			fields = append(fields, agencyClaimWithdrawalRequestedField)
		}
	}
	if err := updateAgencyClaim(ctx, tx, row); err != nil {
		return err
	}
	after, err := agencyClaimView(row, s.pack)
	if err != nil {
		return err
	}
	return WriteHistory(ctx, tx, s.writer, HistoryChange{
		Record: audit.HistoryRecord{
			Target: row.Reference, TargetKind: agencyClaimTargetKind,
			TargetRevision: row.Revision, PreviousRevision: before.Revision,
			Action: agencyClaimActionOffset, Actor: accountingActor, Channel: audit.ChannelService,
			PreviousState: before.State, NextState: row.State, ChangedFields: fields,
			Purpose: agencyClaimPurpose, BasisReference: row.PackVersion,
			CorrelationReference: eventID, TaxpayerReference: row.Taxpayer,
		},
		Before: before, After: after,
	})
}
