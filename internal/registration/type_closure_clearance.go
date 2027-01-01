package registration

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

// typeClosureScope is the explicit single-account scope of a type closure
// clearance case. The closure case shares its reference with the pending type
// status request, so every later clearance, truncation, restoration or ground
// verification operation resolves the one registration and tax type instead of
// iterating sibling accounts.
type typeClosureScope struct {
	StatusRequest TypeStatusRequest
	Registration  TypeRegistration
	Taxpayer      string
	TaxType       string
}

// typeClosureScopeTx resolves the single-account scope of a closure case by
// reference. A reference that is not a pending or decided type closure request
// returns scoped=false and leaves parent deregistration behaviour untouched.
func (s *Service) typeClosureScopeTx(ctx context.Context, db store.DBTX,
	reference string) (typeClosureScope, bool, error) {
	statusReq, found, err := loadTypeStatusRequest(ctx, db, reference, false, s.pack)
	if err != nil {
		return typeClosureScope{}, false, err
	}
	if !found || statusReq.ProposedState != TypeStatusProposalClose {
		return typeClosureScope{}, false, nil
	}
	reg, found, err := loadTypeRegistrationByReference(ctx, db, statusReq.Registration, false)
	if err != nil {
		return typeClosureScope{}, false, err
	}
	if !found {
		return typeClosureScope{}, false, fmt.Errorf("type closure case %s registration %s not found",
			reference, statusReq.Registration)
	}
	return typeClosureScope{
		StatusRequest: statusReq,
		Registration:  reg,
		Taxpayer:      reg.Taxpayer,
		TaxType:       reg.Type,
	}, true, nil
}

func (s *Service) isTypeClosureCaseTx(ctx context.Context, db store.DBTX, reference string) (bool, error) {
	_, scoped, err := s.typeClosureScopeTx(ctx, db, reference)
	return scoped, err
}

// typeClosureBackingCase builds the scoped storage row shared with the type
// status request reference. It is deliberately stored as a non-terminal,
// approved parent-status reservation so the parent pending unique index and
// terminal parent lock never leak onto sibling types; the type status request
// remains the authoritative pending decision and all clearance/filing/ground
// tables key off the same explicit reference.
func typeClosureBackingCase(data typeActionContext, statusReq TypeStatusRequest, now time.Time) TaxpayerStatusRequest {
	return TaxpayerStatusRequest{
		Reference:           statusReq.Reference,
		Taxpayer:            data.taxpayer.Reference,
		TargetRevision:      data.reg.Revision,
		PreviousState:       data.reg.State,
		ProposedState:       TaxpayerStatusActive,
		Reason:              statusReq.Reason,
		SupportingReference: statusReq.SupportingReference,
		EventDate:           statusReq.EventDate,
		Maker:               statusReq.Maker,
		DecisionState:       TypeStatusRequestApproved,
		CreatedAt:           now,
		UpdatedAt:           now,
	}
}

func insertTypeClosureBackingCase(ctx context.Context, tx pgx.Tx,
	backing TaxpayerStatusRequest) error {
	if err := insertTaxpayerStatusRequest(ctx, tx, backing); err != nil {
		return fmt.Errorf("insert type closure backing case: %w", err)
	}
	return nil
}

func loadTypeClosureBackingCase(ctx context.Context, db store.DBTX,
	reference string) (TaxpayerStatusRequest, bool, error) {
	return loadTaxpayerStatusRequest(ctx, db, reference, false)
}

func ensureTypeClosureBackingCase(ctx context.Context, tx pgx.Tx, data typeActionContext,
	statusReq TypeStatusRequest, now time.Time) (TaxpayerStatusRequest, error) {
	backing, found, err := loadTypeClosureBackingCase(ctx, tx, statusReq.Reference)
	if err != nil {
		return TaxpayerStatusRequest{}, err
	}
	if found {
		return backing, nil
	}
	backing = typeClosureBackingCase(data, statusReq, now)
	if err := insertTypeClosureBackingCase(ctx, tx, backing); err != nil {
		return TaxpayerStatusRequest{}, err
	}
	return backing, nil
}

