package party

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/audit"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/duplicate"
	"github.com/mtjikuzu/civiclevy/internal/external"
	"github.com/mtjikuzu/civiclevy/internal/protected"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

// CompulsoryRegistration carries the statutory source, evidence and start
// date of an officer-initiated compulsory registration request.
type CompulsoryRegistration struct {
	Source            string `json:"source"`
	EvidenceReference string `json:"evidence_reference"`
	StatutoryStart    string `json:"statutory_start"`
}

const draftReferencePrefix = "draft-"

// Draft is a stored party application draft with its current snapshot.
type Draft struct {
	Evidence           []Attachment              `json:"evidence,omitempty"`
	segment            string                    `json:"-"`
	FieldPermissions   *FieldPermissions         `json:"field_permissions,omitempty"`
	CompanyCheck       *CompanyCheck             `json:"company_check,omitempty"`
	CaptureDueDate     string                    `json:"capture_due_date"`
	Guidance           *Guidance                 `json:"guidance,omitempty"`
	SubmittedAt        *time.Time                `json:"-"`
	Warnings           []FieldIssue              `json:"warnings,omitempty"`
	Schema             OpeningSchema             `json:"schema"`
	Reference          string                    `json:"reference"`
	Kind               string                    `json:"kind"`
	Purpose            string                    `json:"purpose"`
	State              string                    `json:"state"`
	Revision           int                       `json:"revision"`
	Owner              string                    `json:"owner,omitempty"`
	SubjectParty       string                    `json:"subject_party,omitempty"`
	PriorPartyRevision int                       `json:"prior_party_revision,omitempty"`
	Source             string                    `json:"source"`
	Maker              string                    `json:"maker"`
	Office             string                    `json:"office"`
	PackVersion        string                    `json:"pack_version"`
	Profile            Profile                   `json:"profile"`
	Selections         []countrypack.TaxChoice   `json:"selections"`
	Eligibility        []countrypack.TaxDecision `json:"eligibility,omitempty"`
	Compulsory         *CompulsoryRegistration   `json:"compulsory,omitempty"`
	CreatedAt          time.Time                 `json:"created_at"`
	UpdatedAt          time.Time                 `json:"updated_at"`
	History            []audit.HistoryEntry      `json:"history,omitempty"`
}

// CompletenessResult names missing and invalid fields for a draft.
type CompletenessResult struct {
	Warnings       []FieldIssue `json:"warnings,omitempty"`
	Reference      string       `json:"reference"`
	Revision       int          `json:"revision"`
	Complete       bool         `json:"complete"`
	Missing        []FieldIssue `json:"missing"`
	Invalid        []FieldIssue `json:"invalid"`
	IdentityIssued bool         `json:"identity_issued"`
}

type createRequest struct {
	WalkIn             WalkInBank              `json:"walk_in"`
	EIDAssertion       *string                 `json:"eid_assertion"`
	RefreshGLEIF       bool                    `json:"refresh_gleif"`
	Kind               *string                 `json:"kind"`
	Purpose            *string                 `json:"purpose"`
	SubjectParty       *string                 `json:"subject_party"`
	Party              *string                 `json:"party"`
	PartyRef           *string                 `json:"party_ref"`
	Owner              *string                 `json:"owner"`
	PriorPartyRevision *int                    `json:"prior_party_revision"`
	Profile            *profileInput           `json:"profile"`
	Selections         []countrypack.TaxChoice `json:"selections"`
	Compulsory         *CompulsoryRegistration `json:"compulsory"`
}

type reviseRequest struct {
	AssistedEdit *assistedEdit            `json:"assisted_edit"`
	RefreshGLEIF bool                     `json:"refresh_gleif"`
	Revision     *int                     `json:"revision"`
	Profile      *profileInput            `json:"profile"`
	Selections   *[]countrypack.TaxChoice `json:"selections"`
}

// Service orchestrates party draft use cases inside store transactions.
type Service struct {
	fieldKeys       map[string][]byte
	scan            func(context.Context, []byte) (string, error)
	sms             external.LocalSMS
	companyRegistry fs.FS
	eid             external.LocalEID
	directory       external.LocalGLEIF
	ownershipKey    protected.Key
	store           *store.Store
	pack            *countrypack.Pack
	audit           *audit.Writer
	clock           clock.Clock
	duplicate       *duplicate.Service
}

// NewService builds a party service.
func NewService(st *store.Store, pack *countrypack.Pack, writer *audit.Writer, c clock.Clock) *Service {
	return &Service{scan: external.ScanEvidence, ownershipKey: protected.ProfileKey(nil), store: st, pack: pack, audit: writer, clock: c,
		duplicate: duplicate.NewService(st, pack, writer, c)}
}

// SetDirectory configures the optional local directory before serving requests.
func (s *Service) SetDirectory(directory external.LocalGLEIF) {
	s.directory = directory
}

func (s *Service) refreshEntity(ctx context.Context, tx pgx.Tx, d Draft, requested bool) error {
	if !requested || d.Profile.LEI == nil {
		return nil
	}
	metadata, ok := s.directory.Lookup(*d.Profile.LEI)
	if !ok {
		return nil
	}
	return insertEntitySnapshot(ctx, tx, d, metadata)
}

