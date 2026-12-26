package filing

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

// Deemed assessment request kind, bases and pointers introduced by F6e.
const (
	RequestKindDeemedAssessment = "deemed_assessment"

	DeemedBasisPriorPeriod    = "prior_period"
	DeemedBasisManualEstimate = "manual_estimate"

	reasonEstimateBasisRequired = "estimate_basis_required"

	deemedPointerObligation = "/obligation"
	deemedPointerAmount     = "/amount"
	deemedPointerBasis      = "/basis"
)

// DeemedAssessmentCreateInput is the body of POST /api/v1/deemed-assessments.
type DeemedAssessmentCreateInput struct {
	Obligation string                     `json:"obligation"`
	Amount     string                     `json:"amount"`
	Basis      string                     `json:"basis"`
	Reason     string                     `json:"reason,omitempty"`
	Fields     map[string]json.RawMessage `json:"fields,omitempty"`
}

// DeemedAssessmentUpdateInput is the body of
// PUT /api/v1/deemed-assessments/{id}.
type DeemedAssessmentUpdateInput struct {
	Revision int                        `json:"revision"`
	Amount   string                     `json:"amount"`
	Basis    string                     `json:"basis"`
	Reason   string                     `json:"reason,omitempty"`
	Fields   map[string]json.RawMessage `json:"fields,omitempty"`
}

// DeemedAssessmentView is the served shape of a deemed assessment draft or
// proposed request. Content is the estimated return content in wire form and
// computed is the value produced by the pack's return formulas.
type DeemedAssessmentView struct {
	Reference        string                `json:"reference"`
	Obligation       string                `json:"obligation"`
	ReturnType       string                `json:"return_type"`
	Basis            string                `json:"basis"`
	Amount           string                `json:"amount"`
	BaselineReturn   string                `json:"baseline_return,omitempty"`
	BaselineVersion  int                   `json:"baseline_version,omitempty"`
	ResultingVersion int                   `json:"resulting_version,omitempty"`
	State            string                `json:"state"`
	ProposedBy       string                `json:"proposed_by"`
	Office           string                `json:"office"`
	Reason           string                `json:"reason"`
	Revision         int                   `json:"revision"`
	Content          ReturnVersionContent  `json:"content"`
	Computed         map[string]any        `json:"computed,omitempty"`
	History          []RequestHistoryEntry `json:"history,omitempty"`
}

// DeemedBaselineView is the served shape of the prior-period baseline and the
// current obligation's deemed assessment eligibility.
type DeemedBaselineView struct {
	Obligation        string                `json:"obligation"`
	ReturnType        string                `json:"return_type"`
	TaxType           string                `json:"tax_type"`
	PeriodStart       string                `json:"period_start"`
	PeriodEnd         string                `json:"period_end"`
	Eligible          bool                  `json:"eligible"`
	NotEligibleReason string                `json:"not_eligible_reason,omitempty"`
	PriorPeriodStart  string                `json:"prior_period_start,omitempty"`
	PriorPeriodEnd    string                `json:"prior_period_end,omitempty"`
	BaselineReturn    string                `json:"baseline_return,omitempty"`
	BaselineVersion   int                   `json:"baseline_version,omitempty"`
	Content           *ReturnVersionContent `json:"content,omitempty"`
	Digest            string                `json:"digest,omitempty"`
	FiledOn           string                `json:"filed_on,omitempty"`
}

type deemedAssessmentPayload struct {
	Obligation string `json:"obligation"`
	Amount     string `json:"amount"`
	Basis      string `json:"basis"`
}

type deemedAssessmentRecord struct {
	Request          string
	Obligation       string
	Basis            string
	BaselineReturn   string
	BaselineVersion  int
	Content          json.RawMessage
	ResultingVersion int
}

type resolvedBaseline struct {
	Return      string
	Version     int
	PeriodStart string
	PeriodEnd   string
	Content     *ReturnVersionContent
	Digest      string
	FiledOn     string
}

type normalizedDeemedInput struct {
	amount   string
	basis    string
	reason   string
	fields   map[string]json.RawMessage
	revision int
}

type deemedProposal struct {
	actor    auth.Principal
	rec      obligationRecord
	norm     normalizedDeemedInput
	baseline resolvedBaseline
	content  json.RawMessage
	computed map[string]any
	now      time.Time
}

// DeemedAssessmentService drafts and proposes deemed assessments from the
// prior period baseline or a manual estimate.
type DeemedAssessmentService struct {
	store *store.Store
	pack  *countrypack.Pack
	clock clock.Clock
}

// NewDeemedAssessmentService builds the deemed assessment service over a
// Filing store, pack and clock.
func NewDeemedAssessmentService(st *store.Store, pack *countrypack.Pack,
	c clock.Clock,
) *DeemedAssessmentService {
	if c == nil {
		c = clock.RealClock{}
	}
	return &DeemedAssessmentService{store: st, pack: pack, clock: c}
}

// Baseline returns the prior period's standing return content and whether the
// obligation is eligible for a deemed assessment.
func (s *DeemedAssessmentService) Baseline(ctx context.Context, actor auth.Principal,
	obligationRef string,
) (DeemedBaselineView, error) {
	if err := s.requireAvailable(); err != nil {
		return DeemedBaselineView{}, err
	}
	if err := requireDeemedReader(actor); err != nil {
		return DeemedBaselineView{}, err
	}
	now := s.clock.Now().UTC()
	day, err := s.pack.LocalDay(now)
	if err != nil {
		return DeemedBaselineView{}, fmt.Errorf("deemed baseline local day: %w", err)
	}
	var view DeemedBaselineView
	err = s.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		rec, found, err := loadDeemedObligation(ctx, tx, obligationRef, false)
		if err != nil {
			return err
		}
		if !found {
			return domain.ErrNotFound
		}
		view, err = s.baselineResponse(ctx, tx, actor, rec, day)
		return err
	})
	if err != nil {
		return DeemedBaselineView{}, err
	}
	return view, nil
}

