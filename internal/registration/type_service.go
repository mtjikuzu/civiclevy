package registration

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/party"
)

const (
	refusalTargetDueWork      = "due-work"
	membershipReadAuditReason = "type_membership_read"
	datePointer               = "/date"
	reasonInvalidDate         = "invalid_format"
	detailInvalidDate         = "must be a valid date in YYYY-MM-DD format"
	channelSelfService        = "self_service"
)

type typeActionContext struct {
	partyInfo partyRecord
	taxpayer  TaxpayerSummary
	reg       TypeRegistration
}

func (s *Service) executeTypeRegistrationAction(ctx context.Context, actor auth.Principal, requestID string,
	fn func(context.Context, pgx.Tx) (TypeRegistration, error)) (TypeRegistration, error) {
	var out TypeRegistration
	var outcomeErr error
	err := s.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		reg, err := fn(ctx, tx)
		if err == nil {
			out = reg
			return nil
		}
		var ref refusal
		if !errors.As(err, &ref) {
			return err
		}
		if !ref.skipAudit {
			office := ref.office
			if office == "" {
				office = refusalOffice(actor)
			}
			if auditErr := s.audit.Refusal(ctx, tx, actor.ID, office, requestID, ref.target, refusalReason(ref.cause)); auditErr != nil {
				return auditErr
			}
		}
		outcomeErr = ref.cause
		return nil
	})
	if err != nil {
		return TypeRegistration{}, err
	}
	if outcomeErr != nil {
		return TypeRegistration{}, outcomeErr
	}
	if err := hydrateTypeRegistration(ctx, s.store, &out); err != nil {
		return TypeRegistration{}, err
	}
	return out, nil
}

func (s *Service) loadTypeActionContext(ctx context.Context, tx pgx.Tx, tin, reference string) (typeActionContext, error) {
	if tin != "" {
		if !s.pack.TINRule().ValidTIN(tin) {
			return typeActionContext{}, refuse(refusalTargetTypeRegistration, "",
				validationError(issueList{{Pointer: tinPointer, Reason: reasonInvalidFormat, Detail: detailInvalidTIN}}))
		}
		partyInfo, taxpayer, found, err := loadPartyByTIN(ctx, tx, tin)
		if err != nil {
			return typeActionContext{}, err
		}
		if !found {
			return typeActionContext{}, refuse(refusalTargetTypeRegistration, "", domain.ErrNotFound)
		}
		reg, found, err := loadTypeRegistrationForTaxpayer(ctx, tx, taxpayer.Reference, reference, true)
		if err != nil {
			return typeActionContext{}, err
		}
		if !found {
			return typeActionContext{}, refuse(partyInfo.Reference, partyInfo.Office, domain.ErrNotFound)
		}
		return typeActionContext{partyInfo: partyInfo, taxpayer: taxpayer, reg: reg}, nil
	}
	reg, found, err := loadTypeRegistrationByReference(ctx, tx, reference, true)
	if err != nil {
		return typeActionContext{}, err
	}
	if !found {
		return typeActionContext{}, refuse(refusalTargetTypeRegistration, "", domain.ErrNotFound)
	}
	taxpayer, found, err := loadTaxpayerByReference(ctx, tx, reg.Taxpayer)
	if err != nil {
		return typeActionContext{}, err
	}
	if !found {
		return typeActionContext{}, refuse(refusalTargetTypeRegistration, "", domain.ErrNotFound)
	}
	partyInfo, found, err := loadPartyByReference(ctx, tx, taxpayer.Party, false)
	if err != nil {
		return typeActionContext{}, err
	}
	if !found {
		return typeActionContext{}, refuse(refusalTargetTypeRegistration, "", domain.ErrNotFound)
	}
	return typeActionContext{partyInfo: partyInfo, taxpayer: taxpayer, reg: reg}, nil
}

