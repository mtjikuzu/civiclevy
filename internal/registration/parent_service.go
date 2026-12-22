package registration

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/audit"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/party"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

const (
	refusalTargetTaxpayerStatus = "taxpayer-status"
	purposeTaxpayerStatus       = "taxpayer_status"
	parentStatusReadReason      = "taxpayer_status_read"
	effectivePermissionReason   = "effective_permissions_read"
)

type parentActionContext struct {
	partyInfo partyRecord
	taxpayer  TaxpayerSummary
	revision  int
}

type taxpayerStatusDecisionUpdate struct {
	reference     string
	decisionState string
	decidedBy     string
	reason        string
	effectiveDate string
	now           time.Time
}

type taxpayerStatusDecisionRecord struct {
	target   string
	revision int
	action   string
	actor    domain.PrincipalID
	office   string
	reason   string
	now      time.Time
}

type taxpayerStatusProposalInput struct {
	civilConfirmation *GroundConfirmation
	owner             bool
	actor             auth.Principal
	requestID         string
	tin               string
	req               TypeStatusProposalRequest
	now               time.Time
	today             string
}

type parentProposalInsert struct {
	data         parentActionContext
	proposed     string
	statusReq    TaxpayerStatusRequest
	verification *groundVerificationPlan
	actor        domain.PrincipalID
	now          time.Time
	today        string
}

type parentDecisionRun struct {
	actor     auth.Principal
	requestID string
	dec       parentDecisionContext
	reason    string
	now       time.Time
	today     string
}

type parentApprovedTransition struct {
	actor     auth.Principal
	requestID string
	dec       parentDecisionContext
	reason    string
	event     Event
	now       time.Time
	today     string
}

type taxpayerStatusDecisionInput struct {
	actor           auth.Principal
	requestID       string
	tin             string
	statusReference string
	req             TypeStatusDecisionRequest
	approve         bool
	now             time.Time
	today           string
}

func taxpayerStatusRequestReference() string {
	return "taxpayerstat-" + strings.ToLower(rand.Text())
}

const taxpayerStatusRequestSelect = `SELECT reference, taxpayer, target_revision,
	       previous_state, proposed_state, reason, supporting_reference,
	       COALESCE(to_char(event_date, 'YYYY-MM-DD'), ''), maker, decision_state,
	       decided_by, decided_at, decision_reason,
	       COALESCE(to_char(effective_date, 'YYYY-MM-DD'), ''), created_at, updated_at,
	       verification_state, missing_proofs, terminal_outcome, review_state, review_revision, review_reason,
	       channel, confirming_officers
	FROM taxpayer_status_request`

func scanTaxpayerStatusRequest(scanner rowScanner) (TaxpayerStatusRequest, error) {
	var r TaxpayerStatusRequest
	if err := scanner.Scan(
		&r.Reference, &r.Taxpayer, &r.TargetRevision, &r.PreviousState,
		&r.ProposedState, &r.Reason, &r.SupportingReference, &r.EventDate,
		&r.Maker, &r.DecisionState, &r.DecidedBy, &r.DecidedAt,
		&r.DecisionReason, &r.EffectiveDate, &r.CreatedAt, &r.UpdatedAt,
		&r.VerificationState, &r.MissingProofs, &r.TerminalOutcome, &r.ReviewState, &r.ReviewRevision, &r.ReviewReason,
		&r.Channel, &r.ConfirmingOfficers,
	); err != nil {
		return TaxpayerStatusRequest{}, err
	}
	if !isTerminalTaxpayerStatus(r.ProposedState) && r.VerificationState == "" {
		r.ClosureReview = ClosureReview{}
	}
	r.MissingProofs = normalizeVerificationSlice(r.MissingProofs)
	return r, nil
}

func insertTaxpayerStatusRequest(ctx context.Context, db store.DBTX, r TaxpayerStatusRequest) error {
	var eventDate any
	if r.EventDate != "" {
		parsed, err := parseDay(r.EventDate)
		if err != nil {
			return err
		}
		eventDate = parsed
	}
	_, err := db.Exec(ctx,
		`INSERT INTO taxpayer_status_request
		 (reference, taxpayer, target_revision, previous_state, proposed_state,
		  reason, supporting_reference, event_date, maker, decision_state,
		  decided_by, decided_at, decision_reason, created_at, updated_at,
		  verification_state, missing_proofs, terminal_outcome, channel)
		 VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16, $17, $18, COALESCE(NULLIF($19, ''), 'staff'))`,
		r.Reference, r.Taxpayer, r.TargetRevision, r.PreviousState, r.ProposedState,
		r.Reason, r.SupportingReference, eventDate, r.Maker, r.DecisionState,
		r.DecidedBy, r.DecidedAt, r.DecisionReason, r.CreatedAt, r.UpdatedAt,
		r.VerificationState, normalizeVerificationSlice(r.MissingProofs), r.TerminalOutcome, r.Channel,
	)
	if err != nil {
		return fmt.Errorf("insert taxpayer status request: %w", err)
	}
	return nil
}

func loadTaxpayerStatusRequests(ctx context.Context, db store.DBTX, taxpayer string) ([]TaxpayerStatusRequest, error) {
	rows, err := db.Query(ctx,
		taxpayerStatusRequestSelect+` WHERE taxpayer = $1
		   AND NOT EXISTS (SELECT 1 FROM type_registration_status_request ts
		                   WHERE ts.reference = taxpayer_status_request.reference)
		 ORDER BY created_at, reference`, taxpayer,
	)
	if err != nil {
		return nil, fmt.Errorf("load taxpayer status requests: %w", err)
	}
	defer rows.Close()
	out := make([]TaxpayerStatusRequest, 0)
	for rows.Next() {
		r, scanErr := scanTaxpayerStatusRequest(rows)
		if scanErr != nil {
			return nil, fmt.Errorf("scan taxpayer status request: %w", scanErr)
		}
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate taxpayer status requests: %w", err)
	}
	return out, nil
}

func loadTaxpayerStatusRequest(ctx context.Context, db store.DBTX, reference string, forUpdate bool) (TaxpayerStatusRequest, bool, error) {
	query := taxpayerStatusRequestSelect + ` WHERE reference = $1`
	if forUpdate {
		query += forUpdateClause
	}
	r, err := scanTaxpayerStatusRequest(db.QueryRow(ctx, query, reference))
	if errors.Is(err, pgx.ErrNoRows) {
		return TaxpayerStatusRequest{}, false, nil
	}
	if err != nil {
		return TaxpayerStatusRequest{}, false, fmt.Errorf("load taxpayer status request: %w", err)
	}
	return r, true, nil
}

func loadLatestApprovedTaxpayerStatusRequest(ctx context.Context, db store.DBTX, taxpayer, proposedState string) (TaxpayerStatusRequest, bool, error) {
	r, err := scanTaxpayerStatusRequest(db.QueryRow(ctx,
		taxpayerStatusRequestSelect+` WHERE taxpayer = $1 AND proposed_state = $2
		 AND decision_state = 'approved'
		 AND NOT EXISTS (SELECT 1 FROM type_registration_status_request ts
		                 WHERE ts.reference = taxpayer_status_request.reference)
		 ORDER BY decided_at DESC, created_at DESC, reference DESC LIMIT 1`, taxpayer, proposedState,
	))
	if errors.Is(err, pgx.ErrNoRows) {
		return TaxpayerStatusRequest{}, false, nil
	}
	if err != nil {
		return TaxpayerStatusRequest{}, false, fmt.Errorf("load latest approved taxpayer status request: %w", err)
	}
	return r, true, nil
}

