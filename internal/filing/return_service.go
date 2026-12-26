package filing

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

// Return states exposed by the draft API.
const (
	ReturnStateDraft     = "draft"
	ReturnStateWithdrawn = "withdrawn"

	returnReferencePrefix = "return-"

	pointerObligation         = "/obligation"
	pointerReturn             = "/return"
	returnAlreadyExistsDetail = "a return already exists for this obligation"
	staleDraftRevisionDetail  = "revision does not match the current draft revision"
)

// Return is one tax return opened for an obligation.
type Return struct {
	Reference             string
	Obligation            string
	RegistrationReference string
	ReturnType            string
	StandingVersion       int
	LatestVersionNo       int
	ReviewFlag            string
	LinkedReturn          string
	Revision              int
}

// ReturnDraft is the editable draft of one return.
type ReturnDraft struct {
	Return            string
	BasedOnVersion    int
	DefinitionVersion int
	Content           json.RawMessage
	Reason            string
	Revision          int
	UpdatedBy         string
}

// ReturnDraftContent is the stored JSON shape of a draft: the fields keyed by
// field id and the schedule rows keyed by schedule code, each holding validated
// wire values in sent row order.
type ReturnDraftContent struct {
	Fields    map[string]json.RawMessage              `json:"fields"`
	Schedules map[string][]map[string]json.RawMessage `json:"schedules,omitempty"`
}

// ReturnView is the served shape of one return and its current draft.
type ReturnView struct {
	Reason                string                                  `json:"reason,omitempty"`
	Reference             string                                  `json:"reference"`
	Obligation            string                                  `json:"obligation"`
	RegistrationReference string                                  `json:"registration_reference"`
	ReturnType            string                                  `json:"return_type"`
	DefinitionVersion     int                                     `json:"definition_version"`
	State                 string                                  `json:"state"`
	Currency              string                                  `json:"currency"`
	Revision              int                                     `json:"revision"`
	UpdatedBy             string                                  `json:"updated_by"`
	Fields                map[string]json.RawMessage              `json:"fields"`
	Schedules             map[string][]map[string]json.RawMessage `json:"schedules,omitempty"`
}

// ReturnService creates, reads, saves and discards return drafts inside
// Filing's own schema.
type ReturnService struct {
	store                   *store.Store
	pack                    *countrypack.Pack
	clock                   clock.Clock
	receiptSigner           ReceiptSigner
	receiptDocumentRenderer ReceiptDocumentRenderer
	assessment              *AssessmentService
}

// ReturnServiceOption configures a ReturnService.
type ReturnServiceOption func(*ReturnService)

// WithReceiptSigner supplies the shared signer used to seal accepted filing
// receipts. Wiring adapts the credential signer to ReceiptSigner.
func WithReceiptSigner(signer ReceiptSigner) ReturnServiceOption {
	return func(s *ReturnService) { s.receiptSigner = signer }
}

// WithReceiptDocumentRenderer supplies the shared document renderer used to
// show filing receipts as PDFs. Wiring adapts the credential signer to it.
func WithReceiptDocumentRenderer(renderer ReceiptDocumentRenderer) ReturnServiceOption {
	return func(s *ReturnService) { s.receiptDocumentRenderer = renderer }
}

// NewReturnService builds the draft return service over a Filing store.
func NewReturnService(st *store.Store, pack *countrypack.Pack, c clock.Clock,
	opts ...ReturnServiceOption,
) *ReturnService {
	if c == nil {
		c = clock.RealClock{}
	}
	s := &ReturnService{
		store: st, pack: pack, clock: c,
		assessment: NewAssessmentService(st, pack, c),
	}
	for _, opt := range opts {
		opt(s)
	}
	return s
}

type returnObligationRecord struct {
	obligation        Obligation
	owner             string
	viewState         string
	taxpayerReference string
	taxType           string
	viewRevision      int
}

func (s *ReturnService) access(q mandateQueryer) accessChecker {
	return accessChecker{q: q, pack: s.pack, clock: s.clock}
}

