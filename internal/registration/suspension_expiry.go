package registration

import (
	"context"
	"crypto/rand"
	"fmt"
	"strings"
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

func suspensionExtensionReference() string {
	return "suspext-" + strings.ToLower(rand.Text())
}

func suspensionReferralReference() string {
	return "suspref-" + strings.ToLower(rand.Text())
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
		updated, err := s.applySuspensionExtensionTx(ctx, tx, suspensionExtensionInput{
			actor: actor, requestID: requestID, data: data, caseRec: c, req: req, now: now,
		})
		if err != nil {
			return err
		}
		out = updated
		return nil
	})
	if err != nil {
		return SuspensionCase{}, unwrapRefusal(err)
	}
	return out, nil
}

type suspensionExtensionInput struct {
	actor     auth.Principal
	requestID string
	data      typeActionContext
	caseRec   SuspensionCase
	req       SuspensionExtensionRequest
	now       time.Time
}

func (s *Service) applySuspensionExtensionTx(ctx context.Context, tx pgx.Tx, in suspensionExtensionInput) (SuspensionCase, error) {
	actor, requestID, data := in.actor, in.requestID, in.data
	c, req, now := in.caseRec, in.req, in.now
	endDate, evidence, reason, err := parseSuspensionExtensionRequest(req, c, s.pack)
	if err != nil {
		return SuspensionCase{}, refuse(data.partyInfo.Reference, data.partyInfo.Office, err)
	}
	merged := normalizeEvidenceReferences(append(append([]string(nil), c.EvidenceReferences...), evidence...))
	if strings.TrimSpace(reason) == "" {
		reason = suspensionExtensionReason
	}
	updated, err := updateSuspensionCaseEndDate(ctx, tx, c.Reference, c.Revision, endDate, merged, now)
	if err != nil {
		return SuspensionCase{}, err
	}
	if !updated {
		return SuspensionCase{}, refuse(data.partyInfo.Reference, data.partyInfo.Office, ErrStaleRevision)
	}
	extension := SuspensionExtension{
		Reference:          suspensionExtensionReference(),
		CaseReference:      c.Reference,
		PreviousEndDate:    c.EndDate,
		EndDate:            endDate,
		Reason:             reason,
		EvidenceReferences: evidence,
		RecordedBy:         string(actor.ID),
		RecordedAt:         now,
	}
	if err := insertSuspensionExtension(ctx, tx, extension); err != nil {
		return SuspensionCase{}, err
	}
	if err := s.writeHistory(ctx, tx, historyInput{target: data.reg.Reference, revision: data.reg.Revision, action: ActionTypeSuspensionExtended, actor: actor.ID, office: data.partyInfo.Office, previous: data.reg.State, next: data.reg.State, changed: []string{"end_date"}, reason: reason, purpose: taxTypeRegistrationPurpose, channel: channelService, requestID: requestID}); err != nil {
		return SuspensionCase{}, err
	}
	c.EndDate = endDate
	c.EvidenceReferences = merged
	c.Revision++
	c.UpdatedAt = now
	if err := hydrateSuspensionReview(ctx, tx, &c); err != nil {
		return SuspensionCase{}, err
	}
	return c, nil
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
		if err := s.monitorSuspensionExpiryCaseTx(ctx, tx, suspensionMonitorInput{actor: actor, requestID: requestID, day: day, now: now, result: result}, &due[i]); err != nil {
			return err
		}
	}
	return nil
}

type suspensionMonitorInput struct {
	actor     auth.Principal
	requestID string
	day       string
	now       time.Time
	result    *DueWorkResult
}