func choiceValue(value *string, pointer string, allowed []string, out *issueList) string {
	if value == nil {
		out.add(pointer, "missing", "value is required")
		return ""
	}
	if !checkText(value, pointer, 40, true, out) {
		return ""
	}
	if !containsString(allowed, *value) {
		out.add(pointer, "unknown_code", "must be one of the supported values")
		return ""
	}
	return *value
}

func (s *Service) createAuthority(actor auth.Principal) (source, owner string, err error) {
	if actor.ID == "" {
		return "", "", domain.ErrForbidden
	}
	if actor.HasRole(auth.RoleApplicant) {
		return sourceSelfService, string(actor.ID), nil
	}
	if actor.HasRole(auth.RoleMaker) {
		if !s.officeMatches(actor, string(actor.Office)) {
			return "", "", domain.ErrForbidden
		}
		return sourceAssisted, "", nil
	}
	return "", "", domain.ErrForbidden
}

func (s *Service) assignmentMatches(actor auth.Principal, office, segment string) bool {
	return s.officeMatches(actor, office) && s.pack.CoversAssignment(office, segment, actor.Districts, actor.Segments)
}

func (s *Service) officeMatches(actor auth.Principal, office string) bool {
	return actor.Office != "" &&
		string(actor.Office) == office &&
		actor.OfficeScoped(actor.Office) &&
		hasOffice(s.pack, string(actor.Office))
}

func refusalOffice(actor auth.Principal) string {
	if actor.Office != "" {
		return string(actor.Office)
	}
	return "unassigned"
}

func refusalReason(err error) string {
	var validation *ValidationError
	if errors.As(err, &validation) {
		return "validation_failed"
	}
	switch {
	case errors.Is(err, domain.ErrForbidden):
		return "forbidden"
	case errors.Is(err, domain.ErrNotFound):
		return "not_found"
	case errors.As(err, new(*openApplicationError)):
		return "application_already_open"
	case errors.As(err, new(*rateLimitError)):
		return "application_create_limit"
	case errors.Is(err, domain.ErrConflict):
		return "stale_revision"
	default:
		return "refused"
	}
}

func isRefusal(err error) bool {
	var validation *ValidationError
	if errors.As(err, &validation) {
		return true
	}
	return errors.As(err, new(*rateLimitError)) || errors.Is(err, domain.ErrForbidden) || errors.Is(err, domain.ErrNotFound) ||
		errors.Is(err, domain.ErrConflict) || errors.Is(err, domain.ErrInvalid)
}

const (
	targetKindNewDraft = "new-party-draft"
	targetKindDraft    = "party-draft"
	draftSuccess       = "success"
	purposePartyDraft  = "party_draft"
)

func channelForActor(actor auth.Principal) string {
	switch {
	case actor.ID == "":
		return audit.ChannelNone
	case actor.HasAnyRole(auth.RoleMaker, auth.RoleChecker, auth.RoleAuditor):
		return audit.ChannelStaff
	case actor.HasRole(auth.RoleApplicant):
		return audit.ChannelSelfService
	default:
		return audit.ChannelSelfService
	}
}

type readAuditRecord struct {
	office     string
	requestID  string
	targetKind string
	target     string
	reason     string
}

func (s *Service) recordRead(ctx context.Context, tx pgx.Tx, actor auth.Principal, rec readAuditRecord) error {
	return s.audit.RecordRead(ctx, tx, audit.Event{
		Actor:       actor.ID,
		Office:      rec.office,
		Channel:     channelForActor(actor),
		Purpose:     audit.PurposeReadDetail,
		Correlation: rec.requestID,
		Target:      rec.target,
		TargetKind:  rec.targetKind,
		Reason:      rec.reason,
	})
}

func (s *Service) recordReadDenied(ctx context.Context, tx pgx.Tx, actor auth.Principal, office, requestID, reason string) error {
	return s.audit.RecordReadDenied(ctx, tx, audit.Event{
		Actor:       actor.ID,
		Office:      office,
		Channel:     channelForActor(actor),
		Purpose:     audit.PurposeReadDetail,
		Correlation: requestID,
		Target:      targetKindDraft,
		TargetKind:  targetKindDraft,
		Reason:      reason,
	})
}

func (s *Service) recordActionFailed(ctx context.Context, tx pgx.Tx, actor auth.Principal, office, requestID, target, reason string) error {
	targetKind := target
	if strings.HasPrefix(target, draftReferencePrefix) {
		targetKind = targetKindDraft
	}
	return s.audit.RecordActionFailed(ctx, tx, audit.Event{
		Actor:       actor.ID,
		Office:      office,
		Channel:     channelForActor(actor),
		Purpose:     purposePartyDraft,
		Correlation: requestID,
		Target:      target,
		TargetKind:  targetKind,
		Reason:      reason,
	})
}

func (s *Service) recordRefusal(ctx context.Context, actor auth.Principal, requestID, target, reason string) error {
	return s.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		return s.recordActionFailed(ctx, tx, actor, refusalOffice(actor), requestID, target, reason)
	})
}

const purposePointer = "/purpose"

func validateDraftChannel(purpose, source string, issues *issueList) {
	if source == sourceSelfService {
		return
	}
	switch purpose {
	case PurposeProgramme:
		issues.add(purposePointer, "not_allowed", "programme evidence requires the taxpayer owner")
	case PurposeDigitalVAT:
		issues.add(purposePointer, "not_allowed", "digital VAT requires online self-service")
	}
}

