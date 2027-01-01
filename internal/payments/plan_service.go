package payments

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/approval"
	"github.com/mtjikuzu/civiclevy/internal/audit"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

// PlanDeps are the dependencies for plan requests and reviews.
type PlanDeps struct {
	Store    *Store
	Pack     *countrypack.Pack
	Clock    clock.Clock
	Ledger   LedgerFacts
	Filing   FilingFacts
	Registry RegistryFacts
	Writer   *audit.Writer
}

// PlanService saves, submits, reads, decides and withdraws plans.
type PlanService struct {
	store     *Store
	pack      *countrypack.Pack
	clock     clock.Clock
	writer    *audit.Writer
	sim       *PlanSimulationService
	approvals *ApprovalService
}

// NewPlanService builds the plan request service.
func NewPlanService(deps PlanDeps) *PlanService {
	writer := deps.Writer
	if writer == nil && deps.Clock != nil {
		writer = audit.NewWriter(deps.Clock)
	}
	sim := NewPlanSimulationService(PlanSimulationDeps{
		Pack: deps.Pack, Clock: deps.Clock, Ledger: deps.Ledger,
		Filing: deps.Filing, Registry: deps.Registry,
	})
	return &PlanService{
		store: deps.Store, pack: deps.Pack, clock: deps.Clock, writer: writer,
		sim: sim, approvals: NewApprovalService(deps.Store, deps.Pack, deps.Clock),
	}
}

func (s *PlanService) available() error {
	if s == nil || s.store == nil || s.pack == nil || s.clock == nil || s.writer == nil ||
		s.sim == nil || s.approvals == nil || s.sim.ledger == nil || s.sim.filing == nil ||
		s.sim.registry == nil {
		return domain.ErrUnavailable
	}
	return nil
}

type planRecord struct {
	row         storedPlan
	covers      []storedPlanCover
	instalments []storedPlanInstalment
}

func (r planRecord) view() (Plan, error) {
	return planView(r.row, r.covers, r.instalments)
}

type planAction struct {
	actor     auth.Principal
	requestID string
	reason    string
	at        time.Time
}

type planHistoryChange struct {
	action        planAction
	before        Plan
	after         Plan
	event         string
	changedFields []string
}

// Create saves an accepted simulation as a draft plan.
func (s *PlanService) Create(ctx context.Context, actor auth.Principal,
	requestID, account string, req PlanRequest,
) (Plan, error) {
	if err := s.available(); err != nil {
		return Plan{}, err
	}
	values, err := validatePlanRequestFor(s.pack, req, hasManagePaymentsRole(actor, s.pack))
	if err != nil {
		return Plan{}, err
	}
	now := s.clock.Now().UTC()
	facts, err := s.sim.position(ctx, actor, account, now)
	if err != nil {
		return Plan{}, err
	}
	simulation, err := s.sim.answer(ctx, values.input, facts, now)
	if err != nil {
		return Plan{}, err
	}
	record, err := buildPlanRecord(s.pack, actor, facts, simulation, now,
		values.acceptanceEvidenceSHA256)
	if err != nil {
		return Plan{}, err
	}
	view, err := record.view()
	if err != nil {
		return Plan{}, err
	}
	err = s.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		if err := insertPlan(ctx, tx, record.row); err != nil {
			return err
		}
		if err := insertPlanCovers(ctx, tx, record.covers); err != nil {
			return err
		}
		if err := insertPlanInstalments(ctx, tx, record.instalments); err != nil {
			return err
		}
		changed := []string{planFieldState, planFieldAcceptance,
			planFieldTermsSHA256, planFieldCover, planFieldSchedule}
		if record.row.AcceptanceEvidenceSHA256 != "" {
			changed = append(changed, planFieldAcceptanceEvidence)
		}
		return s.writeHistory(ctx, tx, planHistoryChange{
			action: planAction{actor: actor, requestID: requestID, at: now},
			after:  view, event: planActionRequested, changedFields: changed,
		})
	})
	if err != nil {
		return Plan{}, err
	}
	return view, nil
}

