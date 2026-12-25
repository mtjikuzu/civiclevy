package registration

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/audit"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/clearance"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/duplicate"
	"github.com/mtjikuzu/civiclevy/internal/outbox"
	"github.com/mtjikuzu/civiclevy/internal/party"
	"github.com/mtjikuzu/civiclevy/internal/protected"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

const (
	refusalReasonNotFound         = "not_found"
	refusalReasonForbidden        = "forbidden"
	refusalReasonValidationFailed = "validation_failed"
	allCurrentCausesClearedReason = "all current causes cleared"
	refusalTargetApplication      = "registration-application"
	refusalTargetDecision         = "registration-decision"
	refusalTargetLookup           = "taxpayer-lookup"
	refusalTargetProfile          = "own-profile"
	refusalTargetQueue            = "review-queue"
	refusalTargetSelection        = "tax-choice-evaluation"
	refusalTargetTypeRegistration = "type-registration"
	refusalTargetSegmentation     = "segmentation"
	refusalTargetLegalQueue       = "legal-queue"

	refusalTargetTraderEnquiry        = "trader-enquiry"
	refusalTargetEffectivePermissions = "effective-permissions"

	purposeFull  = "full"
	purposeLight = "light"

	fallbackOffice = "unassigned"

	channelService = "service"
	channelStaff   = "staff"

	purposeDecision     = "registration_decision"
	purposeRevision     = "registration_revision"
	purposeCompletion   = "registration_completion"
	purposeSegmentation = "segmentation"
	outcomeSuccess      = "success"

	contextOnboarding   = "onboarding"
	contextLater        = "later"
	profilePointer      = "/profile"
	selectionPointer    = "/selections"
	tinPointer          = "/tin"
	reasonInvalidFormat = "invalid_format"
	detailInvalidTIN    = "must be a valid TIN"
)

// TINAllocation asks the taxpayer allocator for one permanent TIN inside a
// completion transaction.
type TINAllocation struct {
	Party     string
	Actor     domain.PrincipalID
	Office    string
	RequestID string
}

// TINRecord is the allocated taxpayer binding returned by TINAllocator.
type TINRecord struct {
	Reference    string
	Party        string
	TIN          string
	RegisteredOn string
	Status       string
	CreatedAt    time.Time
}

// TINAllocator is the narrow seam registration declares for taxpayer
// allocation. cmd/civiclevy wires the taxpayer package implementation.
type TINAllocator interface {
	ReserveTx(ctx context.Context, tx pgx.Tx, cmd TINAllocation) (TINRecord, error)
}

// Option configures a registration Service.
type Option func(*Service)

// WithCheckGate configures additional checks; it cannot clear verification holds.
func WithCheckGate(gate CheckGate) Option {
	return func(s *Service) {
		if gate != nil {
			s.gate = gate
		}
	}
}

// WithGuardCostLimit sets the per-evaluation guard cost limit in abstract cost
// units for eligibility decisions made by this service.
func WithGuardCostLimit(limit uint64) Option {
	return func(s *Service) {
		s.guardCostLimit = limit
	}
}

// WithProtectedKey supplies the key material used to encrypt protected
// profile before/after values at rest.
func WithProtectedKey(material []byte) Option {
	return func(s *Service) {
		s.protectedMaterial = append([]byte(nil), material...)
	}
}

// WithOneTimeCodeVerifier replaces the local one-time-code stub used for
// Tier 1 self-service amendments.
func WithOneTimeCodeVerifier(verifier OneTimeCodeVerifier) Option {
	return func(s *Service) {
		if verifier != nil {
			s.oneTimeCode = verifier
		}
	}
}

// WithStepUpVerifier replaces the local step-up authentication stub used for
// Tier 3 amendments and walk-in bank mandate offers.
func WithStepUpVerifier(verifier StepUpVerifier) Option {
	return func(s *Service) {
		if verifier != nil {
			s.stepUp = verifier
		}
	}
}

// WithGroundVerificationAdapter replaces the local terminal-ground
// confirmation adapter. The production path always uses the local adapter.
func WithGroundVerificationAdapter(adapter GroundVerificationAdapter) Option {
	return func(s *Service) {
		if adapter != nil {
			s.groundVerification = adapter
		}
	}
}

// WithDailyWorkHook runs after a daily due-work pass commits, for stages
// another module claims on the same statutory day.
func WithDailyWorkHook(hook func(ctx context.Context, requestID string) error) Option {
	return func(s *Service) {
		if hook != nil {
			s.dailyWorkHook = hook
		}
	}
}

func (s *Service) evalOptions() []countrypack.EvalOption {
	limit := s.guardCostLimit
	if limit == 0 {
		limit = countrypack.DefaultGuardCostLimit
	}
	return []countrypack.EvalOption{countrypack.WithGuardCostLimit(limit)}
}

// Service orchestrates registration decisions inside store transactions.
type Service struct {
	civilDeaths          fs.FS
	sendNotice           func(channel, recipient, body string) bool
	reviewers            map[string]auth.Principal
	store                *store.Store
	pack                 *countrypack.Pack
	duplicate            *duplicate.Service
	tasks                *clearance.Service
	tins                 TINAllocator
	audit                *audit.Writer
	clock                clock.Clock
	gate                 CheckGate
	guardCostLimit       uint64
	simulations          map[string]simulation
	filing               FilingSimulation
	filingReads          FilingReadsPort
	prepareReturns       PrepareReturnsPort
	openedPeriods        OpenedPeriodsPort
	openCases            OpenCasesPort
	balances             BalancePort
	unpostedReturns      UnpostedReturnsPort
	filingInstructions   FilingInstructionPort
	deregistrationFiling DeregistrationFilingPort
	holidays             map[string]bool
	riskReceiver         *riskReceiverFaults
	dailyMu              sync.Mutex
	dailyWorkHook        func(ctx context.Context, requestID string) error
	protectedMaterial    []byte
	protectedKey         protected.Key
	oneTimeCode          OneTimeCodeVerifier
	stepUp               StepUpVerifier
	groundVerification   GroundVerificationAdapter
	practiceCheck        PracticeCheckAdapter
}

// NewService builds the registration service from its dependencies.
func NewService(st *store.Store, pack *countrypack.Pack, dup *duplicate.Service, tins TINAllocator, writer *audit.Writer, c clock.Clock, opts ...Option) *Service {
	if writer == nil {
		writer = audit.NewWriter(c)
	}
	s := &Service{
		sendNotice:         simulateNotice,
		store:              st,
		pack:               pack,
		duplicate:          dup,
		tins:               tins,
		audit:              writer,
		clock:              c,
		gate:               NoChecks{},
		guardCostLimit:     countrypack.DefaultGuardCostLimit,
		simulations:        exampleSimulations(),
		openCases:          NewLocalOpenCasesAdapter(),
		balances:           NewLocalBalanceAdapter(st),
		holidays:           map[string]bool{},
		riskReceiver:       &riskReceiverFaults{},
		oneTimeCode:        defaultOneTimeCodeVerifier{code: DefaultOneTimeCode},
		stepUp:             defaultStepUpVerifier{},
		groundVerification: NewLocalGroundVerificationAdapter(),
		practiceCheck:      NewLocalPracticeCheckAdapter(),
	}
	for _, opt := range opts {
		opt(s)
	}
	s.tasks = clearance.NewService(st, pack, c)
	s.protectedKey = protected.ProfileKey(s.protectedMaterial)
	s.protectedMaterial = nil
	return s
}

type result struct {
	app            Application
	riskDeliveries []string
}

type refusal struct {
	cause     error
	target    string
	office    string
	skipAudit bool
}

func (r refusal) Error() string {
	return r.cause.Error()
}

func (r refusal) Unwrap() error {
	return r.cause
}

func refuse(target, office string, cause error) error {
	return refusal{cause: cause, target: target, office: office}
}

func refuseSilent(target, office string, cause error) error {
	return refusal{cause: cause, target: target, office: office, skipAudit: true}
}

func (s *Service) execute(ctx context.Context, actor auth.Principal, requestID, purpose string, fn func(context.Context, pgx.Tx) (result, error)) (Application, error) {
	if actor.ID != "" {
		ctx = auth.WithPrincipal(ctx, actor)
	}
	var out Application
	var deliveries []string
	var outcomeErr error
	err := s.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		res, err := fn(ctx, tx)
		if err != nil {
			return s.handleExecuteRefusal(ctx, tx, actor, requestID, purpose, err, &outcomeErr)
		}
		out = res.app
		deliveries = res.riskDeliveries
		return nil
	})
	if err != nil {
		return Application{}, err
	}
	if outcomeErr != nil {
		return Application{}, outcomeErr
	}
	return s.finalizeExecutedApplication(ctx, actor, &out, deliveries)
}

// handleExecuteRefusal audits a refusal and stores its cause in outcomeErr, or
// returns non-refusal errors directly. A nil return commits the transaction.
func (s *Service) handleExecuteRefusal(ctx context.Context, tx pgx.Tx, actor auth.Principal,
	requestID, purpose string, err error, outcomeErr *error,
) error {
	var ref refusal
	if !errors.As(err, &ref) {
		return err
	}
	if !ref.skipAudit {
		office := ref.office
		if office == "" {
			office = refusalOffice(actor)
		}
		if auditErr := s.recordActionFailed(ctx, tx, actor, actionFailedInput{office: office, requestID: requestID, purpose: purpose, target: ref.target, reason: refusalReason(ref.cause)}); auditErr != nil {
			return auditErr
		}
	}
	*outcomeErr = ref.cause
	return nil
}

func (s *Service) finalizeExecutedApplication(ctx context.Context, actor auth.Principal,
	out *Application, deliveries []string,
) (Application, error) {
	if err := s.attemptCommittedRiskDeliveries(ctx, deliveries, actor.ID); err != nil {
		return Application{}, err
	}
	if err := s.hydrate(ctx, actor, out); err != nil {
		return Application{}, err
	}
	return *out, nil
}

func channelForActor(actor auth.Principal) string {
	switch {
	case actor.ID == "":
		return audit.ChannelNone
	case actor.HasRole(auth.RoleService):
		return channelService
	case actor.HasAnyRole(auth.RoleMaker, auth.RoleChecker, auth.RoleSeniorApprover, auth.RoleAuditor, auth.RoleSupervisor):
		return channelStaff
	case actor.HasRole(auth.RoleApplicant):
		return audit.ChannelSelfService
	default:
		return channelService
	}
}

// targetKindFor maps a refusal target to a stable categorical kind. It never
// copies free-form request input into an audit event.
func targetKindFor(target string) string {
	switch {
	case target == "":
		return "event"
	case strings.HasPrefix(target, "draft-"):
		return refusalTargetApplication
	case strings.HasPrefix(target, "typereg-"):
		return refusalTargetTypeRegistration
	case strings.HasPrefix(target, "party-"):
		return "party"
	case strings.HasPrefix(target, "taxpayer-"):
		return "taxpayer"
	case strings.HasPrefix(target, "taxpayerstat-"):
		return refusalTargetTaxpayerStatus
	case strings.HasPrefix(target, "TEMP"):
		return "trading-pass"
	default:
		return target
	}
}

type auditReadInput struct {
	office     string
	requestID  string
	purpose    string
	targetKind string
	target     string
	reason     string
}

type actionFailedInput struct {
	office    string
	requestID string
	purpose   string
	target    string
	reason    string
}

func (s *Service) recordRead(ctx context.Context, tx pgx.Tx, actor auth.Principal, in auditReadInput) error {
	return s.audit.RecordRead(ctx, tx, audit.Event{
		Actor:       actor.ID,
		Office:      in.office,
		Channel:     channelForActor(actor),
		Purpose:     in.purpose,
		Correlation: in.requestID,
		Target:      in.target,
		TargetKind:  in.targetKind,
		Reason:      in.reason,
	})
}

func (s *Service) recordReadDenied(ctx context.Context, tx pgx.Tx, actor auth.Principal, in auditReadInput) error {
	return s.audit.RecordReadDenied(ctx, tx, audit.Event{
		Actor:       actor.ID,
		Office:      in.office,
		Channel:     channelForActor(actor),
		Purpose:     in.purpose,
		Correlation: in.requestID,
		Target:      in.targetKind,
		TargetKind:  in.targetKind,
		Reason:      in.reason,
	})
}

func (s *Service) recordActionFailed(ctx context.Context, tx pgx.Tx, actor auth.Principal, in actionFailedInput) error {
	return s.recordActionFailedChannel(ctx, tx, actor.ID, channelForActor(actor), in)
}

func (s *Service) recordDueWorkFailed(ctx context.Context, actor auth.Principal, requestID, purpose string, cause error) error {
	err := s.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		return s.recordActionFailed(ctx, tx, actor, actionFailedInput{
			office: refusalOffice(actor), requestID: requestID,
			purpose: purpose, target: refusalTargetDueWork, reason: refusalReason(cause),
		})
	})
	if err != nil {
		return err
	}
	return cause
}

func (s *Service) recordActionFailedChannel(ctx context.Context, tx pgx.Tx, actor domain.PrincipalID, channel string, in actionFailedInput) error {
	return s.audit.RecordActionFailed(ctx, tx, audit.Event{
		Actor:       actor,
		Office:      in.office,
		Channel:     channel,
		Purpose:     in.purpose,
		Correlation: in.requestID,
		Target:      in.target,
		TargetKind:  targetKindFor(in.target),
		Reason:      in.reason,
	})
}

func officeOr(office, fallback string) string {
	if strings.TrimSpace(office) == "" {
		return fallback
	}
	return office
}

func refusalOffice(actor auth.Principal) string {
	if actor.Office != "" {
		return string(actor.Office)
	}
	return fallbackOffice
}

func refusalReason(err error) string {
	if errors.Is(err, errSupervisorRequired) {
		return supervisorRequired
	}
	var validation *party.ValidationError
	if errors.As(err, &validation) {
		if len(validation.Issues) > 0 {
			switch reason := validation.Issues[0].Reason; reason {
			case domesticSelection, tradeIntentRequired, knownFullParty, sameFrequency, frequencyInterval, frequencyReversion, frequencyTurnover:
				return reason
			}
		}
		return refusalReasonValidationFailed
	}
	switch {
	case errors.Is(err, domain.ErrForbidden):
		return refusalReasonForbidden
	case errors.Is(err, domain.ErrNotFound):
		return refusalReasonNotFound
	case errors.Is(err, domain.ErrConflict):
		return "conflict"
	case errors.Is(err, ErrProhibitedLegalFormTransition):
		return reasonProhibitedLegalFormTransition
	case errors.Is(err, ErrLegalFormInvalidatesTaxType):
		return reasonInvalidatesActiveTaxType
	case errors.Is(err, domain.ErrInvalid):
		return refusalReasonValidationFailed
	default:
		return "refused"
	}
}

func isRefusal(err error) bool {
	var validation *party.ValidationError
	if errors.As(err, &validation) {
		return true
	}
	return errors.Is(err, domain.ErrForbidden) || errors.Is(err, domain.ErrNotFound) ||
		errors.Is(err, domain.ErrConflict) || errors.Is(err, domain.ErrInvalid)
}

func (s *Service) hasOffice(code string) bool {
	if s.pack == nil {
		return false
	}
	for _, office := range s.pack.Offices {
		if office.Code == code {
			return true
		}
	}
	return false
}

func (s *Service) validStaffOffice(actor auth.Principal) bool {
	return actor.Office != "" && actor.OfficeScoped(actor.Office) && s.hasOffice(string(actor.Office))
}

func (s *Service) assignmentMatches(actor auth.Principal, office, segment string) bool {
	return s.officeMatches(actor, office) && s.pack.CoversAssignment(office, segment, actor.Districts, actor.Segments)
}

func (s *Service) officeMatches(actor auth.Principal, office string) bool {
	return string(actor.Office) == office && s.validStaffOffice(actor)
}

func (s *Service) authorizeRead(actor auth.Principal, app Application) error {
	if app.Owner != "" && actor.ID == domain.PrincipalID(app.Owner) {
		return nil
	}
	if actor.HasAnyRole(auth.RoleMaker, auth.RoleChecker, auth.RoleAuditor, auth.RoleSupervisor, auth.RoleLegalOfficer) {
		if s.assignmentMatches(actor, app.Office, app.segment) {
			return nil
		}
		return domain.ErrNotFound
	}
	if actor.HasRole(auth.RoleApplicant) {
		return domain.ErrNotFound
	}
	return domain.ErrForbidden
}

func (s *Service) authorizeWrite(actor auth.Principal, app Application) error {
	if (app.Purpose == party.PurposeConversion || app.Purpose == party.PurposeDigitalVAT) && app.Owner != string(actor.ID) {
		return domain.ErrNotFound
	}
	if app.Owner != "" && actor.ID == domain.PrincipalID(app.Owner) {
		return nil
	}
	if actor.HasRole(auth.RoleMaker) {
		if s.assignmentMatches(actor, app.Office, app.segment) {
			return nil
		}
		return domain.ErrNotFound
	}
	if actor.HasRole(auth.RoleApplicant) {
		return domain.ErrNotFound
	}
	return domain.ErrForbidden
}

func (s *Service) authorizeChecker(actor auth.Principal, app Application, contributors []domain.PrincipalID) error {
	if actor.ID == "" || !actor.HasRole(auth.RoleChecker) {
		return domain.ErrForbidden
	}
	if !s.validStaffOffice(actor) {
		return domain.ErrForbidden
	}
	if err := auth.CheckSeparation(actor.ID, contributors); err != nil {
		return err
	}
	if !s.assignmentMatches(actor, app.Office, app.segment) {
		return domain.ErrNotFound
	}
	return nil
}

// authorizeCompulsoryReviewer requires an independent checker or supervisor
// in the serving office who did not make the request or contribute to it.
func (s *Service) authorizeCompulsoryReviewer(actor auth.Principal, app Application, contributors []domain.PrincipalID) error {
	if actor.ID == "" || !actor.HasAnyRole(auth.RoleChecker, auth.RoleSupervisor) {
		return domain.ErrForbidden
	}
	if !s.validStaffOffice(actor) {
		return domain.ErrForbidden
	}
	if actor.ID == domain.PrincipalID(app.Maker) || actor.ID == domain.PrincipalID(app.Owner) {
		return domain.ErrForbidden
	}
	if err := auth.CheckSeparation(actor.ID, contributors); err != nil {
		return err
	}
	if !s.assignmentMatches(actor, app.Office, app.segment) {
		return domain.ErrNotFound
	}
	return nil
}

// authorizeCompulsoryChecker requires an independent checker or supervisor in
// the serving office for a compulsory application.
func (s *Service) authorizeCompulsoryChecker(actor auth.Principal, app Application, contributors []domain.PrincipalID) error {
	return s.authorizeCompulsoryReviewer(actor, app, contributors)
}

// authorizeCompulsoryTypeChecker requires an independent checker or supervisor
// in the serving office for a compulsory type registration.
func (s *Service) authorizeCompulsoryTypeChecker(ctx context.Context, tx pgx.Tx, actor auth.Principal,
	partyInfo partyRecord, reg TypeRegistration) error {
	if actor.ID == "" || actor.ID == domain.PrincipalID(reg.Requester) {
		return domain.ErrForbidden
	}
	contributors, err := loadTypeRegistrationContributors(ctx, tx, reg.Reference)
	if err != nil {
		return err
	}
	return s.authorizeCompulsoryReviewer(actor, Application{Maker: reg.Requester, Office: partyInfo.Office}, contributors)
}

type mandateEventFacts struct {
	actions                 []string
	clientReference         string
	mandateReference        string
	representativePrincipal string
	representativeReference string
	state                   string
	taxTypes                []string
	validFrom               string
	validUntil              string
}

type historyInput struct {
	detailChange          *outbox.DetailChange
	targetKind            string
	previousRevision      int
	target                string
	revision              int
	action                string
	actor                 domain.PrincipalID
	office                string
	previous              string
	next                  string
	changed               []string
	reason                string
	purpose               string
	channel               string
	requestID             string
	metadata              map[string]any
	registrationReference string
	taxpayerReference     string
	taxType               string
	effectiveDate         string
	filingCadence         string
	segment               string
	previousSegment       string
	mandateEventFacts
}

func (s *Service) writeHistory(ctx context.Context, tx pgx.Tx, in historyInput) error {
	return s.writeHistoryMetadata(ctx, tx, in)
}