func newDraftReference() string { return draftReferencePrefix + strings.ToLower(rand.Text()) }

func (s *Service) newDraft(actor auth.Principal, req createRequest, now time.Time) (Draft, error) {
	return s.newDraftWithReference(actor, req, now, newDraftReference())
}

func (s *Service) newDraftWithReference(actor auth.Principal, req createRequest, now time.Time, ref string) (Draft, error) {
	source, owner, err := s.createAuthority(actor)
	if err != nil {
		return Draft{}, err
	}
	today := now.Format(time.DateOnly)
	issues := issueList{}
	kind := choiceValue(req.Kind, "/kind", []string{kindIndividual, kindOrganisation}, &issues)
	purpose := choiceValue(req.Purpose, purposePointer, []string{purposeFull, purposeLight, PurposeProfileAmendment, PurposeDigitalVAT, PurposeProgramme}, &issues)
	profile := Profile{}
	if req.Profile == nil {
		issues.add("/profile", "missing", "profile is required")
	} else {
		profile = req.Profile.toProfile(s.pack, &issues)
		if req.EIDAssertion != nil {
			s.bindEID(&profile, *req.EIDAssertion, owner, kind, purpose, &issues)
		}
		validateProfile(kind, purpose, &profile, s.pack, today, &issues)
		validateDraftChannel(purpose, source, &issues)
	}
	if purpose == PurposeProfileAmendment && req.Owner != nil {
		issues.add("/owner", "not_allowed", "ownership transfer is not allowed")
	}
	if req.PriorPartyRevision != nil && *req.PriorPartyRevision < 1 {
		issues.add("/prior_party_revision", "invalid", "prior party revision must be a positive integer")
	}
	compulsory, compulsoryIssues := ParseCompulsoryRequest(req.Compulsory, source == sourceAssisted, s.pack, today)
	issues = append(issues, compulsoryIssues...)
	if compulsory != nil && purpose != purposeFull {
		issues.add("/compulsory", "not_allowed", "compulsory registration is only allowed on full registration")
	}
	selections, eligibility, selectionIssues := s.validateRequestSelectionsFor(source, purpose, profile, req.Selections, compulsory, today)
	issues = append(issues, selectionIssues...)
	if len(issues) > 0 {
		return Draft{}, &ValidationError{Issues: []FieldIssue(issues)}
	}
	return Draft{
		Reference: ref,
		Kind:      kind, Purpose: purpose, State: string(StateDraft), Revision: 1,
		Owner: owner, Source: source, Maker: string(actor.ID),
		Office:      draftOffice(s.pack, profile, kind, source, string(actor.Office)),
		PackVersion: s.pack.Edition, Profile: profile, Selections: selections, Eligibility: eligibility,
		Compulsory: compulsory,
		CreatedAt:  now, UpdatedAt: now,
	}, nil
}

func (s *Service) validateRequestSelectionsFor(source, purpose string, profile Profile, choices []countrypack.TaxChoice,
	compulsory *CompulsoryRegistration, today string) ([]countrypack.TaxChoice, []countrypack.TaxDecision, []FieldIssue) {
	if len(choices) == 0 {
		if compulsory != nil {
			return nil, nil, []FieldIssue{{
				Pointer: pointerSelections, Reason: "missing", Detail: "at least one tax type selection is required for a compulsory request",
			}}
		}
		return []countrypack.TaxChoice{}, []countrypack.TaxDecision{}, []FieldIssue{}
	}
	if !AllowsSelections(purpose, choices) {
		return nil, nil, []FieldIssue{{
			Pointer: pointerSelections, Reason: "not_allowed", Detail: SelectionPurposeDetail,
		}}
	}
	if compulsory != nil {
		return ValidateCompulsoryTaxChoices(profile, choices, s.pack, compulsory.StatutoryStart, today)
	}
	return ValidateTaxChoices(profile, choices, s.pack, today, purpose != PurposeProfileAmendment, countrypack.WithEvidenceChannel(source))
}

// Create saves a new draft at revision one. A profile amendment draft also
// captures its target party and the approved profile revision it is based on.
func (s *Service) Create(ctx context.Context, actor auth.Principal, requestID string, req createRequest) (Draft, error) {
	now := s.clock.Now().UTC()
	draft, err := s.newDraft(actor, req, now)
	if err != nil {
		if auditErr := s.recordRefusal(ctx, actor, requestID, targetKindNewDraft, refusalReason(err)); auditErr != nil {
			return Draft{}, auditErr
		}
		return Draft{}, err
	}
	return s.createDraft(ctx, actor, requestID, req, draft, now)
}

func (s *Service) createDraft(ctx context.Context, actor auth.Principal, requestID string, req createRequest, draft Draft, now time.Time) (Draft, error) {
	var outcomeErr error
	err := s.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		if draft.Purpose == PurposeProfileAmendment {
			outcomeErr = s.prepareAmendmentDraft(ctx, tx, actor, draft.Source, req, &draft, now)
		} else if draft.Purpose == purposeFull && draft.Source == sourceSelfService {
			outcomeErr = s.checkFullCreate(ctx, tx, draft)
		}
		if outcomeErr == nil {
			outcomeErr = s.saveDraft(ctx, tx, actor, requestID, &draft)
		}
		if outcomeErr != nil {
			if !isRefusal(outcomeErr) {
				return outcomeErr
			}
			return s.recordActionFailed(ctx, tx, actor, refusalOffice(actor), requestID,
				targetKindNewDraft, refusalReason(outcomeErr))
		}
		if err := saveBankCapture(ctx, tx, draft, req.WalkIn); err != nil {
			return err
		}
		return s.refreshDraft(ctx, tx, &draft, actor.ID, req.RefreshGLEIF)
	})
	if err != nil {
		return Draft{}, err
	}
	if outcomeErr != nil {
		return Draft{}, outcomeErr
	}
	s.describeDraft(&draft, now.Format(time.DateOnly))
	draft.maskStaffRead(string(actor.ID))
	return draft, nil
}

