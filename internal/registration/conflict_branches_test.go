package registration

import (
	"errors"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/party"
	"github.com/mtjikuzu/civiclevy/internal/testpack"
)

func assertConflictInfo(t *testing.T, err error, pointer string, reason domain.Code) {
	t.Helper()
	var conflict domain.ConflictError
	if !errors.As(err, &conflict) {
		t.Fatalf("error = %v, want conflict", err)
	}
	info := conflict.Conflict()
	if info.Pointer != pointer || info.Reason != reason {
		t.Fatalf("conflict info = %+v, want %s %s", info, pointer, reason)
	}
}

func testConflictPack(t *testing.T) *countrypack.Pack {
	t.Helper()
	pack, err := testpack.Default(clock.NewFixedClock(fixedInstant))
	if err != nil {
		t.Fatal(err)
	}
	return pack
}

func TestTypedConflictMethodsNameRules(t *testing.T) {
	t.Parallel()
	errorsList := []struct {
		err     domain.ConflictError
		pointer string
		reason  domain.Code
	}{
		{&openMaintenanceRequestError{reference: "draft-1"}, "/open_request", "maintenance_request_open"},
		{&BankConfirmationRequiredError{}, "/bank_confirmation_reference", reasonBankConfirmationRequired},
		{&DeregistrationClearanceBlockedError{}, "/clearance", domain.ReasonClearanceBlocked},
		{&SuspensionBlockedError{}, "/clearance", domain.ReasonClearanceBlocked},
	}
	for _, tc := range errorsList {
		info := tc.err.Conflict()
		if info.Pointer != tc.pointer || info.Reason != tc.reason {
			t.Errorf("%T conflict info = %+v, want %s %s", tc.err, info, tc.pointer, tc.reason)
		}
	}
}