func (s *Service) writeHistoryMetadata(ctx context.Context, tx pgx.Tx, in historyInput) error {
	if err := s.publishCustomsTransition(ctx, tx, in); err != nil {
		return err
	}
	switch {
	case strings.HasPrefix(in.target, "transfer-"):
		in.targetKind = transferTarget
	case strings.HasPrefix(in.target, "succession-"):
		in.targetKind = successionPurpose
	}
	changed := in.changed
	if changed == nil {
		changed = []string{}
	}
	return s.audit.WriteHistory(ctx, tx, audit.HistoryRecord{
		Target:                in.target,
		DetailChange:          in.detailChange,
		TargetKind:            in.targetKind,
		TargetRevision:        in.revision,
		PreviousRevision:      in.previousRevision,
		Action:                in.action,
		Actor:                 in.actor,
		Office:                officeOr(in.office, fallbackOffice),
		Outcome:               outcomeSuccess,
		PreviousState:         in.previous,
		NextState:             in.next,
		ChangedFields:         changed,
		Reason:                in.reason,
		Purpose:               in.purpose,
		Channel:               in.channel,
		CorrelationReference:  in.requestID,
		Metadata:              in.metadata,
		RegistrationReference: in.registrationReference,
		TaxpayerReference:     in.taxpayerReference,
		TaxType:               in.taxType,
		EffectiveDate:         in.effectiveDate,
		FilingCadence:         in.filingCadence,
		Segment:               in.segment,
		PreviousSegment:       in.previousSegment,

		Actions:                 in.actions,
		ClientReference:         in.clientReference,
		MandateReference:        in.mandateReference,
		RepresentativePrincipal: in.representativePrincipal,
		RepresentativeReference: in.representativeReference,
		State:                   in.state,
		TaxTypes:                in.taxTypes,
		ValidFrom:               in.validFrom,
		ValidUntil:              in.validUntil,
	})
}

type decisionInput struct {
	app         Application
	action      string
	actor       domain.PrincipalID
	reason      string
	packVersion string
	now         time.Time
}

func (s *Service) recordDecision(ctx context.Context, tx pgx.Tx, in decisionInput) error {
	if err := insertDecision(ctx, tx, Decision{
		Target:      in.app.Reference,
		Revision:    in.app.Revision,
		Action:      in.action,
		Actor:       string(in.actor),
		Office:      officeOr(in.app.Office, fallbackOffice),
		Reason:      in.reason,
		RecordedAt:  in.now,
		PackVersion: officeOr(in.packVersion, s.pack.Edition),
	}); err != nil {
		return err
	}
	return queueAmendmentDecision(ctx, tx, in)
}

func (s *Service) evaluateChecks(ctx context.Context, tx pgx.Tx, app Application, actor domain.PrincipalID, requestID string) (CheckResult, error) {
	if tx == nil || s.pack == nil {
		return CheckResult{}, errors.New("verification requires a transaction and country pack")
	}
	gate := s.gate
	if gate == nil {
		gate = NoChecks{}
	}
	packVersion := app.PackVersion
	if packVersion == "" {
		packVersion = s.pack.Edition
	}
	req := CheckRequest{
		Application: app.Reference,
		Revision:    app.Revision,
		PackVersion: packVersion,
		Actor:       actor,
		Office:      app.Office,
		RequestID:   requestID,
	}
	result, err := gate.Evaluate(ctx, tx, req)
	if err != nil {
		return CheckResult{}, err
	}
	return s.verifyRevision(ctx, tx, app, req, result)
}

// showCandidates limits possible-match comparisons, including field scores
// shown side by side, to scoped reviewers (checkers and auditors) whose
// assigned active office is in the pack and matches the application's serving
// office. Applicants and makers never see them.
func (s *Service) showCandidates(actor auth.Principal, app Application) bool {
	if app.Owner != "" && actor.ID == domain.PrincipalID(app.Owner) {
		return false
	}
	if !actor.HasAnyRole(auth.RoleChecker, auth.RoleAuditor) {
		return false
	}
	return s.assignmentMatches(actor, app.Office, app.segment)
}

func (s *Service) hydrate(ctx context.Context, actor auth.Principal, app *Application) error {
	app.CaptureDueDate = party.CaptureDueDate(app.CaptureDueDate, app.CreatedAt, s.pack)
	if err := s.hydrateProposal(ctx, app); err != nil {
		return err
	}
	contributors, err := loadContributors(ctx, s.store, app.Reference)
	if err != nil {
		return err
	}
	app.Contributors = make([]string, 0, len(contributors))
	for _, principal := range contributors {
		app.Contributors = append(app.Contributors, string(principal))
	}
	history, err := audit.ReadHistory(ctx, s.store, app.Reference)
	if err != nil {
		return err
	}
	app.setReviewHistory(actor, history)
	decisions, err := loadDecisions(ctx, s.store, app.Reference)
	if err != nil {
		return err
	}
	app.Decisions = decisions
	app.Clarifications = clarificationsFromHistory(app.History, app.State)
	if err := s.hydrateLegalState(ctx, actor, app); err != nil {
		return err
	}
	if err := s.hydrateBindings(ctx, actor, app); err != nil {
		return err
	}
	app.maskStaffRead(actor)
	return nil
}

func (s *Service) hydrateLegalState(ctx context.Context, actor auth.Principal, app *Application) error {
	now := s.clock.Now().UTC()
	clockView, err := loadProcessingView(ctx, s.store, app.Reference, now, s.pack.Processing.DigitalVatDeadlineHours)
	if err != nil {
		return err
	}
	app.ProcessingClock = clockView
	if !s.showCandidates(actor, *app) && !actor.HasAnyRole(auth.RoleSupervisor, auth.RoleLegalOfficer) {
		return nil
	}
	referrals, err := listLegalReferralsByApplication(ctx, s.store, app.Reference)
	if err != nil {
		return err
	}
	for i := range referrals {
		if err := s.hydrateLegalReferral(ctx, &referrals[i], now); err != nil {
			return err
		}
	}
	app.LegalReferrals = referrals
	return nil
}

func (s *Service) hydrateBindings(ctx context.Context, actor auth.Principal, app *Application) error {
	if err := s.hydratePass(ctx, app); err != nil {
		return err
	}
	if err := s.hydrateComparisons(ctx, actor, app); err != nil {
		return err
	}
	now := s.clock.Now().UTC()
	today := localDay(s.pack, now)
	if len(app.Selections) > 0 {
		app.Eligibility = party.EvaluateTaxChoices(app.Profile, app.Selections, s.pack, today, app.Purpose != PurposeProfileAmendment, append(s.evalOptions(), countrypack.WithEvidenceChannel(app.Source))...)
	} else {
		app.Eligibility = []countrypack.TaxDecision{}
	}
	preview, err := s.previewRisk(ctx, *app, now)
	if err != nil {
		return err
	}
	app.RiskPreview = preview
	if err := s.hydrateCompletedRisk(ctx, app); err != nil {
		return err
	}
	if app.TaxpayerRef == "" {
		return nil
	}
	return s.hydrateTaxpayer(ctx, app)
}

func (s *Service) hydratePass(ctx context.Context, app *Application) error {
	if app.Purpose != purposeLight || app.State != StateCompleted {
		return nil
	}
	p, err := loadPass(ctx, s.store, app.Party)
	if err != nil {
		return err
	}
	p.State = p.stateAt(s.clock.Now(), s.pack)
	app.Pass = &p
	return nil
}

func (s *Service) hydrateCompletedRisk(ctx context.Context, app *Application) error {
	if app.State != StateCompleted || app.Party == "" {
		return nil
	}
	risk, err := loadProfileRisk(ctx, s.store, app.Party, app.PriorPartyRevision+1)
	if err != nil {
		return err
	}
	app.Risk = risk
	delivery, err := loadRiskDeliveryForRisk(ctx, s.store, risk)
	if err != nil {
		return err
	}
	app.RiskDelivery = delivery
	return nil
}

func (s *Service) hydrateTaxpayer(ctx context.Context, app *Application) error {
	taxpayer, found, err := loadTaxpayerByReference(ctx, s.store, app.TaxpayerRef)
	if err != nil {
		return err
	}
	if found {
		taxpayer.SimplifiedVATOnly = app.Purpose == party.PurposeDigitalVAT
		app.Taxpayer = &taxpayer
	}
	registrations, err := loadTypeRegistrationsByTaxpayer(ctx, s.store, app.TaxpayerRef)
	if err != nil {
		return err
	}
	for i := range registrations {
		if err := hydrateDatedRegistration(ctx, s.store, &registrations[i], localDay(s.pack, s.clock.Now())); err != nil {
			return err
		}
	}
	app.TypeRegistrations = registrations
	return nil
}

// Submit validates completeness, pins the pack edition, reserves the exact
// identity key, screens possible matches and moves the revision to Submitted
// or Held.
func (s *Service) Submit(ctx context.Context, actor auth.Principal, requestID, reference string, req SubmitRequest) (Application, error) {
	now := s.clock.Now().UTC()
	return s.execute(ctx, actor, requestID, purposeDecision, func(ctx context.Context, tx pgx.Tx) (result, error) {
		return s.submitCore(ctx, tx, actor, requestID, reference, req, now)
	})
}

func (s *Service) loadForWrite(ctx context.Context, tx pgx.Tx, actor auth.Principal, reference string) (Application, error) {
	app, found, err := loadApplication(ctx, tx, reference, true)
	if err != nil {
		return Application{}, err
	}
	if !found {
		return Application{}, refuse(refusalTargetApplication, "", domain.ErrNotFound)
	}
	if err := s.authorizeWrite(actor, app); err != nil {
		return Application{}, refuse(refusalTargetApplication, app.Office, err)
	}
	if app.Purpose == party.PurposeProgramme {
		return Application{}, refuse(app.Reference, app.Office, domain.NewConflict(domain.ReasonProgrammeStateRefused, "/", "programme applications cannot be edited through registration"))
	}
	return app, nil
}

func (s *Service) loadForChecker(ctx context.Context, tx pgx.Tx, actor auth.Principal, reference string) (Application, []domain.PrincipalID, error) {
	return s.loadReviewer(ctx, tx, actor, reference, false)
}

func (s *Service) authorizeReviewer(actor auth.Principal, app Application, contributors []domain.PrincipalID, decision bool) error {
	if decision && app.escalatedBy != "" {
		return s.authorizeSenior(actor, app, contributors)
	}
	if app.Compulsory != nil {
		return s.authorizeCompulsoryChecker(actor, app, contributors)
	}
	return s.authorizeChecker(actor, app, contributors)
}

func (s *Service) loadReviewer(ctx context.Context, tx pgx.Tx, actor auth.Principal, reference string, decision bool) (Application, []domain.PrincipalID, error) {
	app, found, err := loadApplication(ctx, tx, reference, true)
	if err != nil {
		return Application{}, nil, err
	}
	if !found {
		return Application{}, nil, refuse(refusalTargetApplication, "", domain.ErrNotFound)
	}
	contributors, err := loadContributors(ctx, tx, app.Reference)
	if err != nil {
		return Application{}, nil, err
	}
	if err := s.authorizeReviewer(actor, app, contributors, decision); err != nil {
		return Application{}, nil, refuse(refusalTargetApplication, app.Office, err)
	}
	if app.Claimant != "" && app.Claimant != string(actor.ID) {
		return Application{}, nil, refuse(app.Reference, app.Office, domain.ErrForbidden)
	}
	return app, contributors, nil
}

func (s *Service) validateEntryProfile(app Application, now time.Time) error {
	if app.Purpose == purposeLight {
		if err := lightEligibility(app, s.pack, now, s.evalOptions()...); err != nil {
			return refuse(app.Reference, app.Office, err)
		}
	}
	issues, err := s.ownershipIssues(app.Profile, localDay(s.pack, now))
	if err != nil {
		return err
	}
	if blocked, cause := submissionComplete(app, s.pack, localDay(s.pack, now), issues); blocked {
		return refuse(app.Reference, app.Office, cause)
	}
	return nil
}

func (s *Service) validateSubmissionOffice(app Application, office *string, issues *issueList) {
	if office == nil {
		return
	}
	if app.Source != sourceAssisted || app.Party != "" || app.SubmittedAt != nil {
		issues.add("/office", reasonNotAllowed, "only assisted new registrations may specify an office")
	} else if !s.hasOffice(*office) {
		issues.add("/office", reasonUnknownCode, "unknown submission office")
	}
}

func (s *Service) validateSubmitRequest(app Application, req SubmitRequest, now time.Time, opts ...countrypack.EvalOption) error {
	issues := issueList{}
	revision := parseRevisionValue(req.Revision, &issues)
	if len(issues) > 0 {
		return refuse(app.Reference, app.Office, validationError(issues))
	}
	today := localDay(s.pack, now)
	if app.Purpose == party.PurposeDigitalVAT && s.isWalkInSubmission(app, req) {
		issues.add(pointerWalkIn, reasonNotAllowed, "digital VAT requires online self-service")
	}
	s.validateSubmissionOffice(app, req.Office, &issues)
	issues = append(issues, s.compulsorySubmitIssues(app, today)...)
	if len(issues) > 0 {
		return refuse(app.Reference, app.Office, validationError(issues))
	}
	if revision != app.Revision {
		return refuse(app.Reference, app.Office, ErrStaleRevision)
	}
	if app.State != StateDraft {
		return refuse(app.Reference, app.Office, domain.NewConflict(domain.ReasonInvalidState, pointerState, "application is not a draft"))
	}
	if app.Purpose != purposeLight && req.PassReason != "" {
		return refuse(app.Reference, app.Office, validationError(issueList{{Pointer: passReasonPointer, Reason: reasonNotAllowed, Detail: "pass reason is only for light entry"}}))
	}
	if err := s.validateEntryProfile(app, now); err != nil {
		return err
	}
	return s.validateSubmissionSelections(app, today, opts...)
}

func (s *Service) validateSubmissionSelections(app Application, today string, opts ...countrypack.EvalOption) error {
	if len(app.Selections) > 0 {
		if !party.AllowsSelections(app.Purpose, app.Selections) {
			return refuse(app.Reference, app.Office, validationError(issueList{{
				Pointer: selectionPointer, Reason: reasonNotAllowed, Detail: party.SelectionPurposeDetail,
			}}))
		}
		_, _, selectionIssues := s.validateOnboardingSelections(app, today, opts...)
		if len(selectionIssues) > 0 {
			return refuse(app.Reference, app.Office, validationError(issueList(selectionIssues)))
		}
	}
	if app.Compulsory != nil && len(app.Selections) == 0 {
		return refuse(app.Reference, app.Office, validationError(issueList{{
			Pointer: selectionPointer, Reason: reasonMissing, Detail: "at least one tax type selection is required for a compulsory request",
		}}))
	}
	return nil
}

func (s *Service) compulsorySubmitIssues(app Application, today string) issueList {
	if app.Compulsory == nil {
		return nil
	}
	issues := issueList{}
	if app.Source != sourceAssisted {
		issues.add("/compulsory", reasonNotAllowed, "compulsory registration requires an assisted officer request")
	}
	_, compulsoryIssues := party.ParseCompulsoryRequest(app.Compulsory, app.Source == sourceAssisted, s.pack, today)
	return append(issues, compulsoryIssues...)
}

func (s *Service) validateOnboardingSelections(app Application, today string, extra ...countrypack.EvalOption) ([]countrypack.TaxChoice, []countrypack.TaxDecision, []party.FieldIssue) {
	opts := append(s.evalOptions(), extra...)
	if app.Compulsory != nil {
		return party.ValidateCompulsoryTaxChoices(app.Profile, app.Selections, s.pack, app.Compulsory.StatutoryStart, today, opts...)
	}
	return party.ValidateTaxChoices(app.Profile, app.Selections, s.pack, today, app.Purpose != PurposeProfileAmendment, append(opts, countrypack.WithEvidenceChannel(app.Source))...)
}

func (s *Service) reserveAndScreen(ctx context.Context, tx pgx.Tx, actor auth.Principal, requestID string, app Application, subject duplicate.Subject) (string, []string, error) {
	lineage := app.Lineage
	if lineage == "" {
		lineage = app.Reference
	}
	cmd := duplicate.ScreeningCommand{
		Application: app.Reference, Revision: app.Revision, Lineage: lineage,
		Subject: subject, Actor: actor.ID, Office: app.Office, RequestID: requestID,
	}
	_, err := s.duplicate.ReserveTx(ctx, tx, duplicate.ReservationCommand{
		Application: app.Reference, Revision: app.Revision, Lineage: lineage,
		Subject: subject, Actor: actor.ID, Office: app.Office, RequestID: requestID,
	})
	var screening duplicate.Screening
	switch {
	case errors.Is(err, duplicate.ErrDuplicateIdentity):
		screening, err = s.duplicate.ScreenExactTx(ctx, tx, cmd)
	case err == nil:
		screening, err = s.duplicate.ScreenTx(ctx, tx, cmd)
	}
	if err != nil {
		return "", nil, err
	}
	gate, err := s.evaluateChecks(ctx, tx, app, actor.ID, requestID)
	if err != nil {
		return "", nil, err
	}
	return lineage, holdsFromCandidates(screening.Candidates, gate), nil
}

func (s *Service) submitCore(ctx context.Context, tx pgx.Tx, actor auth.Principal, requestID, reference string, req SubmitRequest, now time.Time) (result, error) {
	app, err := s.loadForWrite(ctx, tx, actor, reference)
	if err != nil {
		return result{}, err
	}
	app.PassReason = req.PassReason
	var records countrypack.VATRecords
	if err := s.validateSubmitRequest(app, req, now, records.Capture); err != nil {
		return result{}, err
	}
	cat, err := s.applicationRequirements(ctx, tx, app)
	if err != nil {
		return result{}, refuse(app.Reference, app.Office, err)
	}
	list, attachments, err := s.attachmentChecklist(ctx, tx, app, cat)
	if err != nil {
		return result{}, refuse(app.Reference, app.Office, err)
	}
	app.EvidenceChecklist = list
	if err := list.check(); err != nil {
		return result{}, refuse(app.Reference, app.Office, err)
	}
	if err := party.CheckSpouseLink(ctx, tx, app.Profile, app.Party); err != nil {
		return result{}, refuse(app.Reference, app.Office, err)
	}
	res, err := s.commitSubmission(ctx, tx, actor, requestID, app, req, now)
	if err != nil {
		return result{}, err
	}
	if err := s.recordVAT(ctx, tx, app.Reference, vatSubmission, vatInput{app.Reference, app.Revision}, records); err != nil {
		return result{}, err
	}
	if err := freezeRequirements(ctx, tx, app.Reference, app.Revision, cat); err != nil {
		return result{}, err
	}
	res.app.Receipt, err = s.issueReceipt(ctx, tx, app, attachments, now)
	return res, err
}

func (s *Service) commitSubmission(ctx context.Context, tx pgx.Tx, actor auth.Principal, requestID string, app Application, req SubmitRequest, now time.Time) (result, error) {
	if app.Purpose == PurposeProfileAmendment {
		return s.submitWithReservation(ctx, tx, actor, requestID, app, req, now)
	}
	metadata := s.routeSubmission(&app, req)
	lineage, holds, err := s.submissionGate(ctx, tx, actor, requestID, app, req)
	if err != nil {
		return result{}, err
	}
	nextState := StateSubmitted
	if len(holds) > 0 {
		nextState = StateHeld
	}
	if _, err := s.pinSubmissionState(ctx, tx, app, holds, nextState, now, false); err != nil {
		return result{}, err
	}
	return s.finishSubmission(ctx, tx, actor, requestID, submissionDetails{
		app: app, lineage: lineage, holds: holds, nextState: nextState, now: now, metadata: metadata,
	})
}

func (s *Service) routeSubmission(app *Application, req SubmitRequest) map[string]any {
	// Existing parties retain their serving office, including light conversions.
	if app.Party != "" || app.SubmittedAt != nil {
		return nil
	}
	named := ""
	if req.Office != nil {
		named = *req.Office
	}
	route := s.pack.RouteApplication(app.Profile.RoutingFacts(s.pack, app.Kind), named)
	metadata := map[string]any{
		"routing_rule_id":   route.RuleID,
		"submission_office": route.Office,
		fieldPackVersion:    s.pack.Edition,
	}
	if app.Source == sourceAssisted {
		metadata["submission_office"] = app.Office
	}
	app.Office = route.Office
	return metadata
}

type submissionDetails struct {
	metadata  map[string]any
	app       Application
	lineage   string
	holds     []string
	nextState string
	now       time.Time
}

func (s *Service) finishSubmission(ctx context.Context, tx pgx.Tx, actor auth.Principal,
	requestID string, d submissionDetails) (result, error) {
	if err := s.screenLinkedSignals(ctx, tx, d.app, d.now); err != nil {
		return result{}, err
	}
	score, err := s.assessEntry(ctx, tx, d.app, d.now)
	if err != nil {
		return result{}, err
	}
	if score != nil {
		if err := insertEntryScore(ctx, tx, d.app, d.now, "submission", s.pack.Edition, *score); err != nil {
			return result{}, err
		}
	}
	if err := s.captureSubmissionChanges(ctx, tx, d.app, d.now); err != nil {
		return result{}, err
	}
	if err := s.writeHistory(ctx, tx, historyInput{
		target: d.app.Reference, revision: d.app.Revision, action: ActionSubmitted,
		metadata: d.metadata, actor: actor.ID, office: d.app.Office,
		previous: StateDraft, next: StateSubmitted, changed: []string{fieldState, fieldPackVersion},
		purpose: purposeDecision, channel: d.app.Source, requestID: requestID,
	}); err != nil {
		return result{}, err
	}
	if err := s.recordDecision(ctx, tx, decisionInput{app: d.app, action: DecisionSubmitted, actor: actor.ID, reason: "", packVersion: s.pack.Edition, now: d.now}); err != nil {
		return result{}, err
	}
	if len(d.holds) > 0 {
		if err := s.holdSubmission(ctx, tx, holdSubmissionInput{app: d.app, holds: d.holds, actor: actor.ID, packVersion: s.pack.Edition, now: d.now, requestID: requestID}); err != nil {
			return result{}, err
		}
	}
	app := d.app
	app.State = d.nextState
	app.Holds = d.holds
	app.PackVersion = s.pack.Edition
	app.Lineage = d.lineage
	app.SubmittedAt = &d.now
	app.UpdatedAt = d.now
	legalHold, err := hasOpenLegalReferral(ctx, tx, app.Reference)
	if err != nil {
		return result{}, err
	}
	if err := startOrResumeProcessing(ctx, tx, app.Reference, legalHold, d.now); err != nil {
		return result{}, err
	}
	return result{app: app}, s.checkDigitalDeadline(ctx, tx, app, string(actor.ID), requestID, d.now)
}

