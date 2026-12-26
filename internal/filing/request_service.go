package filing

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

const (
	requestColumns   = `reference, kind, subject_kind, subject_reference, subject_revision, state, proposed_by, office, payload, schedule, reason, revision, vote_round`
	requestOpenQuery = `SELECT state FROM request
		WHERE kind = $1 AND subject_kind = $2 AND subject_reference = $3
		  AND state IN ('draft', 'proposed', 'sent_back')
		ORDER BY CASE state WHEN 'proposed' THEN 0 ELSE 1 END
		LIMIT 1`
	requestPointerWithdrawal = "/request"
)

// RequestService owns the shared Filing request record and extension requests.
type RequestService struct {
	store            *store.Store
	pack             *countrypack.Pack
	clock            clock.Clock
	intakeCorrection IntakeCorrectionApplier
	assessment       *AssessmentService
}

// NewRequestService builds the request service over a Filing store, pack and
// injected clock.
func NewRequestService(st *store.Store, pack *countrypack.Pack, c clock.Clock,
	opts ...RequestServiceOption,
) *RequestService {
	if c == nil {
		c = clock.RealClock{}
	}
	s := &RequestService{
		store: st, pack: pack, clock: c,
		assessment: NewAssessmentService(st, pack, c),
	}
	for _, opt := range opts {
		opt(s)
	}
	return s
}

// CreateExtensionRequest proposes a filing extension for the owner, or a
// senior extension override when an officer proposes it. The request never
// changes the obligation or its due date.
func (s *RequestService) CreateExtensionRequest(ctx context.Context, actor auth.Principal,
	obligationRef string, in ExtensionRequestInput,
) (RequestView, error) {
	kind, err := extensionRequestKind(actor)
	if err != nil {
		return RequestView{}, err
	}
	return s.createExtensionRequest(ctx, actor, obligationRef, in, kind)
}

// CreateExtensionOverrideRequest proposes an override beyond the pack
// extension limit for an officer.
func (s *RequestService) CreateExtensionOverrideRequest(ctx context.Context,
	actor auth.Principal, obligationRef string, in ExtensionRequestInput,
) (RequestView, error) {
	if err := requireOverrideProposer(actor); err != nil {
		return RequestView{}, err
	}
	return s.createExtensionRequest(ctx, actor, obligationRef, in,
		RequestKindExtensionOverride)
}

func extensionRequestKind(actor auth.Principal) (string, error) {
	if actor.ID != "" && actor.HasRole(auth.RoleApplicant) {
		return RequestKindExtension, nil
	}
	if err := requireOverrideProposer(actor); err != nil {
		return "", err
	}
	return RequestKindExtensionOverride, nil
}

func requireOverrideProposer(actor auth.Principal) error {
	if actor.ID == "" || !actor.HasAnyRole(decisionStaffRoles...) {
		return domain.NewForbidden(domain.ReasonRoleMissing, requestPointerRoles,
			"caller lacks a role that may propose an extension override")
	}
	return nil
}

func (s *RequestService) createExtensionRequest(ctx context.Context, actor auth.Principal,
	obligationRef string, in ExtensionRequestInput, kind string,
) (RequestView, error) {
	if err := s.validateExtension(); err != nil {
		return RequestView{}, err
	}
	reason, days, err := validateExtensionRequest(in.Reason, in.RequestedDays, s.pack.Filing.Extensions)
	if err != nil {
		return RequestView{}, err
	}
	now := s.clock.Now().UTC()
	day, err := s.pack.LocalDay(now)
	if err != nil {
		return RequestView{}, fmt.Errorf("extension request local day: %w", err)
	}
	var out RequestView
	proposal := extensionProposal{
		actor: actor, obligationRef: obligationRef, reason: reason,
		days: days, day: day, now: now, kind: kind,
	}
	err = s.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		view, err := s.proposeExtension(ctx, tx, proposal)
		if err != nil {
			return err
		}
		out = view
		return nil
	})
	if err != nil {
		return RequestView{}, err
	}
	return out, nil
}