func TestPureConflictGuards(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	pack := testConflictPack(t)
	s := &Service{pack: pack}
	revision := 1
	evidence := "BANKPROOF12345"
	reasons := []struct {
		name    string
		run     func() error
		pointer string
		reason  domain.Code
	}{
		{"change set purpose", func() error {
			_, err := s.captureProfileChangeSet(ctx, nil, Application{Purpose: purposeFull}, fixedInstant)
			return err
		}, "/change_set", domain.ReasonChangeSetConflict},
		{"accreditation effective date", func() error {
			snapshot := accreditationSnapshot{AccreditationView: AccreditationView{Revision: 1, ValidStart: "2026-01-01", ValidEnd: "2026-12-31", State: accreditationStateActive}, lastDate: "2026-02-01"}
			return snapshot.validateChange(accreditationProposal{Revision: &revision, EffectiveDate: "2026-01-15", Reason: "correction"}, "2026-03-01")
		}, pointerEffectiveDate, domain.ReasonAccreditationConflict},
		{"replacement unique violation", func() error {
			return replacementPersistenceError(&pgconn.PgError{Code: "23505"})
		}, pointerReplacement, domain.ReasonReplacementAlreadyPending},
		{"stale subscriber snapshot", func() error {
			subscriber := &LocalRegistrationSubscriber{Reference: "reg-1", Day: "2026-01-01", view: Snapshot{DatedFacts: &DatedFacts{DetailsVersion: 2}}}
			return subscriber.replace(Snapshot{RegistrationReference: "reg-1", Date: "2026-01-01", DatedFacts: &DatedFacts{DetailsVersion: 1}, Eligibility: "active"})
		}, "/details_version", domain.ReasonStaleRevision},
		{"evidence context prior profile", func() error {
			_, err := applicationEvidenceContext(Application{Purpose: PurposeProfileAmendment})
			return err
		}, "/profile", domain.ReasonEvidenceCatalogueConflict},
		{"amendment identity target", func() error {
			return s.validateAmendmentIdentity(ctx, nil, Application{Reference: "draft-1"}, party.Profile{})
		}, pointerParty, domain.ReasonInvalidState},
		{"unconfigured tax type", func() error {
			_, err := s.persistTypeRegistrations(ctx, nil, typePersistInput{choices: []countrypack.TaxChoice{{Type: "not_configured"}}})
			return err
		}, "/selections", domain.ReasonNotAllowed},
		{"pack validity reactivation", func() error {
			return s.verifyParentReactivation(TaxpayerStatusRequest{SupportingReference: "SUP", EventDate: "2026-01-01"}, "2099-01-01")
		}, "/event_date", domain.ReasonPackEditionOutsideWindow},
		{"succession merger status", func() error {
			return s.completeSuccession(ctx, nil, successionCommand{actor: auth.Principal{ID: "principal-checker-a"}},
				parentActionContext{taxpayer: TaxpayerSummary{Status: TaxpayerStatusDeregistered}}, succession{Kind: successionMerger}, fixedInstant)
		}, "/taxpayer", domain.ReasonTaxpayerStatusRefused},
		{"tier already cleared", func() error {
			_, err := s.enforceTierTwoRequirements(ctx, nil, Application{Reference: "draft-1"},
				domain.PrincipalID("principal-checker-a"), TierRouting{ClearanceSource: ClearanceSourceAutomatedMatch}, completionContext{}, fixedInstant)
			return err
		}, pointerTierRoute, domain.ReasonTierAlreadyCleared},
		{"tier independent review", func() error {
			_, err := s.enforceTierTwoRequirements(ctx, nil, Application{Reference: "draft-1"},
				domain.PrincipalID("principal-checker-a"), TierRouting{RegistryCheckOutcome: CheckOutcomeFailed}, completionContext{}, fixedInstant)
			return err
		}, pointerTierRoute, domain.ReasonIndependentReviewRequired},
		{"tier automated match", func() error {
			_, err := s.clearTierTwoAutomatedMatch(ctx, nil, Application{Reference: "draft-1"}, TierRouting{Tier: countrypack.ChangeTierHigh}, fixedInstant)
			return err
		}, pointerTierRoute, domain.ReasonAutomatedMatchNotAllowed},
		{"type transition invalid", func() error {
			_, err := s.applyTypeTransitionTx(ctx, nil, typeTransitionInput{data: typeActionContext{reg: TypeRegistration{State: "unknown"}}, toState: TypeRegistrationStateActive})
			return err
		}, pointerState, domain.ReasonTypeStateRefused},
		{"type withdraw not pending", func() error {
			_, err := s.withdrawAuthorizedType(ctx, nil, typeTransitionInput{data: typeActionContext{reg: TypeRegistration{State: TypeRegistrationStateActive}, partyInfo: partyRecord{Reference: "typereg-1"}}},
				ReasonRequest{Revision: nil, Reason: &evidence})
			return err
		}, pointerState, domain.ReasonTypeStateRefused},
		{"type close not started", func() error {
			_, err := s.transitionTypeStatus(ctx, nil, typeActionContext{partyInfo: partyRecord{}},
				TypeStatusRequest{ProposedState: TypeStatusProposalClose}, fixedInstant, "2026-01-01")
			return err
		}, "/effective_start", domain.ReasonTypeStateRefused},
		{"type suspension replay", func() error {
			_, err := s.replaySuspensionStatusDecision(ctx, nil, auth.Principal{ID: "principal-checker-a"}, typeActionContext{partyInfo: partyRecord{}}, TypeStatusRequest{DecisionState: TypeStatusRequestApproved}, false)
			return err
		}, pointerTypeStatusRequest, domain.ReasonTypeStatusRefused},
		{"type closure transition", func() error {
			_, err := s.approveTypeClosure(ctx, nil, typeClosureApprovalInput{action: typeClosureActionInput{data: typeActionContext{reg: TypeRegistration{State: TypeRegistrationStateActive}, partyInfo: partyRecord{}}, statusReq: TypeStatusRequest{ProposedState: "unknown"}}})
			return err
		}, pointerState, domain.ReasonTypeStateRefused},
		{"type closure withdrawal decided", func() error {
			return s.withdrawTypeClosureAsTaxpayerStateTx(ctx, nil, typeClosureStateWithdrawalInput{action: typeClosureActionInput{data: typeActionContext{partyInfo: partyRecord{}}, statusReq: TypeStatusRequest{DecisionState: TypeStatusRequestRejected}}})
		}, pointerStatusRequest, domain.ReasonClosureAlreadyDecided},
		{"check cycle not exhausted", func() error {
			_, err := s.selectCycleTargets(Application{}, map[string]CheckAttempt{}, "")
			return err
		}, pointerProvider, domain.ReasonCheckNotExhausted},
	}
	for _, tc := range reasons {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assertConflictInfo(t, tc.run(), tc.pointer, tc.reason)
		})
	}
}

func TestReceiveCheckResultRequiresProvider(t *testing.T) {
	t.Parallel()
	actor := auth.Principal{ID: "principal-service", Roles: []auth.Role{auth.RoleService}}
	_, err := (&Service{}).ReceiveCheckResult(t.Context(), actor, "req-1", "draft-1",
		CheckResultRequest{Revision: stringInt(1), Cycle: stringInt(1), Attempt: stringInt(1)})
	var validation *party.ValidationError
	if !errors.As(err, &validation) || len(validation.Issues) == 0 || validation.Issues[0].Pointer != pointerProvider {
		t.Fatalf("ReceiveCheckResult error = %v, want provider validation issue", err)
	}
}