func (s *Service) monitorSuspensionExpiryCaseTx(ctx context.Context, tx pgx.Tx, in suspensionMonitorInput, c *SuspensionCase) error {
	actor, requestID, day, now, result := in.actor, in.requestID, in.day, in.now, in.result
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
		if err := releaseReservationByHolder(ctx, tx, c.Reference); err != nil {
			return err
		}
		if flagged {
			result.SuspensionReviewFlagsRaised++
			if err := s.writeHistory(ctx, tx, historyInput{target: reg.Reference, revision: reg.Revision, action: ActionTypeSuspensionReviewFlagged, actor: actor.ID, office: partyInfo.Office, previous: reg.State, next: reg.State, changed: []string{"review_flagged"}, reason: suspensionExpiryReviewReason, purpose: taxTypeRegistrationPurpose, channel: channelService, requestID: requestID}); err != nil {
				return err
			}
		}
		return s.ensureSuspensionReviewTaskTx(ctx, tx, now, c, windowKey, result)
	}
	if err := s.ensureSuspensionOwnerWarningTx(ctx, tx, suspensionOwnerWarningInput{
		actor: actor, requestID: requestID, now: now, c: c, reg: reg, partyInfo: partyInfo, windowKey: windowKey, result: result,
	}); err != nil {
		return err
	}
	return s.ensureSuspensionReviewTaskTx(ctx, tx, now, c, windowKey, result)
}

type suspensionOwnerWarningInput struct {
	actor     auth.Principal
	requestID string
	now       time.Time
	c         *SuspensionCase
	reg       TypeRegistration
	partyInfo partyRecord
	windowKey string
	result    *DueWorkResult
}