type extensionProposal struct {
	actor         auth.Principal
	obligationRef string
	reason        string
	days          int
	day           string
	now           time.Time
	kind          string
}

func (s *RequestService) proposeExtension(ctx context.Context, tx pgx.Tx,
	proposal extensionProposal,
) (RequestView, error) {
	actor := proposal.actor
	obligationRef := proposal.obligationRef
	record, err := s.loadExtensionObligation(ctx, tx, actor, obligationRef, proposal.kind)
	if err != nil {
		return RequestView{}, err
	}
	if err := checkExtensionObligationState(record); err != nil {
		return RequestView{}, err
	}
	if err := checkExtensionOpenRequest(ctx, tx, proposal.kind, obligationRef); err != nil {
		return RequestView{}, err
	}
	if proposal.kind == RequestKindExtension {
		if err := checkExtensionLimit(ctx, tx, record, s.pack.Filing.Extensions.MaxPerObligation); err != nil {
			return RequestView{}, err
		}
	}
	ext := s.pack.Filing.Extensions
	tooLate, err := extensionTooLate(proposal.day, record.EffectiveDueDate, ext.MinDaysBeforeDue, ext.AllowAfterDue)
	if err != nil {
		return RequestView{}, fmt.Errorf("check extension timing for %s: %w", obligationRef, err)
	}
	if tooLate {
		return RequestView{}, &RequestValidationError{Issues: []RequestIssue{{
			Pointer: requestPointerSubject, Reason: reasonExtensionTooLate,
			Detail: "the obligation is too close to its due date for an extension request",
		}}}
	}
	proposedDue, err := proposedExtensionDue(s.pack, record.EffectiveDueDate, proposal.days)
	if err != nil {
		return RequestView{}, fmt.Errorf("compute proposed due date for %s: %w", obligationRef, err)
	}
	payload, err := json.Marshal(ExtensionPayload{
		RequestedDays: proposal.days, CurrentDueDate: record.EffectiveDueDate, ProposedDueDate: proposedDue,
	})
	if err != nil {
		return RequestView{}, fmt.Errorf("encode extension payload: %w", err)
	}
	schedule, err := pinFilingApproval(s.pack, proposal.kind)
	if err != nil {
		return RequestView{}, fmt.Errorf("pin extension approval chain: %w", err)
	}
	req := Request{
		Reference: newRequestReference(), Kind: proposal.kind,
		SubjectKind: RequestSubjectObligation, SubjectReference: obligationRef,
		SubjectRevision: record.Revision, State: RequestStateProposed,
		ProposedBy: string(actor.ID), Office: record.Office,
		Payload: payload, Schedule: schedule, Reason: proposal.reason, Revision: 1,
	}
	if err := insertRequest(ctx, tx, req); err != nil {
		return RequestView{}, err
	}
	if err := appendRequestHistory(ctx, tx, requestHistoryInsert{
		request: req.Reference, sequence: 1, toState: RequestStateProposed,
		cause: requestCauseProposed, actor: string(actor.ID), at: proposal.now,
	}); err != nil {
		return RequestView{}, err
	}
	history, err := loadRequestHistory(ctx, tx, req.Reference)
	if err != nil {
		return RequestView{}, err
	}
	return buildRequestView(req, history)
}

// CreateWaiverRequest proposes a waiver for an obligation that a maker in the
// obligation's office and segment scope believes should never have been due.
// The request never changes the obligation until a second person approves it.
func (s *RequestService) CreateWaiverRequest(ctx context.Context, actor auth.Principal,
	obligationRef string, in WaiverRequestInput,
) (RequestView, error) {
	if err := requireRequestMaker(actor); err != nil {
		return RequestView{}, err
	}
	if err := s.validate(); err != nil {
		return RequestView{}, err
	}
	reason, err := validateWaiverRequest(in.Reason)
	if err != nil {
		return RequestView{}, err
	}
	now := s.clock.Now().UTC()
	var out RequestView
	err = s.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		view, err := s.proposeWaiver(ctx, tx, waiverProposal{
			actor: actor, obligationRef: obligationRef, reason: reason, now: now,
		})
		if err != nil {
			return err
		}
		out = view
		return nil
	})
	if err != nil {
		return RequestView{}, err
	}
	return out, nil
}