func deemedEligibilityRefusal(err error) bool {
	var conflict domain.ConflictError
	if !errors.As(err, &conflict) {
		return false
	}
	reason := conflict.Conflict().Reason
	return reason == domain.ReasonDeemedNotEligible || reason == domain.ReasonActualReturnExists
}

func (s *DeemedAssessmentService) baselineResponse(ctx context.Context, tx pgx.Tx,
	actor auth.Principal, rec obligationRecord, day string,
) (DeemedBaselineView, error) {
	if err := requireReadyDeemedObligation(rec); err != nil {
		return DeemedBaselineView{}, err
	}
	if err := requireDeemedScope(actor, rec, s.pack); err != nil {
		return DeemedBaselineView{}, err
	}
	view, err := s.baselineHeaderView(ctx, tx, rec)
	if err != nil {
		return DeemedBaselineView{}, err
	}
	if err := s.checkDeemedEligible(ctx, tx, rec, day); err != nil {
		if !deemedEligibilityRefusal(err) {
			return DeemedBaselineView{}, err
		}
		view.NotEligibleReason = deemedConflictReason(err)
		return view, nil
	}
	view.Eligible = true
	return view, nil
}

func (s *DeemedAssessmentService) baselineHeaderView(ctx context.Context, tx pgx.Tx,
	rec obligationRecord,
) (DeemedBaselineView, error) {
	view := DeemedBaselineView{
		Obligation: rec.Reference, ReturnType: rec.ReturnType,
		TaxType: rec.TaxType, PeriodStart: rec.PeriodStart, PeriodEnd: rec.PeriodEnd,
	}
	baseline, found, err := s.resolveBaseline(ctx, tx, rec)
	if err != nil {
		return DeemedBaselineView{}, err
	}
	if !found {
		return view, nil
	}
	view.PriorPeriodStart = baseline.PeriodStart
	view.PriorPeriodEnd = baseline.PeriodEnd
	if baseline.Return != "" {
		view.BaselineReturn = baseline.Return
		view.BaselineVersion = baseline.Version
		view.Content = baseline.Content
		view.Digest = baseline.Digest
		view.FiledOn = baseline.FiledOn
	}
	return view, nil
}

// Create saves a deemed assessment draft request from an eligible obligation.
func (s *DeemedAssessmentService) Create(ctx context.Context, actor auth.Principal,
	in DeemedAssessmentCreateInput,
) (DeemedAssessmentView, error) {
	if err := s.requireAvailable(); err != nil {
		return DeemedAssessmentView{}, err
	}
	if err := requireEnforcementOfficer(actor); err != nil {
		return DeemedAssessmentView{}, err
	}
	obligationRef := strings.TrimSpace(in.Obligation)
	if obligationRef == "" {
		return DeemedAssessmentView{}, &RequestValidationError{Issues: []RequestIssue{{
			Pointer: deemedPointerObligation, Reason: reasonFieldRequired,
			Detail: "an obligation is required to draft a deemed assessment",
		}}}
	}
	norm, err := validateDeemedInput(in.Amount, in.Basis, in.Reason, in.Fields, 0, false, s.pack)
	if err != nil {
		return DeemedAssessmentView{}, err
	}
	now := s.clock.Now().UTC()
	day, err := s.pack.LocalDay(now)
	if err != nil {
		return DeemedAssessmentView{}, fmt.Errorf("deemed assessment local day: %w", err)
	}
	var view DeemedAssessmentView
	err = s.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		view, err = s.createDraftInTx(ctx, tx, actor, obligationRef, norm, now, day)
		return err
	})
	if err != nil {
		return DeemedAssessmentView{}, err
	}
	return view, nil
}

func (s *DeemedAssessmentService) createDraftInTx(ctx context.Context, tx pgx.Tx,
	actor auth.Principal, obligationRef string, norm normalizedDeemedInput,
	now time.Time, day string,
) (DeemedAssessmentView, error) {
	rec, err := s.prepareDeemedObligation(ctx, tx, actor, obligationRef, day, true)
	if err != nil {
		return DeemedAssessmentView{}, err
	}
	if err := checkDeemedRequestOpen(ctx, tx, rec.Reference); err != nil {
		return DeemedAssessmentView{}, err
	}
	definition, err := s.deemedDefinition(rec)
	if err != nil {
		return DeemedAssessmentView{}, err
	}
	baseline, err := s.deemedBaselineForBasis(ctx, tx, rec, norm.basis)
	if err != nil {
		return DeemedAssessmentView{}, err
	}
	content, computed, err := s.buildDeemedContent(definition, rec, norm, baseline)
	if err != nil {
		return DeemedAssessmentView{}, err
	}
	proposal := deemedProposal{
		actor: actor, rec: rec, norm: norm, baseline: baseline,
		content: content, computed: computed, now: now,
	}
	req, err := s.insertDeemedDraft(ctx, tx, proposal)
	if err != nil {
		return DeemedAssessmentView{}, err
	}
	history, err := loadRequestHistory(ctx, tx, req.Reference)
	if err != nil {
		return DeemedAssessmentView{}, err
	}
	return deemedAssessmentView(req, rec, deemedRecordFromBaseline(req.Reference,
		rec.Reference, norm.basis, baseline, content), computed, history)
}

