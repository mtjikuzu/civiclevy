package registration

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/duplicate"
)

func assertTxConflict(t *testing.T, s *testServer, pointer string, reason domain.Code, fn func(context.Context, pgx.Tx) error) {
	t.Helper()
	err := s.store.WithTx(t.Context(), fn)
	assertConflictInfo(t, err, pointer, reason)
}

func TestServiceConflictTransactionGuards(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	actor := auth.Principal{ID: "principal-checker-a", Roles: []auth.Role{auth.RoleChecker}}
	cases := []struct {
		name    string
		pointer string
		reason  domain.Code
		run     func(ctx context.Context, tx pgx.Tx) error
	}{
		{"pin emergency", pointerRevision, domain.ReasonStaleRevision, func(ctx context.Context, tx pgx.Tx) error {
			_, err := s.svc.pinSubmissionState(ctx, tx, Application{Reference: "missing", Office: "A", Revision: 1}, nil, StateSubmitted, fixedInstant, true)
			return err
		}},
		{"pin normal", pointerRevision, domain.ReasonStaleRevision, func(ctx context.Context, tx pgx.Tx) error {
			_, err := s.svc.pinSubmissionState(ctx, tx, Application{Reference: "missing", Office: "A", Revision: 1}, nil, StateSubmitted, fixedInstant, false)
			return err
		}},
		{"amendment gate missing party", pointerParty, domain.ReasonApplicationNotActive, func(ctx context.Context, tx pgx.Tx) error {
			_, _, err := s.svc.amendmentSubmissionGate(ctx, tx, actor, "req", Application{Reference: "draft-1", Office: "A", Purpose: PurposeProfileAmendment, Party: "missing"}, SubmitRequest{}, duplicate.Subject{})
			return err
		}},
		{"apply holds clear concurrent", pointerRevision, domain.ReasonStaleRevision, func(ctx context.Context, tx pgx.Tx) error {
			return s.svc.applyHoldsAfterResolution(ctx, tx, &Application{Reference: "missing", Office: "A", Revision: 1, State: StateHeld}, nil, actor.ID, "req", fixedInstant)
		}},
		{"apply holds keep concurrent", pointerRevision, domain.ReasonStaleRevision, func(ctx context.Context, tx pgx.Tx) error {
			return s.svc.applyHoldsAfterResolution(ctx, tx, &Application{Reference: "missing", Office: "A", Revision: 1, State: StateHeld}, []string{HoldChecksPending}, actor.ID, "req", fixedInstant)
		}},
		{"rejection link on existing party", "/link_candidate", domain.ReasonNotAllowed, func(ctx context.Context, tx pgx.Tx) error {
			link := "candidate-1"
			app := Application{Reference: "draft-1", Office: "A", Revision: 1, State: StateSubmitted, Purpose: PurposeProfileAmendment, Party: "party-1"}
			return s.svc.prepareRejection(ctx, tx, app, reviewInput{actor: actor, linkCandidate: &link}, "reason")
		}},
		{"review commit concurrent", pointerRevision, domain.ReasonStaleRevision, func(ctx context.Context, tx pgx.Tx) error {
			return s.svc.commitReviewState(ctx, tx, reviewCommitInput{actor: actor, app: Application{Reference: "missing", Office: "A", Revision: 1, State: StateSubmitted}, toState: StateReturned, reason: "reason", now: fixedInstant})
		}},
		{"hold approval concurrent", pointerRevision, domain.ReasonStaleRevision, func(ctx context.Context, tx pgx.Tx) error {
			_, err := s.svc.holdApproval(ctx, tx, Application{Reference: "missing", Office: "A", Revision: 1, State: StateSubmitted}, []string{HoldChecksPending}, actor.ID, fixedInstant, "req")
			return err
		}},
		{"legal hold concurrent", pointerRevision, domain.ReasonStaleRevision, func(ctx context.Context, tx pgx.Tx) error {
			app := Application{Reference: "missing", Office: "A", Revision: 1, State: StateSubmitted}
			return s.svc.moveToLegalHold(ctx, tx, legalReferralInput{app: app, referral: LegalReferral{}, now: fixedInstant}, []string{HoldLegalAdvice}, StateHeld)
		}},
		{"reject taxpayer status concurrent", pointerRevision, domain.ReasonStaleRevision, func(ctx context.Context, tx pgx.Tx) error {
			dec := parentDecisionContext{data: parentActionContext{partyInfo: partyRecord{Reference: "party-1"}}, statusReq: TaxpayerStatusRequest{Reference: "missing"}}
			_, err := s.svc.rejectTaxpayerStatusCore(ctx, tx, parentDecisionRun{actor: actor, dec: dec, reason: "reason", now: fixedInstant})
			return err
		}},
		{"approve taxpayer status concurrent", pointerRevision, domain.ReasonStaleRevision, func(ctx context.Context, tx pgx.Tx) error {
			dec := parentDecisionContext{
				data:      parentActionContext{partyInfo: partyRecord{Reference: "party-1", Office: "A"}, taxpayer: TaxpayerSummary{Reference: "taxpayer-1", Status: TaxpayerStatusActive}, revision: 1},
				statusReq: TaxpayerStatusRequest{Reference: "missing"}, revision: 1,
			}
			return s.svc.applyApprovedStatusTransition(ctx, tx, parentApprovedTransition{actor: actor, dec: dec, reason: "reason", now: fixedInstant, today: "2026-01-01"})
		}},
		{"reconcile held concurrent", pointerRevision, domain.ReasonStaleRevision, func(ctx context.Context, tx pgx.Tx) error {
			app := &Application{Reference: "missing", Office: "A", Revision: 1, State: StateHeld, Holds: []string{"old"}}
			return s.svc.reconcileHeldApplication(ctx, tx, app, []string{"new"}, holdReconcile{Actor: actor.ID, RequestID: "req", Now: fixedInstant})
		}},
		{"clear held concurrent", pointerRevision, domain.ReasonStaleRevision, func(ctx context.Context, tx pgx.Tx) error {
			app := &Application{Reference: "missing", Office: "A", Revision: 1, State: StateHeld}
			return s.svc.clearHeldApplication(ctx, tx, app, holdReconcile{Actor: actor.ID, RequestID: "req", Now: fixedInstant})
		}},
		{"reconcile submitted concurrent", pointerRevision, domain.ReasonStaleRevision, func(ctx context.Context, tx pgx.Tx) error {
			app := &Application{Reference: "missing", Office: "A", Revision: 1, State: StateSubmitted}
			return s.svc.reconcileSubmittedApplication(ctx, tx, app, []string{HoldChecksPending}, holdReconcile{Actor: actor.ID, RequestID: "req", Now: fixedInstant})
		}},
		{"replacement previous identity changed", pointerReplacement, domain.ReasonReplacementDocumentChanged, func(ctx context.Context, tx pgx.Tx) error {
			return s.svc.validateApprovalPreviousIdentity(ctx, tx, replacementMeta{office: "A"}, partyRecord{Reference: "missing"}, DocumentReplacementRequest{Reference: "replacement-1"})
		}},
		{"update claim concurrent", pointerRevision, domain.ReasonStaleRevision, func(ctx context.Context, tx pgx.Tx) error {
			return updateClaim(ctx, tx, Application{Reference: "missing", Office: "A", Revision: 1, State: StateSubmitted}, "principal-checker-a")
		}},
		{"cancel parent status concurrent", pointerRevision, domain.ReasonStaleRevision, func(ctx context.Context, tx pgx.Tx) error {
			statusReq := &TaxpayerStatusRequest{Reference: "missing"}
			return s.svc.cancelPendingParentStatusRequest(ctx, tx, parentStatusCancellationInput{actor: actor, data: parentActionContext{partyInfo: partyRecord{Reference: "party-1"}, taxpayer: TaxpayerSummary{Reference: "taxpayer-1"}}, statusReq: statusReq, reason: "reason", now: fixedInstant})
		}},
		{"release referral hold concurrent", pointerRevision, domain.ReasonStaleRevision, func(ctx context.Context, tx pgx.Tx) error {
			app := &Application{Reference: "missing", Office: "A", Revision: 1, State: StateHeld}
			return releaseReferralHold(ctx, tx, app, fixedInstant)
		}},
		{"ownership declaration concurrent", "/ownership_declaration", domain.ReasonOwnershipStateRefused, func(ctx context.Context, tx pgx.Tx) error {
			subject := ownershipSubject{partyInfo: partyRecord{Reference: "party-1"}, taxpayer: TaxpayerSummary{Reference: "missing"}}
			row := ownershipDeclarationRow{Decl: OwnershipDeclaration{Reference: "missing"}}
			_, err := s.svc.commitOwnership(ctx, tx, subject, row, nil, ownershipApproval{actor: actor, requestID: "req", now: fixedInstant})
			return err
		}},
		{"programme not submitted", pointerState, domain.ReasonProgrammeStateRefused, func(ctx context.Context, tx pgx.Tx) error {
			checker := auth.Principal{ID: "principal-checker-a", Roles: []auth.Role{auth.RoleChecker}, Office: "A", Offices: []auth.Office{"A"}}
			return s.svc.prepareProgramme(ctx, tx, programmeCommand{actor: checker, requestID: "req"}, Application{Reference: "missing", State: StateDraft}, &programmeApplication{office: "A"})
		}},
		{"reinstatement profile missing", pointerParty, domain.ReasonInvalidState, func(ctx context.Context, tx pgx.Tx) error {
			_, err := s.svc.reinstatementEvidenceIssues(ctx, tx, typeActionContext{reg: TypeRegistration{Taxpayer: "missing"}}, fixedInstant)
			return err
		}},
		{"walk in authority missing", pointerWalkIn, domain.ReasonWalkInAuthorityMissing, func(ctx context.Context, tx pgx.Tx) error {
			return s.svc.enforceWalkInApproval(ctx, tx, Application{Reference: "missing", Revision: 1, Source: sourceAssisted}, TierRouting{})
		}},
		{"customs broker state", "/type_registration", domain.ReasonCustomsPartyStateRefused, func(ctx context.Context, tx pgx.Tx) error {
			return s.svc.changeBroker(ctx, tx, customsInput{actor: actor, requestID: "req", now: fixedInstant}, enquiryTarget{}, TypeRegistrationStatePending, CustomsBroker{})
		}},
		{"accreditation concurrent", pointerRevision, domain.ReasonStaleRevision, func(ctx context.Context, tx pgx.Tx) error {
			rev := 1
			return approveAccreditationChange(ctx, tx, "missing", accreditationChange{Reference: "acc-1", accreditationProposal: accreditationProposal{Revision: &rev, State: accreditationStateActive}}, actor.ID, fixedInstant)
		}},
		{"reject replacement concurrent", pointerRevision, domain.ReasonStaleRevision, func(ctx context.Context, tx pgx.Tx) error {
			req := DocumentReplacementRequest{Reference: "missing", DecisionState: DocumentReplacementPending}
			_, err := s.svc.rejectDocumentReplacementCore(ctx, tx, replacementMeta{actor: actor, office: "A", requestID: "req"}, req, "reason", fixedInstant)
			return err
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assertTxConflict(t, s, tc.pointer, tc.reason, tc.run)
		})
	}
}