func buildPlanRecord(pack *countrypack.Pack, actor auth.Principal, facts PlanFacts,
	simulation PlanSimulation, now time.Time, acceptanceEvidenceSHA256 string,
) (planRecord, error) {
	scale := pack.FractionalDigits
	arrearsMinor, err := planMoneyMinor(simulation.Arrears, scale)
	if err != nil {
		return planRecord{}, err
	}
	downMinor, err := planMoneyMinor(simulation.DownPayment, scale)
	if err != nil {
		return planRecord{}, err
	}
	notYetMinor, err := planMoneyMinor(simulation.NotYetDue, scale)
	if err != nil {
		return planRecord{}, err
	}
	reference := planReferencePrefix + strings.ToLower(rand.Text())
	allocated, err := planAllocateCover(simulation.CoveredLiabilities, downMinor, scale)
	if err != nil {
		return planRecord{}, err
	}
	covers, err := planCoverRows(reference, allocated)
	if err != nil {
		return planRecord{}, err
	}
	instalments, err := planInstalmentRows(reference, simulation.Schedule, scale)
	if err != nil {
		return planRecord{}, err
	}
	row := storedPlan{
		Reference: reference, AccountReference: simulation.AccountReference,
		RegistrationReference: facts.RegistrationReference, TaxpayerReference: facts.TaxpayerReference,
		TaxType: facts.TaxType, Currency: simulation.Currency, FractionalDigits: scale,
		Track: simulation.Track, TermMonths: simulation.Instalments, Method: simulation.Method,
		ArrearsMinor: arrearsMinor, DownPaymentMinor: downMinor, NotYetDueMinor: notYetMinor,
		AcceptedTerms: true, AcceptanceEvidenceSHA256: acceptanceEvidenceSHA256,
		State: PlanStateDraft, Maker: actor.ID,
		PackVersion: pack.Edition, Revision: 1, CreatedAt: now, UpdatedAt: now,
	}
	record := planRecord{row: row, covers: covers, instalments: instalments}
	coverViews, err := planCoversView(row, covers)
	if err != nil {
		return planRecord{}, err
	}
	scheduleViews, err := planInstalmentsView(row, instalments)
	if err != nil {
		return planRecord{}, err
	}
	digest, err := planTermsDigest(planTerms{
		Track: row.Track, Instalments: row.TermMonths, Method: row.Method,
		Arrears: simulation.Arrears, DownPayment: simulation.DownPayment,
		NotYetDue: simulation.NotYetDue, CoveredLiabilities: coverViews, Schedule: scheduleViews,
	})
	if err != nil {
		return planRecord{}, err
	}
	record.row.TermsSHA256 = digest
	return record, nil
}

func planCoverRows(reference string, allocated []planCoverAmount) ([]storedPlanCover, error) {
	out := make([]storedPlanCover, len(allocated))
	for index, item := range allocated {
		open, err := json.Marshal(item.openByComponent)
		if err != nil {
			return nil, fmt.Errorf("encode plan cover components: %w", err)
		}
		out[index] = storedPlanCover{
			PlanReference: reference, Ordinal: index + 1,
			LiabilityReference: item.liabilityReference, DueDate: item.dueDate,
			AmountMinor: item.amountMinor, DownPaymentMinor: item.downPaymentMinor,
			OpenByComponent: open,
		}
	}
	return out, nil
}

func planInstalmentRows(reference string, schedule []PlanSimulationInstalment,
	scale int,
) ([]storedPlanInstalment, error) {
	out := make([]storedPlanInstalment, len(schedule))
	for index, item := range schedule {
		capital, err := planMoneyMinor(item.Capital, scale)
		if err != nil {
			return nil, err
		}
		interest, err := planMoneyMinor(item.Interest, scale)
		if err != nil {
			return nil, err
		}
		out[index] = storedPlanInstalment{
			PlanReference: reference, Number: item.Number, DueDate: item.DueDate,
			CapitalMinor: capital, InterestMinor: interest,
		}
	}
	return out, nil
}

// Get returns one plan to its owner, a mandated applicant or Payments staff.
func (s *PlanService) Get(ctx context.Context, actor auth.Principal,
	requestID, reference string,
) (Plan, error) {
	if err := s.available(); err != nil {
		return Plan{}, err
	}
	reference = strings.TrimSpace(reference)
	if reference == "" {
		return Plan{}, domain.ErrNotFound
	}
	var out Plan
	var refused error
	err := s.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		view, awaiting, err := s.readPlanTx(ctx, tx, actor, requestID, reference)
		if err != nil {
			return err
		}
		if awaiting {
			refused = planDownPaymentNotCleared()
			return s.recordPlanReadDenied(ctx, tx, actor, requestID, reference)
		}
		out = view
		return nil
	})
	if err != nil {
		return Plan{}, err
	}
	if refused != nil {
		return Plan{}, refused
	}
	return out, nil
}

