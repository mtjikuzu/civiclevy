package registration

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/audit"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/outbox"
)

const (
	refusalTargetSuspensionQueue = "suspension-review-queue"
	suspensionExtensionReason    = "suspension_extension"
)

// suspensionExpiryWarningDays returns the pack lead time for pre-expiry
// warnings, defaulting to the reference pack value when a custom pack leaves
// it unset.
func (s *Service) suspensionExpiryWarningDays() int {
	if s.pack != nil && s.pack.Scheduling.SuspensionExpiryWarningDays > 0 {
		return s.pack.Scheduling.SuspensionExpiryWarningDays
	}
	return defaultSuspensionExpiryWarningDays
}

// ExtendSuspensionCase accepts an extension request for a reason-coded
// suspension when the new end date stays within the reason's duration ceiling
// and any required fresh evidence is present.
func (s *Service) ExtendSuspensionCase(ctx context.Context, actor auth.Principal, requestID, reference string,
	req SuspensionExtensionRequest) (SuspensionCase, error) {
	if s.store == nil {
		return SuspensionCase{}, fmt.Errorf("extend suspension case: store unavailable")
	}
	now := s.clock.Now().UTC()
	var out SuspensionCase
	err := s.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		c, data, err := s.prepareSuspensionExtension(ctx, tx, actor, reference, req)
		if err != nil {
			return err
		}
		endDate, evidence, reason, err := parseSuspensionExtensionRequest(req, c, s.pack)
		if err != nil {
			return refuse(data.partyInfo.Reference, data.partyInfo.Office, err)
		}
		merged := append(append([]string(nil), c.EvidenceReferences...), evidence...)
		merged = normalizeEvidenceReferences(merged)
		updated, err := updateSuspensionCaseEndDate(ctx, tx, c.Reference, c.Revision, endDate, merged, now)
		if err != nil {
			return err
		}
		if !updated {
			return refuse(data.partyInfo.Reference, data.partyInfo.Office, ErrStaleRevision)
		}
		if reason == "" {
			reason = suspensionExtensionReason
		}
		if err := s.writeHistory(ctx, tx, data.reg.Reference, data.reg.Revision, ActionTypeSuspensionExtended,
			actor.ID, data.partyInfo.Office, data.reg.State, data.reg.State, []string{"end_date"},
			reason, taxTypeRegistrationPurpose, channelService, requestID); err != nil {
			return err
		}
		c.EndDate = endDate
		c.EvidenceReferences = merged
		c.Revision++
		c.UpdatedAt = now
		out = c
		return nil
	})
	if err != nil {
		return SuspensionCase{}, unwrapRefusal(err)
	}
	return out, nil
}

func (s *Service) prepareSuspensionExtension(ctx context.Context, tx pgx.Tx, actor auth.Principal,
	reference string, req SuspensionExtensionRequest) (SuspensionCase, typeActionContext, error) {
	c, found, err := loadSuspensionCase(ctx, tx, reference, true)
	if err != nil {
		return SuspensionCase{}, typeActionContext{}, err
	}
	if !found {
		return SuspensionCase{}, typeActionContext{}, &SuspensionCaseNotFoundError{Reference: reference}
	}
	if c.State == SuspensionCaseStateRejected || c.State == SuspensionCaseStateWithdrawn {
		return SuspensionCase{}, typeActionContext{},
			&SuspensionCaseClosedError{Reference: c.Reference, State: c.State}
	}
	data, err := loadSuspensionContext(ctx, tx, c, false)
	if err != nil {
		return SuspensionCase{}, typeActionContext{}, err
	}
	if err := s.authorizeSuspensionChecker(ctx, tx, actor, data); err != nil {
		return SuspensionCase{}, typeActionContext{},
			refuse(data.partyInfo.Reference, data.partyInfo.Office, err)
	}
	if req.Revision != nil && *req.Revision != c.Revision {
		return SuspensionCase{}, typeActionContext{},
			refuse(data.partyInfo.Reference, data.partyInfo.Office, ErrStaleRevision)
	}
	if c.State == SuspensionCaseStateExecuted && data.reg.State != TypeRegistrationStateSuspended {
		return SuspensionCase{}, typeActionContext{},
			refuse(data.partyInfo.Reference, data.partyInfo.Office, ErrStateConflict)
	}
	return c, data, nil
}

// monitorSuspensionExpiryTx warns the owner and case officer in the pack lead
// window before a time-bound suspension expires and flags unresolved
// suspensions for review once their end date arrives.
func (s *Service) monitorSuspensionExpiryTx(ctx context.Context, tx pgx.Tx, actor auth.Principal,
	requestID, day string, now time.Time, result *DueWorkResult) error {
	cutoff, err := addSuspensionDays(day, s.suspensionExpiryWarningDays())
	if err != nil {
		return err
	}
	due, err := loadDueSuspensionExpiryCases(ctx, tx, cutoff)
	if err != nil {
		return err
	}
	for i := range due {
		if err := s.monitorSuspensionExpiryCaseTx(ctx, tx, actor, requestID, day, now, &due[i], result); err != nil {
			return err
		}
	}
	return nil
}