func updateTaxpayerStatusRequestDecision(ctx context.Context, db store.DBTX, u taxpayerStatusDecisionUpdate) (bool, error) {
	var effective any
	if u.effectiveDate != "" {
		parsed, err := parseDay(u.effectiveDate)
		if err != nil {
			return false, err
		}
		effective = parsed
	}
	tag, err := db.Exec(ctx,
		`UPDATE taxpayer_status_request
		 SET decision_state = $2, decided_by = $3, decided_at = $4,
		     decision_reason = $5, effective_date = $6, updated_at = $4
		 WHERE reference = $1 AND decision_state = 'pending'`,
		u.reference, u.decisionState, u.decidedBy, u.now, u.reason, effective,
	)
	if err != nil {
		return false, fmt.Errorf("decide taxpayer status request: %w", err)
	}
	return tag.RowsAffected() == 1, nil
}

func pendingTaxpayerStatusRequest(ctx context.Context, db store.DBTX, taxpayer string) (bool, error) {
	var exists bool
	if err := db.QueryRow(ctx,
		`SELECT EXISTS (SELECT 1 FROM taxpayer_status_request c
		 WHERE c.taxpayer = $1 AND c.decision_state = 'pending'
		   AND NOT EXISTS (SELECT 1 FROM type_registration_status_request ts
		                   WHERE ts.reference = c.reference))`, taxpayer,
	).Scan(&exists); err != nil {
		return false, fmt.Errorf("check pending taxpayer status request: %w", err)
	}
	return exists, nil
}

func loadTaxpayerStatusState(ctx context.Context, db store.DBTX, reference string, forUpdate bool) (string, int, bool, error) {
	query := `SELECT status, revision FROM taxpayer WHERE reference = $1`
	if forUpdate {
		query += ` FOR UPDATE`
	}
	var status string
	var revision int
	err := db.QueryRow(ctx, query, reference).Scan(&status, &revision)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", 0, false, nil
	}
	if err != nil {
		return "", 0, false, fmt.Errorf("load taxpayer status state: %w", err)
	}
	return status, revision, true, nil
}

func updateTaxpayerStatusRow(ctx context.Context, db store.DBTX, reference, fromStatus, toStatus string) (bool, error) {
	tag, err := db.Exec(ctx,
		`UPDATE taxpayer SET status = $3 WHERE reference = $1 AND status = $2`,
		reference, fromStatus, toStatus,
	)
	if err != nil {
		return false, fmt.Errorf("update taxpayer status: %w", err)
	}
	return tag.RowsAffected() == 1, nil
}

func insertTaxpayerStatusDecision(ctx context.Context, db store.DBTX, d Decision) error {
	_, err := db.Exec(ctx,
		`INSERT INTO taxpayer_status_decision
		 (target, target_revision, action, actor, office, reason, recorded_at, pack_version)
		 VALUES ($1, $2, $3, $4, $5, $6, $7, $8)`,
		d.Target, d.Revision, d.Action, d.Actor, d.Office, d.Reason, d.RecordedAt, d.PackVersion,
	)
	if err != nil {
		return fmt.Errorf("insert taxpayer status decision: %w", err)
	}
	return nil
}

func (s *Service) recordTaxpayerStatusDecision(ctx context.Context, tx pgx.Tx, d taxpayerStatusDecisionRecord) error {
	return insertTaxpayerStatusDecision(ctx, tx, Decision{
		Target: d.target, Revision: d.revision, Action: d.action, Actor: string(d.actor),
		Office: officeOr(d.office, fallbackOffice), Reason: d.reason, RecordedAt: d.now,
		PackVersion: s.pack.Edition,
	})
}

func parseTaxpayerStatusProposal(req TypeStatusProposalRequest, state string, revision int, today string) (proposed, reason, supporting, eventDate string, err error) {
	issues := issueList{}
	parsedRevision := parseOptionalTypeRevision(req.Revision, &issues)
	reason = parseRequiredReason(req.Reason, &issues)
	proposed = parseTaxpayerStatusProposedState(req.ProposedState, &issues)
	if len(issues) == 0 {
		if parsedRevision != 0 && parsedRevision != revision {
			return "", "", "", "", ErrStaleRevision
		}
		if !taxpayerStatusProposals[state][proposed] {
			return "", "", "", "", ErrStateConflict
		}
	}
	supporting, eventDate = parseTypeStatusEvidence(req, proposed, today, false, &issues)
	if len(issues) > 0 {
		return "", "", "", "", validationError(issues)
	}
	return proposed, reason, supporting, eventDate, nil
}

func (s *Service) loadParentActionContext(ctx context.Context, tx pgx.Tx, tin string) (parentActionContext, error) {
	if !s.pack.TINRule().ValidTIN(tin) {
		return parentActionContext{}, refuse(refusalTargetTaxpayerStatus, string(auth.Office("")),
			validationError(issueList{{Pointer: tinPointer, Reason: reasonInvalidFormat, Detail: detailInvalidTIN}}))
	}
	partyInfo, taxpayer, found, err := loadPartyByTIN(ctx, tx, tin)
	if err != nil {
		return parentActionContext{}, err
	}
	if !found {
		return parentActionContext{}, refuse(refusalTargetTaxpayerStatus, "", domain.ErrNotFound)
	}
	_, revision, found, err := loadTaxpayerStatusState(ctx, tx, taxpayer.Reference, false)
	if err != nil {
		return parentActionContext{}, err
	}
	if !found {
		return parentActionContext{}, refuse(refusalTargetTaxpayerStatus, "", domain.ErrNotFound)
	}
	return parentActionContext{partyInfo: partyInfo, taxpayer: taxpayer, revision: revision}, nil
}

func (s *Service) loadLockedParentForProposal(ctx context.Context, tx pgx.Tx, in taxpayerStatusProposalInput) (parentActionContext, string, int, error) {
	actor, tin := in.actor, in.tin
	if actor.ID == "" {
		return parentActionContext{}, "", 0, refuse(refusalTargetTaxpayerStatus, "", domain.ErrForbidden)
	}
	data, err := s.loadParentActionContext(ctx, tx, tin)
	if err != nil {
		return parentActionContext{}, "", 0, err
	}
	if in.owner {
		err = authorizeClosureOwner(actor, data.partyInfo)
	} else {
		err = s.authorizeTypeStatusMaker(actor, data.partyInfo)
	}
	if err != nil {
		return parentActionContext{}, "", 0, refuse(data.partyInfo.Reference, data.partyInfo.Office, err)
	}
	if _, err := lockTaxpayer(ctx, tx, data.taxpayer.Reference); err != nil {
		return parentActionContext{}, "", 0, err
	}
	state, revision, found, err := loadTaxpayerStatusState(ctx, tx, data.taxpayer.Reference, true)
	if err != nil {
		return parentActionContext{}, "", 0, err
	}
	if !found {
		return parentActionContext{}, "", 0, refuse(data.partyInfo.Reference, data.partyInfo.Office, domain.ErrNotFound)
	}
	return data, state, revision, nil
}

func (s *Service) checkProposalAvailability(ctx context.Context, tx pgx.Tx, actor auth.Principal,
	data parentActionContext, proposed string) error {
	pending, err := pendingTaxpayerStatusRequest(ctx, tx, data.taxpayer.Reference)
	if err != nil {
		return err
	}
	if pending {
		return refuse(data.partyInfo.Reference, data.partyInfo.Office,
			domain.NewError(domain.CodeConflict, "a taxpayer status request is already pending"))
	}
	if proposed != TaxpayerStatusActive {
		return nil
	}
	if err := s.checkReactivationIndependence(ctx, tx, actor, data.taxpayer.Reference); err != nil {
		return refuse(data.partyInfo.Reference, data.partyInfo.Office, err)
	}
	return nil
}