// Open creates a return and its empty draft pinned to the form version in
// force for the obligation's period start.
func (s *ReturnService) Open(ctx context.Context, actor auth.Principal,
	obligationRef string,
) (ReturnView, error) {
	if err := s.requireAvailable(); err != nil {
		return ReturnView{}, err
	}
	var view ReturnView
	err := s.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		view, err = s.openInTx(ctx, tx, actor, obligationRef)
		return err
	})
	if err != nil {
		return ReturnView{}, err
	}
	return view, nil
}

func (s *ReturnService) requireAvailable() error {
	if s == nil || s.store == nil || s.pack == nil {
		return errors.New("filing return service unavailable")
	}
	return nil
}

func (s *ReturnService) openInTx(ctx context.Context, tx pgx.Tx,
	actor auth.Principal, obligationRef string,
) (ReturnView, error) {
	record, err := lockObligationForReturn(ctx, tx, obligationRef)
	if err != nil {
		return ReturnView{}, err
	}
	if err := s.access(tx).authorizeReturnCommand(ctx, returnCommandAuth{
		viewState: record.viewState, owner: record.owner,
		taxpayerReference: record.taxpayerReference, taxType: record.taxType,
		actor: actor,
	}); err != nil {
		return ReturnView{}, err
	}
	existing, err := checkObligationReturnable(ctx, tx, record.obligation, s.clock, s.pack)
	if err != nil {
		return ReturnView{}, err
	}
	definition, err := s.definitionForObligation(record.obligation)
	if err != nil {
		return ReturnView{}, err
	}
	reference := existing
	if existing == "" {
		reference, err = insertReturnDraft(ctx, tx, actor, record.obligation, definition)
	} else {
		err = insertDraftOnExistingReturn(ctx, tx, existing, actor, definition)
	}
	if err != nil {
		return ReturnView{}, err
	}
	view := emptyReturnView(reference, record.obligation, definition.Version,
		actor.ID.String(), 1)
	view.Currency = s.pack.Currency
	return view, nil
}

func (s *ReturnService) definitionForObligation(o Obligation) (countrypack.ReturnDefinition, error) {
	definition, found := s.pack.ReturnDefinition(o.ReturnType, o.PeriodStart)
	if !found {
		return countrypack.ReturnDefinition{}, &ReturnValidationError{Issues: []api.FieldError{{
			Pointer: "/return_type",
			Reason:  reasonDefinitionNotFound,
			Detail:  "no return definition is in force for the obligation's period",
		}}}
	}
	return definition, nil
}

func lockObligationForReturn(ctx context.Context, tx pgx.Tx,
	ref string,
) (returnObligationRecord, error) {
	var record returnObligationRecord
	o := &record.obligation
	err := tx.QueryRow(ctx,
		`SELECT o.reference, o.registration_reference, o.return_type, o.period_start,
		        o.period_end, o.opens_on, o.statutory_due_date, o.effective_due_date,
		        o.extended_due_date, o.state, o.cancel_reason, o.final_period,
		        o.original_period_end, o.filed_return, o.first_filed_on, o.escalated_on,
		        o.review_flag, o.revision, COALESCE(rv.owner_principal, ''),
		        COALESCE(rv.view_state, ''), COALESCE(rv.taxpayer_reference, ''),
		        COALESCE(rv.tax_type, ''), COALESCE(rv.revision, 1)
		 FROM obligation o LEFT JOIN registration_view rv
		   ON rv.registration_reference = o.registration_reference
		 WHERE o.reference = $1
		 FOR UPDATE OF o`, ref).
		Scan(&o.Reference, &o.RegistrationReference, &o.ReturnType, &o.PeriodStart,
			&o.PeriodEnd, &o.OpensOn, &o.StatutoryDueDate, &o.EffectiveDueDate,
			&o.ExtendedDueDate, &o.State, &o.CancelReason, &o.FinalPeriod,
			&o.OriginalPeriodEnd, &o.FiledReturn, &o.FirstFiledOn, &o.EscalatedOn,
			&o.ReviewFlag, &o.Revision, &record.owner, &record.viewState,
			&record.taxpayerReference, &record.taxType, &record.viewRevision)
	if errors.Is(err, pgx.ErrNoRows) {
		return returnObligationRecord{}, domain.ErrNotFound
	}
	if err != nil {
		return returnObligationRecord{}, fmt.Errorf("lock obligation %s for return: %w", ref, err)
	}
	return record, nil
}