func (s *DeemedAssessmentService) prepareDeemedObligation(ctx context.Context, tx pgx.Tx,
	actor auth.Principal, obligationRef, day string, lock bool,
) (obligationRecord, error) {
	rec, found, err := loadDeemedObligation(ctx, tx, obligationRef, lock)
	if err != nil {
		return obligationRecord{}, err
	}
	if !found {
		return obligationRecord{}, domain.ErrNotFound
	}
	if err := s.eligibleObligation(ctx, tx, actor, rec, day); err != nil {
		return obligationRecord{}, err
	}
	return rec, nil
}

func (s *DeemedAssessmentService) eligibleObligation(ctx context.Context, tx pgx.Tx,
	actor auth.Principal, rec obligationRecord, day string,
) error {
	if err := requireReadyDeemedObligation(rec); err != nil {
		return err
	}
	if err := requireDeemedScope(actor, rec, s.pack); err != nil {
		return err
	}
	return s.checkDeemedEligible(ctx, tx, rec, day)
}

// Update saves changes to a draft deemed assessment under its revision.
func (s *DeemedAssessmentService) Update(ctx context.Context, actor auth.Principal,
	ref string, in DeemedAssessmentUpdateInput,
) (DeemedAssessmentView, error) {
	if err := s.requireAvailable(); err != nil {
		return DeemedAssessmentView{}, err
	}
	if err := requireEnforcementOfficer(actor); err != nil {
		return DeemedAssessmentView{}, err
	}
	norm, err := validateDeemedInput(in.Amount, in.Basis, in.Reason, in.Fields,
		in.Revision, true, s.pack)
	if err != nil {
		return DeemedAssessmentView{}, err
	}
	now := s.clock.Now().UTC()
	day, err := s.pack.LocalDay(now)
	if err != nil {
		return DeemedAssessmentView{}, fmt.Errorf("deemed assessment local day: %w", err)
	}
	var view DeemedAssessmentView
	err = s.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		view, err = s.updateDraftInTx(ctx, tx, actor, ref, norm, day)
		return err
	})
	if err != nil {
		return DeemedAssessmentView{}, err
	}
	return view, nil
}

func (s *DeemedAssessmentService) updateDraftInTx(ctx context.Context, tx pgx.Tx,
	actor auth.Principal, ref string, norm normalizedDeemedInput, day string,
) (DeemedAssessmentView, error) {
	req, record, found, err := lockDeemedRequest(ctx, tx, ref)
	if err != nil {
		return DeemedAssessmentView{}, err
	}
	if !found {
		return DeemedAssessmentView{}, domain.ErrNotFound
	}
	if req.State != RequestStateDraft && req.State != RequestStateSentBack {
		return DeemedAssessmentView{}, domain.NewConflict(domain.ReasonInvalidState,
			requestPointerRequest, "only a draft or sent back deemed assessment can be updated")
	}
	if req.Revision != norm.revision {
		return DeemedAssessmentView{}, domain.NewConflict(domain.ReasonStaleRevision,
			pointerRevision, "revision does not match the current deemed assessment revision")
	}
	rec, err := s.lockedEligibleObligation(ctx, tx, actor, record.Obligation, day)
	if err != nil {
		return DeemedAssessmentView{}, err
	}
	definition, err := s.deemedDefinition(rec)
	if err != nil {
		return DeemedAssessmentView{}, err
	}
	baseline, err := s.deemedBaselineForBasis(ctx, tx, rec, norm.basis)
	if err != nil {
		return DeemedAssessmentView{}, err
	}
	content, computed, err := s.buildDeemedContent(definition, rec, norm, baseline)
	if err != nil {
		return DeemedAssessmentView{}, err
	}
	if err := updateDeemedDraft(ctx, tx, &req, rec, norm, baseline, content); err != nil {
		return DeemedAssessmentView{}, err
	}
	history, err := loadRequestHistory(ctx, tx, req.Reference)
	if err != nil {
		return DeemedAssessmentView{}, err
	}
	return deemedAssessmentView(req, rec, deemedRecordFromBaseline(req.Reference,
		rec.Reference, norm.basis, baseline, content), computed, history)
}

func (s *DeemedAssessmentService) lockedEligibleObligation(ctx context.Context, tx pgx.Tx,
	actor auth.Principal, obligationRef, day string,
) (obligationRecord, error) {
	return s.prepareDeemedObligation(ctx, tx, actor, obligationRef, day, true)
}

// Submit moves a draft deemed assessment to proposed, pinning the pack's
// approval chain and the subject revision after rechecking the basis.
func (s *DeemedAssessmentService) Submit(ctx context.Context, actor auth.Principal,
	ref string,
) (DeemedAssessmentView, error) {
	if err := s.requireAvailable(); err != nil {
		return DeemedAssessmentView{}, err
	}
	if err := requireEnforcementOfficer(actor); err != nil {
		return DeemedAssessmentView{}, err
	}
	now := s.clock.Now().UTC()
	day, err := s.pack.LocalDay(now)
	if err != nil {
		return DeemedAssessmentView{}, fmt.Errorf("deemed assessment local day: %w", err)
	}
	var view DeemedAssessmentView
	err = s.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		view, err = s.submitDraftInTx(ctx, tx, actor, ref, now, day)
		return err
	})
	if err != nil {
		return DeemedAssessmentView{}, err
	}
	return view, nil
}

