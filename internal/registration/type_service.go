package registration

import (
	"context"
	"crypto/rand"
	"errors"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/approval"
	"github.com/mtjikuzu/civiclevy/internal/audit"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/outbox"
	"github.com/mtjikuzu/civiclevy/internal/party"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

const (
	refusalTargetDueWork      = "due-work"
	membershipReadAuditReason = "type_membership_read"
	datePointer               = "/date"
	reasonInvalidDate         = "invalid_format"
	detailInvalidDate         = "must be a valid date in YYYY-MM-DD format"
	channelSelfService        = "self_service"
)

type typeActivationBlockInput struct {
	reg         TypeRegistration
	actor       domain.PrincipalID
	office      string
	channel     string
	day         string
	blockReason string
	now         time.Time
	requestID   string
}

type typeActivationCommitInput struct {
	reg       *TypeRegistration
	actor     domain.PrincipalID
	office    string
	channel   string
	day       string
	event     Event
	now       time.Time
	requestID string
}

type typeActionContext struct {
	tier      typeReviewTier
	partyInfo partyRecord
	taxpayer  TaxpayerSummary
	reg       TypeRegistration
}

func (s *Service) executeTypeRegistrationAction(ctx context.Context, actor auth.Principal, requestID string,
	fn func(context.Context, pgx.Tx) (TypeRegistration, error)) (TypeRegistration, error) {
	var out TypeRegistration
	var outcomeErr error
	err := s.store.WithTx(auth.WithPrincipal(ctx, actor), func(ctx context.Context, tx pgx.Tx) error {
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
			if auditErr := s.recordActionFailed(ctx, tx, actor, actionFailedInput{office: office, requestID: requestID, purpose: taxTypeRegistrationPurpose, target: ref.target, reason: refusalReason(ref.cause)}); auditErr != nil {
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
	if err := hydrateDatedRegistration(ctx, s.store, &out, localDay(s.pack, s.clock.Now()), s.pack); err != nil {
		return TypeRegistration{}, err
	}
	return out, nil
}

func (s *Service) loadTypeActionContext(ctx context.Context, tx pgx.Tx, tin, reference string) (typeActionContext, error) {
	if tin != "" {
		return s.loadTypeActionContextByTIN(ctx, tx, tin, reference)
	}
	return s.loadTypeActionContextByReference(ctx, tx, reference)
}

func (s *Service) loadTypeActionContextByTIN(ctx context.Context, tx pgx.Tx, tin, reference string) (typeActionContext, error) {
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

func (s *Service) loadTypeActionContextByReference(ctx context.Context, tx pgx.Tx, reference string) (typeActionContext, error) {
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
		issues.add(pointerRevision, "invalid", "revision must be a positive integer")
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
	if string(actor.ID) == data.reg.Requester {
		return typeActionContext{}, refuse(data.partyInfo.Reference, data.partyInfo.Office, domain.ErrForbidden)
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
	return s.authorizeChecker(actor, Application{Office: partyInfo.Office, segment: partyInfo.segment}, contributors)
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

func (s *Service) typeEligibilityIssues(ctx context.Context, tx pgx.Tx, reg TypeRegistration, day string, opts ...countrypack.EvalOption) ([]party.FieldIssue, error) {
	taxpayer, found, err := loadTaxpayerByReference(ctx, tx, reg.Taxpayer)
	if err != nil {
		return nil, err
	}
	if !found {
		return nil, domain.NewConflict(domain.ReasonTaxpayerNotActive, "/taxpayer", "taxpayer is not available")
	}
	if taxpayer.Status != TaxpayerStatusActive {
		return []party.FieldIssue{{Pointer: pointerTaxpayer, Reason: "inactive", Detail: "taxpayer is not active"}}, nil
	}
	history, err := audit.ReadHistory(ctx, tx, taxpayer.Reference)
	if err != nil {
		return nil, err
	}
	if parentStateAsOf(history, day, taxpayer.Status, s.pack) != TaxpayerStatusActive {
		return []party.FieldIssue{{Pointer: pointerTaxpayer, Reason: "inactive", Detail: "parent restriction is in force"}}, nil
	}
	return s.typeChoiceEligibilityIssues(ctx, tx, reg, day, opts...)
}

func (s *Service) typeChoiceEligibilityIssues(ctx context.Context, tx pgx.Tx, reg TypeRegistration, day string, extra ...countrypack.EvalOption) ([]party.FieldIssue, error) {
	taxpayer, found, err := loadTaxpayerByReference(ctx, tx, reg.Taxpayer)
	if err != nil {
		return nil, err
	}
	if !found {
		return nil, domain.NewConflict(domain.ReasonTaxpayerNotActive, "/taxpayer", "taxpayer is not available")
	}
	partyInfo, found, err := loadPartyByReference(ctx, tx, taxpayer.Party, false)
	if err != nil {
		return nil, err
	}
	if !found {
		return nil, domain.NewConflict(domain.ReasonApplicationNotActive, pointerParty, "party is not available")
	}
	profile, found, err := loadPartyProfile(ctx, tx, partyInfo.Reference, partyInfo.Revision)
	if err != nil {
		return nil, err
	}
	if !found {
		return nil, domain.NewConflict(domain.ReasonInvalidState, "/profile", "party profile revision is not available")
	}
	choices := []countrypack.TaxChoice{{
		Type: reg.Type, BranchReference: reg.BranchReference, RequestedStart: reg.RequestedStart, Voluntary: reg.Voluntary, Details: reg.Details,
	}}
	opts := append(s.evalOptions(), extra...)
	if tax, _ := s.pack.TaxDefinition(reg.Type); len(tax.Prerequisites) > 0 {
		batch := ""
		if reg.State == TypeRegistrationStatePending || reg.State == TypeRegistrationStateApproved {
			batch = reg.requestBatch
		}
		available, err := availableTaxTypes(ctx, tx, reg.Taxpayer, batch)
		if err != nil {
			return nil, err
		}
		opts = append(opts, countrypack.WithAvailableTypes(available))
	}
	var records countrypack.VATRecords
	issues := party.RecheckTaxChoices(profile, choices, s.pack, day, append(opts, records.Capture)...)
	return issues, s.recordVAT(ctx, tx, reg.Reference, vatRecheckPhase(reg.State), vatInput{partyInfo.Reference, partyInfo.Revision}, records)
}

type typeDecisionInput struct {
	reg    TypeRegistration
	office string
	action string
	actor  domain.PrincipalID
	reason string
	now    time.Time
}

func (s *Service) recordTypeDecision(ctx context.Context, tx pgx.Tx, in typeDecisionInput) error {
	reg, office, action, actor, reason, now := in.reg, in.office, in.action, in.actor, in.reason, in.now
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

func (reg TypeRegistration) singleChecker() bool {
	return len(reg.reviewChain) == 1 && reg.reviewChain[0] == string(auth.RoleChecker)
}

// ApproveTypeRegistration advances one pinned tier. Only final approval can
// assign the FIN and activate a registration whose start has arrived.
func (s *Service) ApproveTypeRegistration(ctx context.Context, actor auth.Principal, requestID, tin, reference string,
	req ApproveRequest) (TypeRegistration, error) {
	now := s.clock.Now().UTC()
	today := localDay(s.pack, now)
	return s.executeTypeRegistrationAction(ctx, actor, requestID, func(ctx context.Context, tx pgx.Tx) (TypeRegistration, error) {
		return s.approveTypeRegistrationCore(ctx, tx, typeApprovalInput{actor: actor, requestID: requestID, tin: tin, reference: reference, req: req, now: now, today: today})
	})
}

type typeApprovalInput struct {
	actor     auth.Principal
	requestID string
	tin       string
	reference string
	req       ApproveRequest
	now       time.Time
	today     string
}

func (s *Service) approveTypeRegistrationCore(ctx context.Context, tx pgx.Tx, in typeApprovalInput) (TypeRegistration, error) {
	actor, requestID, tin, reference, req, now, today :=
		in.actor, in.requestID, in.tin, in.reference, in.req, in.now, in.today
	data, err := s.authorizedTypeReviewer(ctx, tx, actor, tin, reference, DecisionApproved)
	if err != nil {
		return TypeRegistration{}, err
	}
	reason, err := s.validateTypeApproval(ctx, tx, data, req, today)
	if err != nil {
		return TypeRegistration{}, err
	}
	if err := data.tier.record(ctx, tx, reference, actor.ID, DecisionApproved, reason, now); err != nil {
		return TypeRegistration{}, err
	}
	if !data.tier.final {
		err := s.writeHistory(ctx, tx, historyInput{
			target: reference, revision: data.reg.Revision, action: "type_tier_approved",
			actor: actor.ID, office: data.partyInfo.Office, previous: data.reg.State, next: data.reg.State,
			changed: []string{"review_tier"}, reason: reason, purpose: taxTypeRegistrationPurpose,
			channel: channelStaff, requestID: requestID,
			metadata: map[string]any{"tier": data.tier.number, "role": data.tier.role},
		})
		return data.reg, err
	}
	effectiveStart := s.typeApprovalEffectiveStart(data.reg, today)
	review := typeApprovalReview{
		data: &data, actor: actor, reason: reason, effectiveStart: effectiveStart, today: today,
		now: now, requestID: requestID,
	}
	if err := s.recordTypeApproval(ctx, tx, review); err != nil {
		return TypeRegistration{}, err
	}
	data.reg.State = TypeRegistrationStateApproved
	data.reg.EffectiveStart = effectiveStart
	data.reg.UpdatedAt = now
	if err := s.activateApprovedType(ctx, tx, review); err != nil {
		return TypeRegistration{}, err
	}
	if err := s.applyCompulsoryTypeApprovalEffects(ctx, tx, data, actor.ID, requestID, effectiveStart, now); err != nil {
		return TypeRegistration{}, err
	}
	if err := releaseReservationByHolder(ctx, tx, data.reg.Reference); err != nil {
		return TypeRegistration{}, err
	}
	return data.reg, nil
}

func (s *Service) validateTypeApproval(ctx context.Context, tx pgx.Tx,
	data typeActionContext, req ApproveRequest, today string) (string, error) {
	if err := s.assertNoPendingSuspensionCaseTx(ctx, tx, data.reg.Reference, data.reg.Type); err != nil {
		return "", refuse(data.partyInfo.Reference, data.partyInfo.Office, err)
	}
	reason, err := parseTypeActionRequest(req.Revision, req.Reason, false, data.reg)
	if err != nil {
		return "", refuse(data.partyInfo.Reference, data.partyInfo.Office, err)
	}
	if err := s.requireReviewedEvidence(ctx, tx, data.reg.Reference, data.reg.Revision, data.partyInfo.Application); err != nil {
		return "", refuse(data.partyInfo.Reference, data.partyInfo.Office, err)
	}
	if err := s.recheckTypeApprovalEligibility(ctx, tx, data, today); err != nil {
		return "", err
	}
	return reason, nil
}

func (s *Service) authorizedTypeReviewer(ctx context.Context, tx pgx.Tx, actor auth.Principal, tin, reference, decision string) (typeActionContext, error) {
	if actor.ID == "" || !actor.HasAnyRole(auth.RoleChecker, auth.RoleSupervisor) {
		return typeActionContext{}, refuse(refusalTargetTypeRegistration, "", domain.ErrForbidden)
	}
	data, err := s.loadTypeActionContext(ctx, tx, tin, reference)
	if err != nil {
		return typeActionContext{}, err
	}
	info := data.partyInfo
	contributors, err := loadTypeRegistrationContributors(ctx, tx, reference)
	if err != nil {
		return typeActionContext{}, err
	}
	app := Application{Maker: data.reg.Requester, Office: info.Office, segment: info.segment}
	if err := s.authorizeCompulsoryReviewer(actor, app, contributors); err != nil {
		return typeActionContext{}, refuse(info.Reference, info.Office, err)
	}
	votes, err := typeReviewVotes(ctx, tx, reference)
	if err != nil {
		return typeActionContext{}, refuse(info.Reference, info.Office, err)
	}
	data.tier, err = data.reg.nextReview(votes, contributors, actor.ID)
	if err != nil {
		return typeActionContext{}, refuse(info.Reference, info.Office, err)
	}
	// Only approval of a single-checker compulsory request has a supervisor exception.
	supervisorApproval := decision == DecisionApproved && data.reg.Compulsory != nil && data.reg.singleChecker()
	if !supervisorApproval && !actor.HasRole(auth.Role(data.tier.role)) {
		return typeActionContext{}, refuse(info.Reference, info.Office, domain.ErrForbidden)
	}
	return data, nil
}

// Each pinned tier requires exactly one decision. Replay the recorded votes
// and the proposed signer through the shared separation and ordering rules.
func (reg TypeRegistration) nextReview(votes []approval.Vote, contributors []domain.PrincipalID, actor domain.PrincipalID) (typeReviewTier, error) {
	if reg.State != TypeRegistrationStatePending || len(votes) >= len(reg.reviewChain) {
		return typeReviewTier{}, domain.NewConflict(domain.ReasonTypeStateRefused, "/type_registration", "type registration is not awaiting review")
	}
	review := approval.Review{
		Maker: domain.PrincipalID(reg.Requester), Contributors: contributors,
		Roles: []string{string(auth.RoleChecker), string(auth.RoleSupervisor)},
	}
	for _, role := range reg.reviewChain {
		review.Schedule.Chain = append(review.Schedule.Chain, approval.Level{Role: role, Minimum: 1})
	}
	role := reg.reviewChain[len(votes)]
	progress, err := review.Evaluate(append(votes, approval.Vote{Signer: actor, Role: role}))
	if err != nil {
		return typeReviewTier{}, domain.ErrForbidden
	}
	return typeReviewTier{number: len(votes) + 1, role: role, final: progress.Complete}, nil
}

func (s *Service) typeApprovalEffectiveStart(reg TypeRegistration, today string) string {
	if reg.Compulsory != nil {
		return reg.Compulsory.StatutoryStart
	}
	tax, _ := s.pack.TaxDefinition(reg.Type)
	return tax.ApprovalStart(reg.RequestedStart, localDay(s.pack, reg.RequestedAt), today)
}

type typeApprovalReview struct {
	data           *typeActionContext
	actor          auth.Principal
	reason         string
	effectiveStart string
	today          string
	now            time.Time
	requestID      string
}

func (s *Service) recordTypeApproval(ctx context.Context, tx pgx.Tx, review typeApprovalReview) error {
	changed := s.assignFIN(&review.data.reg)
	data := *review.data
	approved, err := approveTypeRegistration(ctx, tx, data.reg.Reference, data.reg.Revision,
		review.effectiveStart, review.now, data.reg.FIN)
	if err != nil {
		return err
	}
	if !approved {
		return refuse(data.partyInfo.Reference, data.partyInfo.Office, domain.NewConflict(domain.ReasonStaleRevision, pointerRevision, detailTypeRegistrationStateChanged))
	}
	if data.reg.Compulsory != nil {
		if err := setTypeRegistrationApproval(ctx, tx, data.reg.Reference, string(review.actor.ID), &review.now); err != nil {
			return refuse(data.partyInfo.Reference, data.partyInfo.Office, err)
		}
	}
	if err := s.writeTypeRequestHistory(ctx, tx, "", historyInput{target: data.reg.Reference, revision: data.reg.Revision, action: ActionTypeRegistrationApproved, actor: review.actor.ID, office: data.partyInfo.Office, previous: TypeRegistrationStatePending, next: TypeRegistrationStateApproved, changed: changed, reason: review.reason, purpose: taxTypeRegistrationPurpose, channel: channelStaff, requestID: review.requestID}); err != nil {
		return err
	}
	return s.recordTypeDecision(ctx, tx, typeDecisionInput{reg: data.reg, office: data.partyInfo.Office, action: DecisionApproved, actor: review.actor.ID, reason: review.reason, now: review.now})
}

func (s *Service) activateApprovedType(ctx context.Context, tx pgx.Tx, review typeApprovalReview) error {
	if review.effectiveStart > review.today {
		return nil
	}
	_, err := s.activateTypeRegistrationTx(ctx, tx, typeActivationInput{reg: &review.data.reg, actor: review.actor.ID, office: review.data.partyInfo.Office, channel: channelService, day: review.effectiveStart, evaluationDay: review.today, now: review.now, requestID: review.requestID})
	return err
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
		data, reason, err := s.validateRejectTypeRegistrationTx(ctx, tx, actor, tin, reference, req)
		if err != nil {
			return TypeRegistration{}, err
		}
		if err := data.tier.record(ctx, tx, reference, actor.ID, DecisionRejected, reason, now); err != nil {
			return TypeRegistration{}, err
		}
		return s.applyTypeTransitionTx(ctx, tx, typeTransitionInput{actor: actor, requestID: requestID, data: data, toState: TypeRegistrationStateRejected, decision: DecisionRejected, reason: reason, office: data.partyInfo.Office, channel: channelStaff, now: now})
	})
}

func (s *Service) validateRejectTypeRegistrationTx(ctx context.Context, tx pgx.Tx, actor auth.Principal,
	tin, reference string, req ReasonRequest,
) (typeActionContext, string, error) {
	data, err := s.authorizedTypeReviewer(ctx, tx, actor, tin, reference, DecisionRejected)
	if err != nil {
		return typeActionContext{}, "", err
	}
	issues := issueList{}
	revision := parseOptionalTypeRevision(req.Revision, &issues)
	reason := parseRequiredReason(req.Reason, &issues)
	if len(issues) > 0 {
		return typeActionContext{}, "", refuse(data.partyInfo.Reference, data.partyInfo.Office, validationError(issues))
	}
	if revision != 0 && revision != data.reg.Revision {
		return typeActionContext{}, "", refuse(data.partyInfo.Reference, data.partyInfo.Office, ErrStaleRevision)
	}
	return data, reason, nil
}

// applyTypeTransitionTx moves a type registration to toState and records history
// and the matching decision.
type typeTransitionInput struct {
	actor     auth.Principal
	requestID string
	data      typeActionContext
	toState   string
	decision  string
	reason    string
	office    string
	channel   string
	now       time.Time
}

func (s *Service) applyTypeTransitionTx(ctx context.Context, tx pgx.Tx, in typeTransitionInput) (TypeRegistration, error) {
	actor, requestID, data, toState, decision, reason, office, channel, now :=
		in.actor, in.requestID, in.data, in.toState, in.decision, in.reason, in.office, in.channel, in.now
	event, ok := TypeRegistrationTransition(data.reg.State, toState)
	if !ok {
		return TypeRegistration{}, refuse(data.partyInfo.Reference, data.partyInfo.Office, domain.NewConflict(domain.ReasonTypeStateRefused, pointerState, "type registration state does not allow this action"))
	}
	updated, err := transitionTypeRegistrationState(ctx, tx, data.reg.Reference, data.reg.Revision,
		data.reg.State, toState, now)
	if err != nil {
		return TypeRegistration{}, err
	}
	if !updated {
		return TypeRegistration{}, refuse(data.partyInfo.Reference, data.partyInfo.Office, domain.NewConflict(domain.ReasonStaleRevision, pointerRevision, detailTypeRegistrationStateChanged))
	}
	if err := s.writeTypeRequestHistory(ctx, tx, "", historyInput{target: data.reg.Reference, revision: data.reg.Revision, action: event.Action, actor: actor.ID, office: office, previous: event.PreviousState, next: event.NextState, changed: event.ChangedFields, reason: reason, purpose: taxTypeRegistrationPurpose, channel: channel, requestID: requestID}); err != nil {
		return TypeRegistration{}, err
	}
	if err := s.recordTypeDecision(ctx, tx, typeDecisionInput{reg: data.reg, office: office, action: decision, actor: actor.ID, reason: reason, now: now}); err != nil {
		return TypeRegistration{}, err
	}
	if err := releaseReservationByHolder(ctx, tx, data.reg.Reference); err != nil {
		return TypeRegistration{}, err
	}
	data.reg.State = toState
	data.reg.UpdatedAt = now
	return data.reg, nil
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
		return s.withdrawAuthorizedType(ctx, tx, typeTransitionInput{actor: actor, requestID: requestID, data: data, channel: typeRequestChannel(actor, data.partyInfo), now: now}, req)
	})
}

func (s *Service) withdrawAuthorizedType(ctx context.Context, tx pgx.Tx, in typeTransitionInput, req ReasonRequest) (TypeRegistration, error) {
	data := in.data
	reason, err := validateTypeActionReason(data, req)
	if err != nil {
		return TypeRegistration{}, err
	}
	if data.reg.State != TypeRegistrationStatePending {
		return TypeRegistration{}, refuse(data.partyInfo.Reference, data.partyInfo.Office, domain.NewConflict(domain.ReasonTypeStateRefused, pointerState, "only a pending type registration can be withdrawn"))
	}

	in.toState = TypeRegistrationStateCancelled
	in.decision = DecisionWithdrawn
	in.reason = reason
	in.office = data.partyInfo.Office
	return s.applyTypeTransitionTx(ctx, tx, in)
}

func validateTypeActionReason(data typeActionContext, req ReasonRequest) (string, error) {
	issues := issueList{}
	revision := parseOptionalTypeRevision(req.Revision, &issues)
	reason := parseRequiredReason(req.Reason, &issues)
	if len(issues) > 0 {
		return "", refuse(data.partyInfo.Reference, data.partyInfo.Office, validationError(issues))
	}
	if revision != 0 && revision != data.reg.Revision {
		return "", refuse(data.partyInfo.Reference, data.partyInfo.Office, ErrStaleRevision)
	}
	return reason, nil
}

// ActivateTypeRegistration completes an approved, due type registration once.
func (s *Service) ActivateTypeRegistration(ctx context.Context, actor auth.Principal, requestID, tin, reference string,
	req ApproveRequest) (TypeRegistration, error) {
	now := s.clock.Now().UTC()
	today := localDay(s.pack, now)
	return s.executeTypeRegistrationAction(ctx, actor, requestID, func(ctx context.Context, tx pgx.Tx) (TypeRegistration, error) {
		if actor.ID == "" {
			return TypeRegistration{}, refuse(refusalTargetTypeRegistration, "", domain.ErrForbidden)
		}
		data, err := s.loadTypeActionContext(ctx, tx, tin, reference)
		if err != nil {
			return TypeRegistration{}, err
		}
		if err := s.authorizeTypeActivation(ctx, tx, actor, data, req); err != nil {
			return TypeRegistration{}, err
		}
		if data.reg.State == TypeRegistrationStateActive {
			return data.reg, nil
		}
		if err := s.validateTypeActivation(data, today); err != nil {
			return TypeRegistration{}, err
		}
		activated, err := s.activateTypeRegistrationTx(ctx, tx, typeActivationInput{reg: &data.reg, actor: actor.ID, office: data.partyInfo.Office, channel: channelService, day: today, now: now, requestID: requestID})
		if err != nil {
			return TypeRegistration{}, err
		}
		if !activated {
			return TypeRegistration{}, refuse(data.partyInfo.Reference, data.partyInfo.Office,
				domain.NewConflict(domain.ReasonTypeActivationBlocked, "/activation", "type activation is blocked"))
		}
		return data.reg, nil
	})
}

func (s *Service) authorizeTypeActivation(ctx context.Context, tx pgx.Tx, actor auth.Principal,
	data typeActionContext, req ApproveRequest) error {
	if err := s.authorizeTypeOperator(ctx, tx, actor, data.partyInfo, data.reg.Reference); err != nil {
		return refuse(data.partyInfo.Reference, data.partyInfo.Office, err)
	}
	if err := s.assertNoPendingSuspensionCaseTx(ctx, tx, data.reg.Reference, data.reg.Type); err != nil {
		return refuse(data.partyInfo.Reference, data.partyInfo.Office, err)
	}
	issues := issueList{}
	revision := parseOptionalTypeRevision(req.Revision, &issues)
	if len(issues) > 0 {
		return refuse(data.partyInfo.Reference, data.partyInfo.Office, validationError(issues))
	}
	if revision != 0 && revision != data.reg.Revision {
		return refuse(data.partyInfo.Reference, data.partyInfo.Office, ErrStaleRevision)
	}
	return nil
}

func (s *Service) validateTypeActivation(data typeActionContext, today string) error {
	if data.reg.State != TypeRegistrationStateApproved {
		return refuse(data.partyInfo.Reference, data.partyInfo.Office, domain.NewConflict(domain.ReasonTypeStateRefused, pointerState, "type registration is not approved"))
	}
	if data.reg.EffectiveStart == "" || data.reg.EffectiveStart > today {
		return refuse(data.partyInfo.Reference, data.partyInfo.Office,
			domain.NewConflict(domain.ReasonTypeNotDueForActivation, "/effective_start", "type registration is not due for activation"))
	}
	return nil
}

type typeActivationInput struct {
	evaluationDay string
	reg           *TypeRegistration
	actor         domain.PrincipalID
	office        string
	channel       string
	day           string
	now           time.Time
	requestID     string
}

func (s *Service) activateTypeRegistrationTx(ctx context.Context, tx pgx.Tx, in typeActivationInput) (bool, error) {
	reg, actor, office, channel, day, now, requestID :=
		in.reg, in.actor, in.office, in.channel, in.day, in.now, in.requestID
	event, ok := TypeRegistrationTransition(TypeRegistrationStateApproved, TypeRegistrationStateActive)
	if !ok {
		return false, domain.NewConflict(domain.ReasonTypeStateRefused, pointerState, "type registration cannot be activated")
	}
	eligibility, err := s.typeEligibilityIssues(ctx, tx, *reg, day, countrypack.WithEvaluationDay(in.evaluationDay))
	if err != nil {
		if !errors.Is(err, domain.ErrConflict) {
			return false, err
		}
		eligibility = []party.FieldIssue{{Pointer: pointerTaxpayer, Reason: reasonMissing, Detail: "taxpayer or party is missing"}}
	}
	if len(eligibility) == 0 {
		day, err = cadenceActivationDay(ctx, tx, *reg, day)
		if err != nil {
			return false, err
		}
		eligibility, err = s.prepareCadence(ctx, tx, reg, day)
		if err != nil {
			return false, err
		}
	}
	if len(eligibility) > 0 {
		return false, s.recordActivationBlockTx(ctx, tx, typeActivationBlockInput{reg: *reg, actor: actor, office: office, channel: channel, day: day, blockReason: activationBlockReason(eligibility), now: now, requestID: requestID})
	}
	return s.commitTypeActivationTx(ctx, tx, typeActivationCommitInput{reg: reg, actor: actor, office: office, channel: channel, day: day, event: event, now: now, requestID: requestID})
}

func (s *Service) recordActivationBlockTx(ctx context.Context, tx pgx.Tx, in typeActivationBlockInput) error {
	reg, actor, office, channel, day, blockReason, now, requestID :=
		in.reg, in.actor, in.office, in.channel, in.day, in.blockReason, in.now, in.requestID
	inserted, err := insertActivationBlockIfNew(ctx, tx, reg.Reference, day, blockReason, now)
	if err != nil || !inserted {
		return err
	}
	if err := s.writeTypeRequestHistory(ctx, tx, day, historyInput{target: reg.Reference, revision: reg.Revision, action: ActionTypeRegistrationActivationBlocked, actor: actor, office: office, previous: TypeRegistrationStateApproved, next: TypeRegistrationStateApproved, changed: nil, reason: blockReason, purpose: taxTypeRegistrationPurpose, channel: channel, requestID: requestID}); err != nil {
		return err
	}
	return s.recordTypeDecision(ctx, tx, typeDecisionInput{reg: reg, office: office, action: DecisionBlocked, actor: actor, reason: blockReason, now: now})
}

func (s *Service) commitTypeActivationTx(ctx context.Context, tx pgx.Tx, in typeActivationCommitInput) (bool, error) {
	reg, actor, office, channel, day, event, now, requestID :=
		in.reg, in.actor, in.office, in.channel, in.day, in.event, in.now, in.requestID
	if err := s.firstFilingPeriod(ctx, tx, reg, day); err != nil {
		return false, err
	}
	updated, err := activateTypeRegistrationRow(ctx, tx, typeActivationRowInput{
		reference: reg.Reference, revision: reg.Revision, effectiveStart: day,
		frequency: reg.Frequency, firstPeriodStart: reg.FirstPeriodStart, firstPeriodEnd: reg.FirstPeriodEnd, now: now,
	})
	if err != nil {
		return false, err
	}
	if !updated {
		return false, domain.NewConflict(domain.ReasonStaleRevision, pointerRevision, detailTypeRegistrationStateChanged)
	}
	if err := s.writeTypeRequestHistory(ctx, tx, "", historyInput{target: reg.Reference, revision: reg.Revision, action: event.Action, actor: actor, office: office, previous: event.PreviousState, next: event.NextState, changed: event.ChangedFields, reason: "", purpose: taxTypeRegistrationPurpose, channel: channel, requestID: requestID}); err != nil {
		return false, err
	}
	if err := s.recordTaxpayerActivity(ctx, tx, taxpayerActivityInput{
		taxpayerRef: reg.Taxpayer, kind: ActivityTypeActivation, day: day,
		source: reg.Reference, actor: actor, office: office, now: now, requestID: requestID,
	}); err != nil {
		return false, err
	}
	if err := s.refineIncomeSubtype(ctx, tx, in); err != nil {
		return false, err
	}
	if err := s.issueAccountReference(ctx, tx, in); err != nil {
		return false, err
	}
	if err := s.sendActivationStart(ctx, tx, in); err != nil {
		return false, err
	}
	reg.State = TypeRegistrationStateActive
	reg.EffectiveStart = day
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
	view, err := s.membershipAt(ctx, actor, requestID, tin, day, "")
	return view.members, err
}

func (s *Service) membershipAt(ctx context.Context, actor auth.Principal, requestID, tin, day, recorded string) (registryView, error) {
	return s.registryRead(ctx, actor, tin, day, recorded, auditReadInput{requestID: requestID, purpose: audit.PurposeReadSearch, targetKind: refusalTargetTypeRegistration, reason: membershipReadAuditReason})
}

func validDay(day string) bool {
	parsed, err := time.Parse(isoDateLayout, day)
	return err == nil && parsed.Format(isoDateLayout) == day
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

// RunDueWork completes due type registrations and checks dormancy on the
// requested day (default today). It is the repeatable daily-work entry point
// and guards against parallel mutating runs.
func (s *Service) RunDueWork(ctx context.Context, actor auth.Principal, requestID string, req DueWorkRequest) (DueWorkResult, error) {
	return s.runDailyWork(ctx, actor, requestID, req, s.clock.Now().UTC())
}

func dueWorkDay(req DueWorkRequest, now time.Time, packs ...*countrypack.Pack) string {
	for _, value := range []string{req.Date, req.Day, req.AsOf, req.On, req.EffectiveDate} {
		if value != "" {
			return value
		}
	}
	var pack *countrypack.Pack
	if len(packs) > 0 {
		pack = packs[0]
	}
	return localDay(pack, now)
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

func typeStatusRequestReference() string {
	return "typeregstat-" + strings.ToLower(rand.Text())
}

func membershipStateAsOf(reg TypeRegistration, day string, packs ...*countrypack.Pack) string {
	var pack *countrypack.Pack
	if len(packs) > 0 {
		pack = packs[0]
	}
	state := reg.State
	for _, entry := range reg.History {
		eventDay := localDay(pack, entry.RecordedAt)
		switch entry.Action {
		case ActionTypeRegistrationActivated:
			if reg.EffectiveStart != "" {
				eventDay = reg.EffectiveStart
			}
		case ActionTypeRegistrationSuspended, ActionTypeRegistrationReactivated, ActionTypeRegistrationClosed:
		default:
			continue
		}
		if eventDay <= day && entry.NextState != "" {
			state = entry.NextState
		}
	}
	return state
}

var typeStatusProposals = map[string]map[string]bool{
	TypeRegistrationStateApproved: {
		TypeStatusProposalCancel: true,
	},
	TypeRegistrationStateActive: {
		TypeStatusProposalSuspended: true,
		TypeStatusProposalClose:     true,
	},
	TypeRegistrationStateSuspended: {
		TypeStatusProposalReactivate: true,
		TypeStatusProposalClose:      true,
	},
}

func parseTypeStatusProposedState(value *string, issues *issueList) string {
	if value == nil {
		issues.add(proposedStatePointer, reasonMissing, "proposed state is required")
		return ""
	}
	proposed := strings.TrimSpace(*value)
	switch proposed {
	case "":
		issues.add(proposedStatePointer, "blank", "proposed state must not be blank")
	case TypeStatusProposalSuspended, TypeStatusProposalReactivate, TypeStatusProposalClose, TypeStatusProposalCancel:
	default:
		issues.add(proposedStatePointer, "invalid", "proposed state is not recognized")
	}
	return proposed
}

func parseTypeStatusEvidence(supportingReference, eventDay *string, proposed, today string, suspensionStart bool, issues *issueList) (supporting, eventDate string) {
	if supportingReference != nil {
		supporting = *supportingReference
		if utf8.RuneCountInString(supporting) > 160 {
			issues.add(supportingReferencePointer, "too_long", "supporting reference must be at most 160 characters")
		}
	}
	if eventDay != nil {
		eventDate = strings.TrimSpace(*eventDay)
	}
	required := proposed == TypeStatusProposalReactivate || proposed == TypeStatusProposalClose ||
		proposed == TaxpayerStatusDeregistered || proposed == TaxpayerStatusDeceased
	if required && strings.TrimSpace(supporting) == "" {
		issues.add(supportingReferencePointer, reasonMissing, "supporting reference is required")
	}
	validateStatusEventDate(eventDate, today, required, suspensionStart, issues)
	return supporting, eventDate
}

func validateStatusEventDate(eventDate, today string, required, suspensionStart bool, issues *issueList) {
	switch {
	case eventDate == "":
		if required {
			issues.add(eventDatePointer, reasonMissing, "event date is required")
		}
	case !validDay(eventDate):
		issues.add(eventDatePointer, reasonInvalidFormat, detailInvalidDate)
	case suspensionStart && eventDate < today:
		issues.add(eventDatePointer, "past_date", "suspension start cannot be in the past")
	case !suspensionStart && eventDate > today:
		issues.add(eventDatePointer, "future_date", "event date cannot be in the future")
	}
}

func parseTypeStatusProposal(req TypeStatusProposalRequest, reg TypeRegistration, today string) (proposed, reason, supporting, eventDate string, err error) {
	issues := issueList{}
	revision := parseOptionalTypeRevision(req.Revision, &issues)
	reason = parseRequiredReason(req.Reason, &issues)
	proposed = parseTypeStatusProposedState(req.ProposedState, &issues)
	supporting, eventDate = parseTypeStatusEvidence(req.SupportingReference, req.EventDate, proposed, today,
		proposed == TypeStatusProposalSuspended, &issues)
	if len(issues) > 0 {
		return "", "", "", "", validationError(issues)
	}
	if revision != 0 && revision != reg.Revision {
		return "", "", "", "", ErrStaleRevision
	}
	if !typeStatusProposals[reg.State][proposed] {
		return "", "", "", "", domain.NewConflict(domain.ReasonTypeStatusRefused, "/proposed_state", "proposed state is not allowed from the current type state")
	}
	return proposed, reason, supporting, eventDate, nil
}

func (s *Service) authorizeTypeStatusMaker(actor auth.Principal, partyInfo partyRecord) error {
	if actor.ID == "" || !actor.HasRole(auth.RoleMaker) {
		return domain.ErrForbidden
	}
	if !s.validStaffOffice(actor) {
		return domain.ErrForbidden
	}
	if !s.assignmentMatches(actor, partyInfo.Office, partyInfo.segment) {
		return domain.ErrNotFound
	}
	return nil
}

// Customs can propose only for the scoped Customs membership. Owner requests
// and staff proposals retain their existing review and assignment requirements.
func (s *Service) authorizeTypeStatusProposer(in typeStatusProposalInput, data typeActionContext) error {
	actor, partyInfo := in.actor, data.partyInfo
	if in.customs {
		if data.reg.Type != countrypack.TaxTypeCustomsExcise || !actor.HasRole(auth.RoleService) || !s.assignmentMatches(actor, partyInfo.Office, partyInfo.segment) {
			return domain.ErrForbidden
		}
		return nil
	}
	proposed := strings.TrimSpace(stringValue(in.req.ProposedState))
	ownerRequest := proposed == TypeStatusProposalSuspended || proposed == TypeStatusProposalReactivate
	if ownerRequest && partyInfo.Owner != "" && string(actor.ID) == partyInfo.Owner {
		return nil
	}
	return s.authorizeTypeStatusMaker(actor, partyInfo)
}

func (s *Service) validateTypeStatusProposal(ctx context.Context, tx pgx.Tx,
	in typeStatusProposalInput) (typeActionContext, string, string, string, string, error) {
	actor, tin, reference, req, today := in.actor, in.tin, in.reference, in.req, in.today
	if actor.ID == "" {
		return typeActionContext{}, "", "", "", "",
			refuse(refusalTargetTypeRegistration, "", domain.ErrForbidden)
	}
	data, err := s.loadTypeActionContext(ctx, tx, tin, reference)
	if err != nil {
		return typeActionContext{}, "", "", "", "", err
	}
	if err := s.authorizeTypeStatusProposer(in, data); err != nil {
		return typeActionContext{}, "", "", "", "",
			refuse(data.partyInfo.Reference, data.partyInfo.Office, err)
	}
	if err := s.assertNoPendingSuspensionCaseTx(ctx, tx, data.reg.Reference, data.reg.Type); err != nil {
		return typeActionContext{}, "", "", "", "",
			refuse(data.partyInfo.Reference, data.partyInfo.Office, err)
	}
	proposed, reason, supporting, eventDate, err := parseTypeStatusProposal(req, data.reg, today)
	if err != nil {
		return typeActionContext{}, "", "", "", "",
			refuse(data.partyInfo.Reference, data.partyInfo.Office, err)
	}
	if err := s.checkTypeMove(data, proposed); err != nil {
		return typeActionContext{}, "", "", "", "", err
	}
	pending, err := pendingTypeStatusRequest(ctx, tx, data.reg.Reference)
	if err != nil {
		return typeActionContext{}, "", "", "", "", err
	}
	if pending {
		return typeActionContext{}, "", "", "", "",
			refuse(data.partyInfo.Reference, data.partyInfo.Office,
				domain.NewConflict(domain.ReasonTypeStatusPending, pointerTypeStatusRequest, "a type status request is already pending"))
	}
	return data, proposed, reason, supporting, eventDate, nil
}

type typeStatusProposalInput struct {
	customs   bool
	actor     auth.Principal
	requestID string
	tin       string
	reference string
	req       TypeStatusProposalRequest
	now       time.Time
	today     string
}

func (s *Service) proposeTypeStatusCore(ctx context.Context, tx pgx.Tx, in typeStatusProposalInput) (TypeStatusRequest, error) {
	actor, requestID, now, today := in.actor, in.requestID, in.now, in.today
	data, proposed, reason, supporting, eventDate, err := s.validateTypeStatusProposal(ctx, tx, in)
	if err != nil {
		return TypeStatusRequest{}, err
	}
	startDay := eventDate
	if startDay == "" {
		startDay = today
	}
	terms, err := parseSuspensionTerms(in.req, proposed, startDay, s.pack)
	if err != nil {
		return TypeStatusRequest{}, refuse(data.partyInfo.Reference, data.partyInfo.Office, err)
	}
	statusReq := TypeStatusRequest{
		Reference: typeStatusRequestReference(), Registration: data.reg.Reference,
		TargetRevision: data.reg.Revision, PreviousState: data.reg.State,
		ProposedState: proposed, Reason: reason, SupportingReference: supporting,
		EventDate: eventDate, Owner: data.partyInfo.Owner, Maker: string(actor.ID),
		DecisionState: TypeStatusRequestPending, CreatedAt: now, UpdatedAt: now,
		ReasonCode: terms.ReasonCode, EndDate: terms.EndDate, EvidenceReferences: terms.EvidenceReferences,
	}
	var closingCase TaxpayerStatusRequest
	var closingPlan *groundVerificationPlan
	if proposed == TypeStatusProposalClose {
		var planErr error
		closingCase, closingPlan, planErr = s.prepareTypeClosureProposal(ctx, tx, data,
			in.req.Verification, &statusReq, actor.ID, now)
		if planErr != nil {
			return TypeStatusRequest{}, refuse(data.partyInfo.Reference, data.partyInfo.Office, planErr)
		}
	}
	if err := s.prepareSuspensionMonitoring(ctx, data, proposed, eventDate, today, now, &statusReq); err != nil {
		return TypeStatusRequest{}, err
	}
	if err := s.insertTypeStatusProposal(ctx, tx, typeStatusProposalInsert{actor: actor, requestID: requestID, data: data, statusReq: statusReq, proposed: proposed, closingCase: closingCase, closingPlan: closingPlan, now: now, today: today}); err != nil {
		return TypeStatusRequest{}, err
	}
	if err := addTypeRegistrationContributor(ctx, tx, data.reg.Reference, string(actor.ID)); err != nil {
		return TypeStatusRequest{}, err
	}
	effectiveDate := ""
	if proposed == TypeStatusProposalClose {
		effectiveDate = eventDate
	}
	if err := s.writeHistory(ctx, tx, historyInput{target: data.reg.Reference, revision: data.reg.Revision, action: ActionTypeStatusProposed, actor: actor.ID, office: data.partyInfo.Office, previous: data.reg.State, next: data.reg.State, changed: []string{}, reason: reason, purpose: taxTypeRegistrationPurpose, channel: channelStaff, requestID: requestID, registrationReference: data.reg.Reference, taxpayerReference: data.reg.Taxpayer, effectiveDate: effectiveDate}); err != nil {
		return TypeStatusRequest{}, err
	}
	if err := s.recordTypeDecision(ctx, tx, typeDecisionInput{reg: data.reg, office: data.partyInfo.Office, action: DecisionStatusProposed, actor: actor.ID, reason: reason, now: now}); err != nil {
		return TypeStatusRequest{}, err
	}
	return statusReq, nil
}

type typeStatusProposalInsert struct {
	actor       auth.Principal
	requestID   string
	data        typeActionContext
	statusReq   TypeStatusRequest
	proposed    string
	closingCase TaxpayerStatusRequest
	closingPlan *groundVerificationPlan
	now         time.Time
	today       string
}

func (s *Service) insertTypeStatusProposal(ctx context.Context, tx pgx.Tx, in typeStatusProposalInsert) error {
	actor, requestID, data, statusReq, proposed, closingCase, closingPlan, now, today :=
		in.actor, in.requestID, in.data, in.statusReq, in.proposed, in.closingCase, in.closingPlan, in.now, in.today
	if err := insertTypeStatusRequest(ctx, tx, statusReq); err != nil {
		if isUniqueViolation(err) {
			return refuse(data.partyInfo.Reference, data.partyInfo.Office,
				domain.NewConflict(domain.ReasonTypeStatusPending, pointerTypeStatusRequest, "a type status request is already pending"))
		}
		return err
	}
	if proposed != TypeStatusProposalClose {
		return nil
	}
	if err := s.openTypeClosureCaseTx(ctx, tx, typeClosureOpenInput{
		action: typeClosureActionInput{actor: actor, requestID: requestID, data: data, statusReq: statusReq, now: now}, closing: closingCase, plan: closingPlan, today: today}); err != nil {
		return err
	}
	return s.reserveTypeClosure(ctx, tx, data, statusReq.Reference, now)
}

func (s *Service) reserveTypeClosure(ctx context.Context, tx pgx.Tx, data typeActionContext,
	reference string, now time.Time) error {
	if err := Reserve(ctx, tx, Reservation{
		Taxpayer: data.taxpayer.Reference, Registration: data.reg.Reference,
		HolderKind: ReservationHolderClosure, HolderID: reference,
	}, now); err != nil {
		return refuse(data.partyInfo.Reference, data.partyInfo.Office, reserveConflict(err))
	}
	return nil
}

// ProposeTypeStatus records a reasoned maker proposal for one allowed lifecycle
// change of a type registration. The target state changes only after an
// independent checker decides the proposal.
func (s *Service) ProposeTypeStatus(ctx context.Context, actor auth.Principal, requestID, tin, reference string,
	req TypeStatusProposalRequest) (TypeStatusRequest, error) {
	now := s.clock.Now().UTC()
	today := localDay(s.pack, now)
	var out TypeStatusRequest
	var outcomeErr error
	err := s.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		// The savepoint undoes every write of a refused proposal, so only the
		// refusal audit below commits.
		err := pgx.BeginFunc(ctx, tx, func(inner pgx.Tx) error {
			statusReq, err := s.proposeTypeStatusCore(ctx, inner, typeStatusProposalInput{actor: actor, requestID: requestID, tin: tin, reference: reference, req: req, now: now, today: today})
			out = statusReq
			return err
		})
		if err == nil {
			return nil
		}
		out = TypeStatusRequest{}
		var ref refusal
		if !errors.As(err, &ref) {
			return err
		}
		if !ref.skipAudit {
			office := ref.office
			if office == "" {
				office = refusalOffice(actor)
			}
			if auditErr := s.recordActionFailed(ctx, tx, actor, actionFailedInput{office: office, requestID: requestID, purpose: taxTypeRegistrationPurpose, target: ref.target, reason: refusalReason(ref.cause)}); auditErr != nil {
				return auditErr
			}
		}
		outcomeErr = ref.cause
		return nil
	})
	if err != nil {
		return TypeStatusRequest{}, err
	}
	if outcomeErr != nil {
		return TypeStatusRequest{}, outcomeErr
	}
	return out, nil
}

func typeStatusDecisionAction(proposed string) string {
	switch proposed {
	case TypeStatusProposalSuspended:
		return DecisionSuspended
	case TypeStatusProposalReactivate:
		return DecisionReactivated
	case TypeStatusProposalClose:
		return DecisionClosed
	case TypeStatusProposalCancel:
		return DecisionWithdrawn
	default:
		return DecisionStatusRejected
	}
}

type typeStatusDecisionRun struct {
	actor     auth.Principal
	requestID string
	data      typeActionContext
	statusReq TypeStatusRequest
	event     Event
	reason    string
	req       TypeStatusDecisionRequest
	approve   bool
	now       time.Time
	today     string
}

func (s *Service) rejectTypeStatusCore(ctx context.Context, tx pgx.Tx, in typeStatusDecisionRun) (TypeRegistration, error) {
	actor, requestID, data, statusReq, reason, now :=
		in.actor, in.requestID, in.data, in.statusReq, in.reason, in.now
	today := in.today
	if today == "" {
		today = localDay(s.pack, now)
	}
	updated, err := updateTypeStatusRequestDecision(ctx, tx, statusReq.Reference,
		TypeStatusRequestRejected, string(actor.ID), reason, now)
	if err != nil {
		return TypeRegistration{}, err
	}
	if !updated {
		return TypeRegistration{}, refuse(data.partyInfo.Reference, data.partyInfo.Office, domain.NewConflict(domain.ReasonStaleRevision, pointerRevision, detailTypeStatusRequestDecided))
	}
	if err := s.writeHistory(ctx, tx, historyInput{target: data.reg.Reference, revision: data.reg.Revision, action: ActionTypeStatusRejected, actor: actor.ID, office: data.partyInfo.Office, previous: data.reg.State, next: data.reg.State, changed: []string{}, reason: reason, purpose: taxTypeRegistrationPurpose, channel: channelStaff, requestID: requestID, registrationReference: data.reg.Reference, taxpayerReference: data.reg.Taxpayer, effectiveDate: today}); err != nil {
		return TypeRegistration{}, err
	}
	if err := s.recordTypeDecision(ctx, tx, typeDecisionInput{reg: data.reg, office: data.partyInfo.Office, action: DecisionStatusRejected, actor: actor.ID, reason: reason, now: now}); err != nil {
		return TypeRegistration{}, err
	}
	if err := s.cancelTypeClosureCaseTx(ctx, tx, typeClosureCancelInput{data: data, statusReq: statusReq, decisionState: TypeStatusRequestRejected,
		actor: string(actor.ID), reason: reason, now: now}); err != nil {
		return TypeRegistration{}, err
	}
	return data.reg, nil
}

func (s *Service) verifyTypeStatusReactivation(ctx context.Context, tx pgx.Tx, data typeActionContext,
	statusReq TypeStatusRequest, today string) error {
	return s.verifyTypeStatusReactivationAt(ctx, tx, data, statusReq, s.clock.Now().UTC(), today)
}

func (s *Service) verifyTypeStatusReactivationAt(ctx context.Context, tx pgx.Tx, data typeActionContext,
	statusReq TypeStatusRequest, now time.Time, today string) error {
	issues := issueList{}
	if strings.TrimSpace(statusReq.SupportingReference) == "" {
		issues.add(supportingReferencePointer, reasonMissing, "supporting reference is required")
	}
	if statusReq.EventDate == "" {
		issues.add(eventDatePointer, reasonMissing, "event date is required")
	} else if statusReq.EventDate > today {
		issues.add(eventDatePointer, "future_date", "event date cannot be in the future")
	}
	if len(issues) > 0 {
		return refuse(data.partyInfo.Reference, data.partyInfo.Office, validationError(issues))
	}
	if today < s.pack.ValidFrom || today > s.pack.ValidUntil {
		return refuse(data.partyInfo.Reference, data.partyInfo.Office,
			domain.NewConflict(domain.ReasonTypeOutsidePackValidity, "/event_date", "type registration is outside pack validity"))
	}
	eligibility, err := s.typeEligibilityIssues(ctx, tx, data.reg, today)
	if err != nil {
		return refuse(data.partyInfo.Reference, data.partyInfo.Office, err)
	}
	if len(eligibility) > 0 {
		return refuse(data.partyInfo.Reference, data.partyInfo.Office, validationError(issueList(eligibility)))
	}
	evidenceIssues, err := s.reinstatementEvidenceIssues(ctx, tx, data, now)
	if err != nil {
		return refuse(data.partyInfo.Reference, data.partyInfo.Office, err)
	}
	if len(evidenceIssues) > 0 {
		return refuse(data.partyInfo.Reference, data.partyInfo.Office, validationError(evidenceIssues))
	}
	return nil
}

func typeStatusEffectiveDate(statusReq TypeStatusRequest, packs ...*countrypack.Pack) string {
	if statusReq.ProposedState != TypeStatusProposalReactivate ||
		statusReq.DecisionState != TypeStatusRequestApproved {
		return ""
	}
	if statusReq.EffectiveDate != "" {
		return statusReq.EffectiveDate
	}
	if statusReq.DecidedAt != nil {
		var pack *countrypack.Pack
		if len(packs) > 0 {
			pack = packs[0]
		}
		return localDay(pack, *statusReq.DecidedAt)
	}
	return ""
}

func latestTypeReinstatementDate(ctx context.Context, db store.DBTX, registration string) (string, error) {
	var day string
	err := db.QueryRow(ctx,
		`SELECT COALESCE(to_char(decided_at AT TIME ZONE 'UTC', 'YYYY-MM-DD'), '')
		 FROM type_registration_status_request
		 WHERE registration = $1 AND proposed_state = $2 AND decision_state = $3
		 ORDER BY decided_at DESC, reference DESC LIMIT 1`,
		registration, TypeStatusProposalReactivate, TypeStatusRequestApproved,
	).Scan(&day)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	return day, nil
}

func (s *Service) applyTypeStatusApproval(ctx context.Context, tx pgx.Tx, in typeStatusDecisionRun) (TypeRegistration, error) {
	actor, requestID, data, statusReq, event, reason, now, today :=
		in.actor, in.requestID, in.data, in.statusReq, in.event, in.reason, in.now, in.today
	updated, err := s.transitionTypeStatus(ctx, tx, data, statusReq, now, today)
	if err != nil {
		return TypeRegistration{}, err
	}
	if !updated {
		return TypeRegistration{}, refuse(data.partyInfo.Reference, data.partyInfo.Office, domain.NewConflict(domain.ReasonStaleRevision, pointerRevision, detailTypeStatusRequestDecided))
	}
	if err := s.recordTypeStatusApproval(ctx, tx, typeStatusDecisionRun{actor: actor, requestID: requestID, data: data, statusReq: statusReq, event: event, reason: reason, now: now, today: today}); err != nil {
		return TypeRegistration{}, err
	}
	data.reg.State = event.NextState
	if statusReq.ProposedState == TypeStatusProposalClose {
		data.reg.EffectiveEnd = today
	}
	if statusReq.ProposedState == TypeStatusProposalReactivate {
		data.reg.EffectiveDate = today
	}
	data.reg.UpdatedAt = now
	return data.reg, nil
}

func (s *Service) transitionTypeStatus(ctx context.Context, tx pgx.Tx, data typeActionContext,
	statusReq TypeStatusRequest, now time.Time, today string) (bool, error) {
	if statusReq.ProposedState == TypeStatusProposalSuspended {
		return false, refuse(data.partyInfo.Reference, data.partyInfo.Office, ErrSuspensionClearanceRequired)
	}
	if statusReq.ProposedState == TypeStatusProposalClose {
		if data.reg.EffectiveStart == "" || today < data.reg.EffectiveStart {
			return false, refuse(data.partyInfo.Reference, data.partyInfo.Office, domain.NewConflict(domain.ReasonTypeStateRefused, "/effective_start", "type registration is not yet closable"))
		}
		return transitionTypeRegistrationWithEnd(ctx, tx, typeRegistrationEndInput{
			reference: data.reg.Reference, revision: data.reg.Revision, fromState: data.reg.State,
			toState: statusReq.ProposedState, effectiveEnd: today, now: now,
		})
	}
	return transitionTypeRegistrationState(ctx, tx, data.reg.Reference, data.reg.Revision,
		data.reg.State, statusReq.ProposedState, now)
}

func (s *Service) recordTypeStatusApproval(ctx context.Context, tx pgx.Tx, in typeStatusDecisionRun) error {
	actor, requestID, data, statusReq, event, reason, now, today :=
		in.actor, in.requestID, in.data, in.statusReq, in.event, in.reason, in.now, in.today
	decisionUpdated, err := updateTypeStatusRequestDecision(ctx, tx, statusReq.Reference,
		TypeStatusRequestApproved, string(actor.ID), reason, now)
	if err != nil {
		return err
	}
	if !decisionUpdated {
		return refuse(data.partyInfo.Reference, data.partyInfo.Office, domain.NewConflict(domain.ReasonStaleRevision, pointerRevision, detailTypeStatusRequestDecided))
	}
	statusReq.DecidedBy = string(actor.ID)
	statusReq.DecidedAt = &now
	statusReq.DecisionReason = reason
	if statusReq.ProposedState == TypeStatusProposalReactivate {
		statusReq.EffectiveDate = today
	}
	if err := s.writeHistory(ctx, tx, historyInput{target: data.reg.Reference, revision: data.reg.Revision, action: event.Action, actor: actor.ID, office: data.partyInfo.Office, previous: event.PreviousState, next: event.NextState, changed: event.ChangedFields, reason: reason, purpose: taxTypeRegistrationPurpose, channel: channelStaff, requestID: requestID, registrationReference: data.reg.Reference, taxpayerReference: data.reg.Taxpayer, effectiveDate: today}); err != nil {
		return err
	}
	if err := s.recordTypeDecision(ctx, tx, typeDecisionInput{reg: data.reg, office: data.partyInfo.Office, action: typeStatusDecisionAction(statusReq.ProposedState), actor: actor.ID, reason: reason, now: now}); err != nil {
		return err
	}
	if statusReq.ProposedState != TypeStatusProposalReactivate {
		return nil
	}
	return s.queueTypeReinstatement(ctx, tx, typeStatusDecisionRun{actor: actor, requestID: requestID, data: data, statusReq: statusReq, reason: reason, now: now, today: today})
}

func (s *Service) queueTypeReinstatement(ctx context.Context, tx pgx.Tx, in typeStatusDecisionRun) error {
	actor, requestID, data, statusReq, reason, now, today :=
		in.actor, in.requestID, in.data, in.statusReq, in.reason, in.now, in.today
	if err := s.recordTaxpayerActivity(ctx, tx, taxpayerActivityInput{
		taxpayerRef: data.reg.Taxpayer, kind: ActivityTypeReactivation, day: today,
		source: data.reg.Reference, actor: actor.ID, office: data.partyInfo.Office, now: now, requestID: requestID,
	}); err != nil {
		return err
	}
	_, err := outbox.AppendReinstatementEvents(ctx, tx, outbox.ReinstatementNotice{
		Registration:     data.reg.Reference,
		Taxpayer:         data.reg.Taxpayer,
		TaxType:          data.reg.Type,
		RequestReference: statusReq.Reference,
		Owner:            data.partyInfo.Owner,
		EffectiveDate:    today,
		Reason:           reason,
		Actor:            string(actor.ID),
		Office:           data.partyInfo.Office,
		RequestID:        requestID,
		Revision:         data.reg.Revision,
		Time:             now,
	})
	return err
}

func resolveTypeStatusReference(ctx context.Context, tx pgx.Tx, reference, statusReference string,
	packs ...*countrypack.Pack) (string, error) {
	if reference != "" {
		return reference, nil
	}
	probe, found, err := loadTypeStatusRequest(ctx, tx, statusReference, false, packs...)
	if err != nil {
		return "", err
	}
	if !found {
		return "", refuse(refusalTargetTypeRegistration, "", domain.ErrNotFound)
	}
	return probe.Registration, nil
}

type typeStatusDecisionInput struct {
	actor           auth.Principal
	requestID       string
	tin             string
	reference       string
	statusReference string
	req             TypeStatusDecisionRequest
	approve         bool
	now             time.Time
	today           string
}

func (s *Service) decideTypeStatusCore(ctx context.Context, tx pgx.Tx, in typeStatusDecisionInput) (TypeRegistration, error) {
	actor, requestID, tin, reference, statusReference, req, approve, now, today :=
		in.actor, in.requestID, in.tin, in.reference, in.statusReference, in.req, in.approve, in.now, in.today
	reference, err := resolveTypeStatusReference(ctx, tx, reference, statusReference, s.pack)
	if err != nil {
		return TypeRegistration{}, err
	}
	data, err := s.authorizedTypeCheckerAction(ctx, tx, actor, tin, reference)
	if err != nil {
		return TypeRegistration{}, err
	}
	statusReq, found, err := loadTypeStatusRequestForRegistration(ctx, tx, data.reg.Reference, statusReference, true, s.pack)
	if err != nil {
		return TypeRegistration{}, err
	}
	if !found {
		return TypeRegistration{}, refuse(data.partyInfo.Reference, data.partyInfo.Office, domain.ErrNotFound)
	}
	if statusReq.DecisionState != TypeStatusRequestPending {
		return s.decideDecidedTypeStatus(ctx, tx, typeStatusDecisionRun{actor: actor, data: data, statusReq: statusReq, req: req, approve: approve, now: now})
	}
	if statusReq.paused() {
		return TypeRegistration{}, refuse(statusReq.Reference, data.partyInfo.Office, domain.NewConflict(domain.ReasonTypeStatusPaused, pointerTypeStatusRequest, "type status request is paused"))
	}
	reason, err := parseTypeActionRequest(req.Revision, req.Reason, true, data.reg)
	if err != nil {
		return TypeRegistration{}, refuse(data.partyInfo.Reference, data.partyInfo.Office, err)
	}
	if statusReq.Maker == string(actor.ID) {
		return TypeRegistration{}, refuse(data.partyInfo.Reference, data.partyInfo.Office, domain.ErrForbidden)
	}
	if !approve {
		return s.rejectTypeStatusCore(ctx, tx, typeStatusDecisionRun{actor: actor, requestID: requestID, data: data, statusReq: statusReq, reason: reason, now: now, today: today})
	}
	return s.approvePendingTypeStatus(ctx, tx, typeStatusDecisionRun{actor: actor, requestID: requestID, data: data, statusReq: statusReq, reason: reason, now: now, today: today})
}

func (s *Service) decideDecidedTypeStatus(ctx context.Context, tx pgx.Tx, in typeStatusDecisionRun) (TypeRegistration, error) {
	actor, data, statusReq, req, approve, now := in.actor, in.data, in.statusReq, in.req, in.approve, in.now
	if statusReq.ProposedState == TypeStatusProposalClose {
		return s.decideDecidedTypeClosure(ctx, tx, actor, data, statusReq, approve, now)
	}
	if statusReq.ProposedState == TypeStatusProposalSuspended {
		return s.replaySuspensionStatusDecision(ctx, tx, actor, data, statusReq, approve)
	}
	if !approve || statusReq.DecisionState != TypeStatusRequestApproved ||
		statusReq.ProposedState != TypeStatusProposalReactivate ||
		statusReq.Maker == string(actor.ID) || data.reg.State != TypeRegistrationStateActive {
		return TypeRegistration{}, refuse(data.partyInfo.Reference, data.partyInfo.Office, domain.NewConflict(domain.ReasonTypeStatusRefused, pointerTypeStatusRequest, "type status decision does not match the recorded request"))
	}
	if _, err := parseTypeActionRequest(req.Revision, req.Reason, true, data.reg); err != nil {
		return TypeRegistration{}, refuse(data.partyInfo.Reference, data.partyInfo.Office, err)
	}
	effective := typeStatusEffectiveDate(statusReq, s.pack)
	latest, err := latestTypeReinstatementDate(ctx, tx, data.reg.Reference)
	if err != nil {
		return TypeRegistration{}, err
	}
	if effective == "" || latest != effective {
		return TypeRegistration{}, refuse(data.partyInfo.Reference, data.partyInfo.Office, domain.NewConflict(domain.ReasonTypeStatusRefused, pointerTypeStatusRequest, "reinstatement effective date no longer matches"))
	}
	data.reg.EffectiveDate = latest
	return data.reg, nil
}

func (s *Service) replaySuspensionStatusDecision(ctx context.Context, tx pgx.Tx, actor auth.Principal,
	data typeActionContext, statusReq TypeStatusRequest, approve bool) (TypeRegistration, error) {
	if !approve || statusReq.DecisionState != TypeStatusRequestApproved || statusReq.Maker == string(actor.ID) {
		return TypeRegistration{}, refuse(data.partyInfo.Reference, data.partyInfo.Office, domain.NewConflict(domain.ReasonTypeStatusRefused, pointerTypeStatusRequest, "type status decision does not match the recorded request"))
	}
	c, found, err := s.findSuspensionCaseForStatusRequest(ctx, tx, statusReq, data.reg.Reference)
	if err != nil {
		return TypeRegistration{}, unwrapRefusal(err)
	}
	if !found {
		return TypeRegistration{}, refuse(data.partyInfo.Reference, data.partyInfo.Office, domain.NewConflict(domain.ReasonTypeStatusRefused, pointerTypeStatusRequest, "suspension case for this status request is unavailable"))
	}
	view, err := s.suspensionClearanceView(ctx, tx, c, actor, data)
	if err != nil {
		return TypeRegistration{}, err
	}
	data.reg.Suspension = view
	return data.reg, nil
}

func (s *Service) approvePendingTypeStatus(ctx context.Context, tx pgx.Tx, in typeStatusDecisionRun) (TypeRegistration, error) {
	actor, requestID, data, statusReq, reason, now, today :=
		in.actor, in.requestID, in.data, in.statusReq, in.reason, in.now, in.today
	if err := checkCustomsVersion(ctx, tx, statusReq.Reference, data.partyInfo.Office); err != nil {
		return TypeRegistration{}, err
	}
	if statusReq.TargetRevision != data.reg.Revision || statusReq.PreviousState != data.reg.State {
		return TypeRegistration{}, refuse(data.partyInfo.Reference, data.partyInfo.Office, domain.NewConflict(domain.ReasonStaleRevision, pointerRevision, "type status request no longer matches the type registration"))
	}
	if err := s.checkTypeMove(data, statusReq.ProposedState); err != nil {
		return TypeRegistration{}, err
	}
	if statusReq.ProposedState == TypeStatusProposalSuspended {
		return s.initiateSuspensionClearance(ctx, tx, suspensionClearanceInput{actor: actor, requestID: requestID, data: data, statusReq: statusReq, reason: reason, now: now, today: today})
	}
	if statusReq.ProposedState == TypeStatusProposalClose {
		return s.approveTypeClosure(ctx, tx, typeClosureApprovalInput{action: typeClosureActionInput{actor: actor, requestID: requestID, data: data, statusReq: statusReq, now: now}, reason: reason, today: today})
	}
	if err := s.assertNoPendingSuspensionCaseTx(ctx, tx, data.reg.Reference, data.reg.Type); err != nil {
		return TypeRegistration{}, refuse(data.partyInfo.Reference, data.partyInfo.Office, err)
	}
	event, ok := TypeRegistrationTransition(data.reg.State, statusReq.ProposedState)
	if !ok {
		return TypeRegistration{}, refuse(data.partyInfo.Reference, data.partyInfo.Office, domain.NewConflict(domain.ReasonTypeStateRefused, pointerState, "type registration state does not allow this status decision"))
	}
	if statusReq.ProposedState == TypeStatusProposalReactivate {
		if err := s.verifyTypeStatusReactivationAt(ctx, tx, data, statusReq, now, today); err != nil {
			return TypeRegistration{}, err
		}
	}
	return s.applyTypeStatusApproval(ctx, tx, typeStatusDecisionRun{actor: actor, requestID: requestID, data: data, statusReq: statusReq, event: event, reason: reason, now: now, today: today})
}

// ApproveTypeStatus applies a pending type status proposal after an independent
// checker confirms the guards. Reactivation rechecks eligibility and cure;
// closure records today as the exclusive effective end.
func (s *Service) ApproveTypeStatus(ctx context.Context, actor auth.Principal, requestID, tin, reference, statusReference string,
	req TypeStatusDecisionRequest) (TypeRegistration, error) {
	now := s.clock.Now().UTC()
	today := localDay(s.pack, now)
	return s.executeTypeRegistrationAction(ctx, actor, requestID, func(ctx context.Context, tx pgx.Tx) (TypeRegistration, error) {
		return s.decideTypeStatusCore(ctx, tx, typeStatusDecisionInput{actor: actor, requestID: requestID, tin: tin, reference: reference, statusReference: statusReference, req: req, approve: true, now: now, today: today})
	})
}

// RejectTypeStatus records an independent checker rejection of a pending type
// status proposal, leaving the registration state unchanged.
func (s *Service) RejectTypeStatus(ctx context.Context, actor auth.Principal, requestID, tin, reference, statusReference string,
	req TypeStatusDecisionRequest) (TypeRegistration, error) {
	now := s.clock.Now().UTC()
	today := localDay(s.pack, now)
	return s.executeTypeRegistrationAction(ctx, actor, requestID, func(ctx context.Context, tx pgx.Tx) (TypeRegistration, error) {
		return s.decideTypeStatusCore(ctx, tx, typeStatusDecisionInput{actor: actor, requestID: requestID, tin: tin, reference: reference, statusReference: statusReference, req: req, approve: false, now: now, today: today})
	})
}

func (s *Service) checkTypeMove(data typeActionContext, proposed string) error {
	tax, ok := s.pack.TaxDefinition(data.reg.Type)
	if !ok || (proposed != TypeStatusProposalCancel && !slices.Contains(tax.IndependentMoves, proposed)) {
		return refuse(data.partyInfo.Reference, data.partyInfo.Office, domain.ErrForbidden)
	}
	return nil
}

// Refine the approved profile only when the income account becomes effective.
// A pending, rejected or future request must not change the taxpayer.
func (s *Service) refineIncomeSubtype(ctx context.Context, tx pgx.Tx, in typeActivationCommitInput) error {
	tax, _ := s.pack.TaxDefinition(in.reg.Type)
	subtype := tax.Category(in.reg.Details).Subtype
	if subtype == "" {
		return nil
	}
	owner, found, err := s.partyForTypeRegistration(ctx, tx, *in.reg)
	if err != nil {
		return err
	}
	if !found {
		return domain.NewConflict(domain.ReasonApplicationNotActive, pointerParty, "party is not available")
	}
	profile, found, err := loadPartyProfile(ctx, tx, owner.Reference, owner.Revision)
	if err != nil {
		return err
	}
	if !found {
		return domain.NewConflict(domain.ReasonInvalidState, "/profile", "party profile revision is not available")
	}
	previous := stringValue(profile.Subtype)
	if previous == subtype {
		return nil
	}
	profile.Subtype = &subtype
	next := owner.Revision + 1
	updated, err := updatePartyProfileRevision(ctx, tx, partyProfileRevisionInput{reference: owner.Reference, expectedRevision: owner.Revision, nextRevision: next, display: owner.DisplayName, now: in.now})
	if err != nil {
		return err
	}
	if !updated {
		return ErrProfileSuperseded
	}
	if err := insertPartyProfile(ctx, tx, owner.Reference, next, profile, in.now); err != nil {
		return err
	}
	return s.writeHistory(ctx, tx, historyInput{target: owner.Reference, revision: next, action: "income_subtype_refined", actor: in.actor, office: in.office, previous: previous, next: subtype, changed: []string{"subtype"}, purpose: taxTypeRegistrationPurpose, channel: in.channel, requestID: in.requestID, reason: in.reg.Reference})
}