type waiverProposal struct {
	actor         auth.Principal
	obligationRef string
	reason        string
	now           time.Time
}

func (s *RequestService) proposeWaiver(ctx context.Context, tx pgx.Tx,
	proposal waiverProposal,
) (RequestView, error) {
	record, found, err := loadObligationForRequest(ctx, tx, proposal.obligationRef)
	if err != nil {
		return RequestView{}, err
	}
	if !found {
		return RequestView{}, domain.ErrNotFound
	}
	if record.ViewState != ViewReady {
		return RequestView{}, registrationViewNotReady()
	}
	if err := checkWaiverScope(proposal.actor, record, s.pack); err != nil {
		return RequestView{}, err
	}
	if err := checkWaiverObligationState(record); err != nil {
		return RequestView{}, err
	}
	if err := checkWaiverOpenRequest(ctx, tx, proposal.obligationRef); err != nil {
		return RequestView{}, err
	}
	schedule, err := pinFilingApproval(s.pack, RequestKindWaiver)
	if err != nil {
		return RequestView{}, fmt.Errorf("pin waiver approval chain: %w", err)
	}
	req := Request{
		Reference: newRequestReference(), Kind: RequestKindWaiver,
		SubjectKind: RequestSubjectObligation, SubjectReference: proposal.obligationRef,
		SubjectRevision: record.Revision, State: RequestStateProposed,
		ProposedBy: string(proposal.actor.ID), Office: record.Office,
		Payload: []byte("{}"), Schedule: schedule, Reason: proposal.reason, Revision: 1,
	}
	if err := insertRequest(ctx, tx, req); err != nil {
		return RequestView{}, err
	}
	if err := appendRequestHistory(ctx, tx, requestHistoryInsert{
		request: req.Reference, sequence: 1, toState: RequestStateProposed,
		cause: requestCauseProposed, actor: string(proposal.actor.ID), at: proposal.now,
	}); err != nil {
		return RequestView{}, err
	}
	history, err := loadRequestHistory(ctx, tx, req.Reference)
	if err != nil {
		return RequestView{}, err
	}
	return buildRequestView(req, history)
}

func requireRequestMaker(actor auth.Principal) error {
	if actor.ID == "" || !actor.HasRole(auth.RoleMaker) {
		return domain.NewForbidden(domain.ReasonRoleMissing, requestPointerRoles,
			"caller lacks a role that may propose filing requests")
	}
	return nil
}

func checkWaiverScope(actor auth.Principal, record obligationRecord,
	pack *countrypack.Pack,
) error {
	if !StaffScopeAllows(actor, Assignment{Office: record.Office, Segment: record.Segment}, pack) {
		return domain.NewForbidden(domain.ReasonOfficeScope, requestPointerOffice,
			"the obligation is outside the caller's office or segment scope")
	}
	return nil
}

func checkWaiverObligationState(record obligationRecord) error {
	if record.State == obligationStateFiled || record.FiledReturn != "" {
		return domain.NewConflict(domain.ReasonObligationAlreadyFiled, requestPointerSubject,
			"the obligation is already filed")
	}
	if record.State == obligationStateCancelled || record.State == obligationStateWaived {
		return domain.NewConflict(domain.ReasonInvalidState, requestPointerSubject,
			"the obligation is cancelled or waived and cannot be waived")
	}
	return nil
}

func checkWaiverOpenRequest(ctx context.Context, tx pgx.Tx, obligationRef string) error {
	var state string
	err := tx.QueryRow(ctx, requestOpenQuery, RequestKindWaiver,
		RequestSubjectObligation, obligationRef).Scan(&state)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("load open waiver request for %s: %w", obligationRef, err)
	}
	return domain.NewConflict(domain.ReasonRequestAlreadyOpen, requestPointerSubject,
		"a request of the same kind is already open for the obligation")
}