func (s *Service) ensureSuspensionOwnerWarningTx(ctx context.Context, tx pgx.Tx, in suspensionOwnerWarningInput) error {
	actor, requestID, now := in.actor, in.requestID, in.now
	c, reg, partyInfo := in.c, in.reg, in.partyInfo
	windowKey, result := in.windowKey, in.result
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
	if err := s.recordSuspensionTask(ctx, tx, suspensionTaskRoute{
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

// ReferSuspensionCase records an officer referral for reactivation or closure
// from the expiry review queue and audits the referral on the registration.
func (s *Service) ReferSuspensionCase(ctx context.Context, actor auth.Principal, requestID, reference string,
	req SuspensionReferralRequest) (SuspensionCase, error) {
	if s.store == nil {
		return SuspensionCase{}, fmt.Errorf("refer suspension case: store unavailable")
	}
	target, reason, err := parseSuspensionReferralRequest(req)
	if err != nil {
		return SuspensionCase{}, err
	}
	now := s.clock.Now().UTC()
	var out SuspensionCase
	err = s.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		referralCase, err := s.referSuspensionCaseTx(ctx, tx, suspensionReferralCommand{
			Actor: actor, RequestID: requestID, Reference: reference,
			Revision: req.Revision, Target: target, Reason: reason, Now: now,
		})
		if err != nil {
			return err
		}
		out = referralCase
		return nil
	})
	if err != nil {
		return SuspensionCase{}, unwrapRefusal(err)
	}
	return out, nil
}

func (s *Service) prepareSuspensionReferral(ctx context.Context, tx pgx.Tx, reference string,
	revision *int) (SuspensionCase, typeActionContext, error) {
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
	if revision != nil && *revision != c.Revision {
		return SuspensionCase{}, typeActionContext{}, ErrStaleRevision
	}
	data, err := loadSuspensionContext(ctx, tx, c, false)
	if err != nil {
		return SuspensionCase{}, typeActionContext{}, err
	}
	return c, data, nil
}

type suspensionReferralCommand struct {
	Actor     auth.Principal
	RequestID string
	Reference string
	Revision  *int
	Target    string
	Reason    string
	Now       time.Time
}

func (s *Service) referSuspensionCaseTx(ctx context.Context, tx pgx.Tx,
	cmd suspensionReferralCommand) (SuspensionCase, error) {
	c, data, err := s.prepareSuspensionReferral(ctx, tx, cmd.Reference, cmd.Revision)
	if err != nil {
		return SuspensionCase{}, err
	}
	if err := s.authorizeSuspensionChecker(ctx, tx, cmd.Actor, data); err != nil {
		return SuspensionCase{}, refuse(data.partyInfo.Reference, data.partyInfo.Office, err)
	}
	if c.State != SuspensionCaseStateExecuted || data.reg.State != TypeRegistrationStateSuspended {
		return SuspensionCase{}, refuse(data.partyInfo.Reference, data.partyInfo.Office, ErrStateConflict)
	}
	updated, err := updateSuspensionCaseReviewRevision(ctx, tx, c.Reference, c.Revision, cmd.Now)
	if err != nil {
		return SuspensionCase{}, err
	}
	if !updated {
		return SuspensionCase{}, refuse(data.partyInfo.Reference, data.partyInfo.Office, ErrStaleRevision)
	}
	referral := SuspensionReferral{
		Reference: suspensionReferralReference(), CaseReference: c.Reference,
		Target: cmd.Target, Reason: cmd.Reason, RecordedBy: string(cmd.Actor.ID), RecordedAt: cmd.Now,
	}
	if err := insertSuspensionReferral(ctx, tx, referral); err != nil {
		return SuspensionCase{}, err
	}
	if err := s.writeHistory(ctx, tx, historyInput{target: data.reg.Reference, revision: data.reg.Revision, action: ActionTypeSuspensionReferred, actor: cmd.Actor.ID, office: data.partyInfo.Office, previous: data.reg.State, next: data.reg.State, changed: []string{"referral"}, reason: cmd.Reason, purpose: taxTypeRegistrationPurpose, channel: channelStaff, requestID: cmd.RequestID}); err != nil {
		return SuspensionCase{}, err
	}
	c.Revision++
	c.UpdatedAt = cmd.Now
	if err := hydrateSuspensionReview(ctx, tx, &c); err != nil {
		return SuspensionCase{}, err
	}
	return c, nil
}

// RecordSuspensionReferral is an alias for ReferSuspensionCase.
func (s *Service) RecordSuspensionReferral(ctx context.Context, actor auth.Principal, requestID, reference string,
	req SuspensionReferralRequest) (SuspensionCase, error) {
	return s.ReferSuspensionCase(ctx, actor, requestID, reference, req)
}

func parseSuspensionReferralRequest(req SuspensionReferralRequest) (string, string, error) {
	issues := issueList{}
	rawTarget := ""
	for _, candidate := range []*string{req.Referral, req.Target, req.Outcome} {
		if candidate != nil && strings.TrimSpace(*candidate) != "" {
			rawTarget = strings.TrimSpace(*candidate)
			break
		}
	}
	target := ""
	switch strings.ToLower(rawTarget) {
	case "":
		issues.add("/referral", reasonMissing, "referral outcome is required")
	case SuspensionReferralReactivation, "reactivate", "refer_for_reactivation":
		target = SuspensionReferralReactivation
	case SuspensionReferralClosure, "close", "refer_for_closure":
		target = SuspensionReferralClosure
	default:
		issues.add("/referral", reasonNotAllowed, "referral must be reactivation or closure")
	}
	reason := strings.TrimSpace(parseOptionalReason(req.Reason, &issues))
	if len(issues) > 0 {
		return "", "", validationError(issues)
	}
	if reason == "" {
		reason = suspensionReferralDefaultReason
	}
	return target, reason, nil
}

// SuspensionReviewQueue lists suspensions awaiting officer review in the
// checker's office, including cases inside the configured expiry warning
// window, and records the read in the audit log.
func (s *Service) SuspensionReviewQueue(ctx context.Context, actor auth.Principal, requestID string) ([]SuspensionCase, error) {
	if s.store == nil {
		return nil, fmt.Errorf("suspension review queue: store unavailable")
	}
	if actor.ID == "" || !actor.HasRole(auth.RoleChecker) || !s.validStaffOffice(actor) {
		var outcomeErr error
		err := s.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
			outcomeErr = domain.ErrForbidden
			return s.recordReadDenied(ctx, tx, actor, auditReadInput{office: refusalOffice(actor), requestID: requestID, purpose: audit.PurposeReadSearch, targetKind: refusalTargetSuspensionQueue, reason: refusalReasonForbidden})
		})
		if err != nil {
			return nil, err
		}
		return nil, outcomeErr
	}
	cutoff, err := addSuspensionDays(suspensionToday(s.clock.Now().UTC()), s.suspensionExpiryWarningDays())
	if err != nil {
		return nil, err
	}
	var out []SuspensionCase
	err = s.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		cases, err := loadReviewSuspensionCasesForOffice(ctx, tx, string(actor.Office), cutoff)
		if err != nil {
			return err
		}
		if err := s.recordRead(ctx, tx, actor, auditReadInput{office: string(actor.Office), requestID: requestID, purpose: audit.PurposeReadSearch, targetKind: refusalTargetSuspensionQueue, target: refusalTargetSuspensionQueue, reason: "suspension_review_queue_read"}); err != nil {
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