func (s *DeemedAssessmentService) submitDraftInTx(ctx context.Context, tx pgx.Tx,
	actor auth.Principal, ref string, now time.Time, day string,
) (DeemedAssessmentView, error) {
	req, record, found, err := lockDeemedRequest(ctx, tx, ref)
	if err != nil {
		return DeemedAssessmentView{}, err
	}
	if !found {
		return DeemedAssessmentView{}, domain.ErrNotFound
	}
	if req.State != RequestStateDraft && req.State != RequestStateSentBack {
		return DeemedAssessmentView{}, domain.NewConflict(domain.ReasonInvalidState,
			requestPointerRequest, "only a draft or sent back deemed assessment can be submitted")
	}
	rec, err := s.lockedEligibleObligation(ctx, tx, actor, record.Obligation, day)
	if err != nil {
		return DeemedAssessmentView{}, err
	}
	norm, definition, baseline, err := s.deemedSubmissionInput(ctx, tx, req, record, rec)
	if err != nil {
		return DeemedAssessmentView{}, err
	}
	content, computed, err := s.buildDeemedContent(definition, rec, norm, baseline)
	if err != nil {
		return DeemedAssessmentView{}, err
	}
	return s.proposeDeemedDraft(ctx, tx, req, deemedProposal{
		actor: actor, rec: rec, norm: norm, baseline: baseline,
		content: content, computed: computed, now: now,
	})
}

func (s *DeemedAssessmentService) deemedSubmissionInput(ctx context.Context, tx pgx.Tx,
	req Request, record deemedAssessmentRecord, rec obligationRecord,
) (normalizedDeemedInput, countrypack.ReturnDefinition, resolvedBaseline, error) {
	payload, err := decodeDeemedPayload(req)
	if err != nil {
		return normalizedDeemedInput{}, countrypack.ReturnDefinition{}, resolvedBaseline{}, err
	}
	basis := record.Basis
	if basis == "" {
		basis = payload.Basis
	}
	baseline, err := s.submissionBaseline(ctx, tx, rec, basis, req.Reason)
	if err != nil {
		return normalizedDeemedInput{}, countrypack.ReturnDefinition{}, resolvedBaseline{}, err
	}
	definition, err := s.deemedDefinition(rec)
	if err != nil {
		return normalizedDeemedInput{}, countrypack.ReturnDefinition{}, resolvedBaseline{}, err
	}
	storedFields, err := decodeDeemedContent(record.Content)
	if err != nil {
		return normalizedDeemedInput{}, countrypack.ReturnDefinition{}, resolvedBaseline{}, err
	}
	return normalizedDeemedInput{
		amount: payload.Amount, basis: basis, reason: strings.TrimSpace(req.Reason),
		fields: storedFields,
	}, definition, baseline, nil
}

func (s *DeemedAssessmentService) proposeDeemedDraft(ctx context.Context, tx pgx.Tx,
	req Request, p deemedProposal,
) (DeemedAssessmentView, error) {
	schedule, err := pinFilingApproval(s.pack, RequestKindDeemedAssessment)
	if err != nil {
		return DeemedAssessmentView{}, fmt.Errorf("pin deemed assessment approval: %w", err)
	}
	payloadJSON, err := json.Marshal(deemedAssessmentPayload{
		Obligation: p.rec.Reference, Amount: p.norm.amount, Basis: p.norm.basis,
	})
	if err != nil {
		return DeemedAssessmentView{}, fmt.Errorf("encode deemed assessment payload: %w", err)
	}
	if err := moveDeemedDraftToProposed(ctx, tx, p, &req, payloadJSON, schedule); err != nil {
		return DeemedAssessmentView{}, err
	}
	if err := saveDeemedRecord(ctx, tx, req.Reference, p.rec.Reference, p.norm.basis,
		p.baseline, p.content); err != nil {
		return DeemedAssessmentView{}, err
	}
	history, err := loadRequestHistory(ctx, tx, req.Reference)
	if err != nil {
		return DeemedAssessmentView{}, err
	}
	return deemedAssessmentView(req, p.rec, deemedRecordFromBaseline(req.Reference,
		p.rec.Reference, p.norm.basis, p.baseline, p.content), p.computed, history)
}

func (s *DeemedAssessmentService) requireAvailable() error {
	if s == nil || s.store == nil {
		return errors.New("filing store unavailable")
	}
	if s.pack == nil {
		return errors.New("filing pack unavailable")
	}
	return nil
}

func requireEnforcementOfficer(actor auth.Principal) error {
	if actor.ID == "" || !actor.HasRole(auth.RoleEnforcementOfficer) {
		return domain.NewForbidden(domain.ReasonRoleMissing, "/roles",
			"caller lacks the enforcement officer role")
	}
	return nil
}

func requireDeemedReader(actor auth.Principal) error {
	if actor.ID == "" || !actor.HasAnyRole(auth.RoleEnforcementOfficer, auth.RoleEnforcementManager) {
		return domain.NewForbidden(domain.ReasonRoleMissing, "/roles",
			"caller lacks an enforcement role that may read deemed baselines")
	}
	return nil
}

func requireReadyDeemedObligation(rec obligationRecord) error {
	if rec.ViewState != ViewReady {
		return registrationViewNotReady()
	}
	return nil
}

func requireDeemedScope(actor auth.Principal, rec obligationRecord,
	pack *countrypack.Pack,
) error {
	if !StaffScopeAllows(actor, Assignment{Office: rec.Office, Segment: rec.Segment}, pack) {
		return domain.NewForbidden(domain.ReasonOfficeScope, "/office",
			"the obligation is outside the caller's office or segment scope")
	}
	return nil
}