func checkObligationReturnable(ctx context.Context, tx pgx.Tx, o Obligation,
	c clock.Clock, pack *countrypack.Pack,
) (string, error) {
	day, err := packLocalDay(pack, c)
	if err != nil {
		return "", err
	}
	live, err := ClockObligation(o, day)
	if err != nil {
		return "", err
	}
	if err := refusedObligationState(live.State); err != nil {
		return "", err
	}
	existing, err := returnReferenceForObligation(ctx, tx, o.Reference)
	if err != nil {
		return "", err
	}
	if existing != "" && (o.State == obligationStateFiled || o.FiledReturn != "") {
		return "", returnAlreadyFiled(existing)
	}
	if existing != "" {
		reusable, err := returnAwaitingActualAfterDeemed(ctx, tx, existing)
		if err != nil {
			return "", err
		}
		if reusable {
			return existing, nil
		}
		return "", domain.NewConflict(domain.ReasonReturnAlreadyExists, pointerObligation,
			returnAlreadyExistsDetail)
	}
	if o.State == obligationStateFiled {
		return "", domain.NewConflict(domain.ReasonReturnAlreadyExists, pointerObligation,
			returnAlreadyExistsDetail)
	}
	return "", nil
}

func returnAwaitingActualAfterDeemed(ctx context.Context, tx pgx.Tx,
	returnRef string,
) (bool, error) {
	var latest int
	err := tx.QueryRow(ctx,
		`SELECT latest_version_no FROM tax_return WHERE reference = $1`, returnRef).
		Scan(&latest)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("read return %s for actual filing: %w", returnRef, err)
	}
	deemed, err := latestVersionIsDeemedOnly(ctx, tx, returnRef, latest)
	if err != nil || !deemed {
		return false, err
	}
	var draft bool
	if err := tx.QueryRow(ctx,
		`SELECT EXISTS (SELECT 1 FROM return_draft WHERE "return" = $1)`,
		returnRef).Scan(&draft); err != nil {
		return false, fmt.Errorf("check draft for return %s: %w", returnRef, err)
	}
	return !draft, nil
}

func latestVersionIsDeemedOnly(ctx context.Context, tx pgx.Tx,
	returnRef string, latest int,
) (bool, error) {
	if latest != 1 {
		return false, nil
	}
	var kind string
	err := tx.QueryRow(ctx,
		`SELECT kind FROM return_version WHERE "return" = $1 AND version_no = $2`,
		returnRef, latest).Scan(&kind)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("read latest version of return %s: %w", returnRef, err)
	}
	return kind == ReturnKindDeemed, nil
}

func returnAlreadyFiled(ref string) error {
	return domain.NewConflict(domain.ReasonReturnAlreadyFiled, pointerReturn,
		"return "+ref+" is already filed for this obligation; submit an amendment instead")
}

func refusedObligationState(state string) error {
	switch state {
	case obligationStateScheduled:
		return domain.NewConflict(domain.ReasonObligationNotOpen, pointerObligation,
			"the filing window for this obligation has not opened")
	case obligationStateCancelled:
		return domain.NewConflict(domain.ReasonObligationCancelled, pointerObligation,
			"the obligation has been cancelled")
	case obligationStateWaived:
		return domain.NewConflict(domain.ReasonObligationWaived, pointerObligation,
			"the obligation has been waived")
	default:
		return nil
	}
}

func packLocalDay(pack *countrypack.Pack, c clock.Clock) (string, error) {
	if pack == nil {
		return "", errors.New("filing return pack unavailable")
	}
	if c == nil {
		c = clock.RealClock{}
	}
	day, err := pack.LocalDay(c.Now())
	if err != nil {
		return "", fmt.Errorf("filing return local day: %w", err)
	}
	return day, nil
}

func requireReadyReturnView(viewState string) error {
	if viewState != ViewReady {
		return domain.NewConflict(domain.ReasonRegistrationViewNotReady, "/registration_reference",
			"registration view is missing or stale; repair it from the registry snapshot before continuing")
	}
	return nil
}

func ownsRegistration(actor auth.Principal, owner string) bool {
	return actor.HasRole(auth.RoleApplicant) && actor.ID != "" &&
		owner != "" && string(actor.ID) == owner
}