func (s *Service) proposeTaxpayerStatusCore(ctx context.Context, tx pgx.Tx, in taxpayerStatusProposalInput) (TaxpayerStatusRequest, error) {
	data, state, revision, err := s.loadLockedParentForProposal(ctx, tx, in)
	if err != nil {
		return TaxpayerStatusRequest{}, err
	}
	reference := taxpayerStatusRequestReference()
	channel := channelStaff
	if in.owner {
		channel = ownerClosureChannel
		// The signed-in declaration is the supporting record. Proof is verified separately.
		in.req.SupportingReference = &reference
	}
	proposed, reason, supporting, eventDate, err := parseTaxpayerStatusProposal(in.req, state, revision, in.today)
	if err != nil {
		return TaxpayerStatusRequest{}, refuse(data.partyInfo.Reference, data.partyInfo.Office, err)
	}
	if err := validateTerminalProposalForParty(ctx, tx, data.partyInfo, proposed, eventDate); err != nil {
		return TaxpayerStatusRequest{}, refuse(data.partyInfo.Reference, data.partyInfo.Office, err)
	}
	if err := s.checkProposalAvailability(ctx, tx, in.actor, data, proposed); err != nil {
		return TaxpayerStatusRequest{}, err
	}
	statusReq := TaxpayerStatusRequest{
		Reference: reference, Channel: channel, Taxpayer: data.taxpayer.Reference,
		TargetRevision: revision, PreviousState: state, ProposedState: proposed,
		Reason: reason, SupportingReference: supporting, EventDate: eventDate,
		Maker: string(in.actor.ID), DecisionState: TypeStatusRequestPending,
		CreatedAt: in.now, UpdatedAt: in.now,
	}
	verification, planErr := s.planProposedVerification(ctx, tx, data, &statusReq, in)
	if planErr != nil {
		return TaxpayerStatusRequest{}, refuse(data.partyInfo.Reference, data.partyInfo.Office, planErr)
	}
	if err := s.insertParentProposal(ctx, tx, parentProposalInsert{
		data: data, proposed: proposed, statusReq: statusReq, verification: verification,
		actor: in.actor.ID, now: in.now, today: in.today,
	}); err != nil {
		return TaxpayerStatusRequest{}, err
	}
	if err := s.writeHistory(ctx, tx, historyInput{target: data.taxpayer.Reference, revision: revision, action: ActionTaxpayerStatusProposed, actor: in.actor.ID, office: data.partyInfo.Office, previous: state, next: state, changed: []string{}, reason: reason, purpose: purposeTaxpayerStatus, channel: channelForActor(in.actor), requestID: in.requestID}); err != nil {
		return TaxpayerStatusRequest{}, err
	}
	if err := s.recordTaxpayerStatusDecision(ctx, tx, taxpayerStatusDecisionRecord{
		target: data.taxpayer.Reference, revision: revision, action: DecisionStatusProposed,
		actor: in.actor.ID, office: data.partyInfo.Office, reason: reason, now: in.now,
	}); err != nil {
		return TaxpayerStatusRequest{}, err
	}
	if err := s.queueDeregistrationFinalPeriodTx(ctx, tx, statusReq, in.now); err != nil {
		return TaxpayerStatusRequest{}, err
	}
	if err := s.evaluateProposedDeregistrationClearanceTx(ctx, tx, in.actor, in.requestID, statusReq, in.now); err != nil {
		return TaxpayerStatusRequest{}, err
	}
	return statusReq, nil
}

func (s *Service) insertParentProposal(ctx context.Context, tx pgx.Tx, in parentProposalInsert) error {
	data, proposed, statusReq, verification := in.data, in.proposed, in.statusReq, in.verification
	if err := s.reserveParentClosure(ctx, tx, data, proposed, statusReq.Reference, in.now); err != nil {
		return err
	}
	if err := insertTaxpayerStatusRequest(ctx, tx, statusReq); err != nil {
		if isUniqueViolation(err) {
			return refuse(data.partyInfo.Reference, data.partyInfo.Office,
				domain.NewError(domain.CodeConflict, "a taxpayer status request is already pending"))
		}
		return err
	}
	if verification == nil {
		return nil
	}
	eval := groundContext{Data: data, StatusReq: statusReq, Actor: in.actor, Now: in.now, Today: in.today}
	if err := freezeRequirements(ctx, tx, statusReq.Reference, statusReq.TargetRevision, verification.catalogue); err != nil {
		return err
	}
	_, err := s.persistGroundPlan(ctx, tx, eval, *verification, nil)
	return err
}

func (s *Service) reserveParentClosure(ctx context.Context, tx pgx.Tx, data parentActionContext,
	proposed, reference string, now time.Time) error {
	if !isTerminalTaxpayerStatus(proposed) {
		return nil
	}
	if err := s.checkParentPayoutAccount(ctx, tx, data); err != nil {
		return err
	}
	if err := Reserve(ctx, tx, Reservation{
		Taxpayer: data.taxpayer.Reference, HolderKind: ReservationHolderClosure, HolderID: reference,
	}, now); err != nil {
		return refuse(data.partyInfo.Reference, data.partyInfo.Office, reserveConflict(err))
	}
	return nil
}

func (s *Service) planProposedVerification(ctx context.Context, tx pgx.Tx, data parentActionContext,
	statusReq *TaxpayerStatusRequest, in taxpayerStatusProposalInput) (*groundVerificationPlan, error) {
	if !isTerminalTaxpayerStatus(statusReq.ProposedState) {
		return nil, nil
	}
	statusReq.ClosureReview = newClosureReview()
	verificationReq := DeregistrationVerificationRequest{}
	if in.req.Verification != nil {
		verificationReq = *in.req.Verification
	}
	eval := groundContext{
		Data: data, StatusReq: *statusReq, Actor: in.actor.ID, Now: in.now, Today: in.today,
		civilConfirmation: in.civilConfirmation,
	}
	planned, err := s.planGroundVerification(ctx, tx, eval, verificationReq, nil)
	if err != nil {
		return nil, err
	}
	planned.catalogue, err = s.closureRequirements(ctx, tx, data.partyInfo, planned, in)
	if err != nil {
		return nil, err
	}
	statusReq.VerificationState = planned.Verification.Outcome
	statusReq.MissingProofs = planned.Verification.MissingProofs
	statusReq.TerminalOutcome = planned.Verification.TerminalOutcome
	return &planned, nil
}

func (s *Service) checkReactivationIndependence(ctx context.Context, tx pgx.Tx, actor auth.Principal, taxpayerRef string) error {
	suspension, found, err := loadLatestApprovedTaxpayerStatusRequest(ctx, tx, taxpayerRef, TaxpayerStatusSuspended)
	if err != nil {
		return err
	}
	if found {
		if suspension.Maker == string(actor.ID) {
			return domain.NewError(domain.CodeForbidden, "reactivation requires a different maker from the suspension")
		}
		return nil
	}
	entries, err := audit.ReadHistory(ctx, tx, taxpayerRef)
	if err != nil {
		return err
	}
	for i := len(entries) - 1; i >= 0; i-- {
		if entries[i].Action != ActionTaxpayerSuspended {
			continue
		}
		if entries[i].Actor == string(actor.ID) || parentSuspensionMakerFromHistory(entries, i) == string(actor.ID) {
			return domain.NewError(domain.CodeForbidden, "reactivation requires a different maker from the suspension")
		}
		return nil
	}
	return nil
}

func parentSuspensionMakerFromHistory(entries []audit.HistoryEntry, suspensionIndex int) string {
	for i := suspensionIndex - 1; i >= 0; i-- {
		switch entries[i].Action {
		case ActionTaxpayerStatusProposed:
			return entries[i].Actor
		case ActionTaxpayerSuspended:
			return entries[i].Actor
		}
	}
	return entries[suspensionIndex].Actor
}

// ProposeTaxpayerStatus records a reasoned maker proposal to suspend or
// reactivate a taxpayer (parent). The parent status changes only after an
// independent checker decides the proposal.
func (s *Service) ProposeTaxpayerStatus(ctx context.Context, actor auth.Principal, requestID, tin string,
	req TaxpayerStatusProposalRequest) (TaxpayerStatusRequest, error) {
	now := s.clock.Now().UTC()
	today := now.Format(isoDateLayout)
	var out TaxpayerStatusRequest
	var outcomeErr error
	err := s.store.WithTx(auth.WithPrincipal(ctx, actor), func(ctx context.Context, tx pgx.Tx) error {
		statusReq, err := s.proposeTaxpayerStatusCore(ctx, tx, taxpayerStatusProposalInput{
			actor: actor, requestID: requestID, tin: tin, req: req, now: now, today: today,
		})
		if err == nil {
			out = statusReq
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
			if auditErr := s.recordActionFailed(ctx, tx, actor, actionFailedInput{office: office, requestID: requestID, purpose: purposeTaxpayerStatus, target: ref.target, reason: refusalReason(ref.cause)}); auditErr != nil {
				return auditErr
			}
		}
		outcomeErr = ref.cause
		return nil
	})
	if err != nil {
		return TaxpayerStatusRequest{}, err
	}
	if outcomeErr != nil {
		return TaxpayerStatusRequest{}, outcomeErr
	}
	return out, nil
}