func (s *RequestService) loadExtensionObligation(ctx context.Context, tx pgx.Tx,
	actor auth.Principal, obligationRef, kind string,
) (obligationRecord, error) {
	if kind == RequestKindExtension {
		return s.loadOwnedObligationForRequest(ctx, tx, actor, obligationRef)
	}
	record, found, err := loadObligationForRequest(ctx, tx, obligationRef)
	if err != nil {
		return obligationRecord{}, err
	}
	if !found {
		return obligationRecord{}, domain.ErrNotFound
	}
	if record.ViewState != ViewReady {
		return obligationRecord{}, registrationViewNotReady()
	}
	if string(actor.Office) == "" || !actor.OfficeScoped(actor.Office) ||
		!StaffScopeAllows(actor, Assignment{Office: record.Office, Segment: record.Segment}, s.pack) {
		return obligationRecord{}, domain.NewForbidden(domain.ReasonOfficeScope, requestPointerOffice,
			"the obligation is outside the caller's office or segment scope")
	}
	return record, nil
}

func (s *RequestService) loadOwnedObligationForRequest(ctx context.Context, tx pgx.Tx,
	actor auth.Principal, obligationRef string,
) (obligationRecord, error) {
	record, found, err := loadObligationForRequest(ctx, tx, obligationRef)
	if err != nil {
		return obligationRecord{}, err
	}
	if !found {
		return obligationRecord{}, domain.ErrNotFound
	}
	if record.ViewState != ViewReady {
		return obligationRecord{}, registrationViewNotReady()
	}
	if ownsObligation(actor, record) {
		return record, nil
	}
	err = accessChecker{q: tx, pack: s.pack, clock: s.clock}.requireMandateAction(
		ctx, actor, record.TaxpayerReference, MandateActionRequestExtension, record.TaxType)
	if err != nil {
		return obligationRecord{}, err
	}
	return record, nil
}

func ownsObligation(actor auth.Principal, record obligationRecord) bool {
	return applicantPrincipal(actor) && record.OwnerPrincipal != "" &&
		string(actor.ID) == record.OwnerPrincipal
}

func checkExtensionObligationState(record obligationRecord) error {
	if record.State == obligationStateFiled || record.FiledReturn != "" {
		return domain.NewConflict(domain.ReasonObligationAlreadyFiled, requestPointerSubject,
			"the obligation is already filed")
	}
	if record.State == obligationStateCancelled || record.State == obligationStateWaived {
		return domain.NewConflict(domain.ReasonInvalidState, requestPointerSubject,
			"the obligation is cancelled or waived and cannot be extended")
	}
	return nil
}

func checkExtensionOpenRequest(ctx context.Context, tx pgx.Tx, kind, obligationRef string) error {
	var state string
	err := tx.QueryRow(ctx, requestOpenQuery, kind,
		RequestSubjectObligation, obligationRef).Scan(&state)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("load open extension request for %s: %w", obligationRef, err)
	}
	if state == RequestStateProposed {
		return domain.NewConflict(domain.ReasonExtensionAlreadyPending, requestPointerSubject,
			"an extension request is already pending for the obligation")
	}
	return domain.NewConflict(domain.ReasonRequestAlreadyOpen, requestPointerSubject,
		"a request of the same kind is already open for the obligation")
}

func checkExtensionLimit(ctx context.Context, tx pgx.Tx, record obligationRecord, limit int) error {
	var approved int
	obligationRef := record.Reference
	if err := tx.QueryRow(ctx,
		`SELECT count(*) FROM request
		 WHERE kind = $1 AND subject_kind = $2 AND subject_reference = $3 AND state = $4`,
		RequestKindExtension, RequestSubjectObligation, obligationRef,
		RequestStateApproved).Scan(&approved); err != nil {
		return fmt.Errorf("count approved extensions for %s: %w", obligationRef, err)
	}
	if approved == 0 && record.ExtendedDueDate != "" {
		approved = 1
	}
	if approved >= limit {
		return domain.NewConflict(domain.ReasonExtensionLimitReached, requestPointerSubject,
			"the obligation has reached the pack extension limit")
	}
	return nil
}