func createMaintenanceRequestSavepoint(ctx context.Context, tx pgx.Tx) error {
	if _, err := tx.Exec(ctx, "SAVEPOINT open_maintenance_request"); err != nil {
		return fmt.Errorf("create maintenance request savepoint: %w", err)
	}
	return nil
}

func releaseMaintenanceRequestSavepoint(ctx context.Context, tx pgx.Tx) error {
	if _, err := tx.Exec(ctx, "RELEASE SAVEPOINT open_maintenance_request"); err != nil {
		return fmt.Errorf("release maintenance request savepoint: %w", err)
	}
	return nil
}

func rollbackMaintenanceRequestSavepoint(ctx context.Context, tx pgx.Tx) error {
	if _, err := tx.Exec(ctx, "ROLLBACK TO SAVEPOINT open_maintenance_request"); err != nil {
		return fmt.Errorf("rollback maintenance request savepoint: %w", err)
	}
	return releaseMaintenanceRequestSavepoint(ctx, tx)
}

// submitWithReservation runs amendment submission side effects inside a
// savepoint so a losing concurrent submission rolls all of them back, then
// translates the database reservation guard into a conflict identifying the
// open request already holding the taxpayer reservation.
func (s *Service) submitWithReservation(ctx context.Context, tx pgx.Tx, actor auth.Principal, requestID string, app Application, req SubmitRequest, now time.Time) (result, error) {
	if err := checkCustomsVersion(ctx, tx, app.Reference, app.Office); err != nil {
		return result{}, err
	}
	contactChange, err := s.checkAmendmentChanges(ctx, tx, &app, now)
	if err != nil {
		return result{}, err
	}
	emergency := contactChange && s.pack.EmergencyContactChangesEnabled()
	if contactChange && !emergency {
		openReference, found, findErr := findOpenMaintenanceRequest(ctx, tx, app.Party)
		if findErr != nil {
			return result{}, findErr
		}
		if found {
			return result{}, refuse(app.Reference, app.Office, &openMaintenanceRequestError{reference: openReference})
		}
	}
	if err := createMaintenanceRequestSavepoint(ctx, tx); err != nil {
		return result{}, err
	}
	res, err := s.submitAmendmentInSavepoint(ctx, tx, amendmentSubmitInput{actor: actor, requestID: requestID, app: app, req: req, now: now, emergency: emergency})
	if err != nil {
		if rollbackErr := rollbackMaintenanceRequestSavepoint(ctx, tx); rollbackErr != nil {
			return result{}, rollbackErr
		}
		return result{}, s.amendmentSubmitError(ctx, tx, app, err)
	}
	if err := releaseMaintenanceRequestSavepoint(ctx, tx); err != nil {
		return result{}, err
	}
	return res, nil
}

func (s *Service) reserveMaintenance(ctx context.Context, tx pgx.Tx, app Application, now time.Time) error {
	taxpayer, found, err := loadTaxpayerByParty(ctx, tx, app.Party)
	if err != nil {
		return err
	}
	if !found {
		return nil
	}
	if err := Reserve(ctx, tx, Reservation{
		Taxpayer: taxpayer.Reference, HolderKind: ReservationHolderMaintenance, HolderID: app.Reference,
	}, now); err != nil {
		var conflict *ReservationConflictError
		if errors.As(err, &conflict) {
			if conflict.HolderKind == ReservationHolderMaintenance && conflict.ActiveID != "" {
				return refuse(app.Reference, app.Office, &openMaintenanceRequestError{reference: conflict.ActiveID})
			}
			return refuse(app.Reference, app.Office, conflict)
		}
		return err
	}
	return nil
}

func (s *Service) releaseMaintenanceReservation(ctx context.Context, tx pgx.Tx, app Application) error {
	if app.Purpose != PurposeProfileAmendment {
		return nil
	}
	return releaseReservationByHolder(ctx, tx, app.Reference)
}

func (s *Service) amendmentSubmitError(ctx context.Context, tx pgx.Tx, app Application, err error) error {
	if !isOpenMaintenanceRequestViolation(err) {
		return err
	}
	openReference, loadErr := loadOpenMaintenanceRequest(ctx, tx, app.Party)
	if loadErr != nil {
		return loadErr
	}
	return refuse(app.Reference, app.Office, &openMaintenanceRequestError{reference: openReference})
}

type amendmentSubmitInput struct {
	actor     auth.Principal
	requestID string
	app       Application
	req       SubmitRequest
	now       time.Time
	emergency bool
}

func (s *Service) submitAmendmentInSavepoint(ctx context.Context, tx pgx.Tx, in amendmentSubmitInput) (result, error) {
	actor, requestID, app, req, now, emergency := in.actor, in.requestID, in.app, in.req, in.now, in.emergency
	if !emergency {
		if err := s.reserveMaintenance(ctx, tx, app, now); err != nil {
			return result{}, err
		}
	}
	lineage, holds, err := s.submissionGate(ctx, tx, actor, requestID, app, req)
	if err != nil {
		return result{}, err
	}
	nextState := StateSubmitted
	if len(holds) > 0 {
		nextState = StateHeld
	}
	storedState, err := s.pinSubmissionState(ctx, tx, app, holds, nextState, now, emergency)
	if err != nil {
		return result{}, err
	}
	res, err := s.finishSubmission(ctx, tx, actor, requestID, submissionDetails{
		app: app, lineage: lineage, holds: holds, nextState: nextState, now: now,
	})
	if err != nil {
		return result{}, err
	}
	res, err = s.maybeAutoCommitTierOne(ctx, tx, actor, requestID, res, now, storedState)
	if err != nil {
		return result{}, err
	}
	return s.maybeAutoClearTierTwo(ctx, tx, actor, requestID, res, now, storedState)
}

// pinSubmissionState advances the application, using the emergency draft path
// when every hold is absent.
func (s *Service) pinSubmissionState(ctx context.Context, tx pgx.Tx, app Application, holds []string,
	nextState string, now time.Time, emergency bool,
) (string, error) {
	if emergency && len(holds) == 0 {
		ok, err := pinEmergencySubmission(ctx, tx,
			submissionPinInput{reference: app.Reference, revision: app.Revision, packVersion: s.pack.Edition, now: now, holds: holds, passReason: app.PassReason})
		if err != nil {
			return "", err
		}
		if !ok {
			return "", refuse(app.Reference, app.Office, domain.NewConflict(domain.ReasonStaleRevision, pointerRevision, detailApplicationStateChanged))
		}
		return StateDraft, nil
	}
	ok, err := pinSubmission(ctx, tx, submissionPinInput{office: app.Office, reference: app.Reference, revision: app.Revision, fromState: StateDraft, toState: nextState, packVersion: s.pack.Edition, now: now, holds: holds, passReason: app.PassReason})
	if err != nil {
		return "", err
	}
	if !ok {
		return "", refuse(app.Reference, app.Office, domain.NewConflict(domain.ReasonStaleRevision, pointerRevision, detailApplicationStateChanged))
	}
	return StateSubmitted, nil
}

func (s *Service) maybeAutoCommitTierOne(ctx context.Context, tx pgx.Tx, actor auth.Principal,
	requestID string, res result, now time.Time, storedState string) (result, error) {
	if len(res.app.Holds) > 0 {
		return res, nil
	}
	route, found, err := loadTierRoute(ctx, tx, res.app.Reference, res.app.Revision)
	if err != nil {
		return result{}, err
	}
	if !found || route.Tier != countrypack.ChangeTierLow || !route.OneTimeVerified {
		return res, nil
	}
	return s.autoCommitTierOne(ctx, tx, actor, requestID, res.app, now, storedState)
}

func (s *Service) submissionGate(ctx context.Context, tx pgx.Tx, actor auth.Principal, requestID string, app Application, req SubmitRequest) (string, []string, error) {
	lineage, holds, err := s.submissionGateBase(ctx, tx, actor, requestID, app, req)
	if err != nil {
		return lineage, holds, err
	}
	legalHold, err := hasOpenLegalReferral(ctx, tx, app.Reference)
	if err != nil {
		return "", nil, err
	}
	if legalHold {
		holds = addHold(holds, HoldLegalAdvice)
	}
	return lineage, holds, nil
}

func (s *Service) submissionGateBase(ctx context.Context, tx pgx.Tx, actor auth.Principal, requestID string, app Application, req SubmitRequest) (string, []string, error) {
	subject, err := subjectFromProfile(app.Kind, app.Profile)
	if err != nil {
		// There is no complete key to reserve or screen. Verification still
		// records the missing evidence and prevents this revision progressing.
		gate, checkErr := s.evaluateChecks(ctx, tx, app, actor.ID, requestID)
		return officeOr(app.Lineage, app.Reference), holdList(0, 0, gate), checkErr
	}
	switch app.Purpose {
	case party.PurposeConversion:
		if err := s.validateConversion(ctx, tx, app, s.clock.Now()); err != nil {
			return "", nil, err
		}
		return s.screenExistingParty(ctx, tx, actor, requestID, app, subject)
	case PurposeProfileAmendment:
		return s.amendmentSubmissionGate(ctx, tx, actor, requestID, app, req, subject)
	case purposeLight:
		if err := s.checkLightIdentity(ctx, tx, app, subject); err != nil {
			return "", nil, err
		}
	}
	return s.reserveAndScreen(ctx, tx, actor, requestID, app, subject)
}

func (s *Service) amendmentSubmissionGate(ctx context.Context, tx pgx.Tx, actor auth.Principal, requestID string, app Application, req SubmitRequest, subject duplicate.Subject) (string, []string, error) {
	today := localDay(s.pack, s.clock.Now())
	target, found, err := loadPartyByReference(ctx, tx, app.Party, false)
	if err != nil {
		return "", nil, err
	}
	if !found {
		return "", nil, refuse(app.Reference, app.Office, domain.NewConflict(domain.ReasonApplicationNotActive, pointerParty, detailAmendmentTargetUnavailable))
	}
	if target.Kind != app.Kind {
		return "", nil, refuse(app.Reference, app.Office, validationError(issueList{{
			Pointer: pointerKind, Reason: reasonNotAllowed, Detail: kindImmutableDetail,
		}}))
	}
	if err := requireActiveTaxpayerForAmendment(ctx, tx, target.Reference); err != nil {
		return "", nil, refuse(app.Reference, app.Office, err)
	}
	if target.Revision != app.PriorPartyRevision {
		return "", nil, refuse(app.Reference, app.Office, ErrProfileSuperseded)
	}
	if err := s.validateAmendmentIdentity(ctx, tx, app, app.Profile); err != nil {
		return "", nil, err
	}
	if err := s.recheckAmendmentSelections(ctx, tx, app, target, today); err != nil {
		return "", nil, err
	}
	walkIn, walkInRequired, err := s.validateWalkInProofs(app, req)
	if err != nil {
		return "", nil, err
	}
	now := s.clock.Now().UTC()
	plan, err := s.planAmendmentTier(ctx, tx, actor, requestID, app, req)
	if err != nil {
		return "", nil, err
	}
	if err := s.captureWalkInAuthority(ctx, tx, app, walkIn, walkInRequired, plan.bankDetailsChanged, now); err != nil {
		return "", nil, err
	}
	lineage, holds, err := s.screenExistingParty(ctx, tx, actor, requestID, app, subject)
	if err != nil {
		return "", nil, err
	}
	holds = s.amendmentReviewHolds(holds, plan)
	if _, err := s.recordAmendmentTier(ctx, tx, app, plan, now); err != nil {
		return "", nil, err
	}
	return lineage, holds, nil
}

func (s *Service) screenExistingParty(ctx context.Context, tx pgx.Tx, actor auth.Principal, requestID string, app Application, subject duplicate.Subject) (string, []string, error) {
	lineage := app.Lineage
	if lineage == "" {
		lineage = app.Reference
	}
	screening, err := s.duplicate.ScreenTx(ctx, tx, duplicate.ScreeningCommand{
		Application: app.Reference, Revision: app.Revision, Lineage: lineage,
		ExcludeParty: app.Party, SkipProfileKeys: true, Subject: subject, Actor: actor.ID, Office: app.Office, RequestID: requestID,
	})
	if err != nil {
		return "", nil, err
	}
	gate, err := s.evaluateChecks(ctx, tx, app, actor.ID, requestID)
	if err != nil {
		return "", nil, err
	}
	return lineage, holdsFromCandidates(screening.Candidates, gate), nil
}

func (s *Service) validateAmendmentIdentity(ctx context.Context, tx pgx.Tx, app Application, proposed party.Profile) error {
	if app.Party == "" || app.PriorPartyRevision < 1 {
		return refuse(app.Reference, app.Office, domain.NewConflict(domain.ReasonInvalidState, pointerParty, "amendment application is missing its target party revision"))
	}
	base, found, err := loadPartyProfile(ctx, tx, app.Party, app.PriorPartyRevision)
	if err != nil {
		return err
	}
	if !found {
		return fmt.Errorf("party profile missing for %s revision %d", app.Party, app.PriorPartyRevision)
	}
	if err := party.CheckAmendmentHistory(ctx, tx, app.Party, base, proposed); err != nil {
		return refuse(app.Reference, app.Office, err)
	}
	if issues := party.ValidateAmendmentProfile(base, proposed); len(issues) > 0 {
		return refuse(app.Reference, app.Office, &party.ValidationError{Issues: issues})
	}
	if err := s.validateLegalFormChange(ctx, tx, app.Party, base, proposed); err != nil {
		return refuse(app.Reference, app.Office, err)
	}
	return nil
}

type holdSubmissionInput struct {
	app         Application
	holds       []string
	actor       domain.PrincipalID
	packVersion string
	now         time.Time
	requestID   string
}

func (s *Service) holdSubmission(ctx context.Context, tx pgx.Tx, in holdSubmissionInput) error {
	app, holds, actor, packVersion, now, requestID := in.app, in.holds, in.actor, in.packVersion, in.now, in.requestID
	reason := strings.Join(holds, ",")
	if err := s.writeHistory(ctx, tx, historyInput{target: app.Reference, revision: app.Revision, action: ActionHeld, actor: actor, office: app.Office, previous: StateSubmitted, next: StateHeld, changed: []string{fieldState, fieldHolds}, reason: reason, purpose: purposeDecision, channel: channelService, requestID: requestID}); err != nil {
		return err
	}
	return s.recordDecision(ctx, tx, decisionInput{app: app, action: DecisionHeld, actor: actor, reason: reason, packVersion: packVersion, now: now})
}

func submissionComplete(app Application, pack *countrypack.Pack, today string, ownership issueList) (bool, error) {
	missing, invalid := party.CheckCompleteness(app.Kind, app.Purpose, app.Profile, pack, today)
	invalid = append(invalid, ownership...)
	if app.State == StateDraft && app.Purpose != party.PurposeDigitalVAT {
		missing = slices.DeleteFunc(missing, verificationInput)
	}
	if len(missing) == 0 && len(invalid) == 0 {
		return false, nil
	}
	combined := make(issueList, 0, len(missing)+len(invalid))
	combined = append(combined, missing...)
	combined = append(combined, invalid...)
	return true, validationError(combined)
}

// Get reads an application with its history and decisions, recording a
// protected read.
func (s *Service) Get(ctx context.Context, actor auth.Principal, requestID, reference string) (Application, error) {
	var out Application
	var outcomeErr error
	err := s.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		app, found, err := loadApplication(ctx, tx, reference, false)
		if err != nil {
			return err
		}
		if !found {
			outcomeErr = domain.ErrNotFound
			return s.recordReadDenied(ctx, tx, actor, auditReadInput{office: refusalOffice(actor), requestID: requestID, purpose: audit.PurposeReadDetail, targetKind: refusalTargetApplication, reason: refusalReasonNotFound})
		}
		if err := s.authorizeRead(actor, app); err != nil {
			outcomeErr = err
			return s.recordReadDenied(ctx, tx, actor, auditReadInput{office: officeOr(app.Office, refusalOffice(actor)), requestID: requestID, purpose: audit.PurposeReadDetail, targetKind: refusalTargetApplication, reason: refusalReason(err)})
		}
		if err := s.recordRead(ctx, tx, actor, auditReadInput{office: app.Office, requestID: requestID, purpose: audit.PurposeReadDetail, targetKind: refusalTargetApplication, target: app.Reference, reason: "registration_read"}); err != nil {
			return err
		}
		out = app
		return s.readEvidenceChecklist(ctx, tx, &out)
	})
	if err != nil {
		return Application{}, err
	}
	if outcomeErr != nil {
		return Application{}, outcomeErr
	}
	if err := s.hydrate(ctx, actor, &out); err != nil {
		return Application{}, err
	}
	out.applyOwnerView(string(actor.ID))
	if out.Pass != nil && actor.HasAnyRole(auth.RoleMaker, auth.RoleChecker, auth.RoleAuditor) && s.officeMatches(actor, out.Office) {
		out.PassHistory, err = audit.ReadHistory(ctx, s.store, out.Pass.Identifier)
		if err != nil {
			return Application{}, err
		}
	}
	return out, nil
}

// ReviewQueue lists submitted and held applications for the checker's office.
func (s *Service) ReviewQueue(ctx context.Context, actor auth.Principal, requestID string) ([]Application, error) {
	return s.applicationQueue(ctx, actor, requestID, auth.RoleChecker, refusalTargetQueue, listQueue)
}

// ControllerQueue lists unresolved duplicate holds for an independent checker.
func (s *Service) ControllerQueue(ctx context.Context, actor auth.Principal, requestID string) ([]Application, error) {
	return s.applicationQueue(ctx, actor, requestID, auth.RoleChecker, "controller-queue", func(ctx context.Context, db store.DBTX, office string) ([]Application, error) {
		return listControllerQueue(ctx, db, office, string(actor.ID))
	})
}

// OverdueReviews lists current review breaches in the supervisor's office.
func (s *Service) OverdueReviews(ctx context.Context, actor auth.Principal, requestID string) ([]Application, error) {
	return s.applicationQueue(ctx, actor, requestID, auth.RoleSupervisor, "overdue-reviews", listOverdueReviews)
}