func (s *PlanService) readPlanTx(ctx context.Context, tx pgx.Tx, actor auth.Principal,
	requestID, reference string,
) (Plan, bool, error) {
	row, found, err := loadPlanByReference(ctx, tx, reference)
	if err != nil {
		return Plan{}, false, err
	}
	if !found {
		return Plan{}, false, domain.ErrNotFound
	}
	if err := s.sim.authorize(ctx, actor, planFactsFor(row)); err != nil {
		return Plan{}, false, err
	}
	if row.State == PlanStateAwaitingDownPayment {
		return Plan{}, true, nil
	}
	record, err := loadPlanRecord(ctx, tx, row)
	if err != nil {
		return Plan{}, false, err
	}
	view, err := record.view()
	if err != nil {
		return Plan{}, false, err
	}
	err = s.writer.RecordRead(ctx, tx, audit.Event{
		Actor: actor.ID, Office: string(actor.Office), Channel: channelForPaymentActor(actor),
		Purpose: audit.PurposeReadDetail, Correlation: requestID, Target: row.Reference,
		TargetKind: planTargetKind, Reason: planReadReason,
	})
	return view, false, err
}

func (s *PlanService) recordPlanReadDenied(ctx context.Context, tx pgx.Tx,
	actor auth.Principal, requestID, reference string,
) error {
	return s.writer.RecordReadDenied(ctx, tx, audit.Event{
		Actor: actor.ID, Office: string(actor.Office), Channel: channelForPaymentActor(actor),
		Purpose: audit.PurposeReadDetail, Correlation: requestID, Target: reference,
		TargetKind: planTargetKind, Reason: string(domain.ReasonDownPaymentNotCleared),
	})
}

func planDownPaymentNotCleared() error {
	return domain.NewConflict(domain.ReasonDownPaymentNotCleared, planStatePointer,
		"The plan is awaiting its down payment.")
}

func planFactsFor(row storedPlan) PlanFacts {
	return PlanFacts{TaxpayerReference: row.TaxpayerReference, TaxType: row.TaxType}
}

// Submit approves a draft inside the self-service band or sends it to review.
func (s *PlanService) Submit(ctx context.Context, actor auth.Principal,
	requestID, reference string, req PlanSubmissionRequest,
) (Plan, error) {
	if err := s.available(); err != nil {
		return Plan{}, err
	}
	if req.Revision < 0 {
		return Plan{}, planRevisionValidation()
	}
	reference = strings.TrimSpace(reference)
	if reference == "" {
		return Plan{}, domain.ErrNotFound
	}
	action := planAction{actor: actor, requestID: requestID, at: s.clock.Now().UTC()}
	var out Plan
	err := s.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		row, found, err := lockPlanByReference(ctx, tx, reference)
		if err != nil {
			return err
		}
		if !found {
			return domain.ErrNotFound
		}
		if err := s.sim.authorize(ctx, actor, planFactsFor(row)); err != nil {
			return err
		}
		if req.Revision > 0 && req.Revision != row.Revision {
			return planRevisionConflict()
		}
		if _, err := planStateTransition(row.State, planActionSubmitted); err != nil {
			return err
		}
		out, err = s.submitInTx(ctx, tx, row, action)
		return err
	})
	if err != nil {
		return Plan{}, err
	}
	return out, nil
}

func (s *PlanService) submitInTx(ctx context.Context, tx pgx.Tx,
	row storedPlan, action planAction,
) (Plan, error) {
	record, err := loadPlanRecord(ctx, tx, row)
	if err != nil {
		return Plan{}, err
	}
	before, err := record.view()
	if err != nil {
		return Plan{}, err
	}
	inside, err := planSelfServiceBand(s.pack, row.ArrearsMinor, row.TermMonths)
	if err != nil {
		return Plan{}, err
	}
	if inside && !planRequiresReview(row.Track, row.AcceptanceEvidenceSHA256) {
		return s.approveInBand(ctx, tx, record, before, action)
	}
	return s.submitForReview(ctx, tx, record, before, action)
}

