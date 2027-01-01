package payments

import (
	"context"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/audit"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

// PayoutAccountDeps are the dependencies for the payout account service.
type PayoutAccountDeps struct {
	Store         *Store
	Pack          *countrypack.Pack
	Clock         clock.Clock
	Registry      RegistryFacts
	StepUp        StepUp
	PayeeVerifier PayeeVerifier
	Writer        *audit.Writer
}

// PayoutAccountService registers, verifies and reads taxpayer payout accounts.
type PayoutAccountService struct {
	store         *Store
	pack          *countrypack.Pack
	clock         clock.Clock
	registry      RegistryFacts
	stepUp        StepUp
	payeeVerifier PayeeVerifier
	writer        *audit.Writer
	approval      *ApprovalService
}

// NewPayoutAccountService builds the payout account service.
func NewPayoutAccountService(deps PayoutAccountDeps) *PayoutAccountService {
	writer := deps.Writer
	if writer == nil && deps.Clock != nil {
		writer = audit.NewWriter(deps.Clock)
	}
	return &PayoutAccountService{
		store: deps.Store, pack: deps.Pack, clock: deps.Clock,
		registry: deps.Registry, stepUp: deps.StepUp,
		payeeVerifier: deps.PayeeVerifier, writer: writer,
		approval: NewApprovalService(deps.Store, deps.Pack, deps.Clock),
	}
}

func (s *PayoutAccountService) available() error {
	if s == nil || s.store == nil || s.pack == nil || s.clock == nil ||
		s.registry == nil || s.writer == nil || s.approval == nil {
		return domain.ErrUnavailable
	}
	return nil
}

func (s *PayoutAccountService) canManagePayments(actor auth.Principal) bool {
	if s == nil {
		return false
	}
	return hasManagePaymentsRole(actor, s.pack)
}

// Payout account staff access is broader than permission to manage payments.
func (s *PayoutAccountService) isOfficer(actor auth.Principal) bool {
	if actor.ID == "" {
		return false
	}
	for _, role := range actor.Roles {
		if role != auth.RoleApplicant {
			return true
		}
	}
	return s.canManagePayments(actor)
}

// Create registers a payout account owned by the taxpayer. Only the taxpayer
// owner may register online, and a third-party holder is refused. A payments
// officer at a branch may instead record a third-party account with a pack
// basis and evidence, pending two officer approvals.
func (s *PayoutAccountService) Create(ctx context.Context, actor auth.Principal,
	requestID string, req CreatePayoutAccountRequest,
) (PayoutAccount, error) {
	if err := s.available(); err != nil {
		return PayoutAccount{}, err
	}
	taxpayer := strings.TrimSpace(req.TaxpayerReference)
	if taxpayer == "" {
		return PayoutAccount{}, newPayoutValidationError(api.FieldError{
			Pointer: "/taxpayer_reference", Reason: "missing", Detail: "taxpayer_reference is required",
		})
	}
	if actor.ID == "" {
		return PayoutAccount{}, domain.ErrForbidden
	}
	scope, err := s.registry.AccountScope(ctx, taxpayer, actor.ID)
	if err != nil {
		return PayoutAccount{}, err
	}
	if scope.Owner == "" {
		return PayoutAccount{}, domain.ErrNotFound
	}
	owner := scope.Owner == actor.ID
	if !owner && !s.canManagePayments(actor) {
		return PayoutAccount{}, ownerOnlyError()
	}
	identifier, holder, issue := s.validateCreateRequest(req)
	if issue != nil {
		return PayoutAccount{}, issue
	}
	names, err := s.holderNames(ctx, taxpayer)
	if err != nil {
		return PayoutAccount{}, err
	}
	holderIsTaxpayer := len(names) == 0 || holderNameMatches(holder, names)
	kind, err := taxpayerKind(ctx, s.registry, taxpayer)
	if err != nil {
		return PayoutAccount{}, err
	}
	if !owner {
		return s.createAsStaff(ctx, actor, requestID, createAsStaffInput{
			taxpayer: taxpayer, holder: holder, identifier: identifier,
			kind: kind, holderIsTaxpayer: holderIsTaxpayer, req: req,
		})
	}
	if !holderIsTaxpayer {
		return PayoutAccount{}, thirdPartyNotAllowed()
	}
	stepUpRef, err := s.verifyStepUp(ctx, actor.ID, req.StepUpProof)
	if err != nil {
		return PayoutAccount{}, err
	}
	return s.insertAccount(ctx, payoutAccountDraft{
		actor: actor, requestID: requestID, taxpayer: taxpayer, holder: holder,
		identifier: identifier, stepUpRef: stepUpRef, kind: kind,
	})
}

func taxpayerKind(ctx context.Context, registry RegistryFacts, taxpayer string) (string, error) {
	if registry == nil {
		return "", nil
	}
	facts, ok := registry.(TaxpayerKindFacts)
	if !ok {
		return "", nil
	}
	return facts.TaxpayerKind(ctx, taxpayer)
}

type createAsStaffInput struct {
	taxpayer         string
	holder           string
	identifier       string
	kind             string
	holderIsTaxpayer bool
	req              CreatePayoutAccountRequest
}

type payoutAccountDraft struct {
	actor      auth.Principal
	requestID  string
	taxpayer   string
	holder     string
	identifier string
	stepUpRef  string
	kind       string
}

func (s *PayoutAccountService) createAsStaff(ctx context.Context, actor auth.Principal,
	requestID string, in createAsStaffInput,
) (PayoutAccount, error) {
	if in.holderIsTaxpayer {
		return PayoutAccount{}, ownerOnlyError()
	}
	if strings.TrimSpace(string(actor.Office)) == "" {
		return PayoutAccount{}, domain.NewForbidden(domain.ReasonOfficeScope, "/office",
			"Third-party registration requires an active office.")
	}
	return s.insertThirdParty(ctx, actor, requestID, in)
}

func (s *PayoutAccountService) validateCreateRequest(req CreatePayoutAccountRequest) (string, string, error) {
	identifier, identifierOK := normalizePayoutIdentifier(req.AccountIdentifier, s.pack)
	holder, holderOK := normalizeHolderName(req.HolderName)
	var issues []api.FieldError
	if !identifierOK {
		issues = append(issues, api.FieldError{
			Pointer: "/" + payoutAccountIdentifier, Reason: "account_identifier_invalid",
			Detail: "account identifier does not match the configured format",
		})
	}
	if !holderOK {
		issues = append(issues, api.FieldError{
			Pointer: "/" + payoutAccountHolderName, Reason: "holder_name_required",
			Detail: "holder name is required",
		})
	}
	return identifier, holder, newPayoutValidationError(issues...)
}

func ownerOnlyError() error {
	return domain.NewForbidden(domain.ReasonOwnerOnly, "/taxpayer_reference",
		"only the taxpayer owner may change a payout account")
}

func thirdPartyNotAllowed() error {
	return domain.NewConflict(domain.ReasonThirdPartyNotAllowed, "/holder_name",
		"payout account holder must be the taxpayer unless recorded at a branch with a pack basis and two approvals")
}

func (s *PayoutAccountService) holderNames(ctx context.Context, taxpayer string) ([]string, error) {
	holderFacts, ok := s.registry.(AccountHolderNamesFacts)
	if !ok {
		return nil, nil
	}
	return holderFacts.AccountHolderNames(ctx, taxpayer)
}

func (s *PayoutAccountService) verifyStepUp(ctx context.Context, actor domain.PrincipalID, proof string) (string, error) {
	if s.stepUp == nil {
		return "", domain.NewConflict(domain.ReasonStepUpRequired, "/step_up_proof",
			"step-up authentication is required")
	}
	reference, err := s.stepUp.VerifyStepUp(ctx, actor, strings.TrimSpace(proof))
	if err != nil || strings.TrimSpace(reference) == "" {
		return "", domain.NewConflict(domain.ReasonStepUpRequired, "/step_up_proof",
			"step-up authentication is required")
	}
	return strings.TrimSpace(reference), nil
}

func (s *PayoutAccountService) insertAccount(ctx context.Context,
	in payoutAccountDraft,
) (PayoutAccount, error) {
	now := s.clock.Now().UTC()
	row := storedPayoutAccount{
		Reference: newPayoutAccountReference(), Taxpayer: in.taxpayer, HolderName: in.holder,
		AccountIdentifierLastFour: payoutIdentifierLastFour(in.identifier),
		AccountIdentifierLength:   utf8.RuneCountInString(in.identifier),
		StepUpReference:           in.stepUpRef,
		PackVersion:               s.pack.Edition,
		ThirdPartyApprovalState:   ThirdPartyApprovalNotRequired,
		Revision:                  1, CreatedAt: now, UpdatedAt: now,
	}
	err := s.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		key := store.ProfileKey(tx)
		sealed, err := key.Seal([]byte(in.identifier))
		if err != nil {
			return err
		}
		row.AccountIdentifierCipher = sealed
		row.AccountIdentifierIndex = key.BlindIndex(payoutAccountIndexKind, in.identifier)
		state, err := s.registeredPayoutAccountState(ctx, tx,
			row.AccountIdentifierIndex, in.taxpayer, in.kind)
		if err != nil {
			return err
		}
		row.State = state
		if err := insertPayoutAccount(ctx, tx, row); err != nil {
			return err
		}
		return s.writeCreateHistory(ctx, tx, in.actor, in.requestID, row)
	})
	if err != nil {
		return PayoutAccount{}, err
	}
	return payoutAccountView(row), nil
}