func parseOptionalTypeRevision(value *int, issues *issueList) int {
	if value == nil {
		return 0
	}
	if *value < 1 {
		issues.add("/revision", "invalid", "revision must be a positive integer")
		return 0
	}
	return *value
}

func parseTypeActionRequest(revision *int, reasonValue *string, requiredReason bool, reg TypeRegistration) (string, error) {
	issues := issueList{}
	revisionValue := parseOptionalTypeRevision(revision, &issues)
	var reason string
	if requiredReason {
		reason = parseRequiredReason(reasonValue, &issues)
	} else {
		reason = parseOptionalReason(reasonValue, &issues)
	}
	if len(issues) > 0 {
		return "", validationError(issues)
	}
	if revisionValue != 0 && revisionValue != reg.Revision {
		return "", ErrStaleRevision
	}
	return reason, nil
}

func (s *Service) authorizedTypeCheckerAction(ctx context.Context, tx pgx.Tx, actor auth.Principal,
	tin, reference string) (typeActionContext, error) {
	if actor.ID == "" {
		return typeActionContext{}, refuse(refusalTargetTypeRegistration, "", domain.ErrForbidden)
	}
	data, err := s.loadTypeActionContext(ctx, tx, tin, reference)
	if err != nil {
		return typeActionContext{}, err
	}
	if err := s.typeCheckerError(ctx, tx, actor, data.partyInfo, data.reg.Reference); err != nil {
		return typeActionContext{}, refuse(data.partyInfo.Reference, data.partyInfo.Office, err)
	}
	return data, nil
}

func (s *Service) typeCheckerError(ctx context.Context, tx pgx.Tx, actor auth.Principal, partyInfo partyRecord, regRef string) error {
	contributors, err := loadTypeRegistrationContributors(ctx, tx, regRef)
	if err != nil {
		return err
	}
	return s.authorizeChecker(actor, Application{Office: partyInfo.Office}, contributors)
}

func (s *Service) authorizeTypeOperator(ctx context.Context, tx pgx.Tx, actor auth.Principal, partyInfo partyRecord, regRef string) error {
	if actor.ID == "" {
		return domain.ErrForbidden
	}
	if actor.HasRole(auth.RoleService) {
		if actor.Office != "" && !actor.OfficeScoped(actor.Office) {
			return domain.ErrForbidden
		}
		return nil
	}
	return s.typeCheckerError(ctx, tx, actor, partyInfo, regRef)
}

func (s *Service) typeEligibilityIssues(ctx context.Context, tx pgx.Tx, reg TypeRegistration, day string) ([]party.FieldIssue, error) {
	taxpayer, found, err := loadTaxpayerByReference(ctx, tx, reg.Taxpayer)
	if err != nil {
		return nil, err
	}
	if !found {
		return nil, domain.ErrConflict
	}
	if taxpayer.Status != "active" {
		return []party.FieldIssue{{Pointer: "/taxpayer", Reason: "inactive", Detail: "taxpayer is not active"}}, nil
	}
	partyInfo, found, err := loadPartyByReference(ctx, tx, taxpayer.Party, false)
	if err != nil {
		return nil, err
	}
	if !found {
		return nil, domain.ErrConflict
	}
	profile, found, err := loadPartyProfile(ctx, tx, partyInfo.Reference, partyInfo.Revision)
	if err != nil {
		return nil, err
	}
	if !found {
		return nil, domain.ErrConflict
	}
	choices := []countrypack.TaxChoice{{
		Type: reg.Type, RequestedStart: reg.RequestedStart, Voluntary: reg.Voluntary,
	}}
	return party.RecheckTaxChoices(profile, choices, s.pack, day), nil
}

func effectiveStartForApproval(requestedStart, today string) string {
	if requestedStart > today {
		return requestedStart
	}
	return today
}