// ProposeParentStatus is an alias for ProposeTaxpayerStatus.
func (s *Service) ProposeParentStatus(ctx context.Context, actor auth.Principal, requestID, tin string,
	req ParentStatusProposalRequest) (TaxpayerStatusRequest, error) {
	return s.ProposeTaxpayerStatus(ctx, actor, requestID, tin, req)
}

func (s *Service) resolveTaxpayerStatusContext(ctx context.Context, tx pgx.Tx, tin string,
	statusReq TaxpayerStatusRequest) (parentActionContext, error) {
	if tin != "" {
		data, err := s.loadParentActionContext(ctx, tx, tin)
		if err != nil {
			return parentActionContext{}, err
		}
		if data.taxpayer.Reference != statusReq.Taxpayer {
			return parentActionContext{}, refuse(refusalTargetTaxpayerStatus, "", domain.ErrNotFound)
		}
		return data, nil
	}
	taxpayer, found, err := loadTaxpayerByReference(ctx, tx, statusReq.Taxpayer)
	if err != nil {
		return parentActionContext{}, err
	}
	if !found {
		return parentActionContext{}, refuse(refusalTargetTaxpayerStatus, "", domain.ErrNotFound)
	}
	partyInfo, found, err := loadPartyByReference(ctx, tx, taxpayer.Party, false)
	if err != nil {
		return parentActionContext{}, err
	}
	if !found {
		return parentActionContext{}, refuse(refusalTargetTaxpayerStatus, "", domain.ErrNotFound)
	}
	_, revision, found, err := loadTaxpayerStatusState(ctx, tx, taxpayer.Reference, false)
	if err != nil {
		return parentActionContext{}, err
	}
	if !found {
		return parentActionContext{}, refuse(refusalTargetTaxpayerStatus, "", domain.ErrNotFound)
	}
	return parentActionContext{partyInfo: partyInfo, taxpayer: taxpayer, revision: revision}, nil
}

func (s *Service) verifyParentReactivation(statusReq TaxpayerStatusRequest, today string) error {
	issues := issueList{}
	if strings.TrimSpace(statusReq.SupportingReference) == "" {
		issues.add(supportingReferencePointer, reasonMissing, "supporting reference is required")
	}
	switch {
	case statusReq.EventDate == "":
		issues.add(eventDatePointer, reasonMissing, "event date is required")
	case !validDay(statusReq.EventDate):
		issues.add(eventDatePointer, reasonInvalidFormat, detailInvalidDate)
	case statusReq.EventDate > today:
		issues.add(eventDatePointer, "future_date", "event date cannot be in the future")
	}
	if len(issues) > 0 {
		return validationError(issues)
	}
	if today < s.pack.ValidFrom || today > s.pack.ValidUntil {
		return domain.NewError(domain.CodeConflict, "pack edition is outside its validity")
	}
	return nil
}

func parentStatusDecisionAction(proposed string) string {
	switch proposed {
	case TaxpayerStatusActive:
		return DecisionReactivated
	case TaxpayerStatusDeregistered:
		return DecisionDeregistered
	case TaxpayerStatusDeceased:
		return DecisionDeceased
	default:
		return DecisionSuspended
	}
}

type parentDecisionContext struct {
	data      parentActionContext
	statusReq TaxpayerStatusRequest
	state     string
	revision  int
}

func (s *Service) loadParentDecisionContext(ctx context.Context, tx pgx.Tx, actor auth.Principal,
	tin, statusReference string) (parentDecisionContext, error) {
	if actor.ID == "" || statusReference == "" {
		if actor.ID == "" {
			return parentDecisionContext{}, refuse(refusalTargetTaxpayerStatus, "", domain.ErrForbidden)
		}
		return parentDecisionContext{}, refuse(refusalTargetTaxpayerStatus, "", domain.ErrNotFound)
	}
	probe, found, err := loadTaxpayerStatusRequest(ctx, tx, statusReference, false)
	if err != nil {
		return parentDecisionContext{}, err
	}
	if !found {
		return parentDecisionContext{}, refuse(refusalTargetTaxpayerStatus, "", domain.ErrNotFound)
	}
	if scoped, scopeErr := s.isTypeClosureCaseTx(ctx, tx, statusReference); scopeErr != nil {
		return parentDecisionContext{}, scopeErr
	} else if scoped {
		return parentDecisionContext{}, refuse(refusalTargetTaxpayerStatus, "", ErrStateConflict)
	}
	data, err := s.resolveTaxpayerStatusContext(ctx, tx, tin, probe)
	if err != nil {
		return parentDecisionContext{}, err
	}
	if _, err := lockTaxpayer(ctx, tx, data.taxpayer.Reference); err != nil {
		return parentDecisionContext{}, err
	}
	statusReq, found, err := loadTaxpayerStatusRequest(ctx, tx, statusReference, true)
	if err != nil {
		return parentDecisionContext{}, err
	}
	if !found {
		return parentDecisionContext{}, refuse(data.partyInfo.Reference, data.partyInfo.Office, domain.ErrNotFound)
	}
	state, revision, found, err := loadTaxpayerStatusState(ctx, tx, data.taxpayer.Reference, true)
	if err != nil {
		return parentDecisionContext{}, err
	}
	if !found {
		return parentDecisionContext{}, refuse(data.partyInfo.Reference, data.partyInfo.Office, domain.ErrNotFound)
	}
	if err := s.authorizeParentStatusDecider(ctx, tx, actor, data, statusReq); err != nil {
		return parentDecisionContext{}, err
	}
	return parentDecisionContext{data: data, statusReq: statusReq, state: state, revision: revision}, nil
}

func (s *Service) authorizeParentStatusDecider(ctx context.Context, tx pgx.Tx, actor auth.Principal,
	data parentActionContext, statusReq TaxpayerStatusRequest) error {
	contributors := []domain.PrincipalID{domain.PrincipalID(statusReq.Maker)}
	for _, officer := range statusReq.ConfirmingOfficers {
		contributors = append(contributors, domain.PrincipalID(officer))
	}
	if statusReq.ProposedState == TaxpayerStatusActive {
		suspension, ok, err := loadLatestApprovedTaxpayerStatusRequest(ctx, tx, data.taxpayer.Reference, TaxpayerStatusSuspended)
		if err != nil {
			return err
		}
		if ok {
			contributors = append(contributors, domain.PrincipalID(suspension.Maker))
		}
	}
	if err := s.authorizeChecker(actor, Application{Office: data.partyInfo.Office, segment: data.partyInfo.segment}, contributors); err != nil {
		return refuse(data.partyInfo.Reference, data.partyInfo.Office, err)
	}
	if statusReq.Channel == ownerClosureChannel && len(statusReq.ConfirmingOfficers) == 0 {
		return refuse(data.partyInfo.Reference, data.partyInfo.Office, domain.NewError(domain.CodeConflict, "an officer must confirm this closure request first"))
	}
	return nil
}

func parseParentStatusDecision(req TypeStatusDecisionRequest, revision int, data parentActionContext) (string, error) {
	issues := issueList{}
	requestedRevision := parseOptionalTypeRevision(req.Revision, &issues)
	reason := parseRequiredReason(req.Reason, &issues)
	if len(issues) > 0 {
		return "", refuse(data.partyInfo.Reference, data.partyInfo.Office, validationError(issues))
	}
	if requestedRevision != 0 && requestedRevision != revision {
		return "", refuse(data.partyInfo.Reference, data.partyInfo.Office, ErrStaleRevision)
	}
	return reason, nil
}