func (s *Service) applicationQueue(ctx context.Context, actor auth.Principal, requestID string, role auth.Role, target string,
	list func(context.Context, store.DBTX, string) ([]Application, error)) ([]Application, error) {
	if actor.ID == "" || !actor.HasRole(role) || !s.validStaffOffice(actor) {
		var outcomeErr error
		err := s.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
			outcomeErr = domain.ErrForbidden
			return s.recordReadDenied(ctx, tx, actor, auditReadInput{office: refusalOffice(actor), requestID: requestID, purpose: audit.PurposeReadSearch, targetKind: target, reason: refusalReasonForbidden})
		})
		if err != nil {
			return nil, err
		}
		return nil, outcomeErr
	}
	var out []Application
	err := s.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		apps, err := list(ctx, tx, string(actor.Office))
		if err != nil {
			return err
		}
		if err := s.recordRead(ctx, tx, actor, auditReadInput{office: string(actor.Office), requestID: requestID, purpose: audit.PurposeReadSearch, targetKind: target, target: target, reason: "review_queue_read"}); err != nil {
			return err
		}
		out = slices.DeleteFunc(apps, func(app Application) bool {
			return !s.assignmentMatches(actor, app.Office, app.segment)
		})
		return nil
	})
	if err != nil {
		return nil, err
	}
	for index := range out {
		if err := s.hydrate(ctx, actor, &out[index]); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// ResolveCandidate records an independent checker resolution for one possible
// match and clears a Held application once every current cause is resolved.
func (s *Service) ResolveCandidate(ctx context.Context, actor auth.Principal, requestID, reference, candidateRef string, req ResolveRequest) (Application, error) {
	now := s.clock.Now().UTC()
	return s.execute(ctx, actor, requestID, purposeDecision, func(ctx context.Context, tx pgx.Tx) (result, error) {
		return s.resolveCore(ctx, tx, resolveInput{actor: actor, requestID: requestID, reference: reference, candidateRef: candidateRef, req: req, now: now})
	})
}

type resolveInput struct {
	actor        auth.Principal
	requestID    string
	reference    string
	candidateRef string
	req          ResolveRequest
	now          time.Time
}

func (s *Service) resolveCore(ctx context.Context, tx pgx.Tx, in resolveInput) (result, error) {
	actor, requestID, reference, candidateRef, req, now :=
		in.actor, in.requestID, in.reference, in.candidateRef, in.req, in.now
	app, contributors, err := s.loadForChecker(ctx, tx, actor, reference)
	if err != nil {
		return result{}, err
	}
	issues := issueList{}
	revision := parseRevisionValue(req.Revision, &issues)
	resolution, reason := parseResolution(req, &issues)
	if len(issues) > 0 {
		return result{}, refuse(app.Reference, app.Office, validationError(issues))
	}
	if revision != app.Revision {
		return result{}, refuse(app.Reference, app.Office, ErrStaleRevision)
	}
	if app.State != StateHeld {
		return result{}, refuse(app.Reference, app.Office, domain.NewConflict(domain.ReasonInvalidState, pointerState, "application is not held"))
	}
	subject, err := subjectFromProfile(app.Kind, app.Profile)
	if err != nil {
		return result{}, refuse(app.Reference, app.Office, err)
	}
	if _, err := s.duplicate.ResolveTx(ctx, tx, duplicate.ResolveCommand{
		Subject: subject, Lineage: app.Lineage, ExcludeParty: app.Party,
		Application: app.Reference, Revision: app.Revision, CandidateReference: candidateRef,
		Resolution: resolution, Reason: reason, Actor: actor, Contributors: contributors, RequestID: requestID,
	}); err != nil {
		if isRefusal(err) {
			return result{}, refuseSilent(refusalTargetDecision, app.Office, err)
		}
		return result{}, err
	}
	open, confirmed, err := candidateCountsTx(ctx, tx, app.Reference, app.Revision)
	if err != nil {
		return result{}, err
	}
	gate, err := s.evaluateChecks(ctx, tx, app, actor.ID, requestID)
	if err != nil {
		return result{}, err
	}
	holds := preserveReviewHolds(app.Holds, holdList(open, confirmed, gate))
	if err := s.applyHoldsAfterResolution(ctx, tx, &app, holds, actor.ID, requestID, now); err != nil {
		return result{}, err
	}
	return result{app: app}, nil
}

func parseResolution(req ResolveRequest, issues *issueList) (string, string) {
	resolution := ""
	if req.Resolution == nil {
		issues.add("/resolution", reasonMissing, "resolution is required")
	} else {
		switch strings.TrimSpace(*req.Resolution) {
		case duplicate.ResolutionDistinct, duplicate.ResolutionConfirmed:
			resolution = strings.TrimSpace(*req.Resolution)
		default:
			issues.add("/resolution", reasonUnknownCode, "resolution must be distinct or confirmed")
		}
	}
	reason := parseRequiredReason(req.Reason, issues)
	return resolution, reason
}

func (s *Service) applyHoldsAfterResolution(ctx context.Context, tx pgx.Tx, app *Application, holds []string, actor domain.PrincipalID, requestID string, now time.Time) error {
	if len(holds) == 0 {
		event, ok := Transition(StateHeld, StateSubmitted)
		if !ok {
			return domain.NewConflict(domain.ReasonInvalidState, pointerState, "application cannot return to submitted")
		}
		updated, err := updateApplicationState(ctx, tx, applicationStateInput{reference: app.Reference, revision: app.Revision, fromState: StateHeld, toState: StateSubmitted, holds: nil, now: now})
		if err != nil {
			return err
		}
		if !updated {
			return domain.NewConflict(domain.ReasonStaleRevision, pointerRevision, detailApplicationStateChanged)
		}
		if err := s.writeHistory(ctx, tx, historyInput{target: app.Reference, revision: app.Revision, action: event.Action, actor: actor, office: app.Office, previous: event.PreviousState, next: event.NextState, changed: event.ChangedFields, reason: allCurrentCausesClearedReason, purpose: purposeDecision, channel: channelStaff, requestID: requestID}); err != nil {
			return err
		}
		if err := s.recordDecision(ctx, tx, decisionInput{app: *app, action: DecisionSubmitted, actor: actor, reason: allCurrentCausesClearedReason, packVersion: app.PackVersion, now: now}); err != nil {
			return err
		}
		app.State = StateSubmitted
		app.Holds = []string{}
		app.UpdatedAt = now
		return nil
	}
	updated, err := updateApplicationState(ctx, tx, applicationStateInput{reference: app.Reference, revision: app.Revision, fromState: StateHeld, toState: StateHeld, holds: holds, now: now})
	if err != nil {
		return err
	}
	if !updated {
		return domain.NewConflict(domain.ReasonStaleRevision, pointerRevision, detailApplicationStateChanged)
	}
	app.Holds = holds
	app.UpdatedAt = now
	return nil
}

// Withdraw cancels a draft or in-flight submission, releasing any pending
// identity reservation while retaining the record and its history.
func (s *Service) Withdraw(ctx context.Context, actor auth.Principal, requestID, reference string, req ReasonRequest) (Application, error) {
	now := s.clock.Now().UTC()
	return s.execute(ctx, actor, requestID, purposeDecision, func(ctx context.Context, tx pgx.Tx) (result, error) {
		return s.withdrawCore(ctx, tx, actor, requestID, reference, req, now)
	})
}

func (s *Service) withdrawCore(ctx context.Context, tx pgx.Tx, actor auth.Principal, requestID, reference string, req ReasonRequest, now time.Time) (result, error) {
	app, err := s.loadForWrite(ctx, tx, actor, reference)
	if err != nil {
		return result{}, err
	}
	issues := issueList{}
	revision := parseRevisionValue(req.Revision, &issues)
	reason := parseRequiredReason(req.Reason, &issues)
	if len(issues) > 0 {
		return result{}, refuse(app.Reference, app.Office, validationError(issues))
	}
	if revision != app.Revision {
		return result{}, refuse(app.Reference, app.Office, ErrStaleRevision)
	}
	event, ok := Transition(app.State, StateCancelled)
	if !ok {
		return result{}, refuse(app.Reference, app.Office, domain.NewConflict(domain.ReasonApplicationStateRefused, pointerState, "application cannot be cancelled in its current state"))
	}
	if _, err := s.duplicate.ReleaseApplicationTx(ctx, tx, duplicate.TransitionCommand{
		Application: app.Reference, Revision: 0, Reason: reason,
		Actor: actor.ID, Office: app.Office, RequestID: requestID,
	}); err != nil && !errors.Is(err, domain.ErrNotFound) {
		if isRefusal(err) {
			return result{}, refuse(app.Reference, app.Office, err)
		}
		return result{}, err
	}
	updated, err := updateApplicationState(ctx, tx, applicationStateInput{reference: app.Reference, revision: app.Revision, fromState: app.State, toState: StateCancelled, holds: nil, now: now})
	if err != nil {
		return result{}, err
	}
	if !updated {
		return result{}, refuse(app.Reference, app.Office, domain.NewConflict(domain.ReasonStaleRevision, pointerRevision, detailApplicationStateChanged))
	}
	if err := s.writeHistory(ctx, tx, historyInput{target: app.Reference, revision: app.Revision, action: event.Action, actor: actor.ID, office: app.Office, previous: event.PreviousState, next: event.NextState, changed: event.ChangedFields, reason: reason, purpose: purposeDecision, channel: app.Source, requestID: requestID}); err != nil {
		return result{}, err
	}
	if err := s.recordDecision(ctx, tx, decisionInput{app: app, action: DecisionWithdrawn, actor: actor.ID, reason: reason, packVersion: app.PackVersion, now: now}); err != nil {
		return result{}, err
	}
	if err := s.releaseMaintenanceReservation(ctx, tx, app); err != nil {
		return result{}, err
	}
	if err := stopProcessingClock(ctx, tx, app.Reference, now); err != nil {
		return result{}, err
	}
	app.State = StateCancelled
	app.Holds = []string{}
	app.UpdatedAt = now
	return result{app: app}, nil
}

// Return sends a submitted or held submission back for correction with a
// reason, keeping any pending identity reservation.
func (s *Service) Return(ctx context.Context, actor auth.Principal, requestID, reference string, req ReasonRequest) (Application, error) {
	now := s.clock.Now().UTC()
	return s.execute(ctx, actor, requestID, purposeDecision, func(ctx context.Context, tx pgx.Tx) (result, error) {
		return s.reviewCore(ctx, tx, reviewInput{actor: actor, requestID: requestID, reference: reference, req: req, toState: StateReturned, now: now})
	})
}

type rejectRequest struct {
	ReasonRequest
	LinkCandidate *string `json:"link_candidate"`
}

func (s *Service) reject(ctx context.Context, actor auth.Principal, requestID, reference string, req rejectRequest) (Application, error) {
	now := s.clock.Now().UTC()
	return s.execute(ctx, actor, requestID, purposeDecision, func(ctx context.Context, tx pgx.Tx) (result, error) {
		return s.reviewCore(ctx, tx, reviewInput{actor: actor, requestID: requestID, reference: reference, req: req.ReasonRequest, linkCandidate: req.LinkCandidate, toState: StateRejected, now: now})
	})
}

type reviewInput struct {
	linkCandidate *string
	actor         auth.Principal
	requestID     string
	reference     string
	req           ReasonRequest
	toState       string
	now           time.Time
}

func (s *Service) reviewCore(ctx context.Context, tx pgx.Tx, in reviewInput) (result, error) {
	actor, requestID, reference, req, toState, now :=
		in.actor, in.requestID, in.reference, in.req, in.toState, in.now
	app, _, err := s.loadReviewer(ctx, tx, actor, reference, true)
	if err != nil {
		return result{}, err
	}
	issues := issueList{}
	revision := parseRevisionValue(req.Revision, &issues)
	reason := parseRequiredReason(req.Reason, &issues)
	if len(issues) > 0 {
		return result{}, refuse(app.Reference, app.Office, validationError(issues))
	}
	if revision != app.Revision {
		return result{}, refuse(app.Reference, app.Office, ErrStaleRevision)
	}
	event, ok := Transition(app.State, toState)
	if !ok {
		return result{}, refuse(app.Reference, app.Office, domain.NewConflict(domain.ReasonApplicationStateRefused, pointerState, "application state does not allow this decision"))
	}
	if toState == StateRejected {
		if err := s.prepareRejection(ctx, tx, app, in, reason); err != nil {
			return result{}, err
		}
	}
	if err := s.commitReviewState(ctx, tx, reviewCommitInput{actor: actor, requestID: requestID, app: app, event: event, toState: toState, reason: reason, now: now}); err != nil {
		return result{}, err
	}
	app.State = toState
	app.Holds = []string{}
	app.UpdatedAt = now
	return result{app: app}, nil
}

func (s *Service) checkDispositions(ctx context.Context, tx pgx.Tx, app Application, actor domain.PrincipalID) error {
	err := s.duplicate.CheckDispositionsTx(ctx, tx, app.Reference, app.Revision, actor)
	if isRefusal(err) {
		return refuse(app.Reference, app.Office, err)
	}
	return err
}

func (s *Service) prepareRejection(ctx context.Context, tx pgx.Tx, app Application, in reviewInput, reason string) error {
	if err := s.checkDispositions(ctx, tx, app, in.actor.ID); err != nil {
		return err
	}
	if app.targetsExistingParty() {
		if in.linkCandidate != nil {
			return refuse(app.Reference, app.Office, domain.NewConflict(domain.ReasonNotAllowed, "/link_candidate", "an application targeting an existing party cannot link a duplicate candidate"))
		}
		return nil
	}
	var link duplicateLink
	if in.linkCandidate != nil {
		var err error
		link, err = loadDuplicateLink(ctx, tx, app, *in.linkCandidate)
		if errors.Is(err, pgx.ErrNoRows) {
			return refuse(app.Reference, app.Office, domain.NewConflict(domain.ReasonNotAllowed, "/link_candidate", "candidate link is not available for this application"))
		}
		if err != nil {
			return err
		}
	}
	if err := s.rejectExistingPartyTx(ctx, tx, in.actor, in.requestID, app, reason); err != nil {
		return err
	}
	if in.linkCandidate != nil {
		return insertDuplicateLink(ctx, tx, app, link, in.actor.ID, reason, in.now)
	}
	return nil
}

func (s *Service) rejectExistingPartyTx(ctx context.Context, tx pgx.Tx, actor auth.Principal,
	requestID string, app Application, reason string,
) error {
	exact, err := hasExactHold(ctx, tx, app)
	if err != nil {
		return err
	}
	cmd := duplicate.TransitionCommand{
		Application: app.Reference, Revision: app.Revision, Reason: reason,
		Actor: actor.ID, Office: app.Office, RequestID: requestID,
	}
	if exact {
		// The losing key has no reservation. Release only a retained key
		// from an earlier revision of this application, if any.
		cmd.Revision = 0
		_, err = s.duplicate.ReleaseApplicationTx(ctx, tx, cmd)
		if errors.Is(err, domain.ErrNotFound) {
			return nil
		}
	} else {
		_, err = s.duplicate.RejectApplicationTx(ctx, tx, cmd)
	}
	if err != nil {
		if isRefusal(err) {
			return refuse(app.Reference, app.Office, err)
		}
		return err
	}
	return nil
}

type reviewCommitInput struct {
	actor     auth.Principal
	requestID string
	app       Application
	event     Event
	toState   string
	reason    string
	now       time.Time
}

func (s *Service) commitReviewState(ctx context.Context, tx pgx.Tx, in reviewCommitInput) error {
	actor, requestID, app, event, toState, reason, now :=
		in.actor, in.requestID, in.app, in.event, in.toState, in.reason, in.now
	updated, err := updateApplicationState(ctx, tx, applicationStateInput{reference: app.Reference, revision: app.Revision, fromState: app.State, toState: toState, holds: nil, now: now})
	if err != nil {
		return err
	}
	if !updated {
		return refuse(app.Reference, app.Office, domain.NewConflict(domain.ReasonStaleRevision, pointerRevision, detailApplicationStateChanged))
	}
	history := historyInput{target: app.Reference, revision: app.Revision, action: event.Action, actor: actor.ID, office: app.Office,
		previous: event.PreviousState, next: event.NextState, changed: event.ChangedFields, reason: reason, purpose: purposeDecision, channel: channelStaff, requestID: requestID}
	if toState == StateReturned && (slices.Contains(app.Holds, HoldPossibleMatch) || slices.Contains(app.Holds, HoldPossibleMatchConfirmed)) {
		signature, signErr := s.duplicate.SignEvidenceRequest(app.Reference, app.Revision, actor.ID, reason)
		if signErr != nil {
			return signErr
		}
		history.metadata = map[string]any{"evidence_signature": signature}
	}
	if err := s.writeHistory(ctx, tx, history); err != nil {
		return err
	}
	decisionAction := DecisionReturned
	if toState == StateRejected {
		decisionAction = DecisionRejected
		if err := s.releaseMaintenanceReservation(ctx, tx, app); err != nil {
			return err
		}
	}
	if err := s.recordDecision(ctx, tx, decisionInput{app: app, action: decisionAction, actor: actor.ID, reason: reason, packVersion: app.PackVersion, now: now}); err != nil {
		return err
	}
	return reviewProcessingClock(ctx, tx, app, toState, now)
}

// Revise retains a new draft revision for an owner correction. A rejected
// application requires a reason and stays in its original lineage.
func (s *Service) Revise(ctx context.Context, actor auth.Principal, requestID, reference string, req ReviseRequest) (Application, error) {
	now := s.clock.Now().UTC()
	today := localDay(s.pack, now)
	return s.execute(ctx, actor, requestID, purposeRevision, func(ctx context.Context, tx pgx.Tx) (result, error) {
		return s.reviseCore(ctx, tx, reviseInput{actor: actor, requestID: requestID, reference: reference, req: req, now: now, today: today})
	})
}

func (s *Service) validateReviseRequest(app Application, req ReviseRequest, today string) (string, party.Profile, []countrypack.TaxChoice, error) {
	issues := issueList{}
	revision := parseRevisionValue(req.Revision, &issues)
	reason := parseReviseReason(app.State, req.Reason, &issues)
	if len(req.Profile) == 0 || string(req.Profile) == "null" {
		issues.add("/profile", reasonMissing, "profile is required")
	}
	if len(issues) > 0 {
		return "", party.Profile{}, nil, refuse(app.Reference, app.Office, validationError(issues))
	}
	if revision != app.Revision {
		return "", party.Profile{}, nil, refuse(app.Reference, app.Office, ErrStaleRevision)
	}
	if !reviseStateAllowed(app.State) {
		return "", party.Profile{}, nil, refuse(app.Reference, app.Office, domain.NewConflict(domain.ReasonApplicationStateRefused, pointerState, "application state does not allow revision"))
	}
	profile, err := s.parseAndValidateReviseProfile(app, req.Profile, today)
	if err != nil {
		return "", party.Profile{}, nil, err
	}
	choices, err := s.validateReviseSelections(app, req.Selections, profile, today)
	if err != nil {
		return "", party.Profile{}, nil, err
	}
	return reason, profile, choices, nil
}

func parseReviseReason(state string, raw *string, issues *issueList) string {
	if state == StateRejected {
		return parseRequiredReason(raw, issues)
	}
	return parseOptionalReason(raw, issues)
}

func (s *Service) parseAndValidateReviseProfile(app Application, raw json.RawMessage, today string) (party.Profile, error) {
	profile, parseIssues := party.ParseProfile(raw, s.pack)
	parseIssues = append(parseIssues, profile.PreserveEID(app.Profile)...)
	if len(parseIssues) > 0 {
		return party.Profile{}, refuse(app.Reference, app.Office, &party.ValidationError{Issues: parseIssues})
	}
	invalid := party.ValidateProfile(app.Kind, app.Purpose, &profile, s.pack, today)
	if len(invalid) > 0 {
		return party.Profile{}, refuse(app.Reference, app.Office, &party.ValidationError{Issues: invalid})
	}
	return profile, nil
}

func (s *Service) validateReviseSelections(app Application, raw *[]countrypack.TaxChoice, profile party.Profile, today string) ([]countrypack.TaxChoice, error) {
	choices := app.Selections
	if raw != nil {
		choices = *raw
	}
	if len(choices) > 0 {
		if !party.AllowsSelections(app.Purpose, choices) {
			return nil, refuse(app.Reference, app.Office, validationError(issueList{{
				Pointer: selectionPointer, Reason: reasonNotAllowed, Detail: party.SelectionPurposeDetail,
			}}))
		}
		var normalized []countrypack.TaxChoice
		var selectionIssues []party.FieldIssue
		if app.Compulsory != nil {
			normalized, _, selectionIssues = party.ValidateCompulsoryTaxChoices(profile, choices, s.pack, app.Compulsory.StatutoryStart, today, s.evalOptions()...)
		} else {
			normalized, _, selectionIssues = party.ValidateTaxChoices(profile, choices, s.pack, today, app.Purpose != PurposeProfileAmendment, s.evalOptions()...)
		}
		if len(selectionIssues) > 0 {
			return nil, refuse(app.Reference, app.Office, validationError(issueList(selectionIssues)))
		}
		choices = normalized
	}
	if choices == nil {
		choices = []countrypack.TaxChoice{}
	}
	return choices, nil
}

func reviseStateAllowed(state string) bool {
	switch state {
	case StateDraft, StateReturned, StateRejected:
		return true
	default:
		return false
	}
}

type reviseInput struct {
	actor     auth.Principal
	requestID string
	reference string
	req       ReviseRequest
	now       time.Time
	today     string
}

func (s *Service) validateRevisionTx(ctx context.Context, tx pgx.Tx, app Application, profile party.Profile, today string) error {
	if err := party.CheckSpouseLink(ctx, tx, profile, app.Party); err != nil {
		return refuse(app.Reference, app.Office, err)
	}
	if app.Purpose == PurposeProfileAmendment {
		return s.validateAmendmentRevise(ctx, tx, app, profile, today)
	}
	if app.State != StateRejected || app.Purpose != purposeFull || app.Owner == "" {
		return nil
	}
	err := party.CheckFullOpeningTx(ctx, tx, app.Owner)
	if errors.Is(err, domain.ErrConflict) {
		return refuse(app.Reference, app.Office, err)
	}
	return err
}

func (s *Service) reviseCore(ctx context.Context, tx pgx.Tx, in reviseInput) (result, error) {
	actor, requestID, reference, req, now, today :=
		in.actor, in.requestID, in.reference, in.req, in.now, in.today
	app, err := s.loadForWrite(ctx, tx, actor, reference)
	if err != nil {
		return result{}, err
	}
	reason, profile, selections, err := s.validateReviseRequest(app, req, today)
	if err != nil {
		return result{}, err
	}
	if err := s.validateRevisionTx(ctx, tx, app, profile, today); err != nil {
		return result{}, err
	}
	if err := profile.ProtectOwnership(s.protectedKey, app.Profile.OwnershipCipher); err != nil {
		return result{}, err
	}
	nextRevision := app.Revision + 1
	changed := changedProfileFields(app.Profile, profile)
	draft := party.Draft{
		Kind: app.Kind, State: app.State, Source: app.Source, SubjectParty: app.Party, Office: app.Office,
		Profile: app.Profile, SubmittedAt: app.SubmittedAt,
	}
	app.Office, changed = draft.RevisedOffice(s.pack, profile, changed)
	updated, err := reviseApplication(ctx, tx, applicationRevisionInput{
		office: app.Office, reference: app.Reference, expectedRevision: app.Revision, nextRevision: nextRevision,
		selections: selections, fromState: app.State, now: now,
	})
	if err != nil {
		return result{}, err
	}
	if !updated {
		return result{}, refuse(app.Reference, app.Office, domain.NewConflict(domain.ReasonStaleRevision, pointerRevision, "application revision changed concurrently"))
	}
	if err := insertApplicationVersion(ctx, tx, app.Reference, nextRevision, profile, now); err != nil {
		return result{}, err
	}
	if err := addContributor(ctx, tx, app.Reference, string(actor.ID)); err != nil {
		return result{}, err
	}
	action := ActionRevised
	previous := app.State
	if app.State != StateDraft {
		event, ok := Transition(app.State, StateDraft)
		if !ok {
			return result{}, refuse(app.Reference, app.Office, domain.NewConflict(domain.ReasonApplicationStateRefused, pointerState, "application state does not allow revision"))
		}
		action = event.Action
		previous = event.PreviousState
		changed = append([]string{fieldState}, changed...)
	}
	if err := s.writeHistory(ctx, tx, historyInput{target: app.Reference, revision: nextRevision, action: action, actor: actor.ID, office: app.Office, previous: previous, next: StateDraft, changed: changed, reason: reason, purpose: purposeRevision, channel: app.Source, requestID: requestID}); err != nil {
		return result{}, err
	}
	decisionApp := app
	decisionApp.Revision = nextRevision
	if err := s.recordDecision(ctx, tx, decisionInput{app: decisionApp, action: DecisionRevised, actor: actor.ID, reason: reason, packVersion: app.PackVersion, now: now}); err != nil {
		return result{}, err
	}
	app.Revision = nextRevision
	app.State = StateDraft
	app.Holds = []string{}
	app.Profile = profile
	app.Selections = selections
	app.UpdatedAt = now
	return result{app: app}, nil
}

// Approve rechecks the submitted revision and atomically approves and
// completes a full registration with a live party, TIN and active taxpayer.
func (s *Service) Approve(ctx context.Context, actor auth.Principal, requestID, reference string, req ApproveRequest) (Application, error) {
	now := s.clock.Now().UTC()
	return s.execute(ctx, actor, requestID, purposeDecision, func(ctx context.Context, tx pgx.Tx) (result, error) {
		return s.approveCore(ctx, tx, actor, requestID, reference, req, now)
	})
}

type approvalPreparation struct {
	reason         string
	effectiveDate  string
	tierTwoReview  bool
	reviewEvidence []string
}

func (s *Service) prepareApproval(ctx context.Context, tx pgx.Tx, actor auth.Principal, app Application,
	req ApproveRequest, now time.Time) (approvalPreparation, error) {
	revision, reason, effectiveDate, err := parseApproveRequest(req)
	if err != nil {
		return approvalPreparation{}, refuse(app.Reference, app.Office, err)
	}
	if revision != app.Revision {
		return approvalPreparation{}, refuse(app.Reference, app.Office, ErrStaleRevision)
	}
	if err := s.requireReviewedEvidence(ctx, tx, app.Reference, app.Revision, app.Reference); err != nil {
		return approvalPreparation{}, refuse(app.Reference, app.Office, err)
	}
	tierTwoReview, reviewEvidence, err := s.authorizeTierTwoApproval(ctx, tx, actor, app, req)
	if err != nil {
		return approvalPreparation{}, err
	}
	if app.PackVersion != s.pack.Edition {
		return approvalPreparation{}, refuse(app.Reference, app.Office, domain.NewConflict(domain.ReasonPackEditionNotEffective, "/pack_version", "pack edition is no longer effective"))
	}
	if err := s.validateApprovalPurpose(ctx, tx, app, now); err != nil {
		return approvalPreparation{}, err
	}
	if app.Purpose == PurposeProfileAmendment {
		if err := s.precheckAmendmentAuthority(ctx, tx, app, req.BankConfirmationReference); err != nil {
			return approvalPreparation{}, err
		}
	}
	if app.Compulsory != nil || app.Purpose == party.PurposeDigitalVAT {
		if err := s.requireIndependentApproval(ctx, tx, app, actor.ID); err != nil {
			return approvalPreparation{}, err
		}
	}
	return approvalPreparation{
		reason: reason, effectiveDate: effectiveDate,
		tierTwoReview: tierTwoReview, reviewEvidence: reviewEvidence,
	}, nil
}

func (s *Service) authorizeTierTwoApproval(ctx context.Context, tx pgx.Tx, actor auth.Principal,
	app Application, req ApproveRequest) (bool, []string, error) {
	route, found, err := loadApprovalTierRoute(ctx, tx, app)
	if err != nil {
		return false, nil, err
	}
	if err := s.checkLegalApproval(ctx, tx, app, route); err != nil {
		return false, nil, err
	}
	tierTwoReview := found && route.Tier == countrypack.ChangeTierMedium &&
		route.RegistryCheckOutcome != CheckOutcomePassed && route.ClearanceSource == ""
	if err := checkReviewState(ctx, tx, app, tierTwoReview); err != nil {
		return false, nil, err
	}
	if !tierTwoReview {
		return false, nil, nil
	}
	if err := s.requireIndependentApproval(ctx, tx, app, actor.ID); err != nil {
		return false, nil, err
	}
	evidence, err := parseTierTwoReviewEvidence(req)
	if err != nil {
		return false, nil, refuse(app.Reference, app.Office, err)
	}
	return true, evidence, nil
}

func (s *Service) loadForApproval(ctx context.Context, tx pgx.Tx, actor auth.Principal, reference string) (Application, error) {
	app, _, err := s.loadReviewer(ctx, tx, actor, reference, true)
	if err != nil {
		return Application{}, err
	}
	return app, s.checkDispositions(ctx, tx, app, actor.ID)
}

func (s *Service) approveCore(ctx context.Context, tx pgx.Tx, actor auth.Principal, requestID, reference string, req ApproveRequest, now time.Time) (result, error) {
	app, err := s.loadForApproval(ctx, tx, actor, reference)
	if err != nil {
		return result{}, err
	}
	preparation, err := s.prepareApproval(ctx, tx, actor, app, req, now)
	if err != nil {
		return result{}, err
	}
	score, err := s.assessApproval(ctx, tx, actor, app, now)
	if err != nil {
		return result{}, err
	}
	holds, err := s.approvalHolds(ctx, tx, app, actor, requestID)
	if err != nil {
		return result{}, err
	}
	if len(holds) > 0 {
		if app.escalatedBy != "" {
			holds = addHold(holds, HoldSeniorReview)
		}
		return s.holdApproval(ctx, tx, app, holds, actor.ID, now, requestID)
	}
	if app.escalatedBy != "" && app.partialApprover == "" && s.pack.SeniorReview.DualSignOff[app.Purpose] {
		return s.partialApproval(ctx, tx, app, actor.ID, requestID, preparation.reason)
	}
	completion := completionContext{
		actor: actor.ID, reason: preparation.reason, now: now, requestID: requestID,
		confirmation: req.BankConfirmationReference, effectiveDate: preparation.effectiveDate,
		storedState: app.State,
	}
	if preparation.tierTwoReview {
		completion.clearanceSource = ClearanceSourceIndependentReview
		completion.reviewer = string(actor.ID)
		completion.reviewEvidence = preparation.reviewEvidence
		if strings.TrimSpace(completion.reason) == "" {
			completion.reason = "cleared by independent review with documentary evidence"
		}
	}
	out, err := s.completeApprovalWithConfirmation(ctx, tx, app, completion)
	if err != nil || score == nil {
		return out, err
	}
	return out, insertEntryScore(ctx, tx, app, now, "approval", s.pack.Edition, *score)
}

func (s *Service) approvalHolds(ctx context.Context, tx pgx.Tx, app Application, actor auth.Principal, requestID string) ([]string, error) {
	subject, err := subjectFromProfile(app.Kind, app.Profile)
	if err != nil {
		return nil, refuse(app.Reference, app.Office, validationError(issueList{{Pointer: profilePointer, Reason: "invalid", Detail: "profile has no complete identity"}}))
	}
	approval := duplicate.ApprovalCommand{
		Application: app.Reference, Revision: app.Revision, Lineage: app.Lineage,
		Subject: subject, Actor: actor.ID, Office: app.Office, RequestID: requestID,
	}
	if app.targetsExistingParty() {
		approval.ExcludeParty = app.Party
	}
	if app.Purpose == PurposeProfileAmendment {
		approval.SkipProfileKeys = true
	}
	check, err := s.duplicate.CheckApprovalTx(ctx, tx, approval)
	if errors.Is(err, duplicate.ErrDuplicateIdentity) {
		var screening duplicate.Screening
		screening, err = s.duplicate.ScreenExactTx(ctx, tx, duplicate.ScreeningCommand(approval))
		check.Candidates = screening.Candidates
	}
	if err != nil {
		return nil, err
	}
	gate, err := s.evaluateChecks(ctx, tx, app, actor.ID, requestID)
	if err != nil {
		return nil, err
	}
	open, confirmed := candidateCounts(check.Candidates)
	holds := holdList(open, confirmed, gate)
	if check.NewCandidates > 0 && slices.ContainsFunc(check.Candidates, duplicate.Candidate.ContactSignal) {
		holds = addHold(holds, HoldPossibleMatch)
	}
	return holds, nil
}

func loadApprovalTierRoute(ctx context.Context, tx pgx.Tx, app Application) (TierRouting, bool, error) {
	if app.Purpose != PurposeProfileAmendment {
		return TierRouting{}, false, nil
	}
	return loadTierRoute(ctx, tx, app.Reference, app.Revision)
}

func (s *Service) validateApprovalPurpose(ctx context.Context, tx pgx.Tx, app Application, now time.Time) error {
	if app.Kind == "organisation" {
		if err := s.validateEntryProfile(app, now); err != nil {
			return err
		}
	}
	switch app.Purpose {
	case party.PurposeConversion:
		if err := s.validateEntryProfile(app, now); err != nil {
			return err
		}
		return s.validateConversion(ctx, tx, app, now)
	case PurposeProfileAmendment:
		return s.validateAmendmentApproval(ctx, tx, app, localDay(s.pack, now))
	case purposeLight:
		return s.validateEntryProfile(app, now)
	default:
		var records countrypack.VATRecords
		_, err := s.onboardingTypeChoices(app, now, records.Capture)
		if writeErr := s.recordVAT(ctx, tx, app.Reference, vatApproval, vatInput{app.Reference, app.Revision}, records); writeErr != nil {
			return writeErr
		}
		return err
	}
}

func (s *Service) holdApproval(ctx context.Context, tx pgx.Tx, app Application, holds []string, actor domain.PrincipalID, now time.Time, requestID string) (result, error) {
	updated, err := updateApplicationState(ctx, tx, applicationStateInput{reference: app.Reference, revision: app.Revision, fromState: app.State, toState: StateHeld, holds: holds, now: now})
	if err != nil {
		return result{}, err
	}
	if !updated {
		return result{}, refuse(app.Reference, app.Office, domain.NewConflict(domain.ReasonStaleRevision, pointerRevision, detailApplicationStateChanged))
	}
	reason := strings.Join(holds, ",")
	if err := s.writeHistory(ctx, tx, historyInput{target: app.Reference, revision: app.Revision, action: ActionHeld, actor: actor, office: app.Office, previous: app.State, next: StateHeld, changed: []string{fieldState, fieldHolds}, reason: reason, purpose: purposeDecision, channel: channelService, requestID: requestID}); err != nil {
		return result{}, err
	}
	if err := s.recordDecision(ctx, tx, decisionInput{app: app, action: DecisionHeld, actor: actor, reason: reason, packVersion: app.PackVersion, now: now}); err != nil {
		return result{}, err
	}
	app.State = StateHeld
	app.Holds = holds
	app.UpdatedAt = now
	reasonCode, detail := domain.ReasonApplicationHeld, "application is held for review"
	if slices.Contains(holds, HoldPossibleMatch) || slices.Contains(holds, HoldPossibleMatchConfirmed) {
		reasonCode, detail = domain.ReasonDuplicateHold, "application is held for duplicate review"
	}
	return result{}, refuse(app.Reference, app.Office, domain.NewConflict(reasonCode, "/holds", detail))
}

func (s *Service) validateAmendmentApproval(ctx context.Context, tx pgx.Tx, app Application, today string) error {
	target, found, err := loadPartyByReference(ctx, tx, app.Party, false)
	if err != nil {
		return err
	}
	if !found {
		return refuse(app.Reference, app.Office, domain.NewConflict(domain.ReasonApplicationNotActive, pointerParty, detailAmendmentTargetUnavailable))
	}
	if target.Kind != app.Kind {
		return refuse(app.Reference, app.Office, validationError(issueList{{
			Pointer: pointerKind, Reason: reasonNotAllowed, Detail: kindImmutableDetail,
		}}))
	}
	if err := requireActiveTaxpayerForAmendment(ctx, tx, target.Reference); err != nil {
		return refuse(app.Reference, app.Office, err)
	}
	if target.Revision != app.PriorPartyRevision {
		return refuse(app.Reference, app.Office, ErrProfileSuperseded)
	}
	if err := s.validateAmendmentIdentity(ctx, tx, app, app.Profile); err != nil {
		return err
	}
	return s.recheckAmendmentSelections(ctx, tx, app, target, today)
}

func (s *Service) validateAmendmentRevise(ctx context.Context, tx pgx.Tx, app Application, profile party.Profile, today string) error {
	if err := s.validateAmendmentIdentity(ctx, tx, app, profile); err != nil {
		return err
	}
	if app.Source == sourceAssisted && party.BankChanged(app.Profile, profile) {
		if _, err := s.requireBankMandate(ctx, tx, app); err != nil {
			return err
		}
	}
	target, found, err := loadPartyByReference(ctx, tx, app.Party, false)
	if err != nil {
		return err
	}
	if !found {
		return refuse(app.Reference, app.Office, domain.NewConflict(domain.ReasonApplicationNotActive, pointerParty, detailAmendmentTargetUnavailable))
	}
	if target.Kind != app.Kind {
		return refuse(app.Reference, app.Office, validationError(issueList{{
			Pointer: pointerKind, Reason: reasonNotAllowed, Detail: kindImmutableDetail,
		}}))
	}
	if err := requireActiveTaxpayerForAmendment(ctx, tx, target.Reference); err != nil {
		return refuse(app.Reference, app.Office, err)
	}
	proposed := app
	proposed.Profile = profile
	return s.recheckAmendmentSelections(ctx, tx, proposed, target, today)
}

func (s *Service) recheckAmendmentSelections(ctx context.Context, tx pgx.Tx, app Application, target partyRecord, today string) error {
	selections, err := loadApplicationSelections(ctx, tx, target.Application)
	if err != nil {
		return err
	}
	opts := append(s.evalOptions(), countrypack.ForProfileAmendment)
	var records countrypack.VATRecords
	issues := party.RecheckTaxChoices(app.Profile, selections, s.pack, today, append(opts, records.Capture)...)
	if err := s.recordVAT(ctx, tx, app.Reference, "amendment", vatInput{app.Reference, app.Revision}, records); err != nil {
		return err
	}
	if len(issues) > 0 {
		return refuse(app.Reference, app.Office, validationError(issueList(issues)))
	}
	return nil
}

func (s *Service) onboardingTypeChoices(app Application, now time.Time, opts ...countrypack.EvalOption) ([]countrypack.TaxChoice, error) {
	if app.Purpose == party.PurposeDigitalVAT {
		return []countrypack.TaxChoice{{Type: countrypack.TaxTypeVAT}}, nil
	}
	if !app.acceptsSelections() || len(app.Selections) == 0 {
		return nil, nil
	}
	normalized, _, issues := s.validateOnboardingSelections(app, localDay(s.pack, now), opts...)
	if len(issues) > 0 {
		return nil, refuse(app.Reference, app.Office, validationError(issueList(issues)))
	}
	return normalized, nil
}

type onboardingTypesInput struct {
	app            Application
	taxpayer       TINRecord
	requestedTypes []countrypack.TaxChoice
	actor          domain.PrincipalID
	now            time.Time
	requestID      string
}

func (s *Service) carryOnboardingTypeRequests(ctx context.Context, tx pgx.Tx, in onboardingTypesInput) error {
	app, taxpayer, requestedTypes, actor, now, requestID :=
		in.app, in.taxpayer, in.requestedTypes, in.actor, in.now, in.requestID
	today := localDay(s.pack, now)
	if err := s.recordTaxpayerActivity(ctx, tx, taxpayerActivityInput{
		taxpayerRef: taxpayer.Reference, kind: ActivityRegistration, day: today,
		source: app.Reference, actor: actor, office: app.Office, now: now, requestID: requestID,
	}); err != nil {
		return err
	}
	mandatory, requestedTypes := s.splitMandatoryTypes(app, requestedTypes, today)
	if len(mandatory)+len(requestedTypes) == 0 {
		return nil
	}
	contributors, err := loadContributors(ctx, tx, app.Reference)
	if err != nil {
		return err
	}
	requester := app.Maker
	if requester == "" {
		requester = app.Owner
	}
	if requester == "" {
		requester = string(actor)
	}
	packVersion := app.PackVersion
	if packVersion == "" {
		packVersion = s.pack.Edition
	}
	input := typePersistInput{
		taxpayer: taxpayer.Reference, requester: requester, office: app.Office,
		sourceApplication: app.Reference, packVersion: packVersion,
		contributors: contributors, actor: actor, channel: channelService, now: now, requestID: requestID,
	}
	if len(mandatory) > 0 {
		if err := s.activateMandatoryTypes(ctx, tx, input, mandatory, app.Purpose == party.PurposeDigitalVAT); err != nil {
			return err
		}
	}
	if len(requestedTypes) == 0 {
		return nil
	}
	input.choices = requestedTypes
	input.compulsory = app.Compulsory
	input.approvedBy = app.compulsoryApprovedBy
	input.approvedAt = app.compulsoryApprovedAt
	input.runApproval = app.Compulsory != nil
	regs, err := s.persistTypeRegistrations(ctx, tx, input)
	if err != nil {
		return err
	}
	if regs[0].State == TypeRegistrationStatePending {
		return freezeOnboardingTypeEvidence(ctx, tx, app, regs)
	}
	return s.applyCompulsoryApprovalEffects(ctx, tx, compulsoryApprovalEffect{
		app: app, taxpayer: taxpayer, regs: regs, actor: actor, requestID: requestID, now: now,
	})
}

type completionContext struct {
	actor           domain.PrincipalID
	reason          string
	now             time.Time
	requestID       string
	confirmation    string
	storedState     string
	effectiveDate   string
	clearanceSource string
	reviewer        string
	reviewEvidence  []string
}

func (s *Service) completeApproval(ctx context.Context, tx pgx.Tx, app Application, actor domain.PrincipalID, reason string, now time.Time, requestID string) (result, error) {
	return s.completeApprovalWithConfirmation(ctx, tx, app, completionContext{
		actor: actor, reason: reason, now: now, requestID: requestID,
	})
}

func (s *Service) completeApprovalWithConfirmation(ctx context.Context, tx pgx.Tx, app Application,
	completion completionContext) (result, error) {
	actor, reason, now, requestID := completion.actor, completion.reason, completion.now, completion.requestID
	if app.Purpose == PurposeProfileAmendment {
		return s.completeAmendmentWithConfirmation(ctx, tx, app, completion)
	}
	shared, err := s.prepareSharedBankCommit(ctx, tx, app, completion.confirmation)
	if err != nil {
		return result{}, err
	}
	requestedTypes, err := s.onboardingTypeChoices(app, now)
	if err != nil {
		return result{}, err
	}
	effectiveDate := resolveEffectiveDate(completion.effectiveDate, now, s.pack)
	var taxpayer TINRecord
	if app.Purpose == party.PurposeConversion {
		taxpayer, err = s.convertIdentity(ctx, tx, identityCreateInput{app: &app, actor: actor, reason: reason, effectiveDate: effectiveDate, now: now, requestID: requestID})
	} else {
		taxpayer, err = s.createIdentity(ctx, tx, identityCreateInput{app: &app, actor: actor, reason: reason, effectiveDate: effectiveDate, now: now, requestID: requestID})
	}
	if err != nil {
		return result{}, err
	}
	app.TaxpayerRef = taxpayer.Reference
	if err := finalizeLinkedSignals(ctx, tx, app, shared, now); err != nil {
		return result{}, err
	}
	if err := s.publishOwnership(ctx, tx, app, party.Profile{}, completion); err != nil {
		return result{}, err
	}
	if err := s.completeApprovalAccreditation(ctx, tx, app, taxpayer, actor, requestID, now); err != nil {
		return result{}, err
	}
	if err := s.finishApproval(ctx, tx, approvalFinishInput{app: &app, actor: actor, reason: reason, now: now, requestID: requestID, storedState: completion.storedState, metadata: nil}); err != nil {
		return result{}, err
	}
	risk, err := s.persistFinalRisk(ctx, tx, riskPersistInput{app: app, partyRef: app.Party, profileRevision: app.PriorPartyRevision + 1, actor: actor, now: now, requestID: requestID})
	if err != nil {
		return result{}, err
	}
	app.Risk = risk
	deliveries, err := s.reviewDeliveryRefsForRisk(ctx, tx, risk)
	if err != nil {
		return result{}, err
	}
	if app.Purpose == purposeLight {
		return result{app: app, riskDeliveries: deliveries}, nil
	}
	if err := s.carryOnboardingTypeRequests(ctx, tx, onboardingTypesInput{app: app, taxpayer: taxpayer, requestedTypes: requestedTypes, actor: actor, now: now, requestID: requestID}); err != nil {
		return result{}, err
	}
	if err := s.persistSegmentation(ctx, tx, segmentationPersistInput{
		application: app.Reference, office: app.Office, partyRef: app.Party, kind: app.Kind,
		taxpayer: taxpayer.Reference, profile: app.Profile, revision: app.PriorPartyRevision + 1,
		actor: actor, now: now, requestID: requestID,
	}); err != nil {
		return result{}, err
	}
	app.Taxpayer = &TaxpayerSummary{SimplifiedVATOnly: app.Purpose == party.PurposeDigitalVAT, Reference: taxpayer.Reference, Party: taxpayer.Party, TIN: taxpayer.TIN, RegisteredOn: taxpayer.RegisteredOn, Status: taxpayer.Status}
	return result{app: app, riskDeliveries: deliveries}, nil
}

type identityCreateInput struct {
	app           *Application
	actor         domain.PrincipalID
	reason        string
	effectiveDate string
	now           time.Time
	requestID     string
}

func (s *Service) createIdentity(ctx context.Context, tx pgx.Tx, in identityCreateInput) (TINRecord, error) {
	app, actor, reason, effectiveDate, now, requestID :=
		in.app, in.actor, in.reason, in.effectiveDate, in.now, in.requestID
	partyRef := "party-" + strings.ToLower(rand.Text())
	app.Party = partyRef
	// A terminal claim commits only the allocator refusal and cursor advance.
	// Reserve before creating any party or profile records.
	taxpayer, err := s.reservePermanentTIN(ctx, tx, *app, actor, requestID)
	if err != nil {
		return TINRecord{}, err
	}
	record := partyRecord{
		Reference: partyRef, Application: app.Reference, Kind: app.Kind, Owner: app.Owner,
		Office: app.Office, PackVersion: app.PackVersion, Revision: 1,
		DisplayName: displayName(app.Kind, app.Profile), CreatedAt: now, UpdatedAt: now,
	}
	if err := insertParty(ctx, tx, record); err != nil {
		return TINRecord{}, err
	}
	if err := insertPartyProfile(ctx, tx, partyRef, 1, app.Profile, now); err != nil {
		return TINRecord{}, err
	}
	if err := s.recordProfileEffectiveRevision(ctx, tx, profileIntervalRecordInput{
		Party: partyRef, Revision: 1, Application: app.Reference,
		EffectiveDate: effectiveDate, RecordedAt: now,
		Actor: actor, Office: app.Office, RequestID: requestID, Reason: reason,
	}); err != nil {
		return TINRecord{}, err
	}
	if app.Purpose == purposeLight {
		if err := s.issuePass(ctx, tx, *app, actor, now, requestID); err != nil {
			return TINRecord{}, err
		}
	}
	_, err = s.duplicate.ConfirmPartyTx(ctx, tx, duplicate.PartyCommand{Application: app.Reference, Revision: app.Revision, Party: partyRef, Actor: actor, Office: app.Office, RequestID: requestID})
	return taxpayer, err
}

type approvalFinishInput struct {
	app         *Application
	actor       domain.PrincipalID
	reason      string
	now         time.Time
	requestID   string
	storedState string
	metadata    map[string]any
}

func (s *Service) finishApproval(ctx context.Context, tx pgx.Tx, in approvalFinishInput) error {
	app, actor, reason, now, requestID, storedState, metadata :=
		in.app, in.actor, in.reason, in.now, in.requestID, in.storedState, in.metadata
	if storedState == "" {
		storedState = StateSubmitted
	}
	previous := storedState
	approvalChannel := channelStaff
	if actor == automatedMatchActor {
		approvalChannel = channelService
	}
	if err := s.recordDecision(ctx, tx, decisionInput{app: *app, action: DecisionApproved, actor: actor, reason: reason, packVersion: app.PackVersion, now: now}); err != nil {
		return err
	}
	changedApproval := []string{fieldState}
	if app.Compulsory != nil {
		if err := recordCompulsoryApplicationApproval(ctx, tx, app.Reference, actor, now); err != nil {
			return err
		}
		app.compulsoryApprovedBy = string(actor)
		app.compulsoryApprovedAt = &now
		changedApproval = []string{fieldState, "compulsory_approved_by"}
		metadata = mergeHistoryMetadata(metadata, map[string]any{"compulsory": true})
	}
	if err := s.writeHistoryMetadata(ctx, tx, historyInput{target: app.Reference, revision: app.Revision, action: ActionApproved, actor: actor, office: app.Office, previous: previous, next: StateApproved, changed: changedApproval, reason: reason, purpose: purposeDecision, channel: approvalChannel, requestID: requestID, metadata: metadata}); err != nil {
		return err
	}
	completed, err := completeApplication(ctx, tx, applicationCompletionInput{reference: app.Reference, revision: app.Revision, fromState: storedState, partyRef: app.Party, taxpayerRef: app.TaxpayerRef, completedAt: now})
	if err != nil {
		return err
	}
	if !completed {
		return domain.NewConflict(domain.ReasonInvalidState, pointerState, "application completion state changed")
	}
	fields := []string{fieldState, "party_ref"}
	if app.Purpose != purposeLight {
		fields = append(fields, "taxpayer_ref")
	}
	if err := s.writeHistory(ctx, tx, historyInput{target: app.Reference, revision: app.Revision, action: ActionCompleted, actor: actor, office: app.Office, previous: StateApproved, next: StateCompleted, changed: fields, reason: "", purpose: purposeCompletion, channel: channelService, requestID: requestID}); err != nil {
		return err
	}
	if err := stopProcessingClock(ctx, tx, app.Reference, now); err != nil {
		return err
	}
	app.State = StateCompleted
	app.Holds = []string{}
	app.CompletedAt = &now
	app.UpdatedAt = now
	return nil
}

func (s *Service) reservePermanentTIN(ctx context.Context, tx pgx.Tx, app Application, actor domain.PrincipalID, requestID string) (TINRecord, error) {
	if app.Purpose == purposeLight {
		return TINRecord{}, nil
	}
	if s.tins == nil {
		return TINRecord{}, domain.ErrUnavailable
	}
	record, err := s.tins.ReserveTx(ctx, tx, TINAllocation{Party: app.Party, Actor: actor, Office: app.Office, RequestID: requestID})
	if errors.Is(err, domain.ErrTINReuseForbidden) {
		return TINRecord{}, refuseSilent(app.Reference, app.Office, err)
	}
	return record, err
}

func (s *Service) lockAmendmentTarget(ctx context.Context, tx pgx.Tx, app Application) (partyRecord, TaxpayerSummary, error) {
	target, found, err := loadPartyByReference(ctx, tx, app.Party, true)
	if err != nil {
		return partyRecord{}, TaxpayerSummary{}, err
	}
	if !found {
		return partyRecord{}, TaxpayerSummary{}, refuse(app.Reference, app.Office, domain.NewConflict(domain.ReasonApplicationNotActive, pointerParty, detailAmendmentTargetUnavailable))
	}
	if target.Kind != app.Kind {
		return partyRecord{}, TaxpayerSummary{}, refuse(app.Reference, app.Office, validationError(issueList{{
			Pointer: pointerKind, Reason: reasonNotAllowed, Detail: kindImmutableDetail,
		}}))
	}
	if err := requireActiveTaxpayerForAmendment(ctx, tx, target.Reference); err != nil {
		return partyRecord{}, TaxpayerSummary{}, refuse(app.Reference, app.Office, err)
	}
	if target.Revision != app.PriorPartyRevision {
		return partyRecord{}, TaxpayerSummary{}, refuse(app.Reference, app.Office, ErrProfileSuperseded)
	}
	if err := s.validateAmendmentIdentity(ctx, tx, app, app.Profile); err != nil {
		return partyRecord{}, TaxpayerSummary{}, err
	}
	taxpayer, found, err := loadTaxpayerByParty(ctx, tx, target.Reference)
	if err != nil {
		return partyRecord{}, TaxpayerSummary{}, err
	}
	if !found {
		return partyRecord{}, TaxpayerSummary{}, fmt.Errorf("taxpayer missing for party %s", target.Reference)
	}
	return target, taxpayer, nil
}

type amendmentCommit struct {
	target       partyRecord
	taxpayer     TaxpayerSummary
	priorProfile party.Profile
	route        TierRouting
	shared       *sharedBankRequest
}

func (s *Service) prepareAmendmentCommit(ctx context.Context, tx pgx.Tx, app *Application,
	completion completionContext) (amendmentCommit, error) {
	target, taxpayer, err := s.lockAmendmentTarget(ctx, tx, *app)
	if err != nil {
		return amendmentCommit{}, err
	}
	if err := checkCustomsVersion(ctx, tx, app.Reference, app.Office); err != nil {
		return amendmentCommit{}, err
	}
	priorProfile, found, err := loadPartyProfile(ctx, tx, target.Reference, target.Revision)
	if err != nil {
		return amendmentCommit{}, err
	}
	if !found {
		return amendmentCommit{}, fmt.Errorf("party profile missing for %s revision %d", target.Reference, target.Revision)
	}
	route, err := s.enforceAmendmentTierGate(ctx, tx, *app, completion)
	if err != nil {
		return amendmentCommit{}, err
	}
	if err := s.enforceWalkInApproval(ctx, tx, *app, route); err != nil {
		return amendmentCommit{}, err
	}
	if err := s.checkYearEnd(ctx, tx, app, priorProfile, resolveEffectiveDate(completion.effectiveDate, completion.now, s.pack)); err != nil {
		return amendmentCommit{}, err
	}
	shared, err := s.prepareSharedBankCommit(ctx, tx, *app, completion.confirmation)
	if err != nil {
		return amendmentCommit{}, err
	}
	if route.Tier == countrypack.ChangeTierHigh && route.BankDetailsChanged {
		if _, err := flagPendingRefundsForHold(ctx, tx, taxpayer.Reference, completion.now); err != nil {
			return amendmentCommit{}, err
		}
	}
	return amendmentCommit{target: target, taxpayer: taxpayer, priorProfile: priorProfile, route: route, shared: shared}, nil
}

func (s *Service) finishTierApproval(ctx context.Context, tx pgx.Tx, app *Application,
	route TierRouting, completion completionContext) error {
	clearanceMetadata := tierClearanceMetadata(*app, route, completion)
	if err := s.finishApproval(ctx, tx, approvalFinishInput{app: app, actor: completion.actor, reason: completion.reason, now: completion.now, requestID: completion.requestID, storedState: completion.storedState, metadata: clearanceMetadata}); err != nil {
		return err
	}
	return s.writeTierClearanceHistory(ctx, tx, *app, route, completion)
}

func (s *Service) completeAmendment(ctx context.Context, tx pgx.Tx, app Application, actor domain.PrincipalID, reason string, now time.Time, requestID string) (result, error) {
	return s.completeAmendmentFromState(ctx, tx, app, completionContext{actor: actor, reason: reason, now: now, requestID: requestID, storedState: StateSubmitted})
}

func (s *Service) completeAmendmentFromState(ctx context.Context, tx pgx.Tx, app Application,
	completion completionContext) (result, error) {
	return s.completeAmendmentWithConfirmation(ctx, tx, app, completion)
}

func (s *Service) completeAmendmentWithConfirmation(ctx context.Context, tx pgx.Tx, app Application,
	completion completionContext) (result, error) {
	actor, reason, now, requestID := completion.actor, completion.reason, completion.now, completion.requestID
	commit, err := s.prepareAmendmentCommit(ctx, tx, &app, completion)
	if err != nil {
		return result{}, err
	}
	target, taxpayer, priorProfile := commit.target, commit.taxpayer, commit.priorProfile
	nextRevision := target.Revision + 1
	changeSetRef, err := s.captureProfileChangeSet(ctx, tx, app, now)
	if err != nil {
		return result{}, err
	}
	if err := advancePartyProfile(ctx, tx, app, now); err != nil {
		return result{}, err
	}
	if err := s.recordProfileEffectiveRevision(ctx, tx, profileIntervalRecordInput{
		Party: target.Reference, Revision: nextRevision, Application: app.Reference,
		ChangeSet: changeSetRef, EffectiveDate: resolveEffectiveDate(completion.effectiveDate, now, s.pack),
		RecordedAt: now, Actor: actor, Office: app.Office, RequestID: requestID, Reason: reason,
	}); err != nil {
		return result{}, err
	}
	app.Party = target.Reference
	app.TaxpayerRef = taxpayer.Reference
	if err := s.publishOwnership(ctx, tx, app, priorProfile, completion); err != nil {
		return result{}, err
	}
	if err := s.queueApprovedFollowUps(ctx, tx, amendmentActivityInput{target: target, priorProfile: priorProfile, app: app, taxpayer: taxpayer, actor: actor, now: now, effectiveDate: resolveEffectiveDate(completion.effectiveDate, now, s.pack), requestID: requestID}); err != nil {
		return result{}, err
	}
	if err := s.finishTierApproval(ctx, tx, &app, commit.route, completion); err != nil {
		return result{}, err
	}
	if err := s.writeProfileAmendmentHistory(ctx, tx, amendmentHistoryRecord{
		app: app, partyRef: target.Reference, nextRevision: nextRevision, actor: actor, reason: reason,
		changeSetRef: changeSetRef, changed: changedProfileFields(priorProfile, app.Profile), requestID: requestID,
	}); err != nil {
		return result{}, err
	}
	if err := s.dispatchTierOneContactAlerts(ctx, tx, app, priorProfile, commit.route, now); err != nil {
		return result{}, err
	}
	risk, err := s.persistFinalRisk(ctx, tx, riskPersistInput{app: app, partyRef: target.Reference, profileRevision: nextRevision, actor: actor, now: now, requestID: requestID})
	if err != nil {
		return result{}, err
	}
	app.Risk = risk
	deliveries, err := s.reviewDeliveryRefsForRisk(ctx, tx, risk)
	if err != nil {
		return result{}, err
	}
	if err := s.recordAmendmentActivity(ctx, tx, amendmentActivityInput{priorProfile: priorProfile, app: app, taxpayer: taxpayer, actor: actor, now: now, requestID: requestID}); err != nil {
		return result{}, err
	}
	completed, err := s.finishAmendmentCommit(ctx, tx, app, commit, completion, deliveries)
	if err != nil || !party.SegmentationInputsChanged(priorProfile, app.Profile) {
		return completed, err
	}
	// Hand the released maintenance reservation to any resulting transfer
	// within this same approval transaction.
	return completed, s.persistSegmentation(ctx, tx, segmentationPersistInput{
		application: app.Reference, office: app.Office, partyRef: target.Reference, kind: target.Kind,
		taxpayer: taxpayer.Reference, profile: app.Profile, revision: nextRevision, actor: actor, now: now, requestID: requestID,
	})
}

func (s *Service) finishAmendmentCommit(ctx context.Context, tx pgx.Tx, app Application,
	commit amendmentCommit, completion completionContext, deliveries []string) (result, error) {
	now := completion.now
	if err := stopProcessingClock(ctx, tx, app.Reference, now); err != nil {
		return result{}, err
	}
	if err := finalizeLinkedSignals(ctx, tx, app, commit.shared, now); err != nil {
		return result{}, err
	}
	if err := s.releaseMaintenanceReservation(ctx, tx, app); err != nil {
		return result{}, err
	}
	// Only reserve the new types after releasing the amendment reservation.
	if len(app.Selections) > 0 {
		if err := s.requestAmendmentTypes(ctx, tx, app, commit, completion); err != nil {
			return result{}, err
		}
	}
	if err := s.publishCustomsParty(ctx, tx, commit.taxpayer.Reference); err != nil {
		return result{}, err
	}
	app.Taxpayer = &commit.taxpayer
	return result{app: app, riskDeliveries: deliveries}, nil
}

type amendmentActivityInput struct {
	target        partyRecord
	priorProfile  party.Profile
	app           Application
	taxpayer      TaxpayerSummary
	actor         domain.PrincipalID
	now           time.Time
	effectiveDate string
	requestID     string
}

func (s *Service) recordAmendmentActivity(ctx context.Context, tx pgx.Tx, in amendmentActivityInput) error {
	priorProfile, app, taxpayer, actor, now, requestID :=
		in.priorProfile, in.app, in.taxpayer, in.actor, in.now, in.requestID
	if len(changedProfileFields(priorProfile, app.Profile)) == 0 {
		return nil
	}
	return s.recordTaxpayerActivity(ctx, tx, taxpayerActivityInput{
		taxpayerRef: taxpayer.Reference, kind: ActivityProfileChange, day: localDay(s.pack, now),
		source: app.Reference, actor: actor, office: app.Office, now: now, requestID: requestID,
	})
}

func typeRegistrationReference() string {
	return "typereg-" + strings.ToLower(rand.Text())
}

func hydrateTypeRegistration(ctx context.Context, db store.DBTX, reg *TypeRegistration, packs ...*countrypack.Pack) error {
	contributors, err := loadTypeRegistrationContributors(ctx, db, reg.Reference)
	if err != nil {
		return err
	}
	reg.Contributors = typeRegistrationContributorNames(contributors)
	history, err := audit.ReadHistory(ctx, db, reg.Reference)
	if err != nil {
		return err
	}
	reg.History = history
	decisions, err := loadTypeRegistrationDecisions(ctx, db, reg.Reference)
	if err != nil {
		return err
	}
	reg.Decisions = decisions
	statusRequests, err := loadTypeStatusRequests(ctx, db, reg.Reference, packs...)
	if err != nil {
		return err
	}
	reg.StatusRequests = statusRequests
	reg.EffectiveDate = typeRegistrationEffectiveDate(statusRequests, reg.EffectiveDate)
	return nil
}

func typeRegistrationContributorNames(contributors []domain.PrincipalID) []string {
	out := make([]string, 0, len(contributors))
	for _, principal := range contributors {
		out = append(out, string(principal))
	}
	return out
}

func typeRegistrationEffectiveDate(statusRequests []TypeStatusRequest, current string) string {
	var latestDecided *time.Time
	effective := current
	for _, request := range statusRequests {
		if !isApprovedReactivation(request) {
			continue
		}
		effective = applyReactivationEffectiveDate(request, effective, &latestDecided)
	}
	return effective
}

func isApprovedReactivation(request TypeStatusRequest) bool {
	return request.ProposedState == TypeStatusProposalReactivate &&
		request.DecisionState == TypeStatusRequestApproved && request.EffectiveDate != ""
}

func applyReactivationEffectiveDate(request TypeStatusRequest, current string, latestDecided **time.Time) string {
	if request.DecidedAt == nil {
		if current == "" {
			return request.EffectiveDate
		}
		return current
	}
	if *latestDecided == nil || request.DecidedAt.After(**latestDecided) {
		decided := *request.DecidedAt
		*latestDecided = &decided
		return request.EffectiveDate
	}
	return current
}

type compulsoryApprovalEffect struct {
	app       Application
	taxpayer  TINRecord
	regs      []TypeRegistration
	actor     domain.PrincipalID
	requestID string
	now       time.Time
}

func (s *Service) applyCompulsoryApprovalEffects(ctx context.Context, tx pgx.Tx, effect compulsoryApprovalEffect) error {
	if effect.app.Compulsory == nil || len(effect.regs) == 0 {
		return nil
	}
	recipient := strings.TrimSpace(effect.app.Owner)
	if recipient == "" {
		recipient = strings.TrimSpace(effect.taxpayer.Reference)
	}
	if _, err := outbox.AppendCompulsoryRegistrationNotice(ctx, tx, outbox.CompulsoryRegistrationNotice{
		Request: effect.app.Reference, Registration: effect.regs[0].Reference, Taxpayer: effect.taxpayer.Reference,
		Owner: effect.app.Owner, Recipient: recipient, TaxType: effect.regs[0].Type, Outcome: "active",
		EffectiveDate: effect.app.Compulsory.StatutoryStart, Source: effect.app.Compulsory.Source,
		EvidenceReference: effect.app.Compulsory.EvidenceReference, TIN: effect.taxpayer.TIN,
		Actor:  string(effect.actor),
		Office: officeOr(effect.app.Office, fallbackOffice), RequestID: effect.requestID, Time: effect.now,
	}); err != nil {
		return err
	}

	return nil
}

type typePersistInput struct {
	taxpayer          string
	requester         string
	office            string
	sourceApplication string
	packVersion       string
	choices           []countrypack.TaxChoice
	contributors      []domain.PrincipalID
	actor             domain.PrincipalID
	channel           string
	now               time.Time
	requestID         string
	compulsory        *CompulsoryRegistration
	approvedBy        string
	approvedAt        *time.Time
	runApproval       bool
	mandatory         bool
}

func (s *Service) persistTypeRegistrations(ctx context.Context, tx pgx.Tx, in typePersistInput) ([]TypeRegistration, error) {
	contributors := in.contributors
	if len(contributors) == 0 && in.requester != "" {
		contributors = []domain.PrincipalID{domain.PrincipalID(in.requester)}
	}
	batch := rand.Text()
	registrationDay := localDay(s.pack, in.now)
	out := make([]TypeRegistration, 0, len(in.choices))
	for _, choice := range in.choices {
		tax, ok := s.pack.TaxDefinition(choice.Type)
		if !ok {
			return nil, domain.NewConflict(domain.ReasonNotAllowed, "/selections", "selected tax type is not configured by the pack")
		}
		start := typeChoiceStart(choice, in.compulsory, registrationDay)
		category := tax.Category(choice.Details)
		reg := TypeRegistration{
			reviewChain: s.pack.ReviewChain(tax), mandatory: in.mandatory, requestBatch: batch, Provisional: tax.Provisional || category.Provisional,
			Details: choice.Details, Dormant: category.Dormant, Exempt: category.Exempt,
			BranchReference: choice.BranchReference,
			Reference:       typeRegistrationReference(), Taxpayer: in.taxpayer, Type: choice.Type,
			State: TypeRegistrationStatePending, RequestedStart: start, Requester: in.requester,
			RequestedAt: in.now, Voluntary: choice.Voluntary, PackVersion: in.packVersion,
			SourceApplication: in.sourceApplication, Revision: 1, CreatedAt: in.now, UpdatedAt: in.now,
			Compulsory: in.compulsory,
		}
		if err := s.insertTypeRegistrationRequest(ctx, tx, typeRequestWrite{
			reg: &reg, contributors: contributors, actor: in.actor, office: in.office,
			channel: in.channel, requestID: in.requestID,
		}); err != nil {
			return nil, err
		}
		out = append(out, reg)
	}
	// Make the whole batch visible to activation rechecks, regardless of order.
	if in.runApproval {
		for i := range out {
			reg := &out[i]
			if err := s.completeInitialTypeInsert(ctx, tx, initialTypeComplete{
				reg: reg, actor: in.actor, office: in.office, channel: in.channel,
				approvedBy: in.approvedBy, approvedAt: in.approvedAt, start: s.typeApprovalEffectiveStart(*reg, registrationDay),
				now: in.now, requestID: in.requestID,
			}); err != nil {
				return nil, err
			}
		}
	}
	return out, nil
}

func typeChoiceStart(choice countrypack.TaxChoice, compulsory *CompulsoryRegistration, registrationDay string) string {
	if compulsory != nil {
		return compulsory.StatutoryStart
	}
	if choice.RequestedStart == "" || choice.RequestedStart == countrypack.ReasonRequestedStartCompletion {
		return registrationDay
	}
	return choice.RequestedStart
}

type typeRequestWrite struct {
	reg          *TypeRegistration
	contributors []domain.PrincipalID
	actor        domain.PrincipalID
	office       string
	channel      string
	requestID    string
}

func (s *Service) insertTypeRegistrationRequest(ctx context.Context, tx pgx.Tx, write typeRequestWrite) error {
	if err := insertTypeRegistration(ctx, tx, *write.reg); err != nil {
		if isUniqueViolation(err) {
			return domain.NewConflict(domain.ReasonTypeAlreadyReserved, "/tax_type", "tax type is already reserved for this taxpayer")
		}
		return err
	}
	seen := make(map[string]struct{}, len(write.contributors))
	for _, contributor := range write.contributors {
		principal := string(contributor)
		if principal == "" {
			continue
		}
		if _, exists := seen[principal]; exists {
			continue
		}
		seen[principal] = struct{}{}
		if err := addTypeRegistrationContributor(ctx, tx, write.reg.Reference, principal); err != nil {
			return err
		}
	}
	fields := []string{fieldState, "type", "requested_start", "voluntary"}
	if write.reg.BranchReference != "" {
		fields = append(fields, "branch_reference")
	}
	return s.writeTypeRequestHistory(ctx, tx, "", historyInput{target: write.reg.Reference, revision: write.reg.Revision, action: ActionTypeRegistrationRequested, actor: write.actor, office: write.office, previous: "", next: TypeRegistrationStatePending, changed: fields, reason: "", purpose: taxTypeRegistrationPurpose, channel: write.channel, requestID: write.requestID})
}

type initialTypeComplete struct {
	reg        *TypeRegistration
	actor      domain.PrincipalID
	office     string
	channel    string
	approvedBy string
	approvedAt *time.Time
	start      string
	now        time.Time
	requestID  string
}

func (s *Service) assignFIN(reg *TypeRegistration) []string {
	fields := []string{fieldState, fieldEffectiveStart}
	tax, _ := s.pack.TaxDefinition(reg.Type)
	if reg.FIN == "" && tax.FINPrefix != "" {
		reg.FIN = tax.FINPrefix + "-" + rand.Text()
		fields = append(fields, "fin")
	}
	return fields
}

func (s *Service) completeInitialTypeInsert(ctx context.Context, tx pgx.Tx, in initialTypeComplete) error {
	// Automatic application approval only covers the original single checker policy.
	if !in.reg.singleChecker() {
		return nil
	}
	tier := typeReviewTier{number: 1, role: in.reg.reviewChain[0], final: true}
	if err := tier.record(ctx, tx, in.reg.Reference, in.actor, DecisionApproved, "", in.now); err != nil {
		return err
	}
	changed := s.assignFIN(in.reg)
	if err := s.writeTypeRequestHistory(ctx, tx, "", historyInput{target: in.reg.Reference, revision: in.reg.Revision, action: ActionTypeRegistrationApproved, actor: in.actor, office: in.office, previous: TypeRegistrationStatePending, next: TypeRegistrationStateApproved, changed: changed, reason: "", purpose: taxTypeRegistrationPurpose, channel: in.channel, requestID: in.requestID}); err != nil {
		return err
	}
	if err := s.recordTypeDecision(ctx, tx, typeDecisionInput{reg: *in.reg, office: in.office, action: DecisionApproved, actor: in.actor, reason: "", now: in.now}); err != nil {
		return err
	}
	approved, err := approveTypeRegistration(ctx, tx, in.reg.Reference, in.reg.Revision, in.start, in.now, in.reg.FIN)
	if err != nil {
		return err
	}
	if !approved {
		return domain.NewConflict(domain.ReasonTypeStateRefused, "/type_registration", "type registration state changed")
	}
	if in.start > localDay(s.pack, in.now) {
		in.reg.State = TypeRegistrationStateApproved
		in.reg.EffectiveStart = in.start
		return nil
	}
	if in.reg.Compulsory != nil {
		if err := setTypeRegistrationApproval(ctx, tx, in.reg.Reference, in.approvedBy, in.approvedAt); err != nil {
			return err
		}
	}
	_, err = s.activateTypeRegistrationTx(ctx, tx, typeActivationInput{reg: in.reg, actor: in.actor, office: in.office, channel: channelService, day: in.start, evaluationDay: localDay(s.pack, in.now), now: in.now, requestID: in.requestID})
	return err
}

func (s *Service) parseLaterCompulsoryRequest(actor auth.Principal, partyInfo partyRecord, req RequestTaxTypesRequest,
	today string) (*CompulsoryRegistration, error) {
	if req.Compulsory == nil {
		return nil, nil
	}
	assisted := actor.HasRole(auth.RoleMaker)
	parsed, issues := party.ParseCompulsoryRequest(req.Compulsory, assisted, s.pack, today)
	if len(issues) > 0 {
		return nil, refuse(partyInfo.Reference, partyInfo.Office, validationError(issueList(issues)))
	}
	return parsed, nil
}

func (s *Service) authorizeTypeRequest(actor auth.Principal, partyInfo partyRecord) error {
	if partyInfo.Owner != "" && actor.ID == domain.PrincipalID(partyInfo.Owner) {
		return nil
	}
	if actor.HasRole(auth.RoleMaker) {
		if !s.validStaffOffice(actor) {
			return domain.ErrForbidden
		}
		if !s.assignmentMatches(actor, partyInfo.Office, partyInfo.segment) {
			return domain.ErrNotFound
		}
		return nil
	}
	return domain.ErrForbidden
}

func typeRequestChannel(actor auth.Principal, partyInfo partyRecord) string {
	if partyInfo.Owner != "" && actor.ID == domain.PrincipalID(partyInfo.Owner) {
		return channelSelfService
	}
	return channelStaff
}

func (s *Service) validateLaterTypeRequest(ctx context.Context, tx pgx.Tx, partyInfo partyRecord,
	taxpayer TaxpayerSummary, in taxTypesRequestInput, compulsory *CompulsoryRegistration, records *countrypack.VATRecords) ([]countrypack.TaxChoice, []countrypack.TaxDecision, error) {
	req, today := in.req, in.today
	if req.Selections == nil || len(*req.Selections) == 0 {
		return nil, nil, refuse(partyInfo.Reference, partyInfo.Office, validationError(issueList{{
			Pointer: selectionPointer, Reason: reasonMissing, Detail: "at least one tax type selection is required",
		}}))
	}
	profile, found, err := loadPartyProfile(ctx, tx, partyInfo.Reference, partyInfo.Revision)
	if err != nil {
		return nil, nil, err
	}
	if !found {
		return nil, nil, fmt.Errorf("party profile missing for %s", partyInfo.Reference)
	}
	available, err := availableTaxTypes(ctx, tx, taxpayer.Reference, "")
	if err != nil {
		return nil, nil, err
	}
	opts := append(s.evalOptions(), countrypack.WithAvailableTypes(available), records.Capture)
	if req.BackdateEvidence != "" {
		opts = append(opts, countrypack.WithBackdateAuthority())
	}
	var decisions []countrypack.TaxDecision
	var normalized []countrypack.TaxChoice
	var selectionIssues []party.FieldIssue
	if compulsory != nil {
		normalized, _, selectionIssues = party.ValidateCompulsoryTaxChoices(profile, *req.Selections, s.pack, compulsory.StatutoryStart, today, opts...)
	} else {
		normalized, decisions, selectionIssues = party.ValidateTaxChoices(profile, *req.Selections, s.pack, today, false, opts...)
	}
	if len(selectionIssues) > 0 {
		return nil, nil, refuse(partyInfo.Reference, partyInfo.Office, validationError(issueList(selectionIssues)))
	}
	reserved, err := reservedTypesForTaxpayer(ctx, tx, taxpayer.Reference, normalized)
	if err != nil {
		return nil, nil, err
	}
	if reserved {
		return nil, nil, refuse(partyInfo.Reference, partyInfo.Office,
			domain.NewConflict(domain.ReasonTypeAlreadyReserved, "/tax_type", "tax type is already reserved for this taxpayer"))
	}
	return normalized, decisions, nil
}

// Recheck against the newly written profile inside the approval transaction.
// Type decisions retain the original contributors and their own review chain.
func (s *Service) requestAmendmentTypes(ctx context.Context, tx pgx.Tx, app Application, commit amendmentCommit, c completionContext) error {
	contributors, err := loadContributors(ctx, tx, app.Reference)
	if err != nil {
		return err
	}
	requester := app.Maker
	if requester == "" {
		requester = app.Owner
	}
	actor := auth.Principal{ID: domain.PrincipalID(requester)}
	info := commit.target
	info.Revision++
	_, err = s.requestAuthorizedTypes(ctx, tx, taxTypesRequestInput{
		actor: actor, requestID: c.requestID, now: c.now, today: localDay(s.pack, c.now),
		req: RequestTaxTypesRequest{Selections: &app.Selections}, sourceApplication: app.Reference, contributors: contributors,
	}, info, commit.taxpayer, typeRequestChannel(actor, info))
	return err
}

type taxTypesRequestInput struct {
	sourceApplication string
	contributors      []domain.PrincipalID
	actor             auth.Principal
	requestID         string
	tin               string
	req               RequestTaxTypesRequest
	now               time.Time
	today             string
}

func (s *Service) requestTaxTypesCore(ctx context.Context, tx pgx.Tx, in taxTypesRequestInput) (TypeRegistrationBatch, error) {
	actor, tin := in.actor, in.tin
	if actor.ID == "" {
		return TypeRegistrationBatch{}, refuse(refusalTargetTypeRegistration, "", domain.ErrForbidden)
	}
	if !s.pack.TINRule().ValidTIN(tin) {
		return TypeRegistrationBatch{}, refuse(refusalTargetTypeRegistration, string(actor.Office),
			validationError(issueList{{Pointer: tinPointer, Reason: reasonInvalidFormat, Detail: detailInvalidTIN}}))
	}
	partyInfo, taxpayer, found, err := loadPartyByTIN(ctx, tx, tin)
	if err != nil {
		return TypeRegistrationBatch{}, err
	}
	if !found {
		return TypeRegistrationBatch{}, refuse(refusalTargetTypeRegistration, refusalOffice(actor), domain.ErrNotFound)
	}
	if err := s.authorizeLaterRequest(in, partyInfo); err != nil {
		return TypeRegistrationBatch{}, refuse(partyInfo.Reference, partyInfo.Office, err)
	}
	return s.requestAuthorizedTypes(ctx, tx, in, partyInfo, taxpayer, typeRequestChannel(actor, partyInfo))
}

func (s *Service) requestAuthorizedTypes(ctx context.Context, tx pgx.Tx, in taxTypesRequestInput, partyInfo partyRecord, taxpayer TaxpayerSummary, channel string) (TypeRegistrationBatch, error) {
	actor, requestID, req, now, today := in.actor, in.requestID, in.req, in.now, in.today
	locked, err := lockTaxpayer(ctx, tx, taxpayer.Reference)
	if err != nil {
		return TypeRegistrationBatch{}, err
	}
	if !locked {
		return TypeRegistrationBatch{}, refuse(partyInfo.Reference, partyInfo.Office, domain.ErrNotFound)
	}
	if taxpayer.Status != "active" {
		return TypeRegistrationBatch{}, refuse(partyInfo.Reference, partyInfo.Office,
			domain.NewConflict(domain.ReasonTaxpayerNotActive, "/taxpayer", "taxpayer is not active"))
	}
	compulsory, err := s.parseLaterCompulsoryRequest(actor, partyInfo, req, today)
	if err != nil {
		return TypeRegistrationBatch{}, err
	}
	revision, err := s.verifyBackdate(ctx, tx, in, partyInfo, channel)
	if err != nil {
		return TypeRegistrationBatch{}, refuse(partyInfo.Reference, partyInfo.Office, err)
	}
	var records countrypack.VATRecords
	normalized, decisions, err := s.validateLaterTypeRequest(ctx, tx, partyInfo, taxpayer, in, compulsory, &records)
	if err != nil {
		return TypeRegistrationBatch{}, err
	}
	cat, err := s.laterTypeRequirements(ctx, tx, partyInfo, channel, normalized, decisions)
	if err != nil {
		return TypeRegistrationBatch{}, refuse(partyInfo.Reference, partyInfo.Office, err)
	}
	// Capture the pre-request state before a new pending VAT row masks the review.
	var readiness *CustomsReadiness
	if slices.ContainsFunc(normalized, func(choice countrypack.TaxChoice) bool { return choice.Type == countrypack.TaxTypeVAT }) {
		readiness, err = s.customsReadiness(ctx, tx, taxpayer.Reference, today)
		if err != nil {
			return TypeRegistrationBatch{}, err
		}
	}
	regs, err := s.persistTypeRegistrations(ctx, tx, typePersistInput{
		taxpayer: taxpayer.Reference, requester: string(actor.ID), office: partyInfo.Office,
		packVersion: s.pack.Edition, choices: normalized, contributors: in.contributors, sourceApplication: in.sourceApplication,
		actor: actor.ID, channel: channel, now: now, requestID: requestID,
		compulsory: compulsory,
	})
	if err != nil {
		return TypeRegistrationBatch{}, err
	}
	if err := s.recordLaterVAT(ctx, tx, partyInfo, regs, records); err != nil {
		return TypeRegistrationBatch{}, err
	}
	if err := recordTypeEvidence(ctx, tx, regs, cat, partyInfo.Application, revision, req.BackdateEvidence); err != nil {
		return TypeRegistrationBatch{}, err
	}
	if err := s.reserveAndHydrateTypeEdits(ctx, tx, taxpayer.Reference, partyInfo, regs, now); err != nil {
		return TypeRegistrationBatch{}, err
	}
	return TypeRegistrationBatch{Taxpayer: taxpayer.Reference, TIN: taxpayer.TIN, Registrations: regs, CustomsReadiness: readiness}, nil
}

func (s *Service) reserveAndHydrateTypeEdits(ctx context.Context, tx pgx.Tx, taxpayer string,
	partyInfo partyRecord, regs []TypeRegistration, now time.Time) error {
	for i := range regs {
		if err := Reserve(ctx, tx, Reservation{
			Taxpayer: taxpayer, Registration: regs[i].Reference,
			HolderKind: ReservationHolderTypeEdit, HolderID: regs[i].Reference,
		}, now); err != nil {
			return refuse(partyInfo.Reference, partyInfo.Office, reserveConflict(err))
		}
		if err := hydrateTypeRegistration(ctx, tx, &regs[i], s.pack); err != nil {
			return err
		}
	}
	return nil
}

// RequestTaxTypes persists a validated batch of later tax type requests for an
// active taxpayer. The whole batch is validated and written atomically.
func (s *Service) RequestTaxTypes(ctx context.Context, actor auth.Principal, requestID, tin string,
	req RequestTaxTypesRequest) (TypeRegistrationBatch, error) {
	var out TypeRegistrationBatch
	var outcomeErr error
	now := s.clock.Now().UTC()
	today := localDay(s.pack, now)
	err := s.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		// The savepoint undoes every write of a refused request, so only the
		// refusal audit below commits.
		err := pgx.BeginFunc(ctx, tx, func(inner pgx.Tx) error {
			batch, err := s.requestTaxTypesCore(ctx, inner, taxTypesRequestInput{actor: actor, requestID: requestID, tin: tin, req: req, now: now, today: today})
			out = batch
			return err
		})
		if err == nil {
			return nil
		}
		out = TypeRegistrationBatch{}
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
		return TypeRegistrationBatch{}, err
	}
	if outcomeErr != nil {
		return TypeRegistrationBatch{}, outcomeErr
	}
	return out, nil
}