func (s *Service) recordTypeDecision(ctx context.Context, tx pgx.Tx, reg TypeRegistration, office, action string,
	actor domain.PrincipalID, reason string, now time.Time) error {
	packVersion := reg.PackVersion
	if packVersion == "" {
		packVersion = s.pack.Edition
	}
	return insertTypeRegistrationDecision(ctx, tx, Decision{
		Target: reg.Reference, Revision: reg.Revision, Action: action,
		Actor: string(actor), Office: officeOr(office, fallbackOffice), Reason: reason,
		RecordedAt: now, PackVersion: packVersion,
	})
}

// ApproveTypeRegistration records an independent checker approval of a pending
// type request, immediately activating it when its effective start has arrived.
func (s *Service) ApproveTypeRegistration(ctx context.Context, actor auth.Principal, requestID, tin, reference string,
	req ApproveRequest) (TypeRegistration, error) {
	now := s.clock.Now().UTC()
	today := now.Format("2006-01-02")
	return s.executeTypeRegistrationAction(ctx, actor, requestID, func(ctx context.Context, tx pgx.Tx) (TypeRegistration, error) {
		return s.approveTypeRegistrationCore(ctx, tx, actor, requestID, tin, reference, req, now, today)
	})
}

func (s *Service) approveTypeRegistrationCore(ctx context.Context, tx pgx.Tx, actor auth.Principal, requestID,
	tin, reference string, req ApproveRequest, now time.Time, today string) (TypeRegistration, error) {
	data, err := s.authorizedTypeCheckerAction(ctx, tx, actor, tin, reference)
	if err != nil {
		return TypeRegistration{}, err
	}
	reason, err := parseTypeActionRequest(req.Revision, req.Reason, false, data.reg)
	if err != nil {
		return TypeRegistration{}, refuse(data.partyInfo.Reference, data.partyInfo.Office, err)
	}
	if data.reg.State != TypeRegistrationStatePending ||
		(data.reg.PackVersion != "" && data.reg.PackVersion != s.pack.Edition) {
		return TypeRegistration{}, refuse(data.partyInfo.Reference, data.partyInfo.Office,
			domain.NewError(domain.CodeConflict, "type registration cannot be approved"))
	}
	if err := s.recheckTypeApprovalEligibility(ctx, tx, data, today); err != nil {
		return TypeRegistration{}, err
	}
	effectiveStart := effectiveStartForApproval(data.reg.RequestedStart, today)
	approved, err := approveTypeRegistration(ctx, tx, data.reg.Reference, data.reg.Revision, effectiveStart, now)
	if err != nil {
		return TypeRegistration{}, err
	}
	if !approved {
		return TypeRegistration{}, refuse(data.partyInfo.Reference, data.partyInfo.Office, ErrStateConflict)
	}
	if err := s.writeHistory(ctx, tx, data.reg.Reference, data.reg.Revision, ActionTypeRegistrationApproved,
		actor.ID, data.partyInfo.Office, TypeRegistrationStatePending, TypeRegistrationStateApproved,
		[]string{fieldState, fieldEffectiveStart}, reason, taxTypeRegistrationPurpose, channelStaff, requestID); err != nil {
		return TypeRegistration{}, err
	}
	if err := s.recordTypeDecision(ctx, tx, data.reg, data.partyInfo.Office, DecisionApproved,
		actor.ID, reason, now); err != nil {
		return TypeRegistration{}, err
	}
	data.reg.State = TypeRegistrationStateApproved
	data.reg.EffectiveStart = effectiveStart
	data.reg.UpdatedAt = now
	if effectiveStart <= today {
		if _, err := s.activateTypeRegistrationTx(ctx, tx, &data.reg, actor.ID, data.partyInfo.Office,
			channelService, today, now, requestID); err != nil {
			return TypeRegistration{}, err
		}
	}
	return data.reg, nil
}

func (s *Service) recheckTypeApprovalEligibility(ctx context.Context, tx pgx.Tx, data typeActionContext, today string) error {
	eligibility, err := s.typeEligibilityIssues(ctx, tx, data.reg, today)
	if err != nil {
		return refuse(data.partyInfo.Reference, data.partyInfo.Office, err)
	}
	if len(eligibility) > 0 {
		return refuse(data.partyInfo.Reference, data.partyInfo.Office, validationError(issueList(eligibility)))
	}
	return nil
}