func (s *PlanService) approveInBand(ctx context.Context, tx pgx.Tx,
	record planRecord, before Plan, action planAction,
) (Plan, error) {
	updated := record
	updated.row.State = PlanStateApproved
	updated.row.ApprovedBySystem = true
	updated.row.DecidedBy = ""
	updated.row.RejectionReason = ""
	updated.row.RefusalReason = ""
	updated.row.Revision++
	updated.row.UpdatedAt = action.at
	return s.finishApproval(ctx, tx, updated, before, action, planActionApproved,
		[]string{planFieldState, planFieldApprovedSystem, planFieldRevision})
}

func (s *PlanService) submitForReview(ctx context.Context, tx pgx.Tx,
	record planRecord, before Plan, action planAction,
) (Plan, error) {
	review, err := s.approvals.openTx(ctx, tx, OpenReview{
		TargetKind: planApprovalKind, TargetReference: record.row.Reference,
		Maker: record.row.Maker, Amount: before.Arrears,
	}, action.at)
	if err != nil {
		return Plan{}, err
	}
	updated := record
	updated.row.State = PlanStatePendingApproval
	updated.row.ApprovedBySystem = false
	updated.row.DecidedBy = ""
	updated.row.RejectionReason = ""
	updated.row.RefusalReason = ""
	updated.row.ApprovalID = review.ID
	updated.row.Revision++
	updated.row.UpdatedAt = action.at
	if err := updatePlanRow(ctx, tx, updated.row, record.row.Revision); err != nil {
		return Plan{}, err
	}
	view, err := updated.view()
	if err != nil {
		return Plan{}, err
	}
	if err := s.writeHistory(ctx, tx, planHistoryChange{
		action: action, before: before, after: view, event: planActionSubmitted,
		changedFields: []string{planFieldState, planFieldApproval, planFieldRevision},
	}); err != nil {
		return Plan{}, err
	}
	return view, nil
}

func (s *PlanService) finishApproval(ctx context.Context, tx pgx.Tx,
	record planRecord, before Plan, action planAction, event string, changed []string,
) (Plan, error) {
	if err := updatePlanRow(ctx, tx, record.row, before.Revision); err != nil {
		return Plan{}, err
	}
	view, err := record.view()
	if err != nil {
		return Plan{}, err
	}
	if err := s.publishApproved(ctx, tx, view, action.at); err != nil {
		return Plan{}, err
	}
	if err := s.writeHistory(ctx, tx, planHistoryChange{
		action: action, before: before, after: view, event: event, changedFields: changed,
	}); err != nil {
		return Plan{}, err
	}
	if record.row.DownPaymentMinor != 0 {
		return s.awaitDownPayment(ctx, tx, record, view, action)
	}
	return s.beginActivation(ctx, tx, record, view, action)
}

// awaitDownPayment moves an approved plan with a down payment due into
// awaiting_down_payment and issues the exact order for its pinned shares.
func (s *PlanService) awaitDownPayment(ctx context.Context, tx pgx.Tx,
	record planRecord, approved Plan, action planAction,
) (Plan, error) {
	if _, err := planStateTransition(record.row.State, planActionAwaitingDownPayment); err != nil {
		return Plan{}, err
	}
	updated := record
	updated.row.State = PlanStateAwaitingDownPayment
	updated.row.RefusalReason = ""
	updated.row.Revision++
	updated.row.UpdatedAt = action.at
	if err := updatePlanRow(ctx, tx, updated.row, record.row.Revision); err != nil {
		return Plan{}, err
	}
	if err := s.issueDownPaymentOrder(ctx, tx, updated, action); err != nil {
		return Plan{}, err
	}
	view, err := updated.view()
	if err != nil {
		return Plan{}, err
	}
	if err := s.writeHistory(ctx, tx, planHistoryChange{
		action: action, before: approved, after: view, event: planActionAwaitingDownPayment,
		changedFields: []string{planFieldState, planFieldRevision},
	}); err != nil {
		return Plan{}, err
	}
	return view, nil
}