// ListTypeRegistrations returns the persisted type requests for a taxpayer.
func (s *Service) ListTypeRegistrations(ctx context.Context, actor auth.Principal, requestID, tin string) ([]TypeRegistration, error) {
	var out []TypeRegistration
	var outcomeErr error
	err := s.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		registrations, resultErr, txErr := s.listTypeRegistrationsTx(ctx, tx, actor, requestID, tin)
		if txErr != nil {
			return txErr
		}
		outcomeErr = resultErr
		out = registrations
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

func (s *Service) listTypeRegistrationsTx(ctx context.Context, tx pgx.Tx, actor auth.Principal, requestID, tin string) ([]TypeRegistration, error, error) {
	if actor.ID == "" {
		return nil, domain.ErrForbidden, s.recordReadDenied(ctx, tx, actor, auditReadInput{office: refusalOffice(actor), requestID: requestID, purpose: audit.PurposeReadSearch, targetKind: refusalTargetTypeRegistration, reason: refusalReasonForbidden})
	}
	if !s.pack.TINRule().ValidTIN(tin) {
		return nil, validationError(issueList{{Pointer: tinPointer, Reason: reasonInvalidFormat, Detail: detailInvalidTIN}}),
			s.recordReadDenied(ctx, tx, actor, auditReadInput{office: string(actor.Office), requestID: requestID, purpose: audit.PurposeReadSearch, targetKind: refusalTargetTypeRegistration, reason: refusalReasonValidationFailed})
	}
	partyInfo, _, found, err := loadPartyByTIN(ctx, tx, tin)
	if err != nil {
		return nil, nil, err
	}
	if !found {
		return nil, domain.ErrNotFound, s.recordReadDenied(ctx, tx, actor, auditReadInput{office: refusalOffice(actor), requestID: requestID, purpose: audit.PurposeReadSearch, targetKind: refusalTargetTypeRegistration, reason: refusalReasonNotFound})
	}
	if err := s.authorizeDossierRead(ctx, tx, actor, partyInfo); err != nil {
		return nil, err, s.recordReadDenied(ctx, tx, actor, auditReadInput{office: officeOr(string(actor.Office), refusalOffice(actor)), requestID: requestID, purpose: audit.PurposeReadSearch, targetKind: refusalTargetTypeRegistration, reason: refusalReason(err)})
	}
	taxpayer, found, err := loadTaxpayerByParty(ctx, tx, partyInfo.Reference)
	if err != nil {
		return nil, nil, err
	}
	if !found {
		return nil, domain.ErrNotFound, s.recordReadDenied(ctx, tx, actor, auditReadInput{office: partyInfo.Office, requestID: requestID, purpose: audit.PurposeReadSearch, targetKind: refusalTargetTypeRegistration, reason: refusalReasonNotFound})
	}
	registrations, err := s.hydrateTypeRegistrationsTx(ctx, tx, taxpayer.Reference)
	if err != nil {
		return nil, nil, err
	}
	if err := s.recordRead(ctx, tx, actor, auditReadInput{office: partyInfo.Office, requestID: requestID, purpose: audit.PurposeReadSearch, targetKind: refusalTargetTypeRegistration, target: partyInfo.Reference, reason: "type_registration_read"}); err != nil {
		return nil, nil, err
	}
	return registrations, nil, nil
}

func (s *Service) hydrateTypeRegistrationsTx(ctx context.Context, tx pgx.Tx, taxpayerRef string) ([]TypeRegistration, error) {
	registrations, err := loadTypeRegistrationsByTaxpayer(ctx, tx, taxpayerRef)
	if err != nil {
		return nil, err
	}
	today := localDay(s.pack, s.clock.Now())
	for i := range registrations {
		if err := projectFrequency(ctx, tx, &registrations[i], today); err != nil {
			return nil, err
		}
		if err := hydrateDatedRegistration(ctx, tx, &registrations[i], today, s.pack); err != nil {
			return nil, err
		}
	}
	return registrations, nil
}

// EvaluateApplicationSelections applies section 4 to onboarding choices using
// the application's stored profile. It returns safe decisions and never stores
// them or creates a type registration.
func (s *Service) EvaluateApplicationSelections(ctx context.Context, actor auth.Principal, requestID, reference string, req EvaluateSelectionsRequest) (TaxChoiceEvaluation, error) {
	var out TaxChoiceEvaluation
	var outcomeErr error
	today := localDay(s.pack, s.clock.Now())
	err := s.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		app, found, err := loadApplication(ctx, tx, reference, false)
		if err != nil {
			return err
		}
		if !found {
			outcomeErr = domain.ErrNotFound
			return s.recordReadDenied(ctx, tx, actor, auditReadInput{office: refusalOffice(actor), requestID: requestID, purpose: audit.PurposeReadDetail, targetKind: refusalTargetSelection, reason: refusalReasonNotFound})
		}
		if err := s.authorizeRead(actor, app); err != nil {
			outcomeErr = err
			return s.recordReadDenied(ctx, tx, actor, auditReadInput{office: officeOr(app.Office, refusalOffice(actor)), requestID: requestID, purpose: audit.PurposeReadDetail, targetKind: refusalTargetSelection, reason: refusalReason(err)})
		}
		decisions, err := s.evaluateOnboardingChoices(app, req, today)
		if err != nil {
			outcomeErr = err
			return s.recordReadDenied(ctx, tx, actor, auditReadInput{office: app.Office, requestID: requestID, purpose: audit.PurposeReadDetail, targetKind: refusalTargetSelection, reason: refusalReasonValidationFailed})
		}
		if err := s.recordRead(ctx, tx, actor, auditReadInput{office: app.Office, requestID: requestID, purpose: audit.PurposeReadDetail, targetKind: refusalTargetSelection, target: app.Reference, reason: "tax_choice_evaluation"}); err != nil {
			return err
		}
		out = TaxChoiceEvaluation{PackVersion: s.pack.Edition, Context: contextOnboarding, Eligibility: decisions}
		return nil
	})
	if err != nil {
		return TaxChoiceEvaluation{}, err
	}
	if outcomeErr != nil {
		return TaxChoiceEvaluation{}, outcomeErr
	}
	return out, nil
}