// RejectTypeRegistration records an independent checker rejection of a pending
// type request, preserving earlier decisions and releasing the reservation.
func (s *Service) RejectTypeRegistration(ctx context.Context, actor auth.Principal, requestID, tin, reference string,
	req ReasonRequest) (TypeRegistration, error) {
	now := s.clock.Now().UTC()
	return s.executeTypeRegistrationAction(ctx, actor, requestID, func(ctx context.Context, tx pgx.Tx) (TypeRegistration, error) {
		if actor.ID == "" {
			return TypeRegistration{}, refuse(refusalTargetTypeRegistration, "", domain.ErrForbidden)
		}
		data, err := s.loadTypeActionContext(ctx, tx, tin, reference)
		if err != nil {
			return TypeRegistration{}, err
		}
		if err := s.typeCheckerError(ctx, tx, actor, data.partyInfo, data.reg.Reference); err != nil {
			return TypeRegistration{}, refuse(data.partyInfo.Reference, data.partyInfo.Office, err)
		}
		issues := issueList{}
		revision := parseOptionalTypeRevision(req.Revision, &issues)
		reason := parseRequiredReason(req.Reason, &issues)
		if len(issues) > 0 {
			return TypeRegistration{}, refuse(data.partyInfo.Reference, data.partyInfo.Office, validationError(issues))
		}
		if revision != 0 && revision != data.reg.Revision {
			return TypeRegistration{}, refuse(data.partyInfo.Reference, data.partyInfo.Office, ErrStaleRevision)
		}
		event, ok := TypeRegistrationTransition(data.reg.State, TypeRegistrationStateRejected)
		if !ok {
			return TypeRegistration{}, refuse(data.partyInfo.Reference, data.partyInfo.Office, ErrStateConflict)
		}
		updated, err := transitionTypeRegistrationState(ctx, tx, data.reg.Reference, data.reg.Revision,
			data.reg.State, TypeRegistrationStateRejected, now)
		if err != nil {
			return TypeRegistration{}, err
		}
		if !updated {
			return TypeRegistration{}, refuse(data.partyInfo.Reference, data.partyInfo.Office, ErrStateConflict)
		}
		if err := s.writeHistory(ctx, tx, data.reg.Reference, data.reg.Revision, event.Action,
			actor.ID, data.partyInfo.Office, event.PreviousState, event.NextState, event.ChangedFields,
			reason, taxTypeRegistrationPurpose, channelStaff, requestID); err != nil {
			return TypeRegistration{}, err
		}
		if err := s.recordTypeDecision(ctx, tx, data.reg, data.partyInfo.Office, DecisionRejected,
			actor.ID, reason, now); err != nil {
			return TypeRegistration{}, err
		}
		data.reg.State = TypeRegistrationStateRejected
		data.reg.UpdatedAt = now
		return data.reg, nil
	})
}