func returnReferenceForObligation(ctx context.Context, tx pgx.Tx, obligationRef string) (string, error) {
	var reference string
	err := tx.QueryRow(ctx,
		`SELECT reference FROM tax_return WHERE obligation = $1`, obligationRef).Scan(&reference)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("find return for obligation %s: %w", obligationRef, err)
	}
	return reference, nil
}

func insertReturnDraft(ctx context.Context, tx pgx.Tx, actor auth.Principal,
	o Obligation, def countrypack.ReturnDefinition,
) (string, error) {
	reference := returnReferencePrefix + strings.ToLower(rand.Text())
	_, err := tx.Exec(ctx,
		`INSERT INTO tax_return
		 (reference, obligation, registration_reference, return_type, revision)
		 VALUES ($1, $2, $3, $4, 1)`,
		reference, o.Reference, o.RegistrationReference, o.ReturnType)
	if err != nil {
		if isUniqueReturnViolation(err) {
			return "", domain.NewConflict(domain.ReasonReturnAlreadyExists, pointerObligation,
				returnAlreadyExistsDetail)
		}
		return "", fmt.Errorf("insert tax return for %s: %w", o.Reference, err)
	}
	if err := insertDraftOnExistingReturn(ctx, tx, reference, actor, def); err != nil {
		return "", err
	}
	return reference, nil
}

func insertDraftOnExistingReturn(ctx context.Context, tx pgx.Tx, reference string,
	actor auth.Principal, def countrypack.ReturnDefinition,
) error {
	content, err := json.Marshal(ReturnDraftContent{Fields: map[string]json.RawMessage{}})
	if err != nil {
		return fmt.Errorf("encode empty return draft: %w", err)
	}
	_, err = tx.Exec(ctx,
		`INSERT INTO return_draft
		 ("return", based_on_version, definition_version, content, revision, updated_by)
		 VALUES ($1, 0, $2, $3, 1, $4)`,
		reference, def.Version, content, actor.ID.String())
	if err != nil {
		if isUniqueReturnViolation(err) {
			return domain.NewConflict(domain.ReasonReturnAlreadyExists, pointerReturn,
				"a draft is already open for this return")
		}
		return fmt.Errorf("insert return draft for %s: %w", reference, err)
	}
	return nil
}

func isUniqueReturnViolation(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == "23505"
}

func emptyReturnView(reference string, o Obligation, definitionVersion int,
	updatedBy string, revision int,
) ReturnView {
	return ReturnView{
		Reference:             reference,
		Obligation:            o.Reference,
		RegistrationReference: o.RegistrationReference,
		ReturnType:            o.ReturnType,
		DefinitionVersion:     definitionVersion,
		State:                 ReturnStateDraft,
		Revision:              revision,
		UpdatedBy:             updatedBy,
		Fields:                map[string]json.RawMessage{},
	}
}

type returnRecord struct {
	taxReturn         Return
	draft             ReturnDraft
	owner             string
	office            string
	segment           string
	viewState         string
	taxpayerReference string
	taxType           string
}

// Get returns one return with its draft when actor may read it.
func (s *ReturnService) Get(ctx context.Context, actor auth.Principal,
	ref string,
) (ReturnView, error) {
	if err := s.requireAvailable(); err != nil {
		return ReturnView{}, err
	}
	record, err := loadReturnRead(ctx, s.store, ref)
	if err != nil {
		return ReturnView{}, err
	}
	if err := s.access(s.store).authorizeReturnRead(ctx, actor, record); err != nil {
		return ReturnView{}, err
	}
	if record.viewState == ViewBootstrapping {
		return ReturnView{}, registrationViewNotReady()
	}
	content, err := decodeReturnDraftContent(record.draft.Content)
	if err != nil {
		return ReturnView{}, err
	}
	view := viewForRecord(record, ReturnStateDraft, content.Fields, content.Schedules,
		record.draft.Revision, record.draft.UpdatedBy)
	view.Currency = s.pack.Currency
	return view, nil
}