func (s *Service) evaluateOnboardingChoices(app Application, req EvaluateSelectionsRequest, today string) ([]countrypack.TaxDecision, error) {
	if app.Purpose == purposeLight && req.Selections != nil && len(*req.Selections) > 0 {
		return nil, validationError(issueList{{
			Pointer: selectionPointer, Reason: reasonNotAllowed, Detail: "type selections are not allowed on the light path",
		}})
	}
	choices := onboardingChoices(app, req, s.pack)
	normalized, issues := party.PrepareTaxChoices(choices, s.pack, true, today)
	if len(issues) > 0 {
		return nil, validationError(issueList(issues))
	}
	preview := req.Selections == nil && len(app.Selections) == 0
	opts := append(s.evalOptions(), countrypack.WithCataloguePreview(preview), countrypack.WithEvidenceChannel(app.Source))
	return party.EvaluateTaxChoices(app.Profile, normalized, s.pack, today, true, opts...), nil
}

func onboardingChoices(app Application, req EvaluateSelectionsRequest, pack *countrypack.Pack) []countrypack.TaxChoice {
	if req.Selections != nil {
		return *req.Selections
	}
	if len(app.Selections) > 0 {
		return app.Selections
	}
	if app.Purpose == purposeLight {
		return []countrypack.TaxChoice{}
	}
	return party.DefaultTaxChoices(pack)
}