// WithdrawTypeRegistration cancels a pending type request with a reason while
// preserving the request and its decision history.
func (s *Service) WithdrawTypeRegistration(ctx context.Context, actor auth.Principal, requestID, tin, reference string,
	req ReasonRequest) (TypeRegistration, error) {
	now := s.clock.Now().UTC()
	return s.executeTypeRegistrationAction(ctx, actor, requestID, func(ctx context.Context, tx pgx.Tx) (TypeRegistration, error) {
		if actor.ID == "" {
			return TypeRegistration{}, refuse(refusalTargetTypeRegistration, "", domain.ErrForbidden)
		}
		data, err := s.loadTypeActionContext(ctx, tx, tin, reference)
		if err != nil {
			return TypeRegistration{}, err
		}
		if err := s.authorizeTypeRequest(actor, data.partyInfo); err != nil {
			return TypeRegistration{}, refuse(data.partyInfo.Reference, data.partyInfo.Office, err)
		}
		issues := issueList{}
		revision := parseOptionalTypeRevision(req.Revision, &issues)
		reason := parseRequiredReason(req.Reason, &issues)
		if len(issues) > 0 {
			return TypeRegistration{}, refuse(data.partyInfo.Reference, data.partyInfo.Office, validationError(issues))
		}
		if revision != 0 && revision != data.reg.Revision {
			return TypeRegistration{}, refuse(data.partyInfo.Reference, data.partyInfo.Office, ErrStaleRevision)
		}
		event, ok := TypeRegistrationTransition(data.reg.State, TypeRegistrationStateCancelled)
		if !ok || data.reg.State != TypeRegistrationStatePending {
			return TypeRegistration{}, refuse(data.partyInfo.Reference, data.partyInfo.Office, ErrStateConflict)
		}
		updated, err := transitionTypeRegistrationState(ctx, tx, data.reg.Reference, data.reg.Revision,
			data.reg.State, TypeRegistrationStateCancelled, now)
		if err != nil {
			return TypeRegistration{}, err
		}
		if !updated {
			return TypeRegistration{}, refuse(data.partyInfo.Reference, data.partyInfo.Office, ErrStateConflict)
		}
		channel := typeRequestChannel(actor, data.partyInfo)
		if err := s.writeHistory(ctx, tx, data.reg.Reference, data.reg.Revision, event.Action,
			actor.ID, data.partyInfo.Office, event.PreviousState, event.NextState, event.ChangedFields,
			reason, taxTypeRegistrationPurpose, channel, requestID); err != nil {
			return TypeRegistration{}, err
		}
		if err := s.recordTypeDecision(ctx, tx, data.reg, data.partyInfo.Office, DecisionWithdrawn,
			actor.ID, reason, now); err != nil {
			return TypeRegistration{}, err
		}
		data.reg.State = TypeRegistrationStateCancelled
		data.reg.UpdatedAt = now
		return data.reg, nil
	})
}

// ActivateTypeRegistration completes an approved, due type registration once.
func (s *Service) ActivateTypeRegistration(ctx context.Context, actor auth.Principal, requestID, tin, reference string,
	req ApproveRequest) (TypeRegistration, error) {
	now := s.clock.Now().UTC()
	today := now.Format("2006-01-02")
	return s.executeTypeRegistrationAction(ctx, actor, requestID, func(ctx context.Context, tx pgx.Tx) (TypeRegistration, error) {
		if actor.ID == "" {
			return TypeRegistration{}, refuse(refusalTargetTypeRegistration, "", domain.ErrForbidden)
		}
		data, err := s.loadTypeActionContext(ctx, tx, tin, reference)
		if err != nil {
			return TypeRegistration{}, err
		}
		if err := s.authorizeTypeOperator(ctx, tx, actor, data.partyInfo, data.reg.Reference); err != nil {
			return TypeRegistration{}, refuse(data.partyInfo.Reference, data.partyInfo.Office, err)
		}
		issues := issueList{}
		revision := parseOptionalTypeRevision(req.Revision, &issues)
		if len(issues) > 0 {
			return TypeRegistration{}, refuse(data.partyInfo.Reference, data.partyInfo.Office, validationError(issues))
		}
		if revision != 0 && revision != data.reg.Revision {
			return TypeRegistration{}, refuse(data.partyInfo.Reference, data.partyInfo.Office, ErrStaleRevision)
		}
		if data.reg.State != TypeRegistrationStateApproved {
			return TypeRegistration{}, refuse(data.partyInfo.Reference, data.partyInfo.Office, ErrStateConflict)
		}
		if data.reg.EffectiveStart == "" || data.reg.EffectiveStart > today {
			return TypeRegistration{}, refuse(data.partyInfo.Reference, data.partyInfo.Office,
				domain.NewError(domain.CodeConflict, "type registration is not due for activation"))
		}
		activated, err := s.activateTypeRegistrationTx(ctx, tx, &data.reg, actor.ID, data.partyInfo.Office,
			channelService, today, now, requestID)
		if err != nil {
			return TypeRegistration{}, err
		}
		if !activated {
			return TypeRegistration{}, refuse(data.partyInfo.Reference, data.partyInfo.Office,
				domain.NewError(domain.CodeConflict, "type activation is blocked"))
		}
		return data.reg, nil
	})
}