func (s *Service) rejectTaxpayerStatusCore(ctx context.Context, tx pgx.Tx, in parentDecisionRun) (TaxpayerStatusView, error) {
	actor, requestID, dec, reason, now, today := in.actor, in.requestID, in.dec, in.reason, in.now, in.today
	d := dec.data
	updated, err := updateTaxpayerStatusRequestDecision(ctx, tx, taxpayerStatusDecisionUpdate{
		reference: dec.statusReq.Reference, decisionState: TypeStatusRequestRejected,
		decidedBy: string(actor.ID), reason: reason, now: now,
	})
	if err != nil {
		return TaxpayerStatusView{}, err
	}
	if !updated {
		return TaxpayerStatusView{}, refuse(d.partyInfo.Reference, d.partyInfo.Office, ErrStateConflict)
	}
	if err := s.writeHistory(ctx, tx, historyInput{target: d.taxpayer.Reference, revision: dec.revision, action: ActionTaxpayerStatusRejected, actor: actor.ID, office: d.partyInfo.Office, previous: dec.state, next: dec.state, changed: []string{}, reason: reason, purpose: purposeTaxpayerStatus, channel: channelStaff, requestID: requestID}); err != nil {
		return TaxpayerStatusView{}, err
	}
	if err := s.recordTaxpayerStatusDecision(ctx, tx, taxpayerStatusDecisionRecord{
		target: d.taxpayer.Reference, revision: dec.revision, action: DecisionStatusRejected,
		actor: actor.ID, office: d.partyInfo.Office, reason: reason, now: now,
	}); err != nil {
		return TaxpayerStatusView{}, err
	}
	if err := s.queueDeregistrationRestoreTx(ctx, tx, dec.statusReq, reason, now); err != nil {
		return TaxpayerStatusView{}, err
	}
	if err := releaseReservationByHolder(ctx, tx, dec.statusReq.Reference); err != nil {
		return TaxpayerStatusView{}, err
	}
	decided, _, err := loadTaxpayerStatusRequest(ctx, tx, dec.statusReq.Reference, false)
	if err != nil {
		return TaxpayerStatusView{}, err
	}
	return s.taxpayerStatusViewCore(ctx, tx, d, today, &decided)
}

func (s *Service) checkParentApprovalGuards(ctx context.Context, tx pgx.Tx, actor auth.Principal, requestID string,
	dec parentDecisionContext, now time.Time, today string) error {
	d := dec.data
	proposed := dec.statusReq.ProposedState
	if proposed == TaxpayerStatusActive {
		if err := s.verifyParentReactivation(dec.statusReq, today); err != nil {
			return refuse(d.partyInfo.Reference, d.partyInfo.Office, err)
		}
		return nil
	}
	if !isTerminalTaxpayerStatus(proposed) {
		return nil
	}
	if err := s.verifyParentTerminalRequest(ctx, tx, d.partyInfo, dec.statusReq, today); err != nil {
		return refuse(d.partyInfo.Reference, d.partyInfo.Office, err)
	}
	if err := s.enforceTerminalGroundVerification(ctx, tx, actor, requestID, dec, now, today); err != nil {
		return err
	}
	if proposed != TaxpayerStatusDeregistered {
		return nil
	}
	blockers, err := loadOutstandingLocalRequests(ctx, tx, d.taxpayer.Reference, d.partyInfo.Reference)
	if err != nil {
		return err
	}
	if len(blockers) > 0 {
		blockedReason := "outstanding local request: " + outstandingRequestSummary(blockers)
		if err := s.writeHistory(ctx, tx, historyInput{target: d.taxpayer.Reference, revision: dec.revision, action: ActionTaxpayerClosureBlocked, actor: actor.ID, office: d.partyInfo.Office, previous: dec.state, next: dec.state, changed: []string{}, reason: blockedReason, purpose: purposeTaxpayerStatus, channel: channelStaff, requestID: requestID}); err != nil {
			return err
		}
		if err := s.recordTaxpayerStatusDecision(ctx, tx, taxpayerStatusDecisionRecord{
			target: d.taxpayer.Reference, revision: dec.revision, action: DecisionClosureBlocked,
			actor: actor.ID, office: d.partyInfo.Office, reason: blockedReason, now: now,
		}); err != nil {
			return err
		}
		return refuse(d.partyInfo.Reference, d.partyInfo.Office, domain.NewError(domain.CodeConflict, blockedReason))
	}
	_, err = s.enforceDeregistrationClearance(ctx, tx, actor, requestID, dec, now)
	return err
}

func (s *Service) applyParentStatusRow(ctx context.Context, tx pgx.Tx, dec parentDecisionContext,
	reason string, retentionYears int, retentionUntil string, now time.Time) (bool, error) {
	d := dec.data
	if isTerminalTaxpayerStatus(dec.statusReq.ProposedState) {
		return archiveTaxpayerTerminalRowWithRetention(ctx, tx, taxpayerTerminalArchiveInput{
			reference: d.taxpayer.Reference, fromStatus: dec.state, toStatus: dec.statusReq.ProposedState,
			eventDate: dec.statusReq.EventDate, reason: reason, evidence: dec.statusReq.SupportingReference,
			requestRef: dec.statusReq.Reference, retentionYears: retentionYears,
			retentionUntil: retentionUntil, now: now,
		})
	}
	return updateTaxpayerStatusRow(ctx, tx, d.taxpayer.Reference, dec.state, dec.statusReq.ProposedState)
}

func (s *Service) applyTerminalClosureEffects(ctx context.Context, tx pgx.Tx, actor auth.Principal, requestID string,
	dec parentDecisionContext, now time.Time, today string) error {
	d := dec.data
	proposed := dec.statusReq.ProposedState
	closeReason, cancelReason, archiveReason := terminalClosureReasons(dec.statusReq, proposed)
	if err := s.closeTypesForTerminal(ctx, tx, terminalTypesInput{taxpayerRef: d.taxpayer.Reference, actor: actor.ID, office: d.partyInfo.Office,
		closeReason: closeReason, cancelReason: cancelReason, now: now, today: today, requestID: requestID, cancelPending: proposed == TaxpayerStatusDeceased}); err != nil {
		if isRefusal(err) {
			return refuse(d.partyInfo.Reference, d.partyInfo.Office, err)
		}
		return err
	}
	if err := s.endRepresentativeRolesForTerminal(ctx, tx, terminalRepresentativeInput{taxpayerRef: d.taxpayer.Reference,
		actor: actor.ID, office: d.partyInfo.Office, requestID: requestID, now: now}); err != nil {
		if isRefusal(err) {
			return refuse(d.partyInfo.Reference, d.partyInfo.Office, err)
		}
		return err
	}
	if proposed == TaxpayerStatusDeceased {
		if err := s.cancelPendingApplicationsForTerminal(ctx, tx, terminalApplicationsInput{partyRef: d.partyInfo.Reference,
			actor: actor.ID, office: d.partyInfo.Office, reason: cancelReason, now: now, requestID: requestID}); err != nil {
			if isRefusal(err) {
				return refuse(d.partyInfo.Reference, d.partyInfo.Office, err)
			}
			return err
		}
	}
	if proposed == TaxpayerStatusDeregistered {
		if err := s.applyDeregistrationTerminalEffects(ctx, tx, deregistrationTerminalEffectInput{
			actor: actor, requestID: requestID, dec: dec, reason: closeReason, now: now, effectiveDate: today,
		}); err != nil {
			return err
		}
	}
	return s.archivePartyIdentityForTerminal(ctx, tx, d.partyInfo.Reference, actor.ID,
		d.partyInfo.Office, archiveReason, requestID)
}

