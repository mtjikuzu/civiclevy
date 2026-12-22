package registration

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/audit"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/party"
)

const emergencyKind = "emergency_grant"
const grantIssued = "emergency_grant_issued"
const grantUsed = "emergency_grant_used"

type emergencyRequestBody struct {
	Officer       string    `json:"officer"`
	Action        string    `json:"action"`
	Purpose       string    `json:"purpose"`
	Justification string    `json:"justification"`
	ExpiresAt     time.Time `json:"expires_at"`
}

type emergencyGrant struct {
	Reference string    `json:"reference"`
	IssuedAt  time.Time `json:"issued_at"`
	ExpiresAt time.Time `json:"expires_at"`
}

type emergencyUse struct{ reference, purpose string }

func (s *Service) issueEmergencyGrant(ctx context.Context, actor auth.Principal, requestID, tin string, req emergencyRequestBody) (emergencyGrant, error) {
	req.Officer = strings.TrimSpace(req.Officer)
	req.Purpose = strings.TrimSpace(req.Purpose)
	req.Justification = strings.TrimSpace(req.Justification)
	tin = s.pack.TINRule().SearchTIN(tin)
	var grant emergencyGrant
	var denied error
	err := s.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		info, taxpayer, found, err := queryPartyByTIN(ctx, tx, tin, true)
		if err != nil {
			return err
		}
		now := s.clock.Now().UTC().Truncate(time.Microsecond)
		req.ExpiresAt = req.ExpiresAt.UTC().Truncate(time.Microsecond)
		denied = s.checkEmergencyIssue(actor, info, found, req, now)
		if denied != nil {
			return s.recordActionFailed(ctx, tx, actor, actionFailedInput{
				office:    refusalOffice(actor),
				requestID: requestID,
				purpose:   grantIssued,
				target:    emergencyKind,
				reason:    refusalReason(denied),
			})
		}
		grant = emergencyGrant{Reference: generatedAuthorityReference("eg_"), IssuedAt: now, ExpiresAt: req.ExpiresAt}
		if err := insertEmergencyGrant(ctx, tx, grant, req, string(actor.ID), taxpayer.Reference, s.pack.Edition); err != nil {
			return err
		}
		return s.auditEmergencyIssue(ctx, tx, actor, requestID, grant.Reference, req.Purpose)
	})
	if err != nil {
		return emergencyGrant{}, err
	}
	return grant, denied
}

func (s *Service) checkEmergencyIssue(actor auth.Principal, info partyRecord, found bool, req emergencyRequestBody, now time.Time) error {
	if actor.ID == "" || !actor.HasRole(auth.RoleSupervisor) || string(actor.ID) == req.Officer {
		return domain.ErrForbidden
	}
	if !found || !s.assignmentMatches(actor, info.Office, info.segment) {
		return domain.ErrNotFound
	}
	var issues issueList
	for _, field := range []struct{ path, value string }{{"/officer", req.Officer}, {"/purpose", req.Purpose}, {"/justification", req.Justification}} {
		if field.value == "" {
			issues = append(issues, party.FieldIssue{Pointer: field.path, Reason: "required", Detail: "A nonblank value is required."})
		}
	}
	if req.Action != "read" {
		issues = append(issues, party.FieldIssue{Pointer: "/action", Reason: "unsupported", Detail: "Only dossier reads are supported."})
	}
	if !now.Before(req.ExpiresAt) || req.ExpiresAt.After(now.Add(time.Duration(s.pack.RegistryAccess.EmergencyMinutes)*time.Minute)) {
		issues = append(issues, party.FieldIssue{Pointer: "/expires_at", Reason: "invalid_expiry", Detail: "Expiry must be in the permitted future window."})
	}
	if len(issues) > 0 {
		return validationError(issues)
	}
	return nil
}

func (s *Service) auditEmergencyIssue(ctx context.Context, tx pgx.Tx, actor auth.Principal, requestID, ref, purpose string) error {
	if err := s.audit.Write(ctx, tx, audit.Record{
		Actor:      actor.ID,
		Office:     string(actor.Office),
		RequestID:  requestID,
		Action:     grantIssued,
		Target:     ref,
		TargetKind: emergencyKind,
		Outcome:    audit.OutcomeSuccess,
		Reason:     grantIssued,
		Purpose:    purpose,
		Channel:    audit.ChannelStaff,
	}); err != nil {
		return err
	}
	if err := s.audit.WriteMutation(ctx, tx, audit.MutationRecord{
		Target:               ref,
		TargetKind:           emergencyKind,
		TargetRevision:       1,
		Action:               grantIssued,
		Outcome:              audit.OutcomeSuccess,
		Purpose:              purpose,
		CorrelationReference: requestID,
		VersionReference:     ref,
		Context:              audit.MutationContextFor(ctx, actor.ID, audit.ChannelStaff, grantIssued),
	}); err != nil {
		return err
	}
	return s.alertSecurity(grantIssued, ref)
}

func (s *Service) alertSecurity(event, ref string) error {
	if !s.sendNotice(channelEmail, s.pack.RegistryAccess.SecurityRecipient, event+" "+ref) {
		return errors.New("security notification failed")
	}
	return nil
}

func (s *Service) useEmergencyGrant(ctx context.Context, tx pgx.Tx, actor auth.Principal, requestID, party, taxpayer string, use emergencyUse) (error, error) {
	issued, expires, found, err := emergencyWindow(ctx, tx, use, string(actor.ID), taxpayer)
	if err != nil {
		return nil, err
	}
	now := s.clock.Now()
	event := audit.Event{
		Actor:       actor.ID,
		Office:      string(actor.Office),
		Correlation: requestID,
		Channel:     audit.ChannelStaff,
		TargetKind:  refusalTargetLookup,
		Target:      refusalTargetLookup,
		Purpose:     audit.PurposeReadDetail,
		Reason:      "emergency_grant_denied",
	}
	if !found || now.Before(issued) {
		return domain.ErrNotFound, s.audit.RecordReadDenied(ctx, tx, event)
	}
	event.Purpose = use.purpose
	event.Scope = use.reference
	if !now.Before(expires) {
		event.Reason = "emergency_grant_expired"
		return domain.ErrNotFound, s.audit.RecordReadDenied(ctx, tx, event)
	}
	event.Target = party
	event.Reason = grantUsed
	if err := s.audit.RecordRead(ctx, tx, event); err != nil {
		return nil, err
	}
	return nil, s.alertSecurity(grantUsed, use.reference)
}