func loadReturnRead(ctx context.Context, q ViewQueryer, ref string) (returnRecord, error) {
	if q == nil {
		return returnRecord{}, errors.New("filing return query unavailable")
	}
	var record returnRecord
	err := q.QueryRow(ctx,
		`SELECT tr.reference, tr.obligation, tr.registration_reference, tr.return_type,
		        tr.standing_version, tr.latest_version_no, tr.review_flag, tr.linked_return,
		        tr.revision, rd.based_on_version, rd.definition_version, rd.content,
		        rd.reason, rd.revision, rd.updated_by, COALESCE(rv.owner_principal, ''),
		        COALESCE(rv.office, ''), COALESCE(rv.segment, ''), COALESCE(rv.view_state, ''),
		        COALESCE(rv.taxpayer_reference, ''), COALESCE(rv.tax_type, '')
		 FROM tax_return tr
		 JOIN return_draft rd ON rd."return" = tr.reference
		 LEFT JOIN registration_view rv
		   ON rv.registration_reference = tr.registration_reference
		 WHERE tr.reference = $1`, ref).
		Scan(&record.taxReturn.Reference, &record.taxReturn.Obligation,
			&record.taxReturn.RegistrationReference, &record.taxReturn.ReturnType,
			&record.taxReturn.StandingVersion, &record.taxReturn.LatestVersionNo,
			&record.taxReturn.ReviewFlag, &record.taxReturn.LinkedReturn,
			&record.taxReturn.Revision, &record.draft.BasedOnVersion,
			&record.draft.DefinitionVersion, &record.draft.Content,
			&record.draft.Reason, &record.draft.Revision, &record.draft.UpdatedBy,
			&record.owner, &record.office, &record.segment, &record.viewState,
			&record.taxpayerReference, &record.taxType)
	if errors.Is(err, pgx.ErrNoRows) {
		return returnRecord{}, domain.ErrNotFound
	}
	if err != nil {
		return returnRecord{}, fmt.Errorf("load return %s: %w", ref, err)
	}
	return record, nil
}

func decodeReturnDraftContent(raw json.RawMessage) (ReturnDraftContent, error) {
	var content ReturnDraftContent
	if err := json.Unmarshal(raw, &content); err != nil {
		return ReturnDraftContent{}, fmt.Errorf("decode return draft content: %w", err)
	}
	if content.Fields == nil {
		content.Fields = map[string]json.RawMessage{}
	}
	return content, nil
}

func viewForRecord(record returnRecord, state string,
	fields map[string]json.RawMessage,
	schedules map[string][]map[string]json.RawMessage,
	revision int, updatedBy string,
) ReturnView {
	if fields == nil {
		fields = map[string]json.RawMessage{}
	}
	return ReturnView{
		Reason:                record.draft.Reason,
		Reference:             record.taxReturn.Reference,
		Obligation:            record.taxReturn.Obligation,
		RegistrationReference: record.taxReturn.RegistrationReference,
		ReturnType:            record.taxReturn.ReturnType,
		DefinitionVersion:     record.draft.DefinitionVersion,
		State:                 state,
		Revision:              revision,
		UpdatedBy:             updatedBy,
		Fields:                fields,
		Schedules:             schedules,
	}
}

// SaveDraft validates and saves a draft under an expected revision.
func (s *ReturnService) SaveDraft(ctx context.Context, actor auth.Principal,
	ref string, input saveDraftInput,
) (ReturnView, error) {
	if err := s.requireAvailable(); err != nil {
		return ReturnView{}, err
	}
	var view ReturnView
	err := s.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		view, err = s.saveDraftInTx(ctx, tx, actor, ref, input)
		return err
	})
	if err != nil {
		return ReturnView{}, err
	}
	return view, nil
}