// GetRequest returns one request when actor proposed it, or an officer in the
// subject's office and segment scope reads it. An officer reading an officer
// revision sees only the differences from the standing version.
func (s *RequestService) GetRequest(ctx context.Context, actor auth.Principal,
	ref string,
) (RequestView, error) {
	applicant, staff, err := requestReadActor(actor)
	if err != nil {
		return RequestView{}, err
	}
	if s.store == nil {
		return RequestView{}, errors.New("filing store unavailable")
	}
	req, found, err := loadRequest(ctx, s.store, ref, false)
	if err != nil {
		return RequestView{}, err
	}
	if !found {
		return RequestView{}, domain.ErrNotFound
	}
	if applicant && req.ProposedBy == string(actor.ID) {
		return requestViewWithHistory(ctx, s.store, req)
	}
	if !staff {
		return RequestView{}, domain.ErrNotFound
	}
	return s.staffRequestReadView(ctx, actor, req)
}

func requestReadActor(actor auth.Principal) (bool, bool, error) {
	applicant := actor.HasRole(auth.RoleApplicant)
	staff := actor.HasAnyRole(obligationStaffRoles...)
	if actor.ID == "" || (!applicant && !staff) {
		return false, false, domain.NewForbidden(domain.ReasonRoleMissing, requestPointerRoles,
			"caller lacks a role that may read filing requests")
	}
	if staff && !applicant && (actor.Office == "" || !actor.OfficeScoped(actor.Office)) {
		return false, false, domain.NewForbidden(domain.ReasonOfficeScope, requestPointerOffice,
			"principal has no assigned active office")
	}
	return applicant, staff, nil
}

func requestViewWithHistory(ctx context.Context, q requestQuerier,
	req Request,
) (RequestView, error) {
	history, err := loadRequestHistory(ctx, q, req.Reference)
	if err != nil {
		return RequestView{}, err
	}
	return buildRequestView(req, history)
}

func (s *RequestService) staffRequestReadView(ctx context.Context, actor auth.Principal,
	req Request,
) (RequestView, error) {
	inScope, err := s.staffRequestScope(ctx, actor, req)
	if err != nil {
		return RequestView{}, err
	}
	if !inScope {
		return RequestView{}, domain.ErrNotFound
	}
	view, err := requestViewWithHistory(ctx, s.store, req)
	if err != nil {
		return RequestView{}, err
	}
	if req.Kind == RequestKindOfficerRevision {
		return s.withOfficerRevisionDifferences(ctx, s.store, req, view)
	}
	return view, nil
}

// WithdrawRequest moves a proposed request to withdrawn and appends its
// history row.
func (s *RequestService) WithdrawRequest(ctx context.Context, actor auth.Principal,
	ref string, in RequestWithdrawalInput,
) (RequestView, error) {
	if err := requireRequestApplicant(actor); err != nil {
		return RequestView{}, err
	}
	if err := validateWithdrawalRequest(in); err != nil {
		return RequestView{}, err
	}
	if s.store == nil {
		return RequestView{}, errors.New("filing store unavailable")
	}
	now := s.clock.Now().UTC()
	var out RequestView
	err := s.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		view, err := withdrawRequest(ctx, tx, actor, ref, in, now)
		if err != nil {
			return err
		}
		out = view
		return nil
	})
	if err != nil {
		return RequestView{}, err
	}
	return out, nil
}