func (s *Service) approveTaxpayerStatusCore(ctx context.Context, tx pgx.Tx, in parentDecisionRun) (TaxpayerStatusView, error) {
	actor, requestID, dec, reason, now, today := in.actor, in.requestID, in.dec, in.reason, in.now, in.today
	d := dec.data
	event, ok := TaxpayerStatusTransition(dec.state, dec.statusReq.ProposedState)
	if !ok {
		return TaxpayerStatusView{}, refuse(d.partyInfo.Reference, d.partyInfo.Office, ErrStateConflict)
	}
	if err := s.checkParentApprovalGuards(ctx, tx, actor, requestID, dec, now, today); err != nil {
		return TaxpayerStatusView{}, err
	}
	if err := s.queueDeregistrationFinalPeriodTx(ctx, tx, dec.statusReq, now); err != nil {
		return TaxpayerStatusView{}, err
	}
	if err := s.applyApprovedStatusTransition(ctx, tx, parentApprovedTransition{
		actor: actor, requestID: requestID, dec: dec, reason: reason, event: event, now: now, today: today,
	}); err != nil {
		return TaxpayerStatusView{}, err
	}
	if err := s.recordApprovalSideEffects(ctx, tx, in); err != nil {
		return TaxpayerStatusView{}, err
	}
	if err := releaseReservationByHolder(ctx, tx, dec.statusReq.Reference); err != nil {
		return TaxpayerStatusView{}, err
	}
	decided, _, err := loadTaxpayerStatusRequest(ctx, tx, dec.statusReq.Reference, false)
	if err != nil {
		return TaxpayerStatusView{}, err
	}
	d.taxpayer.Status = dec.statusReq.ProposedState
	return s.taxpayerStatusViewCore(ctx, tx, d, today, &decided)
}

func (s *Service) applyApprovedStatusTransition(ctx context.Context, tx pgx.Tx, in parentApprovedTransition) error {
	actor, requestID, dec, reason, event, now, today :=
		in.actor, in.requestID, in.dec, in.reason, in.event, in.now, in.today
	decisionUpdated, err := updateTaxpayerStatusRequestDecision(ctx, tx, taxpayerStatusDecisionUpdate{
		reference: dec.statusReq.Reference, decisionState: TypeStatusRequestApproved,
		decidedBy: string(actor.ID), reason: reason, effectiveDate: today, now: now,
	})
	if err != nil {
		return err
	}
	if !decisionUpdated {
		return refuse(dec.data.partyInfo.Reference, dec.data.partyInfo.Office, ErrStateConflict)
	}
	retentionYears, retentionUntil, changedFields, historyMetadata :=
		s.terminalApprovalFields(dec.statusReq.ProposedState, event, today)
	updated, err := s.applyParentStatusRow(ctx, tx, dec, reason,
		retentionYears, retentionUntil, now)
	if err != nil {
		return err
	}
	if !updated {
		return refuse(dec.data.partyInfo.Reference, dec.data.partyInfo.Office, ErrStateConflict)
	}
	return s.writeHistoryMetadata(ctx, tx, historyInput{target: dec.data.taxpayer.Reference, revision: dec.revision, action: event.Action, actor: actor.ID, office: dec.data.partyInfo.Office, previous: event.PreviousState, next: event.NextState, changed: changedFields, reason: reason, purpose: purposeTaxpayerStatus, channel: channelStaff, requestID: requestID, metadata: historyMetadata})
}

func (s *Service) recordApprovalSideEffects(ctx context.Context, tx pgx.Tx, in parentDecisionRun) error {
	actor, requestID, dec, reason, now, today := in.actor, in.requestID, in.dec, in.reason, in.now, in.today
	d := dec.data
	if err := s.recordTaxpayerStatusDecision(ctx, tx, taxpayerStatusDecisionRecord{
		target: d.taxpayer.Reference, revision: dec.revision,
		action: parentStatusDecisionAction(dec.statusReq.ProposedState), actor: actor.ID,
		office: d.partyInfo.Office, reason: reason, now: now,
	}); err != nil {
		return err
	}
	if dec.statusReq.ProposedState == TaxpayerStatusActive {
		if err := s.recordTaxpayerActivity(ctx, tx, taxpayerActivityInput{
			taxpayerRef: d.taxpayer.Reference, kind: ActivityTaxpayerReactivation, day: today,
			source: dec.statusReq.Reference, actor: actor.ID, office: d.partyInfo.Office, now: now, requestID: requestID,
		}); err != nil {
			return err
		}
	}
	if !isTerminalTaxpayerStatus(dec.statusReq.ProposedState) {
		return nil
	}
	return s.applyTerminalClosureEffects(ctx, tx, actor, requestID, dec, now, today)
}

func (s *Service) decideTaxpayerStatusCore(ctx context.Context, tx pgx.Tx, in taxpayerStatusDecisionInput) (TaxpayerStatusView, error) {
	actor, requestID, req, approve, now, today := in.actor, in.requestID, in.req, in.approve, in.now, in.today
	dec, err := s.loadParentDecisionContext(ctx, tx, actor, in.tin, in.statusReference)
	if err != nil {
		return TaxpayerStatusView{}, err
	}
	if dec.statusReq.DecisionState != TypeStatusRequestPending {
		view, handled, replayErr := s.replayParentStatusDecision(ctx, tx, dec, approve, now, today)
		if handled {
			return view, replayErr
		}
	}
	if dec.statusReq.paused() {
		return TaxpayerStatusView{}, refuse(dec.statusReq.Reference, dec.data.partyInfo.Office, ErrStateConflict)
	}
	reason, err := parseParentStatusDecision(req, dec.revision, dec.data)
	if err != nil {
		return TaxpayerStatusView{}, err
	}
	if dec.statusReq.DecisionState != TypeStatusRequestPending {
		return TaxpayerStatusView{}, refuse(dec.data.partyInfo.Reference, dec.data.partyInfo.Office, ErrStateConflict)
	}
	run := parentDecisionRun{
		actor: actor, requestID: requestID, dec: dec, reason: reason, now: now, today: today,
	}
	if !approve {
		return s.rejectTaxpayerStatusCore(ctx, tx, run)
	}
	if dec.statusReq.TargetRevision != dec.revision || dec.statusReq.PreviousState != dec.state {
		return TaxpayerStatusView{}, refuse(dec.data.partyInfo.Reference, dec.data.partyInfo.Office, ErrStateConflict)
	}
	return s.approveTaxpayerStatusCore(ctx, tx, run)
}

// ApproveTaxpayerStatus applies a pending parent status proposal after an
// independent checker confirms the guards. Reactivation requires fresh proof
// and restores only types that remain independently eligible.
func (s *Service) ApproveTaxpayerStatus(ctx context.Context, actor auth.Principal, requestID, tin, statusReference string,
	req TaxpayerStatusDecisionRequest) (TaxpayerStatusView, error) {
	now := s.clock.Now().UTC()
	today := now.Format(isoDateLayout)
	return s.executeTaxpayerStatusDecision(ctx, actor, requestID, func(ctx context.Context, tx pgx.Tx) (TaxpayerStatusView, error) {
		return s.decideTaxpayerStatusCore(ctx, tx, taxpayerStatusDecisionInput{
			actor: actor, requestID: requestID, tin: tin, statusReference: statusReference,
			req: req, approve: true, now: now, today: today,
		})
	})
}

// ApproveParentStatus is an alias for ApproveTaxpayerStatus.
func (s *Service) ApproveParentStatus(ctx context.Context, actor auth.Principal, requestID, tin, statusReference string,
	req ParentStatusDecisionRequest) (TaxpayerStatusView, error) {
	return s.ApproveTaxpayerStatus(ctx, actor, requestID, tin, statusReference, req)
}

// RejectTaxpayerStatus records an independent checker rejection of a pending
// parent status proposal, leaving the taxpayer status unchanged.
func (s *Service) RejectTaxpayerStatus(ctx context.Context, actor auth.Principal, requestID, tin, statusReference string,
	req TaxpayerStatusDecisionRequest) (TaxpayerStatusView, error) {
	now := s.clock.Now().UTC()
	today := now.Format(isoDateLayout)
	return s.executeTaxpayerStatusDecision(ctx, actor, requestID, func(ctx context.Context, tx pgx.Tx) (TaxpayerStatusView, error) {
		return s.decideTaxpayerStatusCore(ctx, tx, taxpayerStatusDecisionInput{
			actor: actor, requestID: requestID, tin: tin, statusReference: statusReference,
			req: req, approve: false, now: now, today: today,
		})
	})
}