func (s *Service) monitorSuspensionExpiryCaseTx(ctx context.Context, tx pgx.Tx, actor auth.Principal,
	requestID, day string, now time.Time, c *SuspensionCase, result *DueWorkResult) error {
	cmp, err := compareSuspensionDays(day, c.EndDate)
	if err != nil {
		return fmt.Errorf("compare suspension expiry day: %w", err)
	}
	reg, _, partyInfo, found, err := loadSuspensionMonitorTarget(ctx, tx,
		&TypeStatusRequest{Registration: c.Registration})
	if err != nil {
		return err
	}
	if !found {
		return nil
	}
	windowKey := c.EndDate
	if cmp >= 0 {
		flagged, err := flagSuspensionCaseForReview(ctx, tx, c.Reference, now)
		if err != nil {
			return err
		}
		if flagged {
			result.SuspensionReviewFlagsRaised++
			if err := s.writeHistory(ctx, tx, reg.Reference, reg.Revision, ActionTypeSuspensionReviewFlagged,
				actor.ID, partyInfo.Office, reg.State, reg.State, []string{"review_flagged"},
				suspensionExpiryReviewReason, taxTypeRegistrationPurpose, channelService, requestID); err != nil {
				return err
			}
		}
		return s.ensureSuspensionReviewTaskTx(ctx, tx, now, c, windowKey, result)
	}
	if err := s.ensureSuspensionOwnerWarningTx(ctx, tx, actor, requestID, now, c, reg, partyInfo, windowKey, result); err != nil {
		return err
	}
	return s.ensureSuspensionReviewTaskTx(ctx, tx, now, c, windowKey, result)
}

func (s *Service) ensureSuspensionOwnerWarningTx(ctx context.Context, tx pgx.Tx, actor auth.Principal,
	requestID string, now time.Time, c *SuspensionCase, reg TypeRegistration, partyInfo partyRecord,
	windowKey string, result *DueWorkResult) error {
	inserted, err := recordSuspensionExpiryNotice(ctx, tx, c.Reference, SuspensionExpiryNoticeOwnerWarning, windowKey, now)
	if err != nil || !inserted {
		return err
	}
	if _, err := outbox.AppendSuspensionNotice(ctx, tx, outbox.SuspensionNotice{
		CaseReference: c.Reference,
		Registration:  reg.Reference,
		TaxType:       c.TaxType,
		Recipient:     partyInfo.Owner,
		Kind:          outbox.ActionSuspensionExpiryWarning,
		Reference:     windowKey,
		Reason:        suspensionExpiryWarningReason,
		Actor:         string(actor.ID),
		Office:        officeOr(partyInfo.Office, fallbackOffice),
		RequestID:     requestID,
		Time:          now,
	}); err != nil {
		return err
	}
	result.SuspensionWarningsSent++
	return nil
}

func (s *Service) ensureSuspensionReviewTaskTx(ctx context.Context, tx pgx.Tx, now time.Time,
	c *SuspensionCase, windowKey string, result *DueWorkResult) error {
	inserted, err := recordSuspensionExpiryNotice(ctx, tx, c.Reference, SuspensionExpiryNoticeOfficerReview, windowKey, now)
	if err != nil || !inserted {
		return err
	}
	deadline := now.Add(time.Duration(s.suspensionTaskSLADays()) * 24 * time.Hour)
	if err := recordSuspensionTask(ctx, tx, suspensionTaskRoute{
		ClearanceReference: "sc-expiry-" + c.Reference + "-" + windowKey,
		CaseReference:      c.Reference,
		RetryKey:           "suspension_expiry_review:" + windowKey,
		Destination:        SuspensionDestinationCaseOfficer,
		Action:             SuspensionTaskActionExpiryReview,
		Deadline:           deadline,
		Now:                now,
	}); err != nil {
		return err
	}
	result.SuspensionReviewTasksCreated++
	return nil
}

// SuspensionReviewQueue lists suspensions flagged for review in the checker's
// office and records the read in the audit log.
func (s *Service) SuspensionReviewQueue(ctx context.Context, actor auth.Principal, requestID string) ([]SuspensionCase, error) {
	if s.store == nil {
		return nil, fmt.Errorf("suspension review queue: store unavailable")
	}
	if actor.ID == "" || !actor.HasRole(auth.RoleChecker) || !s.validStaffOffice(actor) {
		var outcomeErr error
		err := s.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
			outcomeErr = domain.ErrForbidden
			return s.recordReadDenied(ctx, tx, actor, refusalOffice(actor), requestID,
				audit.PurposeReadSearch, refusalTargetSuspensionQueue, "forbidden")
		})
		if err != nil {
			return nil, err
		}
		return nil, outcomeErr
	}
	var out []SuspensionCase
	err := s.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		cases, err := loadFlaggedSuspensionCasesForOffice(ctx, tx, string(actor.Office))
		if err != nil {
			return err
		}
		if err := s.recordRead(ctx, tx, actor, string(actor.Office), requestID,
			audit.PurposeReadSearch, refusalTargetSuspensionQueue,
			refusalTargetSuspensionQueue, "suspension_review_queue_read"); err != nil {
			return err
		}
		out = cases
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}