func withdrawRequest(ctx context.Context, tx pgx.Tx, actor auth.Principal,
	ref string, in RequestWithdrawalInput, now time.Time,
) (RequestView, error) {
	req, found, err := loadRequest(ctx, tx, ref, true)
	if err != nil {
		return RequestView{}, err
	}
	if !found || req.ProposedBy != string(actor.ID) {
		return RequestView{}, domain.ErrNotFound
	}
	if req.State != RequestStateProposed {
		return RequestView{}, domain.NewConflict(domain.ReasonInvalidState, requestPointerWithdrawal,
			"only a proposed request can be withdrawn")
	}
	if in.Revision != nil && *in.Revision != req.Revision {
		return RequestView{}, domain.NewConflict(domain.ReasonStaleRevision, "/revision",
			"revision does not match the current request revision")
	}
	tag, err := tx.Exec(ctx,
		`UPDATE request SET state = $2, revision = revision + 1
		 WHERE reference = $1 AND revision = $3 AND state = $4`,
		ref, RequestStateWithdrawn, req.Revision, RequestStateProposed)
	if err != nil {
		return RequestView{}, fmt.Errorf("withdraw request %s: %w", ref, err)
	}
	if tag.RowsAffected() == 0 {
		return RequestView{}, domain.NewConflict(domain.ReasonStaleRevision, "/revision",
			"request changed before the withdrawal committed")
	}
	next, err := nextRequestHistorySequence(ctx, tx, ref)
	if err != nil {
		return RequestView{}, err
	}
	if err := appendRequestHistory(ctx, tx, requestHistoryInsert{
		request: ref, sequence: next, fromState: RequestStateProposed,
		toState: RequestStateWithdrawn, cause: requestCauseWithdrawn,
		actor: string(actor.ID), at: now,
	}); err != nil {
		return RequestView{}, err
	}
	req.State = RequestStateWithdrawn
	req.Revision++
	history, err := loadRequestHistory(ctx, tx, ref)
	if err != nil {
		return RequestView{}, err
	}
	return buildRequestView(req, history)
}

func (s *RequestService) validate() error {
	if s == nil || s.store == nil {
		return errors.New("filing store unavailable")
	}
	if s.pack == nil {
		return errors.New("filing pack unavailable")
	}
	return nil
}

func (s *RequestService) validateExtension() error {
	if err := s.validate(); err != nil {
		return err
	}
	if s.pack.Filing.Extensions.Days <= 0 {
		return errors.New("filing extensions are not configured")
	}
	return nil
}

func requireRequestApplicant(actor auth.Principal) error {
	if actor.ID == "" || !actor.HasRole(auth.RoleApplicant) {
		return domain.NewForbidden(domain.ReasonRoleMissing, requestPointerRoles,
			"caller lacks a role that may manage filing requests")
	}
	return nil
}

func loadObligationForRequest(ctx context.Context, tx pgx.Tx,
	ref string,
) (obligationRecord, bool, error) {
	record, err := scanObligationRecord(tx.QueryRow(ctx,
		`SELECT `+obligationReadColumns+`
		 FROM obligation o JOIN registration_view rv
		   ON rv.registration_reference = o.registration_reference
		 WHERE o.reference = $1 AND rv.registration_reference = o.registration_reference
		 FOR UPDATE OF o`, ref))
	if errors.Is(err, pgx.ErrNoRows) {
		return obligationRecord{}, false, nil
	}
	if err != nil {
		return obligationRecord{}, false, fmt.Errorf("load obligation %s for request: %w", ref, err)
	}
	return record, true, nil
}

func insertRequest(ctx context.Context, tx pgx.Tx, req Request) error {
	if req.VoteRound < 1 {
		req.VoteRound = 1
	}
	_, err := tx.Exec(ctx,
		`INSERT INTO request
		 (reference, kind, subject_kind, subject_reference, subject_revision, state,
		  proposed_by, office, payload, schedule, reason, revision, vote_round)
		 VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13)`,
		req.Reference, req.Kind, req.SubjectKind, req.SubjectReference,
		req.SubjectRevision, req.State, req.ProposedBy, req.Office,
		req.Payload, req.Schedule, req.Reason, req.Revision, req.VoteRound)
	if err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "23505" &&
			pgErr.ConstraintName == "request_open_subject_key" {
			pointer := requestPointerSubject
			if req.SubjectKind == RequestSubjectReturn {
				pointer = cancellationPointerReturn
			}
			if req.SubjectKind == RequestSubjectPaperDocument {
				pointer = "/document"
			}
			return domain.NewConflict(domain.ReasonRequestAlreadyOpen, pointer,
				"a request of the same kind is already open for the subject")
		}
		return fmt.Errorf("insert request %s: %w", req.Reference, err)
	}
	return nil
}