func (s *DeemedAssessmentService) checkDeemedEligible(ctx context.Context, tx pgx.Tx,
	rec obligationRecord, day string,
) error {
	return checkDeemedEligibility(ctx, tx, s.pack, rec, day)
}

func checkDeemedEligibility(ctx context.Context, tx pgx.Tx, pack *countrypack.Pack,
	rec obligationRecord, day string,
) error {
	if !pack.DeemedEligible(rec.ReturnType) {
		return domain.NewConflict(domain.ReasonDeemedNotEligible, deemedPointerObligation,
			"the pack does not make this return type eligible for a deemed assessment")
	}
	actual, err := actualReturnExists(ctx, tx, rec)
	if err != nil {
		return err
	}
	if actual {
		return domain.NewConflict(domain.ReasonActualReturnExists, deemedPointerObligation,
			"an actual return already exists for the obligation")
	}
	escalationDays := pack.EscalationDays(rec.TaxType, rec.Segment)
	clock, err := ClockObligation(rec.Obligation, day, escalationDays)
	if err != nil {
		return err
	}
	if clock.State != obligationStateOverdue && clock.State != obligationStateEscalated {
		return domain.NewConflict(domain.ReasonDeemedNotEligible, deemedPointerObligation,
			"a deemed assessment needs an overdue or escalated obligation")
	}
	return nil
}

func actualReturnExists(ctx context.Context, tx pgx.Tx, rec obligationRecord) (bool, error) {
	if rec.FiledReturn != "" || rec.State == obligationStateFiled {
		return true, nil
	}
	var exists bool
	if err := tx.QueryRow(ctx,
		`SELECT EXISTS (
		   SELECT 1 FROM return_version v JOIN tax_return tr ON tr.reference = v."return"
		   WHERE tr.obligation = $1 AND v.kind <> 'deemed')`, rec.Reference).Scan(&exists); err != nil {
		return false, fmt.Errorf("check actual return for %s: %w", rec.Reference, err)
	}
	return exists, nil
}

func checkDeemedRequestOpen(ctx context.Context, tx pgx.Tx, obligationRef string) error {
	var state string
	err := tx.QueryRow(ctx, requestOpenQuery, RequestKindDeemedAssessment,
		RequestSubjectObligation, obligationRef).Scan(&state)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("load open deemed assessment for %s: %w", obligationRef, err)
	}
	return domain.NewConflict(domain.ReasonRequestAlreadyOpen, deemedPointerObligation,
		"a deemed assessment request is already open for the obligation")
}

func (s *DeemedAssessmentService) deemedDefinition(rec obligationRecord) (countrypack.ReturnDefinition, error) {
	definition, found := s.pack.ReturnDefinition(rec.ReturnType, rec.PeriodStart)
	if !found {
		return countrypack.ReturnDefinition{}, &RequestValidationError{Issues: []RequestIssue{{
			Pointer: "/return_type", Reason: "definition_not_found",
			Detail: "no return definition is in force for the obligation's period",
		}}}
	}
	return definition, nil
}

func (s *DeemedAssessmentService) deemedBaselineForBasis(ctx context.Context, tx pgx.Tx,
	rec obligationRecord, basis string,
) (resolvedBaseline, error) {
	if basis != DeemedBasisPriorPeriod {
		return resolvedBaseline{}, nil
	}
	baseline, _, err := s.resolveBaseline(ctx, tx, rec)
	return baseline, err
}

func (s *DeemedAssessmentService) submissionBaseline(ctx context.Context, tx pgx.Tx,
	rec obligationRecord, basis, reason string,
) (resolvedBaseline, error) {
	if basis == DeemedBasisManualEstimate {
		if strings.TrimSpace(reason) == "" {
			return resolvedBaseline{}, estimateBasisRequired()
		}
		return resolvedBaseline{}, nil
	}
	if basis != DeemedBasisPriorPeriod {
		return resolvedBaseline{}, estimateBasisRequired()
	}
	baseline, found, err := s.resolveBaseline(ctx, tx, rec)
	if err != nil {
		return resolvedBaseline{}, err
	}
	if !found || baseline.Return == "" {
		return resolvedBaseline{}, estimateBasisRequired()
	}
	return baseline, nil
}

func estimateBasisRequired() error {
	return &RequestValidationError{Issues: []RequestIssue{{
		Pointer: deemedPointerBasis, Reason: reasonEstimateBasisRequired,
		Detail: "a deemed assessment needs a prior period baseline or a reasoned manual estimate",
	}}}
}