func (s *PayoutAccountService) registeredPayoutAccountState(ctx context.Context, tx pgx.Tx,
	index, taxpayer, kind string,
) (string, error) {
	if err := lockPayoutIndex(ctx, tx, index); err != nil {
		return "", err
	}
	count, err := countSharedPayoutTaxpayers(ctx, tx, index, taxpayer)
	if err != nil {
		return "", err
	}
	limit := s.pack.Payments.PayoutAccounts.SharedAccountLimit(kind)
	if count > limit {
		return PayoutAccountStateSuspended, nil
	}
	return PayoutAccountStateUnverified, nil
}

func (s *PayoutAccountService) writeCreateHistory(ctx context.Context, tx pgx.Tx,
	actor auth.Principal, requestID string, row storedPayoutAccount,
) error {
	changed := []string{payoutAccountIdentifier, payoutAccountHolderName, payoutAccountStateField}
	if row.ThirdParty {
		changed = append(changed, thirdPartyBasisField, thirdPartyApprovalField)
	}
	return WriteHistory(ctx, tx, s.writer, HistoryChange{
		Record: audit.HistoryRecord{
			Target: row.Reference, TargetKind: payoutAccountTargetKind, TargetRevision: row.Revision,
			Action: payoutAccountRegistered, Actor: actor.ID, Office: string(actor.Office),
			Outcome: audit.OutcomeSuccess, PreviousState: "", NextState: row.State,
			ChangedFields: changed,
			Purpose:       payoutAccountPurpose, BasisReference: s.pack.Edition,
			Channel: channelForPaymentActor(actor), CorrelationReference: requestID,
			TaxpayerReference: row.Taxpayer,
		},
		After: row,
	})
}