type requestQuerier interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

func loadRequest(ctx context.Context, q requestQuerier, ref string, forUpdate bool) (Request, bool, error) {
	query := `SELECT ` + requestColumns + ` FROM request WHERE reference = $1`
	if forUpdate {
		query += " FOR UPDATE"
	}
	var req Request
	err := q.QueryRow(ctx, query, ref).Scan(
		&req.Reference, &req.Kind, &req.SubjectKind, &req.SubjectReference,
		&req.SubjectRevision, &req.State, &req.ProposedBy, &req.Office,
		&req.Payload, &req.Schedule, &req.Reason, &req.Revision, &req.VoteRound)
	if errors.Is(err, pgx.ErrNoRows) {
		return Request{}, false, nil
	}
	if err != nil {
		return Request{}, false, fmt.Errorf("load request %s: %w", ref, err)
	}
	return req, true, nil
}

func nextRequestHistorySequence(ctx context.Context, tx pgx.Tx, ref string) (int, error) {
	var sequence int
	if err := tx.QueryRow(ctx,
		`SELECT COALESCE(MAX(sequence), 0) + 1 FROM request_history WHERE request = $1`,
		ref).Scan(&sequence); err != nil {
		return 0, fmt.Errorf("next request history sequence for %s: %w", ref, err)
	}
	return sequence, nil
}

type requestHistoryInsert struct {
	request   string
	sequence  int
	fromState string
	toState   string
	cause     string
	actor     string
	at        time.Time
}

func appendRequestHistory(ctx context.Context, tx pgx.Tx, row requestHistoryInsert) error {
	if _, err := tx.Exec(ctx,
		`INSERT INTO request_history
		 (request, sequence, from_state, to_state, cause, actor, recorded_at)
		 VALUES ($1, $2, $3, $4, $5, $6, $7)`,
		row.request, row.sequence, row.fromState, row.toState, row.cause,
		row.actor, row.at.UTC()); err != nil {
		return fmt.Errorf("append request history for %s: %w", row.request, err)
	}
	return nil
}

func loadRequestHistory(ctx context.Context, q requestQuerier,
	ref string,
) ([]RequestHistoryEntry, error) {
	rows, err := q.Query(ctx,
		`SELECT sequence, from_state, to_state, cause, actor, recorded_at
		 FROM request_history WHERE request = $1 ORDER BY sequence`, ref)
	if err != nil {
		return nil, fmt.Errorf("list request history %s: %w", ref, err)
	}
	defer rows.Close()
	var history []RequestHistoryEntry
	for rows.Next() {
		var entry RequestHistoryEntry
		if err := rows.Scan(&entry.Sequence, &entry.FromState, &entry.ToState,
			&entry.Cause, &entry.Actor, &entry.RecordedAt); err != nil {
			return nil, fmt.Errorf("scan request history %s: %w", ref, err)
		}
		history = append(history, entry)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate request history %s: %w", ref, err)
	}
	return history, nil
}

func buildRequestView(req Request, history []RequestHistoryEntry) (RequestView, error) {
	view := RequestView{
		Reference: req.Reference, Kind: req.Kind,
		SubjectKind: req.SubjectKind, SubjectReference: req.SubjectReference,
		SubjectRevision: req.SubjectRevision, State: req.State,
		ProposedBy: req.ProposedBy, Office: req.Office, Reason: req.Reason,
		Revision: req.Revision, History: history,
	}
	if err := applyRequestPayload(&view, req); err != nil {
		return RequestView{}, err
	}
	return view, nil
}