func (s *DeemedAssessmentService) resolveBaseline(ctx context.Context, tx pgx.Tx,
	rec obligationRecord,
) (resolvedBaseline, bool, error) {
	var ref, periodStart, periodEnd string
	err := tx.QueryRow(ctx,
		`SELECT reference, period_start, period_end
		 FROM obligation
		 WHERE registration_reference = $1 AND return_type = $2 AND period_start < $3
		 ORDER BY period_start DESC LIMIT 1`,
		rec.RegistrationReference, rec.ReturnType, rec.PeriodStart).
		Scan(&ref, &periodStart, &periodEnd)
	if errors.Is(err, pgx.ErrNoRows) {
		return resolvedBaseline{}, false, nil
	}
	if err != nil {
		return resolvedBaseline{}, false, fmt.Errorf("locate prior period for %s: %w",
			rec.Reference, err)
	}
	baseline := resolvedBaseline{PeriodStart: periodStart, PeriodEnd: periodEnd}
	var returnRef string
	var standing int
	err = tx.QueryRow(ctx,
		`SELECT reference, standing_version FROM tax_return WHERE obligation = $1`, ref).
		Scan(&returnRef, &standing)
	if errors.Is(err, pgx.ErrNoRows) {
		return baseline, true, nil
	}
	if err != nil {
		return resolvedBaseline{}, false, fmt.Errorf("load prior return for %s: %w", ref, err)
	}
	if standing < 1 {
		return baseline, true, nil
	}
	record, err := scanReturnVersion(tx.QueryRow(ctx,
		`SELECT `+returnVersionColumns+` FROM return_version
		 WHERE "return" = $1 AND version_no = $2`, returnRef, standing))
	if err != nil {
		return resolvedBaseline{}, false, fmt.Errorf("load prior standing version %s/v%d: %w",
			returnRef, standing, err)
	}
	scheduleRows, err := loadScheduleRows(ctx, tx, returnRef, standing)
	if err != nil {
		return resolvedBaseline{}, false, err
	}
	view, err := returnVersionView(s.pack, record, nil, scheduleRows)
	if err != nil {
		return resolvedBaseline{}, false, err
	}
	content := view.Content
	baseline.Return = returnRef
	baseline.Version = standing
	baseline.Content = &content
	baseline.Digest = view.Digest
	baseline.FiledOn = view.FiledOn
	return baseline, true, nil
}

func (s *DeemedAssessmentService) buildDeemedContent(definition countrypack.ReturnDefinition,
	rec obligationRecord, norm normalizedDeemedInput, baseline resolvedBaseline,
) (json.RawMessage, map[string]any, error) {
	fields, err := s.deemedFields(definition, norm, baseline)
	if err != nil {
		return nil, nil, err
	}
	wire, err := json.Marshal(norm.amount)
	if err != nil {
		return nil, nil, fmt.Errorf("encode estimated amount: %w", err)
	}
	fields[definition.TaxDueField] = wire
	content, err := json.Marshal(ReturnVersionContent{Fields: fields})
	if err != nil {
		return nil, nil, fmt.Errorf("encode deemed assessment content: %w", err)
	}
	validation, err := validateDraftForPeriod(definition, s.pack, rec.PeriodStart, fields)
	if err != nil {
		return nil, nil, err
	}
	return content, validation.Computed, nil
}

func (s *DeemedAssessmentService) deemedFields(definition countrypack.ReturnDefinition,
	norm normalizedDeemedInput, baseline resolvedBaseline,
) (map[string]json.RawMessage, error) {
	if len(norm.fields) > 0 {
		normalized, issues := validateReturnFields(definition, s.pack, norm.fields)
		if len(issues) > 0 {
			return nil, requestValidationFromFields(issues)
		}
		return normalized, nil
	}
	if norm.basis == DeemedBasisPriorPeriod && baseline.Content != nil {
		return copyDeemedFields(baseline.Content.Fields), nil
	}
	return copyDeemedFields(definition.NilTemplate), nil
}

func copyDeemedFields(fields map[string]json.RawMessage) map[string]json.RawMessage {
	out := make(map[string]json.RawMessage, len(fields)+1)
	for id, raw := range fields {
		out[id] = append(json.RawMessage(nil), raw...)
	}
	return out
}

func requestValidationFromFields(issues []api.FieldError) error {
	converted := make([]RequestIssue, 0, len(issues))
	for _, issue := range issues {
		converted = append(converted, RequestIssue{
			Pointer: issue.Pointer, Reason: issue.Reason, Detail: issue.Detail,
		})
	}
	return &RequestValidationError{Issues: converted}
}

func validateDeemedInput(amount, basis, reason string,
	fields map[string]json.RawMessage, revision int, requireRevision bool,
	pack *countrypack.Pack,
) (normalizedDeemedInput, error) {
	issues := make([]RequestIssue, 0)
	if requireRevision {
		if revision < 1 {
			issues = append(issues, RequestIssue{
				Pointer: "/revision", Reason: reasonFieldRequired,
				Detail: "revision is required to update a deemed assessment",
			})
		}
	}
	canonical, issue := validateDeemedAmount(amount, pack)
	if issue != nil {
		issues = append(issues, *issue)
	}
	trimmedBasis := strings.TrimSpace(basis)
	switch trimmedBasis {
	case "":
		issues = append(issues, RequestIssue{
			Pointer: deemedPointerBasis, Reason: reasonFieldRequired,
			Detail: "a basis is required for a deemed assessment",
		})
	case DeemedBasisPriorPeriod, DeemedBasisManualEstimate:
	default:
		issues = append(issues, RequestIssue{
			Pointer: deemedPointerBasis, Reason: "not_a_choice",
			Detail: "basis must be prior_period or manual_estimate",
		})
	}
	trimmedReason := strings.TrimSpace(reason)
	if len(trimmedReason) > requestReasonMaxLength {
		issues = append(issues, RequestIssue{
			Pointer: requestPointerReason, Reason: reasonTooLong,
			Detail: detailReasonTooLong,
		})
	}
	if len(issues) > 0 {
		return normalizedDeemedInput{}, &RequestValidationError{Issues: issues}
	}
	return normalizedDeemedInput{
		amount: canonical, basis: trimmedBasis, reason: trimmedReason,
		fields: fields, revision: revision,
	}, nil
}