// RejectParentStatus is an alias for RejectTaxpayerStatus.
func (s *Service) RejectParentStatus(ctx context.Context, actor auth.Principal, requestID, tin, statusReference string,
	req ParentStatusDecisionRequest) (TaxpayerStatusView, error) {
	return s.RejectTaxpayerStatus(ctx, actor, requestID, tin, statusReference, req)
}

func (s *Service) executeTaxpayerStatusDecision(ctx context.Context, actor auth.Principal, requestID string,
	fn func(context.Context, pgx.Tx) (TaxpayerStatusView, error)) (TaxpayerStatusView, error) {
	var out TaxpayerStatusView
	var outcomeErr error
	err := s.store.WithTx(auth.WithPrincipal(ctx, actor), func(ctx context.Context, tx pgx.Tx) error {
		view, err := fn(ctx, tx)
		if err == nil {
			out = view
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
			if auditErr := s.recordActionFailed(ctx, tx, actor, actionFailedInput{office: office, requestID: requestID, purpose: purposeTaxpayerStatus, target: ref.target, reason: refusalReason(ref.cause)}); auditErr != nil {
				return auditErr
			}
		}
		outcomeErr = ref.cause
		return nil
	})
	if err != nil {
		return TaxpayerStatusView{}, err
	}
	if outcomeErr != nil {
		return TaxpayerStatusView{}, outcomeErr
	}
	return out, nil
}

func latestTerminalOutcome(request *TaxpayerStatusRequest, requests []TaxpayerStatusRequest) string {
	if request != nil && request.TerminalOutcome != "" {
		return request.TerminalOutcome
	}
	for index := len(requests) - 1; index >= 0; index-- {
		if requests[index].TerminalOutcome != "" {
			return requests[index].TerminalOutcome
		}
	}
	return ""
}

func (s *Service) effectivePermissionsCore(ctx context.Context, tx pgx.Tx, taxpayer TaxpayerSummary, day string) (EffectivePermissionsView, error) {
	history, err := audit.ReadHistory(ctx, tx, taxpayer.Reference)
	if err != nil {
		return EffectivePermissionsView{}, err
	}
	parentState := parentStateAsOf(history, day, taxpayer.Status)
	view := EffectivePermissionsView{
		Taxpayer: taxpayer.Reference, TIN: taxpayer.TIN, Date: day,
		ParentState: parentState, Permissions: []EffectivePermission{},
	}
	if parentState != TaxpayerStatusActive {
		_, view.ParentRestriction = DeriveEffectivePermission(parentState, TypeRegistrationStateActive)
	}
	registrations, err := loadDatedMemberships(ctx, tx, taxpayer.Reference, day)
	if err != nil {
		return EffectivePermissionsView{}, err
	}
	for i := range registrations {
		permission, entryErr := s.effectivePermissionForRegistration(ctx, tx, registrations[i], parentState, day)
		if entryErr != nil {
			return EffectivePermissionsView{}, entryErr
		}
		view.Permissions = append(view.Permissions, permission)
	}
	return view, nil
}

func (s *Service) effectivePermissionForRegistration(ctx context.Context, tx pgx.Tx,
	reg TypeRegistration, parentState, day string,
) (EffectivePermission, error) {
	if err := hydrateDatedRegistration(ctx, tx, &reg, day); err != nil {
		return EffectivePermission{}, err
	}
	typeState := membershipStateAsOf(reg, day)
	allowed, reason := DeriveEffectivePermission(parentState, typeState)
	permission := EffectivePermission{
		Type: reg.Type, Registration: reg.Reference, Date: day,
		ParentState: parentState, TypeState: typeState,
		EffectiveStart: reg.EffectiveStart, EffectiveEnd: reg.EffectiveEnd,
	}
	if allowed {
		issues, err := s.typeChoiceEligibilityIssues(ctx, tx, reg, day)
		if err != nil {
			return EffectivePermission{}, err
		}
		if len(issues) > 0 {
			allowed = false
			reason = RestrictionIneligible
			permission.EligibilityReasons = issueReasons(issues)
		}
	}
	permission.Allowed = allowed
	permission.Reason = reason
	permission.EffectiveState = "restricted"
	if allowed {
		permission.EffectiveState = TypeRegistrationStateActive
	}
	return permission, nil
}

func issueReasons(issues []party.FieldIssue) []string {
	reasons := make([]string, 0, len(issues))
	for _, issue := range issues {
		if strings.TrimSpace(issue.Reason) != "" {
			reasons = append(reasons, issue.Reason)
		}
	}
	return dedupeStrings(reasons)
}

func (s *Service) taxpayerStatusViewCore(ctx context.Context, tx pgx.Tx, data parentActionContext, day string,
	request *TaxpayerStatusRequest) (TaxpayerStatusView, error) {
	state, revision, found, err := loadTaxpayerStatusState(ctx, tx, data.taxpayer.Reference, false)
	if err != nil {
		return TaxpayerStatusView{}, err
	}
	if !found {
		return TaxpayerStatusView{}, refuse(data.partyInfo.Reference, data.partyInfo.Office, domain.ErrNotFound)
	}
	requests, err := loadTaxpayerStatusRequests(ctx, tx, data.taxpayer.Reference)
	if err != nil {
		return TaxpayerStatusView{}, err
	}
	history, err := audit.ReadHistory(ctx, tx, data.taxpayer.Reference)
	if err != nil {
		return TaxpayerStatusView{}, err
	}
	data.taxpayer.Status = state
	permissions, err := s.effectivePermissionsCore(ctx, tx, data.taxpayer, day)
	if err != nil {
		return TaxpayerStatusView{}, err
	}
	activityDate, hasActivity, err := latestTaxpayerActivity(ctx, tx, data.taxpayer.Reference)
	if err != nil {
		return TaxpayerStatusView{}, err
	}
	inactiveDays := 0
	if hasActivity {
		inactiveDays, err = elapsedCalendarDays(activityDate, day)
		if err != nil {
			return TaxpayerStatusView{}, err
		}
	}
	view := TaxpayerStatusView{
		Taxpayer: data.taxpayer.Reference, TIN: data.taxpayer.TIN, Status: parentStateAsOf(history, day, state),
		Revision: revision, Date: day, Request: request, StatusRequests: requests,
		History: history, EffectivePermissions: permissions.Permissions,
		LastActivityDate: activityDate, ActivityDate: activityDate, InactiveDays: inactiveDays,
	}
	archivedAt, terminalEventDate, closureReason, closureEvidence, closureRequest, archived, err :=
		loadTaxpayerArchive(ctx, tx, data.taxpayer.Reference)
	if err != nil {
		return TaxpayerStatusView{}, err
	}
	view.Archived = archived
	view.ArchivedAt = archivedAt
	view.TerminalEventDate = terminalEventDate
	view.TerminalOutcome = latestTerminalOutcome(request, requests)
	view.ClosureReason = closureReason
	view.ClosureEvidence = closureEvidence
	view.ClosureRequest = closureRequest
	retentionYears, retentionUntil, err := loadTaxpayerRetention(ctx, tx, data.taxpayer.Reference)
	if err != nil {
		return TaxpayerStatusView{}, err
	}
	view.RetentionYears = retentionYears
	view.RetentionUntil = retentionUntil
	view.ReadOnly = archived || view.Status == TaxpayerStatusMerged
	outstanding, err := loadOutstandingLocalRequests(ctx, tx, data.taxpayer.Reference, data.partyInfo.Reference)
	if err != nil {
		return TaxpayerStatusView{}, err
	}
	view.OutstandingRequests = outstanding
	view.EffectiveDate = latestStatusEffectiveDate(requests)
	return view, nil
}