func channelForPaymentActor(actor auth.Principal) string {
	switch {
	case actor.ID == domain.PrincipalID(Source):
		return audit.ChannelService
	case actor.ID == "":
		return audit.ChannelNone
	case actor.HasRole(auth.RoleApplicant):
		return audit.ChannelSelfService
	default:
		return audit.ChannelStaff
	}
}

func (s *PayoutAccountService) authorizeRead(ctx context.Context, actor auth.Principal,
	taxpayer string,
) error {
	if actor.ID == "" {
		return domain.ErrForbidden
	}
	if s.isOfficer(actor) {
		return nil
	}
	scope, err := s.registry.AccountScope(ctx, taxpayer, actor.ID)
	if err != nil {
		return err
	}
	if scope.Owner == "" {
		return domain.ErrNotFound
	}
	if scope.Owner == actor.ID {
		return nil
	}
	if activePayoutMandate(scope.Mandates, s.pack, s.clock.Now()) {
		return nil
	}
	return domain.ErrNotFound
}

func activePayoutMandate(mandates []AccountMandate, pack *countrypack.Pack, now time.Time) bool {
	return activeMandate(mandates, "", pack, now)
}

// Get returns one payout account with its identifier masked.
func (s *PayoutAccountService) Get(ctx context.Context, actor auth.Principal,
	_, reference string,
) (PayoutAccount, error) {
	if err := s.available(); err != nil {
		return PayoutAccount{}, err
	}
	row, found, err := loadPayoutAccount(ctx, s.store, strings.TrimSpace(reference))
	if err != nil {
		return PayoutAccount{}, err
	}
	if !found {
		return PayoutAccount{}, domain.ErrNotFound
	}
	if err := s.authorizeRead(ctx, actor, row.Taxpayer); err != nil {
		return PayoutAccount{}, err
	}
	return payoutAccountView(row), nil
}