func TestTypeServiceConflictTransactionGuards(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	actor := auth.Principal{ID: "principal-checker-a", Roles: []auth.Role{auth.RoleChecker}}
	reason := "reason"
	incomeTax, _ := s.svc.pack.TaxDefinition("income_tax")
	incomeDetails := &countrypack.RegistrationDetails{}
	for code, category := range incomeTax.Income.Categories {
		if category.Subtype != "" {
			incomeDetails.Category = code
			break
		}
	}
	if incomeDetails.Category == "" {
		t.Fatal("pack has no income category with a subtype")
	}
	cases := []struct {
		name    string
		pointer string
		reason  domain.Code
		run     func(ctx context.Context, tx pgx.Tx) error
	}{
		{"eligibility missing taxpayer", "/taxpayer", domain.ReasonTaxpayerNotActive, func(ctx context.Context, tx pgx.Tx) error {
			_, err := s.svc.typeChoiceEligibilityIssues(ctx, tx, TypeRegistration{Taxpayer: "missing"}, "2026-01-01")
			return err
		}},
		{"type approval changed", pointerRevision, domain.ReasonStaleRevision, func(ctx context.Context, tx pgx.Tx) error {
			data := &typeActionContext{reg: TypeRegistration{Reference: "missing", Revision: 1, State: TypeRegistrationStatePending}, partyInfo: partyRecord{Reference: "party-1"}}
			return s.svc.recordTypeApproval(ctx, tx, typeApprovalReview{data: data, actor: actor, reason: "reason", effectiveStart: "2026-01-01", today: "2026-01-01", now: fixedInstant, requestID: "req"})
		}},
		{"type transition changed", pointerRevision, domain.ReasonStaleRevision, func(ctx context.Context, tx pgx.Tx) error {
			_, err := s.svc.applyTypeTransitionTx(ctx, tx, typeTransitionInput{
				actor: actor, data: typeActionContext{reg: TypeRegistration{Reference: "missing", Revision: 1, State: TypeRegistrationStatePending}, partyInfo: partyRecord{Reference: "party-1"}},
				toState: TypeRegistrationStateRejected, decision: DecisionRejected, reason: "reason", office: "A", channel: channelStaff, now: fixedInstant,
			})
			return err
		}},
		{"refine income subtype missing party", pointerParty, domain.ReasonApplicationNotActive, func(ctx context.Context, tx pgx.Tx) error {
			reg := &TypeRegistration{Type: "income_tax", Taxpayer: "missing", Details: incomeDetails}
			return s.svc.refineIncomeSubtype(ctx, tx, typeActivationCommitInput{reg: reg, now: fixedInstant})
		}},
		{"reject type status decided", pointerRevision, domain.ReasonStaleRevision, func(ctx context.Context, tx pgx.Tx) error {
			_, err := s.svc.rejectTypeStatusCore(ctx, tx, typeStatusDecisionRun{
				actor: actor, data: typeActionContext{reg: TypeRegistration{Reference: "typereg-1"}, partyInfo: partyRecord{Reference: "party-1"}},
				statusReq: TypeStatusRequest{Reference: "missing"}, reason: "reason", now: fixedInstant,
			})
			return err
		}},
		{"approve type status changed", pointerRevision, domain.ReasonStaleRevision, func(ctx context.Context, tx pgx.Tx) error {
			_, err := s.svc.applyTypeStatusApproval(ctx, tx, typeStatusDecisionRun{
				actor: actor, data: typeActionContext{reg: TypeRegistration{Reference: "missing", Revision: 1, State: TypeRegistrationStateActive}, partyInfo: partyRecord{Reference: "party-1"}},
				statusReq: TypeStatusRequest{Reference: "missing", ProposedState: TypeStatusProposalReactivate}, reason: "reason", now: fixedInstant, today: "2026-01-01",
			})
			return err
		}},
		{"record type status approval decided", pointerRevision, domain.ReasonStaleRevision, func(ctx context.Context, tx pgx.Tx) error {
			return s.svc.recordTypeStatusApproval(ctx, tx, typeStatusDecisionRun{
				actor: actor, data: typeActionContext{partyInfo: partyRecord{Reference: "party-1"}},
				statusReq: TypeStatusRequest{Reference: "missing"}, reason: "reason", now: fixedInstant, today: "2026-01-01",
			})
		}},
		{"decided type status effective date", pointerTypeStatusRequest, domain.ReasonTypeStatusRefused, func(ctx context.Context, tx pgx.Tx) error {
			_, err := s.svc.decideDecidedTypeStatus(ctx, tx, typeStatusDecisionRun{
				actor: actor, data: typeActionContext{reg: TypeRegistration{Reference: "missing", Revision: 1, State: TypeRegistrationStateActive}, partyInfo: partyRecord{Reference: "party-1"}},
				statusReq: TypeStatusRequest{DecisionState: TypeStatusRequestApproved, ProposedState: TypeStatusProposalReactivate, EffectiveDate: "2026-01-01", Maker: "maker"},
				req:       TypeStatusDecisionRequest{Reason: &reason}, approve: true, now: fixedInstant,
			})
			return err
		}},
		{"replay suspension unavailable", pointerTypeStatusRequest, domain.ReasonTypeStatusRefused, func(ctx context.Context, tx pgx.Tx) error {
			_, err := s.svc.replaySuspensionStatusDecision(ctx, tx, actor, typeActionContext{reg: TypeRegistration{Reference: "missing"}, partyInfo: partyRecord{Reference: "party-1"}},
				TypeStatusRequest{DecisionState: TypeStatusRequestApproved, Maker: "maker"}, true)
			return err
		}},
		{"withdraw closure decision concurrent", pointerRevision, domain.ReasonStaleRevision, func(ctx context.Context, tx pgx.Tx) error {
			return s.svc.applyTypeStatusWithdrawalTx(ctx, tx, typeStatusWithdrawalInput{
				action: typeClosureActionInput{actor: actor, data: typeActionContext{reg: TypeRegistration{Reference: "typereg-1"}, partyInfo: partyRecord{Reference: "party-1"}}, statusReq: TypeStatusRequest{Reference: "missing"}, now: fixedInstant},
				reason: "reason",
			})
		}},
		{"closure archive concurrent", pointerRevision, domain.ReasonStaleRevision, func(ctx context.Context, tx pgx.Tx) error {
			data := typeActionContext{reg: TypeRegistration{Reference: "missing", Revision: 1, State: TypeRegistrationStatePending}, partyInfo: partyRecord{Reference: "party-1"}}
			_, err := s.svc.applyTypeClosureApproval(ctx, tx, typeClosureActionInput{actor: actor, data: data, statusReq: TypeStatusRequest{Reference: "missing", SupportingReference: "SUP"}, now: fixedInstant}, Event{}, "reason", "2026-01-01")
			return err
		}},
		{"backdate application missing", "/application", domain.ReasonInvalidState, func(ctx context.Context, tx pgx.Tx) error {
			selection := []countrypack.TaxChoice{{Type: "vat", RequestedStart: "2026-01-01"}}
			_, err := s.svc.verifyBackdate(ctx, tx, taxTypesRequestInput{
				actor: actor, today: "2026-02-01",
				req: RequestTaxTypesRequest{BackdateEvidence: "BANKPROOF12345", Selections: &selection},
			}, partyRecord{Application: "missing"}, channelStaff)
			return err
		}},
		{"activation start missing taxpayer", "/taxpayer", domain.ReasonTaxpayerNotActive, func(ctx context.Context, tx pgx.Tx) error {
			reg := &TypeRegistration{Reference: "typereg-1", Taxpayer: "missing", Type: "vat", mandatory: true}
			return s.svc.sendActivationStart(ctx, tx, typeActivationCommitInput{reg: reg, day: "2026-01-01", now: fixedInstant})
		}},
		{"type referral application missing", pointerLegalReferral, domain.ReasonLegalReferralConflict, func(ctx context.Context, tx pgx.Tx) error {
			return s.svc.openTypeReferral(ctx, tx, typeActionContext{reg: TypeRegistration{Reference: "typereg-1"}, partyInfo: partyRecord{Office: "A", Application: "missing"}}, actor, "req", "question")
		}},
		{"party evidence profile missing", "/profile", domain.ReasonInvalidState, func(ctx context.Context, tx pgx.Tx) error {
			_, err := s.svc.partyRequirements(ctx, tx, partyRecord{Reference: "missing", Revision: 1}, evidenceContext{})
			return err
		}},
		{"refund ceiling unavailable", "/accreditation", domain.ReasonRefundStateRefused, func(_ context.Context, _ pgx.Tx) error {
			_, err := s.svc.refundCeiling(accreditationSnapshot{AccreditationView: AccreditationView{Subtype: "missing"}}, &refundCertificate{}, "2026-01-01")
			return err
		}},
		{"refund inactive taxpayer", "/taxpayer", domain.ReasonRefundStateRefused, func(ctx context.Context, tx pgx.Tx) error {
			a := accreditationSnapshot{AccreditationView: AccreditationView{}, party: "missing"}
			return s.svc.issueRefundTx(ctx, tx, a, &refundCertificate{}, domain.PrincipalID("principal-checker-a"), "0", fixedInstant)
		}},
		{"refund proposal revision", pointerRevision, domain.ReasonStaleRevision, func(_ context.Context, _ pgx.Tx) error {
			rev := 1
			a := accreditationSnapshot{AccreditationView: AccreditationView{Revision: 2, ValidStart: "2026-01-01", ValidEnd: "2026-12-31"}}
			return refundProposal{Revision: &rev, From: "2026-01-01", Until: "2026-06-01", Signatories: []string{"Signer"}}.validate(a, "2026-05-01")
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assertTxConflict(t, s, tc.pointer, tc.reason, tc.run)
		})
	}
}