// ImportedPartialInput carries the actor, serving office and partial profile
// for an imported record draft.
type ImportedPartialInput struct {
	Actor     auth.Principal
	RequestID string
	Kind      string
	Office    string
	Profile   Profile
	Now       time.Time
}

// CreateImportedPartialTx stages a partial imported record as a normal party
// draft inside the caller's transaction, reusing the draft store, reference
// identity and contribution history without applying full-profile validation.
func (s *Service) CreateImportedPartialTx(ctx context.Context, tx pgx.Tx, input ImportedPartialInput) (Draft, error) {
	draft := Draft{
		Reference: newDraftReference(),
		Kind:      input.Kind, Purpose: purposeFull, State: string(StateDraft), Revision: 1,
		Source: sourceAssisted, Maker: string(input.Actor.ID), Office: input.Office,
		PackVersion: s.pack.Edition, Profile: input.Profile, Selections: []countrypack.TaxChoice{},
		CreatedAt: input.Now, UpdatedAt: input.Now,
	}
	if err := s.saveDraft(ctx, tx, input.Actor, input.RequestID, &draft); err != nil {
		return Draft{}, err
	}
	return draft, nil
}

// LoadDraftTx loads one stored draft inside a caller transaction, optionally
// locking the application row for update.
func (s *Service) LoadDraftTx(ctx context.Context, tx pgx.Tx, reference string, forUpdate bool) (Draft, bool, error) {
	return loadDraft(ctx, tx, reference, forUpdate)
}

// LightDraftInput uses the same strict profile decoding as the draft endpoint.
type LightDraftInput struct {
	Kind    *string       `json:"kind"`
	Profile *profileInput `json:"profile"`
}

// PurposeConversion binds full evidence to the verified holder of a pass.
const PurposeConversion = "conversion"

// ConversionInput uses the full draft fields without accepting a client-supplied owner or party.
type ConversionInput struct {
	LightDraftInput
	Selections []countrypack.TaxChoice `json:"selections"`
}

// CreateConversionTx stages the full profile against the pass party's current revision.
func (s *Service) CreateConversionTx(ctx context.Context, tx pgx.Tx, actor auth.Principal, requestID, partyRef string, input ConversionInput, now time.Time) (Draft, error) {
	purpose := purposeFull
	draft, err := s.newDraft(actor, createRequest{Kind: input.Kind, Purpose: &purpose, Profile: input.Profile, Selections: input.Selections}, now)
	if err != nil {
		return Draft{}, err
	}
	target, found, err := loadAmendmentTargetByReference(ctx, tx, partyRef)
	if err != nil {
		return Draft{}, err
	}
	if !found || draft.Owner == "" || target.Owner != draft.Owner {
		return Draft{}, domain.ErrNotFound
	}
	if draft.Kind != target.Kind {
		return Draft{}, domain.NewConflict(domain.ReasonDraftKindMismatch, "/kind", "conversion draft kind must match the pass holder")
	}
	draft.Purpose = PurposeConversion
	draft.SubjectParty = target.Reference
	draft.PriorPartyRevision = target.Revision
	draft.Office = target.Office
	err = s.saveDraft(ctx, tx, actor, requestID, &draft)
	return draft, err
}

// CreateLightTx stages a light draft within the caller's submission transaction.
func (s *Service) CreateLightTx(ctx context.Context, tx pgx.Tx, actor auth.Principal, requestID string, input LightDraftInput, now time.Time) (Draft, error) {
	purpose := purposeLight
	draft, err := s.newDraft(actor, createRequest{Kind: input.Kind, Purpose: &purpose, Profile: input.Profile}, now)
	if err != nil {
		return Draft{}, err
	}
	err = s.saveDraft(ctx, tx, actor, requestID, &draft)
	return draft, err
}

func (s *Service) saveDraft(ctx context.Context, tx pgx.Tx, actor auth.Principal, requestID string, draft *Draft) error {
	if err := CheckSpouseLink(ctx, tx, draft.Profile, draft.SubjectParty); err != nil {
		return err
	}
	if err := draft.Profile.ProtectOwnership(s.ownershipKey, draft.Profile.OwnershipCipher); err != nil {
		return err
	}
	draft.CaptureDueDate = CaptureDueDate("", draft.CreatedAt, s.pack)
	if err := insertDraft(ctx, tx, *draft); err != nil {
		return err
	}
	if err := addContributor(ctx, tx, draft.Reference, string(actor.ID)); err != nil {
		return err
	}
	if err := insertVersion(ctx, tx, draft.Reference, draft.Revision, draft.Profile, draft.CreatedAt); err != nil {
		return err
	}
	return s.audit.WriteHistory(ctx, tx, audit.HistoryRecord{
		Target:               draft.Reference,
		TargetRevision:       draft.Revision,
		Action:               "draft_created",
		Actor:                actor.ID,
		Office:               draft.Office,
		Outcome:              draftSuccess,
		PreviousState:        "",
		NextState:            draft.State,
		ChangedFields:        []string{"kind", "purpose", "profile"},
		Purpose:              purposePartyDraft,
		Channel:              draft.Source,
		CorrelationReference: requestID,
	})
}