func (s *Service) activateTypeRegistrationTx(ctx context.Context, tx pgx.Tx, reg *TypeRegistration,
	actor domain.PrincipalID, office, channel, day string, now time.Time, requestID string) (bool, error) {
	event, ok := TypeRegistrationTransition(TypeRegistrationStateApproved, TypeRegistrationStateActive)
	if !ok {
		return false, ErrStateConflict
	}
	eligibility, err := s.typeEligibilityIssues(ctx, tx, *reg, day)
	if err != nil {
		if errors.Is(err, domain.ErrConflict) {
			eligibility = []party.FieldIssue{{Pointer: "/taxpayer", Reason: "missing", Detail: "taxpayer or party is missing"}}
		} else {
			return false, err
		}
	}
	if len(eligibility) > 0 {
		blockReason := activationBlockReason(eligibility)
		inserted, err := insertActivationBlockIfNew(ctx, tx, reg.Reference, day, blockReason, now)
		if err != nil {
			return false, err
		}
		if inserted {
			if err := s.writeHistory(ctx, tx, reg.Reference, reg.Revision, ActionTypeRegistrationActivationBlocked,
				actor, office, TypeRegistrationStateApproved, TypeRegistrationStateApproved, nil,
				blockReason, taxTypeRegistrationPurpose, channel, requestID); err != nil {
				return false, err
			}
			if err := s.recordTypeDecision(ctx, tx, *reg, office, DecisionBlocked, actor, blockReason, now); err != nil {
				return false, err
			}
		}
		return false, nil
	}
	frequency, firstPeriod := s.pack.ActivationSchedule(reg.Type, day)
	updated, err := activateTypeRegistrationRow(ctx, tx, reg.Reference, reg.Revision, day, frequency, firstPeriod, now)
	if err != nil {
		return false, err
	}
	if !updated {
		return false, ErrStateConflict
	}
	if err := s.writeHistory(ctx, tx, reg.Reference, reg.Revision, event.Action,
		actor, office, event.PreviousState, event.NextState, event.ChangedFields,
		"", taxTypeRegistrationPurpose, channel, requestID); err != nil {
		return false, err
	}
	reg.State = TypeRegistrationStateActive
	reg.EffectiveStart = day
	reg.Frequency = frequency
	reg.FirstPeriodStart = firstPeriod
	reg.UpdatedAt = now
	return true, nil
}

func activationBlockReason(issues []party.FieldIssue) string {
	reasons := make([]string, 0, len(issues))
	for _, issue := range issues {
		if strings.TrimSpace(issue.Reason) != "" {
			reasons = append(reasons, issue.Reason)
		}
	}
	if len(reasons) == 0 {
		return "activation_blocked"
	}
	return strings.Join(dedupeStrings(reasons), ",")
}

// MembershipAsOf returns only activated memberships whose effective interval
// covers day. An empty day defaults to the clock's current day.
func (s *Service) MembershipAsOf(ctx context.Context, actor auth.Principal, requestID, tin, day string) ([]TypeRegistration, error) {
	if day == "" {
		day = s.clock.Now().UTC().Format("2006-01-02")
	}
	var out []TypeRegistration
	var outcomeErr error
	err := s.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		registrations, err := s.membershipAsOfCore(ctx, tx, actor, requestID, tin, day)
		if err == nil {
			out = registrations
			return nil
		}
		var ref refusal
		if !errors.As(err, &ref) {
			return err
		}
		if !ref.skipAudit {
			office := ref.office
			if office == "" {
				office = refusalOffice(actor)
			}
			if auditErr := s.audit.Refusal(ctx, tx, actor.ID, office, requestID, ref.target, refusalReason(ref.cause)); auditErr != nil {
				return auditErr
			}
		}
		outcomeErr = ref.cause
		return nil
	})
	if err != nil {
		return nil, err
	}
	if outcomeErr != nil {
		return nil, outcomeErr
	}
	return out, nil
}