func (s *ReturnService) saveDraftInTx(ctx context.Context, tx pgx.Tx, actor auth.Principal,
	ref string, input saveDraftInput,
) (ReturnView, error) {
	record, err := lockReturnForUpdate(ctx, tx, ref)
	if err != nil {
		return ReturnView{}, err
	}
	if err := s.access(tx).authorizeReturnCommand(ctx, returnCommandAuth{
		viewState: record.viewState, owner: record.owner,
		taxpayerReference: record.taxpayerReference, taxType: record.taxType,
		actor: actor,
	}); err != nil {
		return ReturnView{}, err
	}
	record.draft.Return = record.taxReturn.Reference
	if input.revisionIssue != nil {
		return ReturnView{}, &ReturnValidationError{Issues: input.preFieldIssues()}
	}
	if input.revision != record.draft.Revision {
		return ReturnView{}, domain.NewConflict(domain.ReasonStaleRevision, pointerRevision,
			staleDraftRevisionDetail)
	}
	definition, err := pinnedReturnDefinition(s.pack, record)
	if err != nil {
		return ReturnView{}, err
	}
	normalized, issues := draftShapeIssues(definition, s.pack, input)
	if len(issues) > 0 {
		return ReturnView{}, &ReturnValidationError{Issues: issues}
	}
	nextRevision := record.draft.Revision + 1
	if err := updateReturnDraft(ctx, tx, ref, actor, normalized,
		record.draft.Revision, nextRevision); err != nil {
		return ReturnView{}, err
	}
	view := viewForRecord(record, ReturnStateDraft, normalized.Fields, normalized.Schedules,
		nextRevision, actor.ID.String())
	view.Currency = s.pack.Currency
	return view, nil
}

func pinnedReturnDefinition(pack *countrypack.Pack,
	record returnRecord,
) (countrypack.ReturnDefinition, error) {
	definition, found := returnDefinitionVersion(pack,
		record.taxReturn.ReturnType, record.draft.DefinitionVersion)
	if !found {
		return countrypack.ReturnDefinition{}, fmt.Errorf("return %s pins missing %s definition version %d",
			record.taxReturn.Reference, record.taxReturn.ReturnType, record.draft.DefinitionVersion)
	}
	return definition, nil
}

func draftShapeIssues(definition countrypack.ReturnDefinition, pack *countrypack.Pack,
	input saveDraftInput,
) (ReturnDraftContent, []api.FieldError) {
	issues := input.preFieldIssues()
	normalized := ReturnDraftContent{Fields: map[string]json.RawMessage{}}
	if input.fields == nil {
		return normalized, issues
	}
	fields, fieldIssues := validateReturnFields(definition, pack, input.fields)
	issues = append(issues, fieldIssues...)
	schedules, scheduleIssues := validateDraftSchedules(definition, pack, input.schedules)
	issues = append(issues, scheduleIssues...)
	normalized.Fields = fields
	normalized.Schedules = schedules
	return normalized, issues
}

func lockReturnForUpdate(ctx context.Context, tx pgx.Tx, ref string) (returnRecord, error) {
	var record returnRecord
	err := tx.QueryRow(ctx,
		`SELECT tr.reference, tr.obligation, tr.registration_reference, tr.return_type,
		        tr.standing_version, tr.latest_version_no, tr.review_flag, tr.linked_return,
		        tr.revision, rd.based_on_version, rd.definition_version, rd.content,
		        rd.reason, rd.revision, rd.updated_by, COALESCE(rv.owner_principal, ''),
		        COALESCE(rv.office, ''), COALESCE(rv.segment, ''), COALESCE(rv.view_state, ''),
		        COALESCE(rv.taxpayer_reference, ''), COALESCE(rv.tax_type, '')
		 FROM tax_return tr
		 JOIN return_draft rd ON rd."return" = tr.reference
		 LEFT JOIN registration_view rv
		   ON rv.registration_reference = tr.registration_reference
		 WHERE tr.reference = $1
		 FOR UPDATE OF tr, rd`, ref).
		Scan(&record.taxReturn.Reference, &record.taxReturn.Obligation,
			&record.taxReturn.RegistrationReference, &record.taxReturn.ReturnType,
			&record.taxReturn.StandingVersion, &record.taxReturn.LatestVersionNo,
			&record.taxReturn.ReviewFlag, &record.taxReturn.LinkedReturn,
			&record.taxReturn.Revision, &record.draft.BasedOnVersion,
			&record.draft.DefinitionVersion, &record.draft.Content,
			&record.draft.Reason, &record.draft.Revision, &record.draft.UpdatedBy,
			&record.owner, &record.office, &record.segment, &record.viewState,
			&record.taxpayerReference, &record.taxType)
	if errors.Is(err, pgx.ErrNoRows) {
		return returnRecord{}, domain.ErrNotFound
	}
	if err != nil {
		return returnRecord{}, fmt.Errorf("lock return %s: %w", ref, err)
	}
	return record, nil
}