func TestStoreConflictTransactionGuards(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	pack := testConflictPack(t)
	now := fixedInstant
	cases := []struct {
		name    string
		pointer string
		reason  domain.Code
		run     func(ctx context.Context, tx pgx.Tx) error
	}{
		{"approve details concurrent", pointerRevision, domain.ReasonStaleRevision, func(ctx context.Context, tx pgx.Tx) error {
			return approveDetails(ctx, tx, TypeRegistration{Reference: "missing"}, detailVersion{detailProposal: detailProposal{Version: 1, Start: "2026-01-01"}}, domain.PrincipalID("principal-checker-a"))
		}},
		{"transition pass concurrent", "/pass", domain.ReasonTradingPermitStateRefused, func(ctx context.Context, tx pgx.Tx) error {
			return transitionPass(ctx, tx, TradingPass{Identifier: "missing", Revision: 1}, passRevoked)
		}},
		{"save delivery concurrent", pointerRevision, domain.ReasonStaleRevision, func(ctx context.Context, tx pgx.Tx) error {
			return saveDelivery(ctx, tx, noticeDelivery{ID: 999999, Revision: 2}, noticeChange{actor: "p", source: "retry", edition: pack.Edition, at: now})
		}},
		{"approve refund concurrent", pointerRevision, domain.ReasonStaleRevision, func(ctx context.Context, tx pgx.Tx) error {
			return approveRefund(ctx, tx, refundCertificate{refundProposal: refundProposal{Revision: nil}, Reference: "missing"}, domain.PrincipalID("principal-checker-a"), "record", now)
		}},
		{"save frequency concurrent", pointerRevision, domain.ReasonStaleRevision, func(ctx context.Context, tx pgx.Tx) error {
			return saveFrequency(ctx, tx, frequencyChange{Reference: "missing", Revision: 2, Start: "2026-01-01"}, now)
		}},
		{"approve succession concurrent", pointerRevision, domain.ReasonStaleRevision, func(ctx context.Context, tx pgx.Tx) error {
			return approveSuccession(ctx, tx, succession{Reference: "missing", Revision: 1}, parentActionContext{taxpayer: TaxpayerSummary{Reference: "missing"}, revision: 1}, domain.PrincipalID("principal-checker-a"), TaxpayerStatusActive, now)
		}},
		{"owner confirmation concurrent", pointerRevision, domain.ReasonStaleRevision, func(ctx context.Context, tx pgx.Tx) error {
			return recordConfirmingOfficer(ctx, tx, TaxpayerStatusRequest{Reference: "missing", TargetRevision: 1}, domain.PrincipalID("principal-maker-a"))
		}},
		{"apply secondary invalid pack", pointerSecondaryIdentifier, domain.ReasonSecondaryIdentifierConflict, func(ctx context.Context, tx pgx.Tx) error {
			return (&Service{pack: pack}).applySecondary(ctx, tx, TaxpayerSummary{Party: "party-1"}, secondaryChangeRecord{Reference: "idchange-1", PackVersion: "other"}, historyInput{office: "A"})
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assertTxConflict(t, s, tc.pointer, tc.reason, tc.run)
		})
	}
}