// beginActivation moves an approved plan with no down payment due into
// activating and sends the pinned cover and schedule to the ledger at once.
func (s *PlanService) beginActivation(ctx context.Context, tx pgx.Tx,
	record planRecord, approved Plan, action planAction,
) (Plan, error) {
	if _, err := planStateTransition(record.row.State, planActionActivating); err != nil {
		return Plan{}, err
	}
	updated := record
	updated.row.State = PlanStateActivating
	updated.row.RefusalReason = ""
	updated.row.Revision++
	updated.row.UpdatedAt = action.at
	if err := updatePlanRow(ctx, tx, updated.row, record.row.Revision); err != nil {
		return Plan{}, err
	}
	view, err := updated.view()
	if err != nil {
		return Plan{}, err
	}
	payload, err := planActivatedPayload(view, record.row.FractionalDigits)
	if err != nil {
		return Plan{}, err
	}
	if _, err := AppendInstruction(ctx, tx, action.at, InstructionRequest{
		Message: PlanActivatedAction, Reference: view.Reference,
		Payload: payload,
	}); err != nil {
		return Plan{}, err
	}
	if err := s.writeHistory(ctx, tx, planHistoryChange{
		action: action, before: approved, after: view, event: planActionActivating,
		changedFields: []string{planFieldState, planFieldRevision},
	}); err != nil {
		return Plan{}, err
	}
	return view, nil
}

// Decide approves or rejects a plan awaiting banded review.
func (s *PlanService) Decide(ctx context.Context, actor auth.Principal,
	requestID, reference string, req PlanDecisionRequest,
) (Plan, error) {
	if err := s.available(); err != nil {
		return Plan{}, err
	}
	cmd, err := planDecisionCommand(actor, reference, requestID, req, s.clock.Now().UTC())
	if err != nil {
		return Plan{}, err
	}
	var out Plan
	err = s.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		out, err = s.decidePlanInTx(ctx, tx, cmd)
		return err
	})
	if err != nil {
		return Plan{}, err
	}
	return out, nil
}

type planDecisionCmd struct {
	reference string
	decision  string
	event     string
	revision  int
	action    planAction
}

func planDecisionCommand(actor auth.Principal, reference, requestID string,
	req PlanDecisionRequest, at time.Time,
) (planDecisionCmd, error) {
	if req.Revision < 0 {
		return planDecisionCmd{}, planRevisionValidation()
	}
	if err := planDecisionIssue(req); err != nil {
		return planDecisionCmd{}, err
	}
	reference = strings.TrimSpace(reference)
	if reference == "" {
		return planDecisionCmd{}, domain.ErrNotFound
	}
	decision := strings.TrimSpace(req.Decision)
	event := planActionRejected
	if decision == PlanDecisionApprove {
		event = planActionApproved
	}
	return planDecisionCmd{
		reference: reference, decision: decision, event: event, revision: req.Revision,
		action: planAction{actor: actor, requestID: requestID,
			reason: strings.TrimSpace(req.Reason), at: at},
	}, nil
}

func (s *PlanService) decidePlanInTx(ctx context.Context, tx pgx.Tx,
	cmd planDecisionCmd,
) (Plan, error) {
	row, found, err := lockPlanByReference(ctx, tx, cmd.reference)
	if err != nil {
		return Plan{}, err
	}
	if !found {
		return Plan{}, domain.ErrNotFound
	}
	if err := checkPlanDecision(row, cmd); err != nil {
		return Plan{}, err
	}
	record, err := loadPlanRecord(ctx, tx, row)
	if err != nil {
		return Plan{}, err
	}
	before, err := record.view()
	if err != nil {
		return Plan{}, err
	}
	if cmd.decision == PlanDecisionApprove {
		return s.approveReviewed(ctx, tx, record, before, cmd.action)
	}
	return s.rejectReviewed(ctx, tx, record, before, cmd.action)
}

func checkPlanDecision(row storedPlan, cmd planDecisionCmd) error {
	if cmd.revision > 0 && cmd.revision != row.Revision {
		return planRevisionConflict()
	}
	if _, err := planStateTransition(row.State, cmd.event); err != nil {
		return err
	}
	if cmd.action.actor.ID == row.Maker {
		return domain.NewForbidden(domain.ReasonMakerIsApprover, planMakerPointer,
			planReasonMakerApprover)
	}
	return nil
}