// ListByTaxpayer returns every payout account for one taxpayer, masked.
func (s *PayoutAccountService) ListByTaxpayer(ctx context.Context, actor auth.Principal,
	_, taxpayer string,
) ([]PayoutAccount, error) {
	if err := s.available(); err != nil {
		return nil, err
	}
	taxpayer = strings.TrimSpace(taxpayer)
	if taxpayer == "" {
		return nil, domain.ErrNotFound
	}
	if err := s.authorizeRead(ctx, actor, taxpayer); err != nil {
		return nil, err
	}
	rows, err := listPayoutAccounts(ctx, s.store, taxpayer)
	if err != nil {
		return nil, err
	}
	out := make([]PayoutAccount, len(rows))
	for i, row := range rows {
		out[i] = payoutAccountView(row)
	}
	return out, nil
}

// RevealIdentifier opens one payout account identifier in clear. The open is
// a protected read recorded in the same transaction.
func (s *PayoutAccountService) RevealIdentifier(ctx context.Context, actor auth.Principal,
	requestID, reference, purpose string,
) (string, error) {
	if err := s.available(); err != nil {
		return "", err
	}
	row, found, err := loadPayoutAccount(ctx, s.store, strings.TrimSpace(reference))
	if err != nil {
		return "", err
	}
	if !found {
		return "", domain.ErrNotFound
	}
	if err := s.authorizeReveal(ctx, actor, row.Taxpayer); err != nil {
		return "", err
	}
	purpose = strings.TrimSpace(purpose)
	if purpose == "" {
		purpose = audit.PurposeReadDetail
	}
	var identifier string
	err = s.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		plain, err := store.ProfileKey(tx).Open(row.AccountIdentifierCipher)
		if err != nil {
			return err
		}
		identifier = string(plain)
		return s.writer.RecordRead(ctx, tx, audit.Event{
			Actor: actor.ID, Office: string(actor.Office), Channel: channelForPaymentActor(actor),
			Purpose: purpose, Correlation: requestID, Target: row.Reference,
			TargetKind: payoutAccountTargetKind, Reason: payoutAccountReadID,
		})
	})
	if err != nil {
		return "", err
	}
	return identifier, nil
}

func (s *PayoutAccountService) authorizeReveal(ctx context.Context, actor auth.Principal, taxpayer string) error {
	if actor.ID == "" {
		return domain.ErrForbidden
	}
	if s.isOfficer(actor) {
		return nil
	}
	scope, err := s.registry.AccountScope(ctx, taxpayer, actor.ID)
	if err != nil {
		return err
	}
	if scope.Owner == "" || scope.Owner != actor.ID {
		return domain.ErrNotFound
	}
	return nil
}