func TestRoleAndDetailConflictGuards(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	actor := auth.Principal{ID: "principal-checker-a", Roles: []auth.Role{auth.RoleChecker}}
	cases := []struct {
		name    string
		pointer string
		reason  domain.Code
		run     func(ctx context.Context, tx pgx.Tx) error
	}{
		{"role approval concurrent", pointerRevision, domain.ReasonStaleRevision, func(ctx context.Context, tx pgx.Tx) error {
			change := RepresentativeRoleChange{Reference: "rolechange-1", ProposedState: RepresentativeStateSuspended, PreviousState: RepresentativeStateVerified}
			agent := RepresentativeAgent{Reference: "missing", State: RepresentativeStateVerified}
			scope := roleChangeScope{partyInfo: partyRecord{Reference: "party-1", Office: "A"}, taxpayer: TaxpayerSummary{Status: TaxpayerStatusActive}}
			_, err := s.svc.approveRoleChange(ctx, tx, roleDecisionInput{actor: actor}, change, agent, scope, "reason")
			return err
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assertTxConflict(t, s, tc.pointer, tc.reason, tc.run)
		})
	}
}

func TestTerminalInactiveAmendmentConflict(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	app := approveIndividual(t, s)
	err := s.store.WithTx(t.Context(), func(ctx context.Context, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `UPDATE taxpayer SET status='deregistered' WHERE reference=$1`, app.TaxpayerRef); err != nil {
			return err
		}
		return requireActiveTaxpayerForAmendment(ctx, tx, app.Party)
	})
	assertConflictInfo(t, err, "/taxpayer", domain.ReasonTaxpayerNotActive)
}