func (s *Service) prepareAmendmentDraft(ctx context.Context, tx pgx.Tx, actor auth.Principal, source string, req createRequest, draft *Draft, now time.Time) error {
	target, err := s.resolveAmendmentTarget(ctx, tx, actor, source, req)
	if err != nil {
		return err
	}
	return s.prepareTargetDraft(ctx, tx, target, req, draft, now, false)
}

// DelegatedAmendment only accepts a proposed profile and its base revision.
type DelegatedAmendment struct {
	Profile            *profileInput `json:"profile"`
	PriorPartyRevision int           `json:"prior_party_revision"`
}

// CreateDelegatedAmendmentTx stages an already authorized proposal in the
// caller's transaction. Keep ownership with the client and record the agent
// as maker and contributor, so it grants no future access to the agent.
func (s *Service) CreateDelegatedAmendmentTx(ctx context.Context, tx pgx.Tx, actor auth.Principal, requestID, partyRef string, in DelegatedAmendment, now time.Time) (Draft, error) {
	if in.Profile != nil && in.Profile.BankReference != nil {
		return Draft{}, domain.ErrForbidden
	}
	target, found, err := loadAmendmentTargetByReference(ctx, tx, partyRef)
	if err != nil {
		return Draft{}, err
	}
	if !found {
		return Draft{}, domain.ErrForbidden
	}
	purpose := PurposeProfileAmendment
	req := createRequest{Kind: &target.Kind, Purpose: &purpose, Profile: in.Profile, PriorPartyRevision: &in.PriorPartyRevision}
	draft, err := s.newDraft(actor, req, now)
	if err != nil {
		return Draft{}, err
	}
	draft.Owner = target.Owner
	if err := s.prepareTargetDraft(ctx, tx, target, req, &draft, now, true); err != nil {
		return Draft{}, err
	}
	err = s.saveDraft(ctx, tx, actor, requestID, &draft)
	return draft, err
}

func (s *Service) prepareTargetDraft(ctx context.Context, tx pgx.Tx, target amendmentTarget, req createRequest, draft *Draft, now time.Time, preserveBank bool) error {
	if target.Kind != draft.Kind {
		return &ValidationError{Issues: []FieldIssue{{
			Pointer: "/kind", Reason: "not_allowed", Detail: "party kind changes require closure and fresh registration",
		}}}
	}
	if err := checkAmendmentTaxpayerActive(ctx, tx, target.Reference); err != nil {
		return err
	}
	if req.PriorPartyRevision != nil && *req.PriorPartyRevision != target.Revision {
		return domain.NewConflict(domain.ReasonStaleRevision, "/prior_party_revision", "prior party revision does not match the current profile revision")
	}
	base, found, err := loadAmendmentProfile(ctx, tx, target.Reference, target.Revision)
	if err != nil {
		return err
	}
	if !found {
		return fmt.Errorf("party profile missing for %s revision %d", target.Reference, target.Revision)
	}
	if preserveBank {
		draft.Profile.BankReference = base.BankReference
	}
	if err := CheckAmendmentHistory(ctx, tx, target.Reference, base, draft.Profile); err != nil {
		return err
	}
	draft.Profile.OwnershipCipher = base.OwnershipCipher
	if issues := s.amendmentIssues(base, draft.Profile); len(issues) > 0 {
		return &ValidationError{Issues: issues}
	}
	if err := s.recheckAmendmentSelections(ctx, tx, target.Reference, draft.Profile, now); err != nil {
		return err
	}
	draft.Office = target.Office
	draft.SubjectParty = target.Reference
	draft.PriorPartyRevision = target.Revision
	draft.UpdatedAt = now
	return draft.checkWalkInBank(ctx, tx, s.pack, req.WalkIn, BankChanged(base, draft.Profile), now)
}

// Get reads a draft and its history, recording the protected read.
func (s *Service) Get(ctx context.Context, actor auth.Principal, requestID, reference string) (Draft, error) {
	var out Draft
	var outcomeErr error
	err := s.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		d, refused, txErr := s.loadReadableDraft(ctx, tx, actor, requestID, reference, "party_draft_read")
		if txErr != nil {
			return txErr
		}
		if refused != nil {
			outcomeErr = refused.cause
			return nil
		}
		if err := s.hydrateDraft(ctx, tx, actor, &d); err != nil {
			return err
		}
		d.Eligibility = s.draftEligibility(d)
		out = d
		return nil
	})
	if err != nil {
		return Draft{}, err
	}
	if outcomeErr != nil {
		return Draft{}, outcomeErr
	}
	out.Guidance = OwnerGuidance(out.State, out.Owner, string(actor.ID))
	s.describeDraft(&out, s.clock.Now().UTC().Format(time.DateOnly))
	out.maskStaffRead(string(actor.ID))
	return out, nil
}