func (s *PlanService) approveReviewed(ctx context.Context, tx pgx.Tx,
	record planRecord, before Plan, action planAction,
) (Plan, error) {
	if record.row.ApprovalID <= 0 {
		return Plan{}, planNoApprovalReview()
	}
	result, err := s.approvals.voteTx(ctx, tx, CastVote{
		ApprovalID: record.row.ApprovalID, Actor: action.actor,
	})
	if err != nil {
		return Plan{}, err
	}
	if !result.Complete {
		if err := s.writeHistory(ctx, tx, planHistoryChange{
			action: action, before: before, after: before, event: planActionVoted,
			changedFields: []string{planFieldApproval},
		}); err != nil {
			return Plan{}, err
		}
		return before, nil
	}
	updated := record
	updated.row.State = PlanStateApproved
	updated.row.ApprovedBySystem = false
	updated.row.DecidedBy = action.actor.ID
	updated.row.RejectionReason = ""
	updated.row.RefusalReason = ""
	updated.row.Revision++
	updated.row.UpdatedAt = action.at
	return s.finishApproval(ctx, tx, updated, before, action, planActionApproved,
		[]string{planFieldState, planFieldDecidedBy, planFieldRevision})
}

func (s *PlanService) rejectReviewed(ctx context.Context, tx pgx.Tx,
	record planRecord, before Plan, action planAction,
) (Plan, error) {
	if err := s.authorizeRejection(ctx, tx, record.row, action.actor); err != nil {
		return Plan{}, err
	}
	if err := closeApproval(ctx, tx, record.row.ApprovalID, action.at); err != nil {
		return Plan{}, err
	}
	updated := record
	updated.row.State = PlanStateRejected
	updated.row.ApprovedBySystem = false
	updated.row.DecidedBy = action.actor.ID
	updated.row.RejectionReason = action.reason
	updated.row.Revision++
	updated.row.UpdatedAt = action.at
	if err := updatePlanRow(ctx, tx, updated.row, record.row.Revision); err != nil {
		return Plan{}, err
	}
	view, err := updated.view()
	if err != nil {
		return Plan{}, err
	}
	if err := s.publishRejected(ctx, tx, view, action.at); err != nil {
		return Plan{}, err
	}
	if err := s.writeHistory(ctx, tx, planHistoryChange{
		action: action, before: before, after: view, event: planActionRejected,
		changedFields: []string{planFieldState, planFieldDecidedBy,
			planFieldRejectionReason, planFieldRevision},
	}); err != nil {
		return Plan{}, err
	}
	return view, nil
}

func (s *PlanService) authorizeRejection(ctx context.Context, tx pgx.Tx,
	row storedPlan, actor auth.Principal,
) error {
	if row.ApprovalID <= 0 {
		return planNoApprovalReview()
	}
	return authorizeApprovalRejection(ctx, tx, row.ApprovalID, actor)
}

func authorizeApprovalRejection(ctx context.Context, tx pgx.Tx,
	approvalID int64, actor auth.Principal,
) error {
	review, pin, err := loadApprovalForUpdate(ctx, tx, approvalID)
	if err != nil {
		return err
	}
	if review.State != ApprovalOpen {
		return approvalClosed()
	}
	votes, err := loadApprovalVotes(ctx, tx, review.ID)
	if err != nil {
		return err
	}
	approvalReview := approval.Review{
		Maker: review.Maker, Roles: pinnedRoles(pin.Chain),
		Schedule: approval.Schedule{Chain: pin.Chain},
	}
	progress, err := approvalReview.Evaluate(votes)
	if err != nil || progress.Complete {
		return approvalInvalidVotesError()
	}
	if hasVoter(votes, actor.ID) {
		return approvalAlreadyVotedError()
	}
	if !actor.HasRole(auth.Role(progress.NextRole)) {
		return domain.NewForbidden(domain.ReasonRoleNotInBand, planRolesPointer, approvalRoleDetail)
	}
	return nil
}

func planNoApprovalReview() error {
	return domain.NewConflict(domain.ReasonInvalidState, planApprovalPointer,
		"No open approval review exists for this plan.")
}

// Withdraw cancels a draft or a plan awaiting review.
func (s *PlanService) Withdraw(ctx context.Context, actor auth.Principal,
	requestID, reference string, req PlanWithdrawalRequest,
) (Plan, error) {
	if err := s.available(); err != nil {
		return Plan{}, err
	}
	if req.Revision < 0 {
		return Plan{}, planRevisionValidation()
	}
	reference = strings.TrimSpace(reference)
	if reference == "" {
		return Plan{}, domain.ErrNotFound
	}
	action := planAction{actor: actor, requestID: requestID,
		reason: strings.TrimSpace(req.Reason), at: s.clock.Now().UTC()}
	var out Plan
	err := s.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		row, found, err := lockPlanByReference(ctx, tx, reference)
		if err != nil {
			return err
		}
		if !found {
			return domain.ErrNotFound
		}
		if err := s.sim.authorize(ctx, actor, planFactsFor(row)); err != nil {
			return err
		}
		if req.Revision > 0 && req.Revision != row.Revision {
			return planRevisionConflict()
		}
		if _, err := planStateTransition(row.State, planActionWithdrawn); err != nil {
			return err
		}
		out, err = s.withdrawInTx(ctx, tx, row, action)
		return err
	})
	if err != nil {
		return Plan{}, err
	}
	return out, nil
}