// EvaluateTaxChoices applies section 4 to later requests for an active
// taxpayer, using the current profile revision. It never stores a decision.
func (s *Service) EvaluateTaxChoices(ctx context.Context, actor auth.Principal, requestID, tin string, req EvaluateSelectionsRequest) (TaxChoiceEvaluation, error) {
	var out TaxChoiceEvaluation
	var outcomeErr error
	today := localDay(s.pack, s.clock.Now())
	err := s.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		evaluation, resultErr, txErr := s.evaluateTaxChoicesTx(ctx, tx, actor, requestID, tin, req, today)
		if txErr != nil {
			return txErr
		}
		outcomeErr = resultErr
		out = evaluation
		return nil
	})
	if err != nil {
		return TaxChoiceEvaluation{}, err
	}
	if outcomeErr != nil {
		return TaxChoiceEvaluation{}, outcomeErr
	}
	return out, nil
}

func (s *Service) evaluateTaxChoicesTx(ctx context.Context, tx pgx.Tx, actor auth.Principal, requestID, tin string,
	req EvaluateSelectionsRequest, today string) (TaxChoiceEvaluation, error, error) {
	if actor.ID == "" {
		return TaxChoiceEvaluation{}, domain.ErrForbidden, s.recordReadDenied(ctx, tx, actor, auditReadInput{office: refusalOffice(actor), requestID: requestID, purpose: audit.PurposeReadDetail, targetKind: refusalTargetSelection, reason: refusalReasonForbidden})
	}
	if !s.pack.TINRule().ValidTIN(tin) {
		return TaxChoiceEvaluation{}, validationError(issueList{{Pointer: tinPointer, Reason: reasonInvalidFormat, Detail: detailInvalidTIN}}),
			s.recordReadDenied(ctx, tx, actor, auditReadInput{office: string(actor.Office), requestID: requestID, purpose: audit.PurposeReadDetail, targetKind: refusalTargetSelection, reason: refusalReasonValidationFailed})
	}
	partyInfo, taxpayer, found, err := loadPartyByTIN(ctx, tx, tin)
	if err != nil {
		return TaxChoiceEvaluation{}, nil, err
	}
	if !found {
		return TaxChoiceEvaluation{}, domain.ErrNotFound, s.recordReadDenied(ctx, tx, actor, auditReadInput{office: string(actor.Office), requestID: requestID, purpose: audit.PurposeReadDetail, targetKind: refusalTargetSelection, reason: refusalReasonNotFound})
	}
	if err := s.authorizeDossierRead(ctx, tx, actor, partyInfo); err != nil {
		return TaxChoiceEvaluation{}, err, s.recordReadDenied(ctx, tx, actor, auditReadInput{office: officeOr(string(actor.Office), refusalOffice(actor)), requestID: requestID, purpose: audit.PurposeReadDetail, targetKind: refusalTargetSelection, reason: refusalReason(err)})
	}
	profile, found, err := loadPartyProfile(ctx, tx, partyInfo.Reference, partyInfo.Revision)
	if err != nil {
		return TaxChoiceEvaluation{}, nil, err
	}
	if !found {
		return TaxChoiceEvaluation{}, nil, fmt.Errorf("party profile missing for %s", partyInfo.Reference)
	}
	normalized, syntaxIssues := party.PrepareTaxChoices(laterTaxChoices(req, s.pack), s.pack, false, today)
	if len(syntaxIssues) > 0 {
		return TaxChoiceEvaluation{}, validationError(issueList(syntaxIssues)),
			s.recordReadDenied(ctx, tx, actor, auditReadInput{office: partyInfo.Office, requestID: requestID, purpose: audit.PurposeReadDetail, targetKind: refusalTargetSelection, reason: refusalReasonValidationFailed})
	}
	available, err := availableTaxTypes(ctx, tx, taxpayer.Reference, "")
	if err != nil {
		return TaxChoiceEvaluation{}, nil, err
	}
	opts := append(s.evalOptions(), countrypack.WithAvailableTypes(available))
	channel := typeRequestChannel(actor, partyInfo)
	if channel == channelStaff {
		channel = sourceAssisted
	}
	opts = append(opts, countrypack.WithCataloguePreview(req.Selections == nil), countrypack.WithEvidenceChannel(channel))
	decisions := party.EvaluateTaxChoices(profile, normalized, s.pack, today, false, opts...)
	readiness, err := s.customsReadiness(ctx, tx, taxpayer.Reference, today)
	if err != nil {
		return TaxChoiceEvaluation{}, nil, err
	}
	if err := s.recordRead(ctx, tx, actor, auditReadInput{office: partyInfo.Office, requestID: requestID, purpose: audit.PurposeReadDetail, targetKind: refusalTargetSelection, target: partyInfo.Reference, reason: "tax_choice_evaluation"}); err != nil {
		return TaxChoiceEvaluation{}, nil, err
	}
	return TaxChoiceEvaluation{PackVersion: s.pack.Edition, Context: contextLater, Eligibility: decisions, CustomsReadiness: readiness}, nil, nil
}