// loadReadableDraft loads a draft, checks read authorization, and records the
// read or its refusal. A non-nil refused error is an outcome error reported
// after the transaction commits.
func (s *Service) loadReadableDraft(ctx context.Context, tx pgx.Tx, actor auth.Principal,
	requestID, reference, readReason string,
) (Draft, *partyOutcome, error) {
	d, found, err := loadDraft(ctx, tx, reference, false)
	if err != nil {
		return Draft{}, nil, err
	}
	if !found {
		if auditErr := s.recordReadDenied(ctx, tx, actor, refusalOffice(actor), requestID,
			"not_found"); auditErr != nil {
			return Draft{}, nil, auditErr
		}
		return Draft{}, &partyOutcome{cause: domain.ErrNotFound}, nil
	}
	if authErr := s.authorizeRead(actor, d); authErr != nil {
		if auditErr := s.recordReadDenied(ctx, tx, actor, d.Office, requestID,
			refusalReason(authErr)); auditErr != nil {
			return Draft{}, nil, auditErr
		}
		return Draft{}, &partyOutcome{cause: authErr}, nil
	}
	if err := s.recordRead(ctx, tx, actor, readAuditRecord{
		office: d.Office, requestID: requestID, targetKind: targetKindDraft, target: d.Reference, reason: readReason,
	}); err != nil {
		return Draft{}, nil, err
	}
	return d, nil, nil
}

// partyOutcome carries a refusal cause from inside a transaction to the caller,
// which returns it after the transaction commits.
type partyOutcome struct {
	cause error
}

func (s *Service) draftEligibility(d Draft) []countrypack.TaxDecision {
	if len(d.Selections) == 0 {
		return []countrypack.TaxDecision{}
	}
	return EvaluateTaxChoices(d.Profile, d.Selections, s.pack, s.clock.Now().UTC().Format(time.DateOnly), d.Purpose != PurposeProfileAmendment, countrypack.WithEvidenceChannel(d.Source))
}

func (s *Service) authorizeRead(actor auth.Principal, d Draft) error {
	if d.Owner != "" && actor.ID == domain.PrincipalID(d.Owner) {
		return nil
	}
	if actor.HasAnyRole(auth.RoleMaker, auth.RoleChecker, auth.RoleAuditor) {
		if s.assignmentMatches(actor, d.Office, d.segment) {
			return nil
		}
		return domain.ErrNotFound
	}
	if actor.HasRole(auth.RoleApplicant) {
		return domain.ErrNotFound
	}
	return domain.ErrForbidden
}

func (s *Service) authorizeWrite(actor auth.Principal, d Draft) error {
	if (d.Purpose == PurposeConversion || d.Purpose == PurposeDigitalVAT || d.Purpose == PurposeProgramme) && d.Owner != string(actor.ID) {
		return domain.ErrNotFound
	}
	if d.State == string(StateProgramme) {
		return domain.NewConflict(domain.ReasonDraftStateNotEditable, "/state", "programme application drafts are not editable")
	}
	if d.Owner != "" && actor.ID == domain.PrincipalID(d.Owner) {
		return nil
	}
	if actor.HasRole(auth.RoleMaker) {
		if s.assignmentMatches(actor, d.Office, d.segment) {
			return nil
		}
		return domain.ErrNotFound
	}
	if actor.HasRole(auth.RoleApplicant) {
		return domain.ErrNotFound
	}
	return domain.ErrForbidden
}

func validateReviseRequest(req reviseRequest, d Draft, pack *countrypack.Pack, today string, out *issueList) (Profile, int, []countrypack.TaxChoice, []countrypack.TaxDecision) {
	revision := 0
	switch {
	case req.Revision == nil:
		out.add(pointerRevision, "missing", "revision is required")
	case *req.Revision < 1:
		out.add(pointerRevision, "invalid", "revision must be a positive integer")
	default:
		revision = *req.Revision
	}
	profile := Profile{}
	switch {
	case req.AssistedEdit != nil:
		profile = req.AssistedEdit.apply(d, req.Profile, out)
		validateProfile(d.Kind, d.Purpose, &profile, pack, today, out)
	case req.Profile == nil:
		out.add("/profile", "missing", "profile is required")
	default:
		profile = req.Profile.toProfile(pack, out)
		*out = append(*out, profile.PreserveEID(d.Profile)...)
		validateProfile(d.Kind, d.Purpose, &profile, pack, today, out)
	}
	selections := d.Selections
	if req.Selections != nil {
		selections = *req.Selections
	}
	if len(selections) == 0 {
		return profile, revision, []countrypack.TaxChoice{}, []countrypack.TaxDecision{}
	}
	if !AllowsSelections(d.Purpose, selections) {
		out.add(pointerSelections, "not_allowed", SelectionPurposeDetail)
		return profile, revision, nil, nil
	}
	if d.Compulsory != nil {
		normalized, decisions, selectionIssues := ValidateCompulsoryTaxChoices(profile, selections, pack, d.Compulsory.StatutoryStart, today)
		*out = append(*out, selectionIssues...)
		return profile, revision, normalized, decisions
	}
	normalized, decisions, selectionIssues := ValidateTaxChoices(profile, selections, pack, today, d.Purpose != PurposeProfileAmendment, countrypack.WithEvidenceChannel(d.Source))
	*out = append(*out, selectionIssues...)
	return profile, revision, normalized, decisions
}