func TestSuspensionStateTransitionConflict(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	assertTxConflict(t, s, pointerState, domain.ReasonTypeStateRefused, func(ctx context.Context, tx pgx.Tx) error {
		data := typeActionContext{reg: TypeRegistration{Type: "vat", Reference: "missing", Revision: 1, State: TypeRegistrationStatePending}, partyInfo: partyRecord{Reference: "party-1"}}
		_, err := s.svc.executeSuspensionTx(ctx, tx, suspensionExecuteInput{actor: auth.Principal{ID: "principal-checker-a"}, data: data, now: fixedInstant})
		return err
	})
}

func TestTypeClosureDecisionConflict(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	_, vat := e3aActiveVAT(t, s, "000000001", "Ada", "Lovelace")
	assertTxConflict(t, s, pointerRevision, domain.ReasonStaleRevision, func(ctx context.Context, tx pgx.Tx) error {
		data := typeActionContext{reg: vat, partyInfo: partyRecord{Reference: "party-1", Office: "A"}}
		_, err := s.svc.applyTypeClosureApproval(ctx, tx,
			typeClosureActionInput{actor: auth.Principal{ID: "principal-checker-a"}, data: data, statusReq: TypeStatusRequest{Reference: "missing", SupportingReference: "SUP"}, now: fixedInstant},
			Event{ChangedFields: []string{fieldState}}, "closure", "2026-12-15")
		return err
	})
}