func (s *PlanService) withdrawInTx(ctx context.Context, tx pgx.Tx,
	row storedPlan, action planAction,
) (Plan, error) {
	if row.State == PlanStatePendingApproval && row.ApprovalID > 0 {
		if err := closeOpenApproval(ctx, tx, row.ApprovalID, action.at); err != nil {
			return Plan{}, err
		}
	}
	record, err := loadPlanRecord(ctx, tx, row)
	if err != nil {
		return Plan{}, err
	}
	before, err := record.view()
	if err != nil {
		return Plan{}, err
	}
	updated := record
	updated.row.State = PlanStateWithdrawn
	updated.row.ApprovedBySystem = false
	updated.row.DecidedBy = ""
	updated.row.RejectionReason = ""
	updated.row.RefusalReason = ""
	updated.row.Revision++
	updated.row.UpdatedAt = action.at
	if err := updatePlanRow(ctx, tx, updated.row, record.row.Revision); err != nil {
		return Plan{}, err
	}
	view, err := updated.view()
	if err != nil {
		return Plan{}, err
	}
	if err := s.writeHistory(ctx, tx, planHistoryChange{
		action: action, before: before, after: view, event: planActionWithdrawn,
		changedFields: []string{planFieldState, planFieldRevision},
	}); err != nil {
		return Plan{}, err
	}
	return view, nil
}

func closeOpenApproval(ctx context.Context, tx pgx.Tx, approvalID int64, at time.Time) error {
	review, _, err := loadApprovalForUpdate(ctx, tx, approvalID)
	if err != nil {
		return err
	}
	if review.State != ApprovalOpen {
		return nil
	}
	return closeApproval(ctx, tx, approvalID, at)
}

func (s *PlanService) publishApproved(ctx context.Context, tx pgx.Tx,
	plan Plan, at time.Time,
) error {
	data, err := json.Marshal(planApprovedPayload(plan))
	if err != nil {
		return fmt.Errorf("encode plan approved payload: %w", err)
	}
	return appendPaymentEvent(ctx, tx, Event{
		ID: PlanApprovedAction + ":" + plan.Reference, Type: PlanApprovedType,
		Subject: plan.Reference, Time: at.UTC(), Data: data,
	}, plan.Revision)
}

func (s *PlanService) publishRejected(ctx context.Context, tx pgx.Tx,
	plan Plan, at time.Time,
) error {
	data, err := json.Marshal(planRejectedPayload(plan))
	if err != nil {
		return fmt.Errorf("encode plan rejected payload: %w", err)
	}
	return appendPaymentEvent(ctx, tx, Event{
		ID: PlanRejectedAction + ":" + plan.Reference, Type: PlanRejectedType,
		Subject: plan.Reference, Time: at.UTC(), Data: data,
	}, plan.Revision)
}

func (s *PlanService) writeHistory(ctx context.Context, tx pgx.Tx,
	change planHistoryChange,
) error {
	var before any
	if change.before.Reference != "" {
		before = change.before
	}
	return WriteHistory(ctx, tx, s.writer, HistoryChange{
		Record: audit.HistoryRecord{
			Target: change.after.Reference, TargetKind: planTargetKind,
			TargetRevision: change.after.Revision, PreviousRevision: change.before.Revision,
			Action: change.event, Actor: change.action.actor.ID,
			Office: string(change.action.actor.Office), Outcome: audit.OutcomeSuccess,
			PreviousState: change.before.State, NextState: change.after.State,
			Reason: change.action.reason, ChangedFields: change.changedFields,
			Purpose: planPurpose, BasisReference: s.pack.Edition,
			Channel:              channelForPaymentActor(change.action.actor),
			CorrelationReference: change.action.requestID,
			TaxpayerReference:    change.after.TaxpayerReference,
		},
		Before: before, After: change.after,
	})
}