func (s *Service) checkAmendmentRevision(ctx context.Context, tx pgx.Tx, d *Draft, profile Profile, today string) error {
	if err := checkAmendmentTaxpayerActive(ctx, tx, d.SubjectParty); err != nil {
		return err
	}
	base, found, err := loadAmendmentProfile(ctx, tx, d.SubjectParty, d.PriorPartyRevision)
	if err != nil {
		return err
	}
	if !found {
		return fmt.Errorf("party profile missing for %s revision %d", d.SubjectParty, d.PriorPartyRevision)
	}
	if err := s.refreshBankPermissions(ctx, tx, d, BankChanged(base, profile)); err != nil {
		return err
	}
	if err := CheckAmendmentHistory(ctx, tx, d.SubjectParty, base, profile); err != nil {
		return err
	}
	if issues := s.amendmentIssues(base, profile); len(issues) > 0 {
		return &ValidationError{Issues: issues}
	}
	selections, err := loadPartySelectionsForAmendment(ctx, tx, d.SubjectParty)
	if err != nil {
		return err
	}
	if issues := RecheckTaxChoices(profile, selections, s.pack, today, countrypack.ForProfileAmendment); len(issues) > 0 {
		return &ValidationError{Issues: issues}
	}
	return nil
}

func (s *Service) recheckAmendmentSelections(ctx context.Context, tx pgx.Tx, partyRef string, profile Profile, now time.Time) error {
	selections, err := loadPartySelectionsForAmendment(ctx, tx, partyRef)
	if err != nil {
		return err
	}
	if issues := RecheckTaxChoices(profile, selections, s.pack, now.Format(time.DateOnly), countrypack.ForProfileAmendment); len(issues) > 0 {
		return &ValidationError{Issues: issues}
	}
	return nil
}

type revisionWrite struct {
	requestID  string
	draft      Draft
	profile    Profile
	selections []countrypack.TaxChoice
	decisions  []countrypack.TaxDecision
	today      string
	now        time.Time
}

func (s *Service) reviseLoaded(ctx context.Context, tx pgx.Tx, actor auth.Principal, w revisionWrite, req reviseRequest) (Draft, error) {
	issues := issueList{}
	profile, revision, selections, decisions := validateReviseRequest(req, w.draft, s.pack, w.today, &issues)
	if len(issues) > 0 {
		return Draft{}, &ValidationError{Issues: []FieldIssue(issues)}
	}
	if revision != w.draft.Revision {
		return Draft{}, domain.NewConflict(domain.ReasonStaleRevision, pointerRevision, "draft revision does not match")
	}
	if err := CheckSpouseLink(ctx, tx, profile, w.draft.SubjectParty); err != nil {
		return Draft{}, err
	}
	if w.draft.Purpose == PurposeProfileAmendment {
		if err := s.checkAmendmentRevision(ctx, tx, &w.draft, profile, w.today); err != nil {
			return Draft{}, err
		}
	}
	if err := profile.ProtectOwnership(s.ownershipKey, w.draft.Profile.OwnershipCipher); err != nil {
		return Draft{}, err
	}
	w.profile = profile
	w.selections = selections
	w.decisions = decisions
	return s.writeRevision(ctx, tx, actor, w)
}

// Revise writes a new snapshot when the expected revision matches.
func (s *Service) Revise(ctx context.Context, actor auth.Principal, requestID, reference string, req reviseRequest) (Draft, error) {
	var updated Draft
	var outcomeErr error
	now := s.clock.Now().UTC()
	today := now.Format(time.DateOnly)
	err := s.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		d, refused, txErr := s.openRevisionTx(ctx, tx, actor, requestID, reference)
		if txErr != nil {
			return txErr
		}
		if refused != nil {
			outcomeErr = refused.cause
			return nil
		}
		var reviseErr error
		updated, reviseErr = s.reviseLoaded(ctx, tx, actor, revisionWrite{requestID: requestID, draft: d, today: today, now: now}, req)
		if reviseErr == nil {
			return s.refreshDraft(ctx, tx, &updated, actor.ID, req.RefreshGLEIF)
		}
		if !isRefusal(reviseErr) {
			return reviseErr
		}
		if auditErr := s.recordActionFailed(ctx, tx, actor, d.Office, requestID, d.Reference, refusalReason(reviseErr)); auditErr != nil {
			return auditErr
		}
		outcomeErr = reviseErr
		return nil
	})
	if err != nil {
		return Draft{}, err
	}
	if outcomeErr != nil {
		return Draft{}, outcomeErr
	}
	s.describeDraft(&updated, today)
	updated.maskStaffRead(string(actor.ID))
	return updated, nil
}

// openRevisionTx loads the draft under lock and checks write authorization,
// auditing not-found and refused attempts. A non-nil refused error is reported
// after the transaction commits.
func (s *Service) openRevisionTx(ctx context.Context, tx pgx.Tx, actor auth.Principal,
	requestID, reference string,
) (Draft, *partyOutcome, error) {
	d, found, err := loadDraft(ctx, tx, reference, true)
	if err != nil {
		return Draft{}, nil, err
	}
	if !found {
		if auditErr := s.recordActionFailed(ctx, tx, actor, refusalOffice(actor), requestID,
			targetKindDraft, "not_found"); auditErr != nil {
			return Draft{}, nil, auditErr
		}
		return Draft{}, &partyOutcome{cause: domain.ErrNotFound}, nil
	}
	if authErr := s.authorizeWrite(actor, d); authErr != nil {
		if auditErr := s.recordActionFailed(ctx, tx, actor, d.Office, requestID,
			targetKindDraft, refusalReason(authErr)); auditErr != nil {
			return Draft{}, nil, auditErr
		}
		return Draft{}, &partyOutcome{cause: authErr}, nil
	}
	return d, nil, nil
}