func laterTaxChoices(req EvaluateSelectionsRequest, pack *countrypack.Pack) []countrypack.TaxChoice {
	if req.Selections != nil {
		return *req.Selections
	}
	return party.DefaultTaxChoices(pack)
}

func (s *Service) authorizeTaxChoiceRead(actor auth.Principal, partyInfo partyRecord) error {
	if partyInfo.Owner != "" && actor.ID == domain.PrincipalID(partyInfo.Owner) {
		return nil
	}
	if !actor.HasAnyRole(auth.RoleMaker, auth.RoleChecker, auth.RoleAuditor) || !s.validStaffOffice(actor) {
		return domain.ErrForbidden
	}
	if !s.assignmentMatches(actor, partyInfo.Office, partyInfo.segment) {
		return domain.ErrNotFound
	}
	return nil
}

// LookupByTIN returns a party profile and active taxpayer binding to scoped
// staff in the party's serving office.
func (s *Service) LookupByTIN(ctx context.Context, actor auth.Principal, requestID, tin string) (ProfileView, error) {
	return s.lookupDossier(ctx, actor, requestID, tin, emergencyUse{})
}

func (s *Service) lookupDossier(ctx context.Context, actor auth.Principal, requestID, tin string, use emergencyUse) (ProfileView, error) {
	tin = s.pack.TINRule().SearchTIN(tin)
	var out ProfileView
	var outcomeErr error
	err := s.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		view, resultErr, txErr := s.lookupByTINTx(ctx, tx, actor, requestID, tin, use)
		if txErr != nil {
			return txErr
		}
		outcomeErr = resultErr
		out = view
		return nil
	})
	if err != nil {
		return ProfileView{}, err
	}
	if outcomeErr != nil {
		return ProfileView{}, outcomeErr
	}
	return out, nil
}

func (s *Service) lookupByTINTx(ctx context.Context, tx pgx.Tx, actor auth.Principal, requestID, tin string, use emergencyUse) (ProfileView, error, error) {
	if actor.ID == "" || !actor.HasAnyRole(auth.RoleMaker, auth.RoleChecker, auth.RoleAuditor) || !s.validStaffOffice(actor) {
		return ProfileView{}, domain.ErrForbidden, s.recordReadDenied(ctx, tx, actor, auditReadInput{office: refusalOffice(actor), requestID: requestID, purpose: audit.PurposeReadDetail, targetKind: refusalTargetLookup, reason: refusalReasonForbidden})
	}
	if !s.pack.TINRule().ValidTIN(tin) {
		return ProfileView{}, validationError(issueList{{Pointer: tinPointer, Reason: reasonInvalidFormat, Detail: detailInvalidTIN}}),
			s.recordReadDenied(ctx, tx, actor, auditReadInput{office: string(actor.Office), requestID: requestID, purpose: audit.PurposeReadDetail, targetKind: refusalTargetLookup, reason: refusalReasonValidationFailed})
	}
	partyInfo, taxpayer, found, err := loadPartyByTIN(ctx, tx, tin)
	if err != nil {
		return ProfileView{}, nil, err
	}
	if !found {
		return ProfileView{}, domain.ErrNotFound, s.recordReadDenied(ctx, tx, actor, auditReadInput{office: string(actor.Office), requestID: requestID, purpose: audit.PurposeReadDetail, targetKind: refusalTargetLookup, reason: refusalReasonNotFound})
	}
	if denied, err := s.authorizeLookup(ctx, tx, actor, requestID, partyInfo, taxpayer, use); err != nil || denied != nil {
		return ProfileView{}, denied, err
	}
	profile, found, err := loadPartyProfile(ctx, tx, partyInfo.Reference, partyInfo.Revision)
	if err != nil {
		return ProfileView{}, nil, err
	}
	if !found {
		return ProfileView{}, nil, fmt.Errorf("party profile missing for %s", partyInfo.Reference)
	}
	view, err := s.profileViewFromTx(ctx, tx, partyInfo, taxpayer, profile, true)
	if err != nil {
		return ProfileView{}, nil, err
	}
	view.Profile.MaskForStaff()
	view.DisplayName = protected.Name(view.DisplayName)
	view.LegalReferrals, err = s.dossierReferrals(ctx, tx, partyInfo.Reference)
	return view, nil, err
}

func (s *Service) authorizeLookup(ctx context.Context, tx pgx.Tx, actor auth.Principal, requestID string, partyInfo partyRecord, taxpayer TaxpayerSummary, use emergencyUse) (error, error) {
	if use != (emergencyUse{}) {
		return s.useEmergencyGrant(ctx, tx, actor, requestID, partyInfo.Reference, taxpayer.Reference, use)
	}
	if !s.assignmentMatches(actor, partyInfo.Office, partyInfo.segment) {
		allowed, accessErr := s.receivingDossierAccess(ctx, tx, actor, taxpayer.Reference, partyInfo.segment)
		if accessErr != nil {
			return nil, accessErr
		}
		if !allowed {
			return domain.ErrNotFound, s.recordReadDenied(ctx, tx, actor, auditReadInput{office: string(actor.Office), requestID: requestID, purpose: audit.PurposeReadDetail, targetKind: refusalTargetLookup, reason: refusalReasonNotFound})
		}
	}
	return nil, s.recordRead(ctx, tx, actor, auditReadInput{office: partyInfo.Office, requestID: requestID, purpose: audit.PurposeReadDetail, targetKind: refusalTargetLookup, target: partyInfo.Reference, reason: "taxpayer_lookup"})
}

// OwnProfile returns the profile bound to the signed-in owner.
func (s *Service) OwnProfile(ctx context.Context, actor auth.Principal, requestID string) (ProfileView, error) {
	var out ProfileView
	var outcomeErr error
	err := s.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		view, resultErr, txErr := s.ownProfileTx(ctx, tx, actor, requestID)
		if txErr != nil {
			return txErr
		}
		outcomeErr = resultErr
		out = view
		return nil
	})
	if err != nil {
		return ProfileView{}, err
	}
	if outcomeErr != nil {
		return ProfileView{}, outcomeErr
	}
	return out, nil
}

func (s *Service) ownProfileTx(ctx context.Context, tx pgx.Tx, actor auth.Principal, requestID string) (ProfileView, error, error) {
	if actor.ID == "" {
		return ProfileView{}, domain.ErrForbidden, s.recordReadDenied(ctx, tx, actor, auditReadInput{office: refusalOffice(actor), requestID: requestID, purpose: audit.PurposeReadDetail, targetKind: refusalTargetProfile, reason: refusalReasonForbidden})
	}
	partyInfo, found, err := loadPartyByOwner(ctx, tx, string(actor.ID))
	if err != nil {
		return ProfileView{}, nil, err
	}
	if !found {
		return ProfileView{}, domain.ErrNotFound, s.recordReadDenied(ctx, tx, actor, auditReadInput{office: refusalOffice(actor), requestID: requestID, purpose: audit.PurposeReadDetail, targetKind: refusalTargetProfile, reason: refusalReasonNotFound})
	}
	taxpayer, found, err := loadTaxpayerByParty(ctx, tx, partyInfo.Reference)
	if err != nil {
		return ProfileView{}, nil, err
	}
	if !found {
		return ProfileView{}, nil, fmt.Errorf("taxpayer missing for party %s", partyInfo.Reference)
	}
	profile, found, err := loadPartyProfile(ctx, tx, partyInfo.Reference, partyInfo.Revision)
	if err != nil {
		return ProfileView{}, nil, err
	}
	if !found {
		return ProfileView{}, nil, fmt.Errorf("party profile missing for %s", partyInfo.Reference)
	}
	if err := s.recordRead(ctx, tx, actor, auditReadInput{office: partyInfo.Office, requestID: requestID, purpose: audit.PurposeReadDetail, targetKind: refusalTargetProfile, target: partyInfo.Reference, reason: "own_profile_read"}); err != nil {
		return ProfileView{}, nil, err
	}
	view, err := s.profileViewFromTx(ctx, tx, partyInfo, taxpayer, profile, false)
	if err != nil {
		return ProfileView{}, nil, err
	}
	return view, nil, nil
}

func (s *Service) profileViewFromTx(ctx context.Context, tx pgx.Tx, partyInfo partyRecord,
	taxpayer TaxpayerSummary, profile party.Profile, withSegmentation bool) (ProfileView, error) {
	firstImport, risk, segmentation, err := loadProfileViewDetails(ctx, tx, partyInfo.Reference, partyInfo.Revision)
	if err != nil {
		return ProfileView{}, err
	}
	delivery, err := loadRiskDeliveryForRisk(ctx, tx, risk)
	if err != nil {
		return ProfileView{}, err
	}
	view := ProfileView{
		DisplayTIN: s.pack.TINRule().Display(taxpayer.TIN),
		Party:      partyInfo.Reference, Application: partyInfo.Application, Kind: partyInfo.Kind,
		DisplayName: partyInfo.DisplayName, Office: partyInfo.Office,
		PackVersion: partyInfo.PackVersion, Revision: partyInfo.Revision,
		Profile: profile, Taxpayer: taxpayer, FirstImportIntentOn: firstImport,
		Risk: risk, RiskDelivery: delivery,
	}
	terminal, err := s.profileTerminalArchive(ctx, tx, taxpayer)
	if err != nil {
		return ProfileView{}, err
	}
	accreditation, err := loadCurrentAccreditation(ctx, tx, partyInfo.Reference)
	if err != nil {
		return ProfileView{}, err
	}
	view.Accreditation = accreditation
	view.FilingSignals, err = loadFilingSignals(ctx, tx, partyInfo.Reference)
	if err != nil {
		return ProfileView{}, err
	}
	if profile.SimplifiedVATOnly {
		view.Taxpayer.SimplifiedVATOnly = true
		view.FilingSignals = s.digitalFilingSignals(partyInfo)
	}
	view.EffectiveDate = terminal.EffectiveDate
	view.Archived = terminal.Archived
	view.ArchivedAt = terminal.ArchivedAt
	view.TerminalEventDate = terminal.TerminalEventDate
	view.RetentionYears = terminal.RetentionYears
	view.RetentionUntil = terminal.RetentionUntil
	view.ReadOnly = terminal.ReadOnly
	view.History = terminal.History
	if withSegmentation {
		view.Segmentation = segmentation
	}
	return view, nil
}

func (s *Service) hydrateProposal(ctx context.Context, app *Application) error {
	if app.Purpose == PurposeProfileAmendment {
		route, found, err := loadTierRoute(ctx, s.store, app.Reference, app.Revision)
		if err != nil {
			return err
		}
		if found {
			app.TierRouting = &route
		}
	}
	shared, sharedFound, err := loadSharedBankRequest(ctx, s.store, app.Reference, app.Revision)
	if err != nil {
		return err
	}
	if sharedFound && shared.Shared {
		app.SharedBank = &SharedBankStatus{
			Shared:                   true,
			Cleared:                  shared.Cleared,
			RequiresBankConfirmation: !shared.Cleared,
		}
	}
	return nil
}