func validateDeemedAmount(amount string, pack *countrypack.Pack) (string, *RequestIssue) {
	if strings.TrimSpace(amount) == "" {
		return "", &RequestIssue{
			Pointer: deemedPointerAmount, Reason: reasonFieldRequired,
			Detail: "an estimated amount is required",
		}
	}
	reason, detail := checkDecimalToken(amount, pack.FractionalDigits, true)
	if reason != "" {
		return "", &RequestIssue{
			Pointer: deemedPointerAmount, Reason: "invalid_format", Detail: detail,
		}
	}
	value, err := parseDraftMoney(amount, pack)
	if err != nil {
		return "", &RequestIssue{
			Pointer: deemedPointerAmount, Reason: "invalid_format",
			Detail: "amount must be a plain decimal string",
		}
	}
	if value.MinorUnits() < 0 {
		return "", &RequestIssue{
			Pointer: deemedPointerAmount, Reason: "negative_not_allowed",
			Detail: "amount must not be negative",
		}
	}
	return value.String(), nil
}

func (s *DeemedAssessmentService) insertDeemedDraft(ctx context.Context, tx pgx.Tx,
	p deemedProposal,
) (Request, error) {
	payload, err := json.Marshal(deemedAssessmentPayload{
		Obligation: p.rec.Reference, Amount: p.norm.amount, Basis: p.norm.basis,
	})
	if err != nil {
		return Request{}, fmt.Errorf("encode deemed assessment payload: %w", err)
	}
	req := Request{
		Reference: newRequestReference(), Kind: RequestKindDeemedAssessment,
		SubjectKind: RequestSubjectObligation, SubjectReference: p.rec.Reference,
		SubjectRevision: p.rec.Revision, State: RequestStateDraft,
		ProposedBy: string(p.actor.ID), Office: p.rec.Office, Payload: payload,
		Schedule: []byte("{}"), Reason: p.norm.reason, Revision: 1,
	}
	if err := insertRequest(ctx, tx, req); err != nil {
		return Request{}, err
	}
	if err := saveDeemedRecord(ctx, tx, req.Reference, p.rec.Reference, p.norm.basis,
		p.baseline, p.content); err != nil {
		return Request{}, err
	}
	if err := appendRequestHistory(ctx, tx, requestHistoryInsert{
		request: req.Reference, sequence: 1, toState: RequestStateDraft,
		cause: requestCauseDraft, actor: string(p.actor.ID), at: p.now,
	}); err != nil {
		return Request{}, err
	}
	return req, nil
}

const requestCauseDraft = "draft"

func saveDeemedRecord(ctx context.Context, tx pgx.Tx, requestRef, obligationRef,
	basis string, baseline resolvedBaseline, content json.RawMessage,
) error {
	baselineReturn := ""
	if baseline.Return != "" {
		baselineReturn = baseline.Return
	}
	baselineVersion := 0
	if baseline.Return != "" {
		baselineVersion = baseline.Version
	}
	_, err := tx.Exec(ctx,
		`INSERT INTO deemed_assessment
		 (request, obligation, basis, baseline_return, baseline_version, content)
		 VALUES ($1, $2, $3, $4, $5, $6)
		 ON CONFLICT (request) DO UPDATE SET
		   obligation = EXCLUDED.obligation,
		   basis = EXCLUDED.basis,
		   baseline_return = EXCLUDED.baseline_return,
		   baseline_version = EXCLUDED.baseline_version,
		   content = EXCLUDED.content`,
		requestRef, obligationRef, basis, baselineReturn, baselineVersion, content)
	if err != nil {
		return fmt.Errorf("save deemed assessment %s: %w", requestRef, err)
	}
	return nil
}

func updateDeemedDraft(ctx context.Context, tx pgx.Tx,
	req *Request, rec obligationRecord, norm normalizedDeemedInput,
	baseline resolvedBaseline, content json.RawMessage,
) error {
	payload, err := json.Marshal(deemedAssessmentPayload{
		Obligation: rec.Reference, Amount: norm.amount, Basis: norm.basis,
	})
	if err != nil {
		return fmt.Errorf("encode deemed assessment payload: %w", err)
	}
	tag, err := tx.Exec(ctx,
		`UPDATE request SET payload = $2, reason = $3, subject_revision = $4,
		        revision = revision + 1
		 WHERE reference = $1 AND revision = $5 AND state = $6`,
		req.Reference, payload, norm.reason, rec.Revision, req.Revision, req.State)
	if err != nil {
		return fmt.Errorf("update deemed assessment draft %s: %w", req.Reference, err)
	}
	if tag.RowsAffected() != 1 {
		return domain.NewConflict(domain.ReasonStaleRevision, pointerRevision,
			"revision does not match the current deemed assessment revision")
	}
	if err := saveDeemedRecord(ctx, tx, req.Reference, rec.Reference, norm.basis,
		baseline, content); err != nil {
		return err
	}
	req.Payload = payload
	req.Reason = norm.reason
	req.SubjectRevision = rec.Revision
	req.Revision++
	return nil
}