func TestTypeStatusTransitionRefusedGuard(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	actor := auth.Principal{ID: "principal-checker-a", Roles: []auth.Role{auth.RoleChecker}}
	assertTxConflict(t, s, pointerState, domain.ReasonTypeStateRefused, func(ctx context.Context, tx pgx.Tx) error {
		data := typeActionContext{reg: TypeRegistration{Type: "vat", Reference: "missing", Revision: 1, State: TypeRegistrationStateActive}, partyInfo: partyRecord{Reference: "party-1"}}
		statusReq := TypeStatusRequest{Reference: "missing", TargetRevision: 1, PreviousState: TypeRegistrationStateActive, ProposedState: TypeStatusProposalCancel}
		_, err := s.svc.approvePendingTypeStatus(ctx, tx, typeStatusDecisionRun{actor: actor, data: data, statusReq: statusReq, reason: "reason", now: fixedInstant, today: "2026-01-01"})
		return err
	})
}

func TestTypeReferralStateConflict(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	_, vat := e3aActiveVAT(t, s, "000000001", "Ada", "Lovelace")
	actor := auth.Principal{ID: "principal-legal-officer", Roles: []auth.Role{auth.RoleLegalOfficer}, Office: "A", Offices: []auth.Office{"A"}}
	assertTxConflict(t, s, pointerState, domain.ReasonTypeStateRefused, func(ctx context.Context, tx pgx.Tx) error {
		_, err := s.svc.typeOpinionTarget(ctx, tx, actor, LegalReferral{Registration: vat.Reference})
		return err
	})
}