func latestStatusEffectiveDate(requests []TaxpayerStatusRequest) string {
	for i := len(requests) - 1; i >= 0; i-- {
		if requests[i].EffectiveDate != "" {
			return requests[i].EffectiveDate
		}
	}
	return ""
}

// EffectivePermissionsAsOf derives effective permissions for a taxpayer on day
// from both the parent status history and each type's status history.
func (s *Service) EffectivePermissionsAsOf(ctx context.Context, actor auth.Principal, requestID, tin, day string) (EffectivePermissionsView, error) {
	if day == "" {
		day = s.clock.Now().UTC().Format(isoDateLayout)
	}
	var out EffectivePermissionsView
	var outcomeErr error
	err := s.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		view, err := s.effectivePermissionsForActor(ctx, tx, actor, requestID, tin, day)
		if err == nil {
			out = view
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
			if auditErr := s.recordReadDenied(ctx, tx, actor, auditReadInput{office: office, requestID: requestID, purpose: audit.PurposeReadHistory, targetKind: refusalTargetEffectivePermissions, reason: refusalReason(ref.cause)}); auditErr != nil {
				return auditErr
			}
		}
		outcomeErr = ref.cause
		return nil
	})
	if err != nil {
		return EffectivePermissionsView{}, err
	}
	if outcomeErr != nil {
		return EffectivePermissionsView{}, outcomeErr
	}
	return out, nil
}

// EffectivePermissions returns effective permissions for today.
func (s *Service) EffectivePermissions(ctx context.Context, actor auth.Principal, requestID, tin string) (EffectivePermissionsView, error) {
	return s.EffectivePermissionsAsOf(ctx, actor, requestID, tin, s.clock.Now().UTC().Format(isoDateLayout))
}

func (s *Service) effectivePermissionsForActor(ctx context.Context, tx pgx.Tx, actor auth.Principal,
	requestID, tin, day string) (EffectivePermissionsView, error) {
	if actor.ID == "" {
		return EffectivePermissionsView{}, refuse(refusalTargetTaxpayerStatus, "", domain.ErrForbidden)
	}
	if !validDay(day) {
		return EffectivePermissionsView{}, refuse(refusalTargetTaxpayerStatus, string(actor.Office),
			validationError(issueList{{Pointer: datePointer, Reason: reasonInvalidDate, Detail: detailInvalidDate}}))
	}
	if !s.pack.TINRule().ValidTIN(tin) {
		return EffectivePermissionsView{}, refuse(refusalTargetTaxpayerStatus, string(actor.Office),
			validationError(issueList{{Pointer: tinPointer, Reason: reasonInvalidFormat, Detail: detailInvalidTIN}}))
	}
	partyInfo, taxpayer, found, err := loadPartyByTIN(ctx, tx, tin)
	if err != nil {
		return EffectivePermissionsView{}, err
	}
	if !found {
		return EffectivePermissionsView{}, refuse(refusalTargetTaxpayerStatus, refusalOffice(actor), domain.ErrNotFound)
	}
	if err := s.authorizeDossierRead(ctx, tx, actor, partyInfo); err != nil {
		return EffectivePermissionsView{}, refuse(partyInfo.Reference, officeOr(string(actor.Office), refusalOffice(actor)), err)
	}
	view, err := s.effectivePermissionsCore(ctx, tx, taxpayer, day)
	if err != nil {
		return EffectivePermissionsView{}, err
	}
	if err := s.recordRead(ctx, tx, actor, auditReadInput{office: partyInfo.Office, requestID: requestID, purpose: audit.PurposeReadHistory, targetKind: refusalTargetEffectivePermissions, target: partyInfo.Reference, reason: effectivePermissionReason}); err != nil {
		return EffectivePermissionsView{}, err
	}
	return view, nil
}

// TaxpayerStatusAsOf returns the parent status and effective permissions for a
// taxpayer on day. An empty day defaults to the clock's current day.
func (s *Service) TaxpayerStatusAsOf(ctx context.Context, actor auth.Principal, requestID, tin, day string) (TaxpayerStatusView, error) {
	if day == "" {
		day = s.clock.Now().UTC().Format(isoDateLayout)
	}
	var out TaxpayerStatusView
	var outcomeErr error
	err := s.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		view, err := s.taxpayerStatusForActor(ctx, tx, actor, requestID, tin, day)
		if err == nil {
			out = view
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
			if auditErr := s.recordReadDenied(ctx, tx, actor, auditReadInput{office: office, requestID: requestID, purpose: audit.PurposeReadHistory, targetKind: refusalTargetTaxpayerStatus, reason: refusalReason(ref.cause)}); auditErr != nil {
				return auditErr
			}
		}
		outcomeErr = ref.cause
		return nil
	})
	if err != nil {
		return TaxpayerStatusView{}, err
	}
	if outcomeErr != nil {
		return TaxpayerStatusView{}, outcomeErr
	}
	return out, nil
}

// TaxpayerStatus returns the parent status view for today.
func (s *Service) TaxpayerStatus(ctx context.Context, actor auth.Principal, requestID, tin string) (TaxpayerStatusView, error) {
	return s.TaxpayerStatusAsOf(ctx, actor, requestID, tin, s.clock.Now().UTC().Format(isoDateLayout))
}

func (s *Service) taxpayerStatusForActor(ctx context.Context, tx pgx.Tx, actor auth.Principal,
	requestID, tin, day string) (TaxpayerStatusView, error) {
	if actor.ID == "" {
		return TaxpayerStatusView{}, refuse(refusalTargetTaxpayerStatus, "", domain.ErrForbidden)
	}
	if !validDay(day) {
		return TaxpayerStatusView{}, refuse(refusalTargetTaxpayerStatus, string(actor.Office),
			validationError(issueList{{Pointer: datePointer, Reason: reasonInvalidDate, Detail: detailInvalidDate}}))
	}
	if !s.pack.TINRule().ValidTIN(tin) {
		return TaxpayerStatusView{}, refuse(refusalTargetTaxpayerStatus, string(actor.Office),
			validationError(issueList{{Pointer: tinPointer, Reason: reasonInvalidFormat, Detail: detailInvalidTIN}}))
	}
	partyInfo, taxpayer, found, err := loadPartyByTIN(ctx, tx, tin)
	if err != nil {
		return TaxpayerStatusView{}, err
	}
	if !found {
		return TaxpayerStatusView{}, refuse(refusalTargetTaxpayerStatus, refusalOffice(actor), domain.ErrNotFound)
	}
	if err := s.authorizeDossierRead(ctx, tx, actor, partyInfo); err != nil {
		return TaxpayerStatusView{}, refuse(partyInfo.Reference, officeOr(string(actor.Office), refusalOffice(actor)), err)
	}
	_, revision, found, err := loadTaxpayerStatusState(ctx, tx, taxpayer.Reference, false)
	if err != nil {
		return TaxpayerStatusView{}, err
	}
	if !found {
		return TaxpayerStatusView{}, refuse(partyInfo.Reference, partyInfo.Office, domain.ErrNotFound)
	}
	view, err := s.taxpayerStatusViewCore(ctx, tx,
		parentActionContext{partyInfo: partyInfo, taxpayer: taxpayer, revision: revision}, day, nil)
	if err != nil {
		return TaxpayerStatusView{}, err
	}
	if err := s.recordRead(ctx, tx, actor, auditReadInput{office: partyInfo.Office, requestID: requestID, purpose: audit.PurposeReadHistory, targetKind: refusalTargetTaxpayerStatus, target: partyInfo.Reference, reason: parentStatusReadReason}); err != nil {
		return TaxpayerStatusView{}, err
	}
	return view, nil
}

// ListTaxpayerStatusRequests returns every parent status request for a
// taxpayer in append order.
func (s *Service) ListTaxpayerStatusRequests(ctx context.Context, actor auth.Principal, requestID, tin string) ([]TaxpayerStatusRequest, error) {
	status, err := s.TaxpayerStatus(ctx, actor, requestID, tin)
	if err != nil {
		return nil, err
	}
	return status.StatusRequests, nil
}