func returnDefinitionVersion(pack *countrypack.Pack, returnType string,
	version int,
) (countrypack.ReturnDefinition, bool) {
	for _, def := range pack.ReturnDefinitions() {
		if def.ReturnType == returnType && def.Version == version {
			return def, true
		}
	}
	return countrypack.ReturnDefinition{}, false
}

func updateReturnDraft(ctx context.Context, tx pgx.Tx, ref string,
	actor auth.Principal, draftContent ReturnDraftContent,
	expectedRevision, nextRevision int,
) error {
	content, err := json.Marshal(ReturnDraftContent{
		Fields: draftContent.Fields, Schedules: draftContent.Schedules,
	})
	if err != nil {
		return fmt.Errorf("encode return draft %s: %w", ref, err)
	}
	tag, err := tx.Exec(ctx,
		`UPDATE return_draft
		 SET content = $2, revision = $3, updated_by = $4
		 WHERE "return" = $1 AND revision = $5`,
		ref, content, nextRevision, actor.ID.String(), expectedRevision)
	if err != nil {
		return fmt.Errorf("update return draft %s: %w", ref, err)
	}
	if tag.RowsAffected() != 1 {
		return domain.NewConflict(domain.ReasonStaleRevision, pointerRevision,
			staleDraftRevisionDetail)
	}
	tag, err = tx.Exec(ctx,
		`UPDATE tax_return SET revision = revision + 1 WHERE reference = $1`, ref)
	if err != nil {
		return fmt.Errorf("update return revision %s: %w", ref, err)
	}
	if tag.RowsAffected() != 1 {
		return domain.NewConflict(domain.ReasonStaleRevision, pointerRevision,
			staleDraftRevisionDetail)
	}
	return nil
}

// DeleteDraft discards a return's draft. A return with no versions has no
// remaining document, so it is removed and the obligation may open another.
func (s *ReturnService) DeleteDraft(ctx context.Context, actor auth.Principal,
	ref string,
) (ReturnView, error) {
	if err := s.requireAvailable(); err != nil {
		return ReturnView{}, err
	}
	var view ReturnView
	err := s.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		view, err = s.deleteDraftInTx(ctx, tx, actor, ref)
		return err
	})
	if err != nil {
		return ReturnView{}, err
	}
	return view, nil
}

func (s *ReturnService) deleteDraftInTx(ctx context.Context, tx pgx.Tx,
	actor auth.Principal, ref string,
) (ReturnView, error) {
	record, err := lockReturnForUpdate(ctx, tx, ref)
	if err != nil {
		return ReturnView{}, err
	}
	if err := s.access(tx).authorizeReturnCommand(ctx, returnCommandAuth{
		viewState: record.viewState, owner: record.owner,
		taxpayerReference: record.taxpayerReference, taxType: record.taxType,
		actor: actor,
	}); err != nil {
		return ReturnView{}, err
	}
	if err := rejectActiveUpload(ctx, tx, ref); err != nil {
		return ReturnView{}, err
	}
	view := viewForRecord(record, ReturnStateWithdrawn,
		map[string]json.RawMessage{}, nil, record.draft.Revision, actor.ID.String())
	view.Currency = s.pack.Currency
	if err := discardReturnDraft(ctx, tx, ref, record.taxReturn.LatestVersionNo); err != nil {
		return ReturnView{}, err
	}
	return view, nil
}

func discardReturnDraft(ctx context.Context, tx pgx.Tx, ref string, latestVersion int) error {
	if latestVersion == 0 {
		if _, err := tx.Exec(ctx, `DELETE FROM tax_return WHERE reference = $1`, ref); err != nil {
			return fmt.Errorf("discard draft return %s: %w", ref, err)
		}
		return nil
	}
	if _, err := tx.Exec(ctx, `DELETE FROM return_draft WHERE "return" = $1`, ref); err != nil {
		return fmt.Errorf("discard draft of return %s: %w", ref, err)
	}
	if _, err := tx.Exec(ctx,
		`UPDATE tax_return SET revision = revision + 1 WHERE reference = $1`, ref); err != nil {
		return fmt.Errorf("bump return revision after discarding draft %s: %w", ref, err)
	}
	return nil
}