func (s *Service) writeRevision(ctx context.Context, tx pgx.Tx, actor auth.Principal, w revisionWrite) (Draft, error) {
	d := w.draft
	profile := w.profile
	selections := w.selections
	decisions := w.decisions
	now := w.now
	requestID := w.requestID
	changed := changedProfileFields(d.Profile, profile)
	if len(d.Selections) != len(selections) {
		changed = append(changed, "selections")
	} else {
		oldJSON, _ := json.Marshal(d.Selections)
		newJSON, _ := json.Marshal(selections)
		if string(oldJSON) != string(newJSON) {
			changed = append(changed, "selections")
		}
	}
	d.Office, changed = d.RevisedOffice(s.pack, profile, changed)
	next := d.Revision + 1
	affected, err := updateDraftRevision(ctx, tx, d, selections, now)
	if err != nil {
		return Draft{}, err
	}
	if !affected {
		return Draft{}, domain.NewConflict(domain.ReasonStaleRevision, pointerRevision, "draft revision changed concurrently")
	}
	if err := insertVersion(ctx, tx, d.Reference, next, profile, now); err != nil {
		return Draft{}, err
	}
	if err := addContributor(ctx, tx, d.Reference, string(actor.ID)); err != nil {
		return Draft{}, err
	}
	if err := s.audit.WriteHistory(ctx, tx, audit.HistoryRecord{
		Target:               d.Reference,
		TargetRevision:       next,
		Action:               "draft_revised",
		Actor:                actor.ID,
		Office:               d.Office,
		Outcome:              draftSuccess,
		PreviousState:        d.State,
		NextState:            d.State,
		ChangedFields:        changed,
		Purpose:              purposePartyDraft,
		Channel:              d.Source,
		CorrelationReference: requestID,
	}); err != nil {
		return Draft{}, err
	}
	d.Revision = next
	d.Profile = profile
	d.Selections = selections
	d.Eligibility = decisions
	d.UpdatedAt = now
	return d, nil
}

func (s *Service) describeDraft(d *Draft, today string) {
	d.CaptureDueDate = CaptureDueDate(d.CaptureDueDate, d.CreatedAt, s.pack)
	d.Schema, _ = requirements(d.Kind, d.Purpose, d.Profile, s.pack)
	d.Warnings = checkAge(d.Kind, d.Profile, s.pack, today).warnings
}

// Completeness reports missing and invalid fields for the stored snapshot.
func (s *Service) Completeness(ctx context.Context, actor auth.Principal, requestID, reference string) (CompletenessResult, error) {
	var out CompletenessResult
	var outcomeErr error
	err := s.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		d, refused, txErr := s.loadReadableDraft(ctx, tx, actor, requestID, reference, "party_completeness")
		if txErr != nil {
			return txErr
		}
		if refused != nil {
			outcomeErr = refused.cause
			return nil
		}
		missing, invalid, warnings := checkCompleteness(d.Kind, d.Purpose, d.Profile, s.pack, s.clock.Now().UTC().Format(time.DateOnly))
		evidence, err := s.draftEvidence(ctx, tx, d)
		if err != nil {
			return err
		}
		for _, e := range evidence {
			if !e.Verified {
				missing = append(missing, missingProof(e.Reference))
			}
		}
		out = CompletenessResult{
			Warnings:       warnings,
			Reference:      d.Reference,
			Revision:       d.Revision,
			Complete:       len(missing) == 0 && len(invalid) == 0,
			Missing:        missing,
			Invalid:        invalid,
			IdentityIssued: false,
		}
		return nil
	})
	if err != nil {
		return CompletenessResult{}, err
	}
	if outcomeErr != nil {
		return CompletenessResult{}, outcomeErr
	}
	return out, nil
}

// CheckSpouseLink checks only existence and never returns another party's data.
func CheckSpouseLink(ctx context.Context, tx pgx.Tx, profile Profile, subject string) error {
	if profile.SpouseTIN == nil {
		return nil
	}
	found, err := individualTINExists(ctx, tx, *profile.SpouseTIN, subject)
	if err != nil {
		return err
	}
	if !found {
		return &ValidationError{Issues: []FieldIssue{invalidSpouseTIN()}}
	}
	return nil
}

func (s *Service) hydrateDraft(ctx context.Context, tx pgx.Tx, actor auth.Principal, d *Draft) error {
	history, err := audit.ReadHistory(ctx, tx, d.Reference)
	if err != nil {
		return err
	}
	if d.Owner == string(actor.ID) || !actor.HasAnyRole(auth.RoleChecker, auth.RoleAuditor) {
		history = audit.WithoutDuplicateReview(history)
	}
	d.History = history
	d.Evidence, err = s.draftEvidence(ctx, tx, *d)
	if err != nil {
		return err
	}
	if err := s.refreshBankPermissions(ctx, tx, d, false); err != nil {
		return err
	}
	if err := s.readCompanyCheck(ctx, tx, d); err != nil {
		return err
	}
	return nil
}