func applyRequestPayload(view *RequestView, req Request) error {
	switch req.Kind {
	case RequestKindExtension, RequestKindExtensionOverride:
		return applyExtensionPayload(view, req)
	case RequestKindGroupExtension:
		return applyGroupExtensionPayload(view, req)
	case RequestKindElectronicFilingWaiver:
		return applyElectronicFilingWaiverPayload(view, req)
	case RequestKindIntakeCorrection:
		return applyIntakeCorrectionPayload(view, req)
	case RequestKindOfficerRevision:
		return applyOfficerRevisionPayload(view, req)
	case RequestKindAmendmentReview:
		return applyAmendmentReviewPayload(view, req)
	case RequestKindRejectionReview:
		var payload rejectionReviewPayload
		if err := json.Unmarshal(req.Payload, &payload); err != nil {
			return fmt.Errorf("decode rejection review: %w", err)
		}
		view.Version, view.VersionRevision, view.Issues = payload.Version, payload.VersionRevision, payload.Issues
		return nil
	case RequestKindCancellation:
		return applyCancellationPayload(view, req)
	default:
		return nil
	}
}

func applyCancellationPayload(view *RequestView, req Request) error {
	payload, err := decodeCancellationPayload(req)
	if err != nil {
		return err
	}
	view.Version = payload.Version
	view.VersionRevision = payload.VersionRevision
	view.ReasonCategory = payload.Category
	return nil
}

func applyExtensionPayload(view *RequestView, req Request) error {
	var payload ExtensionPayload
	if err := json.Unmarshal(req.Payload, &payload); err != nil {
		return fmt.Errorf("decode extension payload for %s: %w", req.Reference, err)
	}
	view.RequestedDays = payload.RequestedDays
	view.CurrentDueDate = payload.CurrentDueDate
	view.ProposedDueDate = payload.ProposedDueDate
	view.ReasonCategory = ExtensionReasonCategoryExtension
	if req.Kind == RequestKindExtensionOverride {
		view.ReasonCategory = ExtensionReasonCategoryOverride
	}
	return nil
}

func applyGroupExtensionPayload(view *RequestView, req Request) error {
	var payload GroupExtensionPayload
	if err := json.Unmarshal(req.Payload, &payload); err != nil {
		return fmt.Errorf("decode group extension payload for %s: %w", req.Reference, err)
	}
	view.ReturnType = payload.ReturnType
	view.PeriodStart = payload.PeriodStart
	view.NewDueDate = payload.NewDueDate
	return nil
}

func applyElectronicFilingWaiverPayload(view *RequestView, req Request) error {
	var payload ElectronicFilingWaiverPayload
	if err := json.Unmarshal(req.Payload, &payload); err != nil {
		return fmt.Errorf("decode electronic filing waiver payload for %s: %w", req.Reference, err)
	}
	view.ReturnType = payload.ReturnType
	view.PeriodStart = payload.PeriodStart
	return nil
}

func applyIntakeCorrectionPayload(view *RequestView, req Request) error {
	payload, err := decodeIntakeCorrectionPayload(req)
	if err != nil {
		return err
	}
	view.ReturnType = payload.ReturnType
	if payload.PeriodStart != nil {
		view.PeriodStart = *payload.PeriodStart
	}
	if payload.BranchReference != nil {
		view.BranchReference = *payload.BranchReference
	}
	view.ResultingDocument = payload.ResultingDocument
	return nil
}

func applyOfficerRevisionPayload(view *RequestView, req Request) error {
	var payload OfficerRevisionPayload
	if err := json.Unmarshal(req.Payload, &payload); err != nil {
		return fmt.Errorf(
			"decode officer revision payload for %s: %w", req.Reference, err)
	}
	view.Version = payload.Version
	view.VersionRevision = payload.VersionRevision
	view.Fields = payload.Content.Fields
	view.Schedules = payload.Content.Schedules
	return nil
}

func applyAmendmentReviewPayload(view *RequestView, req Request) error {
	payload, err := decodeAmendmentReviewPayload(req)
	if err != nil {
		return err
	}
	view.Version = payload.Version
	view.VersionRevision = payload.VersionRevision
	view.PriorVersion = payload.PriorVersion
	view.Changes = payload.Changes
	view.TaxDueChange = payload.TaxDueChange
	return nil
}