func (s *Service) membershipAsOfCore(ctx context.Context, tx pgx.Tx, actor auth.Principal, requestID, tin, day string) ([]TypeRegistration, error) {
	if actor.ID == "" {
		return nil, refuse(refusalTargetTypeRegistration, "", domain.ErrForbidden)
	}
	if !validDay(day) {
		return nil, refuse(refusalTargetTypeRegistration, string(actor.Office),
			validationError(issueList{{Pointer: datePointer, Reason: reasonInvalidDate, Detail: detailInvalidDate}}))
	}
	if !s.pack.TINRule().ValidTIN(tin) {
		return nil, refuse(refusalTargetTypeRegistration, string(actor.Office),
			validationError(issueList{{Pointer: tinPointer, Reason: reasonInvalidFormat, Detail: detailInvalidTIN}}))
	}
	partyInfo, _, found, err := loadPartyByTIN(ctx, tx, tin)
	if err != nil {
		return nil, err
	}
	if !found {
		return nil, refuse(refusalTargetTypeRegistration, refusalOffice(actor), domain.ErrNotFound)
	}
	if err := s.authorizeTaxChoiceRead(actor, partyInfo); err != nil {
		return nil, refuse(partyInfo.Reference, officeOr(string(actor.Office), refusalOffice(actor)), err)
	}
	taxpayer, found, err := loadTaxpayerByParty(ctx, tx, partyInfo.Reference)
	if err != nil {
		return nil, err
	}
	if !found {
		return nil, refuse(partyInfo.Reference, partyInfo.Office, domain.ErrNotFound)
	}
	registrations, err := loadDatedMemberships(ctx, tx, taxpayer.Reference, day)
	if err != nil {
		return nil, err
	}
	for i := range registrations {
		if err := hydrateTypeRegistration(ctx, tx, &registrations[i]); err != nil {
			return nil, err
		}
	}
	if err := s.audit.ProtectedRead(ctx, tx, actor.ID, partyInfo.Office, requestID, partyInfo.Reference, membershipReadAuditReason); err != nil {
		return nil, err
	}
	return registrations, nil
}

// ListDatedMemberships is an alias for MembershipAsOf.
func (s *Service) ListDatedMemberships(ctx context.Context, actor auth.Principal, requestID, tin, day string) ([]TypeRegistration, error) {
	return s.MembershipAsOf(ctx, actor, requestID, tin, day)
}

func validDay(day string) bool {
	parsed, err := time.Parse("2006-01-02", day)
	return err == nil && parsed.Format("2006-01-02") == day
}

func (s *Service) authorizeDueWork(actor auth.Principal) error {
	if actor.ID == "" {
		return domain.ErrForbidden
	}
	if actor.HasRole(auth.RoleService) {
		if actor.Office != "" && !actor.OfficeScoped(actor.Office) {
			return domain.ErrForbidden
		}
		return nil
	}
	if actor.HasAnyRole(auth.RoleMaker, auth.RoleChecker) && s.validStaffOffice(actor) {
		return nil
	}
	return domain.ErrForbidden
}