func moveDeemedDraftToProposed(ctx context.Context, tx pgx.Tx, p deemedProposal,
	req *Request, payload, schedule []byte,
) error {
	fromState := req.State
	round := req.VoteRound
	if round < 1 {
		round = 1
	}
	if fromState == RequestStateSentBack {
		round++
	}
	tag, err := tx.Exec(ctx,
		`UPDATE request
		 SET state = $2, payload = $3, schedule = $4, subject_revision = $5,
		     revision = revision + 1, vote_round = $6
		 WHERE reference = $1 AND revision = $7 AND state = $8`,
		req.Reference, RequestStateProposed, payload, schedule, p.rec.Revision,
		round, req.Revision, fromState)
	if err != nil {
		return fmt.Errorf("propose deemed assessment %s: %w", req.Reference, err)
	}
	if tag.RowsAffected() != 1 {
		return domain.NewConflict(domain.ReasonStaleRevision, pointerRevision,
			"deemed assessment changed before submission committed")
	}
	sequence, err := nextRequestHistorySequence(ctx, tx, req.Reference)
	if err != nil {
		return err
	}
	if err := appendRequestHistory(ctx, tx, requestHistoryInsert{
		request: req.Reference, sequence: sequence, fromState: fromState,
		toState: RequestStateProposed, cause: requestCauseProposed,
		actor: string(p.actor.ID), at: p.now,
	}); err != nil {
		return err
	}
	req.State = RequestStateProposed
	req.Payload = payload
	req.Schedule = schedule
	req.SubjectRevision = p.rec.Revision
	req.Revision++
	req.VoteRound = round
	return nil
}

func lockDeemedRequest(ctx context.Context, tx pgx.Tx, ref string) (Request, deemedAssessmentRecord,
	bool, error,
) {
	if err := lockDeemedRequestObligation(ctx, tx, ref); err != nil {
		return Request{}, deemedAssessmentRecord{}, false, err
	}
	req, found, err := loadRequest(ctx, tx, ref, true)
	if err != nil {
		return Request{}, deemedAssessmentRecord{}, false, err
	}
	if !found || req.Kind != RequestKindDeemedAssessment {
		return Request{}, deemedAssessmentRecord{}, false, nil
	}
	var record deemedAssessmentRecord
	err = tx.QueryRow(ctx,
		`SELECT request, obligation, basis, baseline_return, baseline_version,
		        content, resulting_version
		 FROM deemed_assessment WHERE request = $1 FOR UPDATE`, ref).
		Scan(&record.Request, &record.Obligation, &record.Basis,
			&record.BaselineReturn, &record.BaselineVersion, &record.Content,
			&record.ResultingVersion)
	if errors.Is(err, pgx.ErrNoRows) {
		return Request{}, deemedAssessmentRecord{}, false, nil
	}
	if err != nil {
		return Request{}, deemedAssessmentRecord{}, false,
			fmt.Errorf("load deemed assessment %s: %w", ref, err)
	}
	return req, record, true, nil
}

func loadDeemedObligation(ctx context.Context, q requestQuerier, ref string,
	forUpdate bool,
) (obligationRecord, bool, error) {
	query := `SELECT ` + obligationReadColumns + `
		FROM obligation o JOIN registration_view rv
		  ON rv.registration_reference = o.registration_reference
		WHERE o.reference = $1`
	if forUpdate {
		query += " FOR UPDATE OF o"
	}
	record, err := scanObligationRecord(q.QueryRow(ctx, query, ref))
	if errors.Is(err, pgx.ErrNoRows) {
		return obligationRecord{}, false, nil
	}
	if err != nil {
		return obligationRecord{}, false, fmt.Errorf("load obligation %s for deemed assessment: %w", ref, err)
	}
	return record, true, nil
}

func decodeDeemedPayload(req Request) (deemedAssessmentPayload, error) {
	var payload deemedAssessmentPayload
	if err := json.Unmarshal(req.Payload, &payload); err != nil {
		return deemedAssessmentPayload{}, fmt.Errorf("decode deemed assessment payload %s: %w",
			req.Reference, err)
	}
	return payload, nil
}

func decodeDeemedContent(raw json.RawMessage) (map[string]json.RawMessage, error) {
	var content ReturnVersionContent
	if err := json.Unmarshal(raw, &content); err != nil {
		return nil, fmt.Errorf("decode deemed assessment content: %w", err)
	}
	if content.Fields == nil {
		content.Fields = map[string]json.RawMessage{}
	}
	return content.Fields, nil
}

func deemedRecordFromBaseline(requestRef, obligationRef, basis string,
	baseline resolvedBaseline, content json.RawMessage,
) deemedAssessmentRecord {
	record := deemedAssessmentRecord{
		Request: requestRef, Obligation: obligationRef, Basis: basis, Content: content,
	}
	if baseline.Return != "" {
		record.BaselineReturn = baseline.Return
		record.BaselineVersion = baseline.Version
	}
	return record
}

func deemedAssessmentView(req Request, rec obligationRecord, record deemedAssessmentRecord,
	computed map[string]any, history []RequestHistoryEntry,
) (DeemedAssessmentView, error) {
	payload, err := decodeDeemedPayload(req)
	if err != nil {
		return DeemedAssessmentView{}, err
	}
	fields, err := decodeDeemedContent(record.Content)
	if err != nil {
		return DeemedAssessmentView{}, err
	}
	return DeemedAssessmentView{
		Reference: req.Reference, Obligation: record.Obligation,
		ReturnType: rec.ReturnType, Basis: record.Basis, Amount: payload.Amount,
		BaselineReturn: record.BaselineReturn, BaselineVersion: record.BaselineVersion,
		ResultingVersion: record.ResultingVersion, State: req.State,
		ProposedBy: req.ProposedBy, Office: req.Office, Reason: req.Reason,
		Revision: req.Revision,
		Content:  ReturnVersionContent{Fields: fields},
		Computed: computed, History: history,
	}, nil
}

func deemedConflictReason(err error) string {
	var conflict domain.ConflictError
	if errors.As(err, &conflict) {
		return string(conflict.Conflict().Reason)
	}
	return ""
}