func updateTypeClosureCaseDecision(ctx context.Context, db store.DBTX, reference, decisionState,
	decidedBy, reason string, now time.Time) error {
	tag, err := db.Exec(ctx,
		`UPDATE taxpayer_status_request
		 SET decision_state = $2, decided_by = $3, decided_at = $4,
		     decision_reason = $5, updated_at = $4
		 WHERE reference = $1`,
		reference, decisionState, decidedBy, now.UTC(), reason,
	)
	if err != nil {
		return fmt.Errorf("decide type closure case: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return nil
	}
	return nil
}

func (s *Service) planTypeClosureVerification(ctx context.Context, tx pgx.Tx, data typeActionContext,
	backing *TaxpayerStatusRequest, req *DeregistrationVerificationRequest,
	actor domain.PrincipalID, now time.Time) (*groundVerificationPlan, error) {
	verificationReq := DeregistrationVerificationRequest{}
	if req != nil {
		verificationReq = *req
	}
	eval := groundContext{
		Data: parentActionContext{
			partyInfo: data.partyInfo,
			taxpayer:  data.taxpayer,
			revision:  data.reg.Revision,
		},
		StatusReq:   *backing,
		Actor:       actor,
		Now:         now,
		Today:       localDay(s.pack, now),
		TypeClosure: true,
	}
	planned, err := s.planGroundVerification(ctx, tx, eval, verificationReq, nil)
	if err != nil {
		return nil, err
	}
	backing.VerificationState = planned.Verification.Outcome
	backing.MissingProofs = append([]string(nil), planned.Verification.MissingProofs...)
	backing.TerminalOutcome = planned.Verification.TerminalOutcome
	backing.UpdatedAt = now
	return &planned, nil
}

func (s *Service) prepareTypeClosureProposal(ctx context.Context, tx pgx.Tx, data typeActionContext,
	req *DeregistrationVerificationRequest, statusReq *TypeStatusRequest,
	actor domain.PrincipalID, now time.Time) (TaxpayerStatusRequest, *groundVerificationPlan, error) {
	closing := typeClosureBackingCase(data, *statusReq, now)
	plan, err := s.planTypeClosureVerification(ctx, tx, data, &closing, req, actor, now)
	if err != nil {
		return TaxpayerStatusRequest{}, nil, err
	}
	statusReq.ClosureReview = newClosureReview()
	statusReq.VerificationState = closing.VerificationState
	statusReq.MissingProofs = append([]string(nil), closing.MissingProofs...)
	statusReq.TerminalOutcome = closing.TerminalOutcome
	return closing, plan, nil
}

// typeClosureActionInput carries the values shared by type status actions on
// a single registration.
type typeClosureActionInput struct {
	actor     auth.Principal
	requestID string
	data      typeActionContext
	statusReq TypeStatusRequest
	now       time.Time
}

type typeClosureOpenInput struct {
	action  typeClosureActionInput
	closing TaxpayerStatusRequest
	plan    *groundVerificationPlan
	today   string
}

type typeClosureApprovalInput struct {
	action typeClosureActionInput
	reason string
	today  string
}

type typeClosureWithdrawalInput struct {
	actor           auth.Principal
	requestID       string
	tin             string
	reference       string
	statusReference string
	req             TypeStatusDecisionRequest
	now             time.Time
}

type typeStatusWithdrawalInput struct {
	action typeClosureActionInput
	reason string
}

type typeClosureTaxpayerWithdrawalInput struct {
	actor           auth.Principal
	requestID       string
	tin             string
	statusReference string
	req             TypeStatusDecisionRequest
	now             time.Time
	today           string
}

type typeClosureStateWithdrawalInput struct {
	action typeClosureActionInput
	req    TypeStatusDecisionRequest
}

type typeClosureCancelInput struct {
	data          typeActionContext
	statusReq     TypeStatusRequest
	decisionState string
	actor         string
	reason        string
	now           time.Time
}

func (s *Service) openTypeClosureCaseTx(ctx context.Context, tx pgx.Tx, in typeClosureOpenInput) error {
	action := in.action
	if slices.Contains(s.pack.Taxes.RefundTypes, action.data.reg.Type) {
		if err := s.requireVerifiedPayoutAccount(ctx, action.data.reg.Taxpayer, action.data.partyInfo); err != nil {
			return err
		}
	}
	if err := insertTypeClosureBackingCase(ctx, tx, in.closing); err != nil {
		return err
	}
	if err := s.persistTypeClosureGroundPlan(ctx, tx, action.data, in.closing, in.plan, action.now, in.today); err != nil {
		return err
	}
	if err := s.queueDeregistrationFinalPeriodTx(ctx, tx, in.closing, action.now); err != nil {
		return err
	}
	return s.evaluateProposedDeregistrationClearanceTx(ctx, tx, action.actor, action.requestID, in.closing, action.now)
}

func (s *Service) persistTypeClosureGroundPlan(ctx context.Context, tx pgx.Tx,
	data typeActionContext, backing TaxpayerStatusRequest,
	plan *groundVerificationPlan, now time.Time, today string) error {
	eval := groundContext{
		Data: parentActionContext{
			partyInfo: data.partyInfo,
			taxpayer:  data.taxpayer,
			revision:  data.reg.Revision,
		},
		StatusReq:   backing,
		Actor:       domain.PrincipalID(backing.Maker),
		Now:         now,
		Today:       today,
		TypeClosure: true,
	}
	_, err := s.persistGroundPlan(ctx, tx, eval, *plan, nil)
	return err
}

func hydrateTypeStatusClosureFields(ctx context.Context, db store.DBTX,
	r *TypeStatusRequest) error {
	if r.ProposedState != TypeStatusProposalClose {
		return nil
	}
	var state, outcome string
	var proofs []string
	err := db.QueryRow(ctx,
		`SELECT verification_state, missing_proofs, terminal_outcome, review_state, review_revision, review_reason
		 FROM taxpayer_status_request WHERE reference = $1`, r.Reference,
	).Scan(&state, &proofs, &outcome, &r.ReviewState, &r.ReviewRevision, &r.ReviewReason)
	if errors.Is(err, pgx.ErrNoRows) {
		r.VerificationState = ""
		r.MissingProofs = []string{}
		r.TerminalOutcome = ""
		return nil
	}
	if err != nil {
		return fmt.Errorf("load type closure verification state: %w", err)
	}
	r.VerificationState = state
	r.MissingProofs = normalizeVerificationSlice(proofs)
	r.TerminalOutcome = outcome
	return nil
}

func (s *Service) decideDecidedTypeClosure(ctx context.Context, tx pgx.Tx, actor auth.Principal,
	data typeActionContext, statusReq TypeStatusRequest, approve bool, now time.Time) (TypeRegistration, error) {
	switch {
	case !approve && statusReq.DecisionState == TypeStatusRequestRejected:
		if err := s.cancelTypeClosureCaseTx(ctx, tx, typeClosureCancelInput{data: data, statusReq: statusReq, decisionState: TypeStatusRequestRejected,
			actor: string(actor.ID), reason: statusReq.DecisionReason, now: now}); err != nil {
			return TypeRegistration{}, err
		}
		return data.reg, nil
	case approve && statusReq.DecisionState == TypeStatusRequestApproved:
		return data.reg, nil
	default:
		return TypeRegistration{}, refuse(data.partyInfo.Reference, data.partyInfo.Office, domain.NewConflict(domain.ReasonTypeStatusRefused, pointerStatusRequest, "type closure decision does not match the recorded request"))
	}
}

func (s *Service) approveTypeClosure(ctx context.Context, tx pgx.Tx, in typeClosureApprovalInput) (TypeRegistration, error) {
	action := in.action
	actor, requestID, data, statusReq, reason, now, today := action.actor, action.requestID, action.data, action.statusReq, in.reason, action.now, in.today
	event, ok := TypeRegistrationTransition(data.reg.State, statusReq.ProposedState)
	if !ok {
		return TypeRegistration{}, refuse(data.partyInfo.Reference, data.partyInfo.Office, domain.NewConflict(domain.ReasonTypeStateRefused, pointerState, "type registration state does not allow closure"))
	}
	if pending, err := pendingSuspensionCaseForRegistration(ctx, tx, data.reg.Reference); err != nil {
		return TypeRegistration{}, err
	} else if pending != "" {
		return TypeRegistration{}, refuse(data.partyInfo.Reference, data.partyInfo.Office,
			&SuspensionLockedError{TaxType: data.reg.Type, CaseReference: pending,
				Operation: TaxTypeOperationMaintenance})
	}
	backing, err := ensureTypeClosureBackingCase(ctx, tx, data, statusReq, now)
	if err != nil {
		return TypeRegistration{}, err
	}
	if _, found, err := loadGroundVerificationByCase(ctx, tx, statusReq.Reference); err != nil {
		return TypeRegistration{}, err
	} else if !found {
		plan, planErr := s.planTypeClosureVerification(ctx, tx, data, &backing, nil, actor.ID, now)
		if planErr != nil {
			return TypeRegistration{}, refuse(data.partyInfo.Reference, data.partyInfo.Office, planErr)
		}
		if err := s.persistTypeClosureGroundPlan(ctx, tx, data, backing, plan, now, today); err != nil {
			return TypeRegistration{}, err
		}
	}
	if err := s.queueDeregistrationFinalPeriodTx(ctx, tx, backing, now); err != nil {
		return TypeRegistration{}, err
	}
	dec := parentDecisionContext{
		data: parentActionContext{
			partyInfo: data.partyInfo,
			taxpayer:  data.taxpayer,
			revision:  data.reg.Revision,
		},
		statusReq: backing,
		state:     data.reg.State,
		revision:  data.reg.Revision,
	}
	if err := s.enforceTerminalGroundVerification(ctx, tx, actor, requestID, dec, now, today); err != nil {
		return TypeRegistration{}, err
	}
	closureDate, err := s.enforceDeregistrationClearance(ctx, tx, actor, requestID, dec, now)
	if err != nil {
		return TypeRegistration{}, err
	}
	if data.reg.EffectiveStart == "" || closureDate < data.reg.EffectiveStart {
		return TypeRegistration{}, refuse(data.partyInfo.Reference, data.partyInfo.Office, domain.NewConflict(domain.ReasonTypeStartPreventsClosure, "/effective_start", "type registration effective start prevents closure"))
	}
	return s.applyTypeClosureApproval(ctx, tx, typeClosureActionInput{actor: actor, requestID: requestID, data: data, statusReq: statusReq, now: now}, event, reason, closureDate)
}

// WithdrawTypeStatus cancels a pending type status request. Withdrawing a
// scoped closure case restores only the account that case truncated, exactly
// once, and never approves closure.
func (s *Service) WithdrawTypeStatus(ctx context.Context, actor auth.Principal, requestID,
	tin, reference, statusReference string, req TypeStatusDecisionRequest) (TypeRegistration, error) {
	now := s.clock.Now().UTC()
	return s.executeTypeRegistrationAction(ctx, actor, requestID, func(ctx context.Context, tx pgx.Tx) (TypeRegistration, error) {
		return s.withdrawTypeStatusCore(ctx, tx, typeClosureWithdrawalInput{actor: actor, requestID: requestID, tin: tin, reference: reference, statusReference: statusReference, req: req, now: now})
	})
}

func (s *Service) withdrawTypeStatusCore(ctx context.Context, tx pgx.Tx, in typeClosureWithdrawalInput) (TypeRegistration, error) {
	actor, requestID, tin, reference, statusReference, req, now := in.actor, in.requestID, in.tin, in.reference, in.statusReference, in.req, in.now
	reference, err := resolveTypeStatusReference(ctx, tx, reference, statusReference, s.pack)
	if err != nil {
		return TypeRegistration{}, err
	}
	data, err := s.loadTypeActionContext(ctx, tx, tin, reference)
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
	if err := authorizeTypeClosureWithdrawer(actor, data, statusReq); err != nil {
		return TypeRegistration{}, refuse(data.partyInfo.Reference, data.partyInfo.Office, err)
	}
	if statusReq.DecisionState == TypeStatusRequestCancelled {
		if err := s.cancelTypeClosureCaseTx(ctx, tx, typeClosureCancelInput{data: data, statusReq: statusReq,
			decisionState: TypeStatusRequestCancelled, actor: string(actor.ID), reason: statusReq.DecisionReason, now: now}); err != nil {
			return TypeRegistration{}, err
		}
		return data.reg, nil
	}
	if statusReq.DecisionState != TypeStatusRequestPending {
		return TypeRegistration{}, refuse(data.partyInfo.Reference, data.partyInfo.Office, domain.NewConflict(domain.ReasonClosureAlreadyDecided, pointerStatusRequest, "type status request is no longer pending"))
	}
	reason, err := parseTypeActionRequest(req.Revision, req.Reason, true, data.reg)
	if err != nil {
		return TypeRegistration{}, refuse(data.partyInfo.Reference, data.partyInfo.Office, err)
	}
	if err := s.applyTypeStatusWithdrawalTx(ctx, tx, typeStatusWithdrawalInput{action: typeClosureActionInput{actor: actor, requestID: requestID, data: data, statusReq: statusReq, now: now}, reason: reason}); err != nil {
		return TypeRegistration{}, err
	}
	data.reg.UpdatedAt = now
	return data.reg, nil
}

func (s *Service) applyTypeStatusWithdrawalTx(ctx context.Context, tx pgx.Tx, in typeStatusWithdrawalInput) error {
	action := in.action
	actor, requestID, data, statusReq, reason, now := action.actor, action.requestID, action.data, action.statusReq, in.reason, action.now
	updated, err := updateTypeStatusRequestDecision(ctx, tx, statusReq.Reference,
		TypeStatusRequestCancelled, string(actor.ID), reason, now)
	if err != nil {
		return err
	}
	if !updated {
		return refuse(data.partyInfo.Reference, data.partyInfo.Office, domain.NewConflict(domain.ReasonStaleRevision, pointerRevision, detailTypeStatusRequestDecided))
	}
	if err := s.writeHistory(ctx, tx, historyInput{target: data.reg.Reference, revision: data.reg.Revision, action: ActionTypeStatusCancelled, actor: actor.ID, office: data.partyInfo.Office, previous: data.reg.State, next: data.reg.State, changed: []string{}, reason: reason, purpose: taxTypeRegistrationPurpose, channel: channelStaff, requestID: requestID, registrationReference: data.reg.Reference, taxpayerReference: data.reg.Taxpayer, effectiveDate: localDay(s.pack, now)}); err != nil {
		return err
	}
	if err := s.recordTypeDecision(ctx, tx, typeDecisionInput{reg: data.reg, office: data.partyInfo.Office, action: DecisionStatusCancelled, actor: actor.ID, reason: reason, now: now}); err != nil {
		return err
	}
	return s.cancelTypeClosureCaseTx(ctx, tx, typeClosureCancelInput{data: data, statusReq: statusReq,
		decisionState: TypeStatusRequestCancelled, actor: string(actor.ID), reason: reason, now: now})
}

func (s *Service) withdrawTypeClosureAsTaxpayerCore(ctx context.Context, tx pgx.Tx,
	in typeClosureTaxpayerWithdrawalInput) (TaxpayerStatusView, error) {
	actor, requestID, tin, statusReference, req, now, today := in.actor, in.requestID, in.tin, in.statusReference, in.req, in.now, in.today
	statusReq, found, err := loadTypeStatusRequest(ctx, tx, statusReference, true, s.pack)
	if err != nil {
		return TaxpayerStatusView{}, err
	}
	if !found {
		return TaxpayerStatusView{}, refuse(refusalTargetTaxpayerStatus, "", domain.ErrNotFound)
	}
	if err := lockRegistrationTaxpayer(ctx, tx, statusReq.Registration); err != nil {
		return TaxpayerStatusView{}, err
	}
	data, err := s.loadTypeActionContext(ctx, tx, tin, statusReq.Registration)
	if err != nil {
		return TaxpayerStatusView{}, err
	}
	if err := authorizeTypeClosureWithdrawer(actor, data, statusReq); err != nil {
		return TaxpayerStatusView{}, refuse(data.partyInfo.Reference, data.partyInfo.Office, err)
	}
	if err := s.withdrawTypeClosureAsTaxpayerStateTx(ctx, tx, typeClosureStateWithdrawalInput{action: typeClosureActionInput{actor: actor, requestID: requestID, data: data, statusReq: statusReq, now: now}, req: req}); err != nil {
		return TaxpayerStatusView{}, err
	}
	return s.typeClosureWithdrawalView(ctx, tx, data, statusReference, today)
}

func (s *Service) withdrawTypeClosureAsTaxpayerStateTx(ctx context.Context, tx pgx.Tx,
	in typeClosureStateWithdrawalInput) error {
	action := in.action
	actor, data, statusReq, req, now := action.actor, action.data, action.statusReq, in.req, action.now
	if statusReq.DecisionState == TypeStatusRequestCancelled {
		return s.cancelTypeClosureCaseTx(ctx, tx, typeClosureCancelInput{data: data, statusReq: statusReq,
			decisionState: TypeStatusRequestCancelled, actor: string(actor.ID), reason: statusReq.DecisionReason, now: now})
	}
	if statusReq.DecisionState != TypeStatusRequestPending {
		return refuse(data.partyInfo.Reference, data.partyInfo.Office, domain.NewConflict(domain.ReasonClosureAlreadyDecided, pointerStatusRequest, "type status request is no longer pending"))
	}
	reason, err := parseTypeActionRequest(req.Revision, req.Reason, true, data.reg)
	if err != nil {
		return refuse(data.partyInfo.Reference, data.partyInfo.Office, err)
	}
	return s.applyTypeStatusWithdrawalTx(ctx, tx, typeStatusWithdrawalInput{action: action, reason: reason})
}

func (s *Service) typeClosureWithdrawalView(ctx context.Context, tx pgx.Tx, data typeActionContext,
	statusReference, today string) (TaxpayerStatusView, error) {
	_, revision, found, err := loadTaxpayerStatusState(ctx, tx, data.taxpayer.Reference, false)
	if err != nil {
		return TaxpayerStatusView{}, err
	}
	if !found {
		return TaxpayerStatusView{}, refuse(data.partyInfo.Reference, data.partyInfo.Office, domain.ErrNotFound)
	}
	backing, backingFound, err := loadTaxpayerStatusRequest(ctx, tx, statusReference, false)
	if err != nil {
		return TaxpayerStatusView{}, err
	}
	var requestPtr *TaxpayerStatusRequest
	if backingFound {
		requestPtr = &backing
	}
	pdata := parentActionContext{
		partyInfo: data.partyInfo,
		taxpayer:  data.taxpayer,
		revision:  revision,
	}
	return s.taxpayerStatusViewCore(ctx, tx, pdata, today, requestPtr)
}

func (s *Service) cancelTypeClosureCaseTx(ctx context.Context, tx pgx.Tx, in typeClosureCancelInput) error {
	data, statusReq, decisionState, actor, reason, now := in.data, in.statusReq, in.decisionState, in.actor, in.reason, in.now
	if statusReq.ProposedState != TypeStatusProposalClose {
		return nil
	}
	backing, found, err := loadTypeClosureBackingCase(ctx, tx, statusReq.Reference)
	if err != nil {
		return err
	}
	if !found {
		backing = typeClosureBackingCase(data, statusReq, now)
	}
	if err := s.queueDeregistrationRestoreTx(ctx, tx, backing, reason, now); err != nil {
		return err
	}
	if err := releaseReservationByHolder(ctx, tx, statusReq.Reference); err != nil {
		return err
	}
	return updateTypeClosureCaseDecision(ctx, tx, statusReq.Reference, decisionState, actor, reason, now)
}

func authorizeTypeClosureWithdrawer(actor auth.Principal, data typeActionContext,
	statusReq TypeStatusRequest) error {
	if actor.ID == "" {
		return domain.ErrForbidden
	}
	if string(actor.ID) == statusReq.Maker {
		return nil
	}
	if data.partyInfo.Owner != "" && string(actor.ID) == data.partyInfo.Owner {
		return nil
	}
	if actor.HasRole(auth.RoleMaker) && actor.Office != "" && actor.OfficeScoped(actor.Office) &&
		string(actor.Office) == data.partyInfo.Office {
		return nil
	}
	return domain.ErrForbidden
}

// loadPendingTypeClosureCases returns the backing rows of pending single-type
// closure cases in deterministic order. The backing row shares the reference
// of its pending type status request.
func loadPendingTypeClosureCases(ctx context.Context, db store.DBTX) ([]TaxpayerStatusRequest, error) {
	rows, err := db.Query(ctx,
		taxpayerStatusRequestSelect+`
		 WHERE review_state = 'pending' AND EXISTS (
		   SELECT 1 FROM type_registration_status_request ts
		   WHERE ts.reference = taxpayer_status_request.reference
		     AND ts.proposed_state = 'closed'
		     AND ts.decision_state = 'pending'
		 )
		 ORDER BY created_at, reference
		 FOR UPDATE SKIP LOCKED`)
	if err != nil {
		return nil, fmt.Errorf("load pending type closure cases: %w", err)
	}
	defer rows.Close()
	return collectRows(rows, scanTaxpayerStatusRequest,
		"scan pending type closure case", "iterate pending type closure cases")
}

func pendingTypeClosureCaseForRegistration(ctx context.Context, db store.DBTX,
	registration string) (string, error) {
	var reference string
	err := db.QueryRow(ctx,
		`SELECT reference FROM type_registration_status_request
		 WHERE registration = $1 AND proposed_state = 'closed'
		   AND decision_state = 'pending'
		 ORDER BY created_at, reference LIMIT 1`, registration,
	).Scan(&reference)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("load pending type closure case: %w", err)
	}
	return reference, nil
}