// RunDueWork completes every approved type registration whose effective start
// has arrived on the requested day (default today). It is safe to run
// repeatedly and concurrently: already-active rows are never selected and
// each transition is state-guarded.
func (s *Service) RunDueWork(ctx context.Context, actor auth.Principal, requestID string, req DueWorkRequest) (DueWorkResult, error) {
	now := s.clock.Now().UTC()
	var out DueWorkResult
	var outcomeErr error
	err := s.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		result, err := s.runDueWorkCore(ctx, tx, actor, requestID, req, now)
		if err == nil {
			out = result
			return nil
		}
		var ref refusal
		if !errors.As(err, &ref) {
			return err
		}
		if !ref.skipAudit {
			office := ref.office
			if office == "" {
				office = refusalOffice(actor)
			}
			if auditErr := s.audit.Refusal(ctx, tx, actor.ID, office, requestID, ref.target, refusalReason(ref.cause)); auditErr != nil {
				return auditErr
			}
		}
		outcomeErr = ref.cause
		return nil
	})
	if err != nil {
		return DueWorkResult{}, err
	}
	if outcomeErr != nil {
		return DueWorkResult{}, outcomeErr
	}
	return out, nil
}

// DueWork is an alias for RunDueWork.
func (s *Service) DueWork(ctx context.Context, actor auth.Principal, requestID string, req DueWorkRequest) (DueWorkResult, error) {
	return s.RunDueWork(ctx, actor, requestID, req)
}

func dueWorkDay(req DueWorkRequest, now time.Time) string {
	for _, value := range []string{req.Date, req.Day, req.AsOf, req.On, req.EffectiveDate} {
		if value != "" {
			return value
		}
	}
	return now.Format("2006-01-02")
}

func (s *Service) runDueWorkCore(ctx context.Context, tx pgx.Tx, actor auth.Principal, requestID string,
	req DueWorkRequest, now time.Time) (DueWorkResult, error) {
	if err := s.authorizeDueWork(actor); err != nil {
		return DueWorkResult{}, refuse(refusalTargetDueWork, refusalOffice(actor), err)
	}
	day := dueWorkDay(req, now)
	if !validDay(day) {
		return DueWorkResult{}, refuse(refusalTargetDueWork, refusalOffice(actor),
			validationError(issueList{{Pointer: datePointer, Reason: reasonInvalidDate, Detail: detailInvalidDate}}))
	}
	due, err := loadDueApprovedRegistrations(ctx, tx, day)
	if err != nil {
		return DueWorkResult{}, err
	}
	result := DueWorkResult{
		Date: day, Day: day,
		Activated: []TypeRegistration{}, Completed: []TypeRegistration{},
	}
	for i := range due {
		reg := due[i]
		partyInfo, found, err := s.partyForTypeRegistration(ctx, tx, reg)
		if err != nil {
			return DueWorkResult{}, err
		}
		office := fallbackOffice
		if found {
			office = partyInfo.Office
		}
		activated, err := s.activateTypeRegistrationTx(ctx, tx, &reg, actor.ID, office,
			channelService, day, now, requestID)
		if err != nil {
			if errors.Is(err, ErrStateConflict) {
				continue
			}
			return DueWorkResult{}, err
		}
		if !activated {
			result.BlockedCount++
			continue
		}
		if err := hydrateTypeRegistration(ctx, tx, &reg); err != nil {
			return DueWorkResult{}, err
		}
		result.Activated = append(result.Activated, reg)
	}
	result.ActivatedCount = len(result.Activated)
	result.Completed = result.Activated
	return result, nil
}

func (s *Service) partyForTypeRegistration(ctx context.Context, tx pgx.Tx, reg TypeRegistration) (partyRecord, bool, error) {
	taxpayer, found, err := loadTaxpayerByReference(ctx, tx, reg.Taxpayer)
	if err != nil {
		return partyRecord{}, false, err
	}
	if !found {
		return partyRecord{}, false, nil
	}
	partyInfo, found, err := loadPartyByReference(ctx, tx, taxpayer.Party, false)
	if err != nil {
		return partyRecord{}, false, err
	}
	return partyInfo, found, nil
}

// CompleteDueWork is an alias for RunDueWork.
func (s *Service) CompleteDueWork(ctx context.Context, actor auth.Principal, requestID string, req DueWorkRequest) (DueWorkResult, error) {
	return s.RunDueWork(ctx, actor, requestID, req)
}
