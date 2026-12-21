package registration

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/jackc/pgx/v5"
)

func TestR7dTypeStoreHelperErrors(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	ctx := t.Context()

	if _, err := transitionTypeRegistrationWithEnd(ctx, s.store, typeRegistrationEndInput{
		reference: "missing", revision: 1, fromState: TypeRegistrationStateActive,
		toState: TypeRegistrationStateClosed, effectiveEnd: "bad-day", now: fixedInstant,
	}); err == nil {
		t.Fatal("transitionTypeRegistrationWithEnd with bad day = nil, want error")
	}
	if _, err := transitionTypeRegistrationWithEnd(ctx, s.store, typeRegistrationEndInput{
		reference: "missing", revision: 1, fromState: TypeRegistrationStateActive,
		toState: TypeRegistrationStateClosed, effectiveEnd: "2026-12-15", now: fixedInstant,
	}); err != nil {
		t.Fatalf("transitionTypeRegistrationWithEnd missing = %v, want nil error", err)
	}
	if _, err := scanTypeStatusRequest(failingScanner{err: errors.New("scan failed")}); err == nil {
		t.Fatal("scanTypeStatusRequest with failing scanner = nil, want error")
	}
	if err := insertTypeStatusRequest(ctx, s.store, TypeStatusRequest{
		Reference: "status-bad-date", Registration: "missing", TargetRevision: 1,
		PreviousState: TypeRegistrationStateActive, ProposedState: TypeStatusProposalSuspended,
		Reason: "reason", Maker: "maker", DecisionState: TypeStatusRequestPending,
		EventDate: "bad-day", CreatedAt: fixedInstant, UpdatedAt: fixedInstant,
	}); err == nil {
		t.Fatal("insertTypeStatusRequest with bad event date = nil, want error")
	}
	if err := insertTypeStatusRequest(ctx, s.store, TypeStatusRequest{
		Reference: "status-missing-reg", Registration: "missing", TargetRevision: 1,
		PreviousState: TypeRegistrationStateActive, ProposedState: TypeStatusProposalSuspended,
		Reason: "reason", Maker: "maker", DecisionState: TypeStatusRequestPending,
		CreatedAt: fixedInstant, UpdatedAt: fixedInstant,
	}); err == nil {
		t.Fatal("insertTypeStatusRequest with missing registration = nil, want error")
	}
	if _, found, err := loadTypeStatusRequest(ctx, s.store, "missing", true); err != nil || found {
		t.Fatalf("loadTypeStatusRequest missing locked = %v, %v", found, err)
	}
	if _, found, err := loadTypeStatusRequestForRegistration(ctx, s.store, "reg", "missing", true); err != nil || found {
		t.Fatalf("loadTypeStatusRequestForRegistration missing locked = %v, %v", found, err)
	}

	s.store.Close()
	if _, err := transitionTypeRegistrationWithEnd(ctx, s.store, typeRegistrationEndInput{
		reference: "missing", revision: 1, fromState: TypeRegistrationStateActive,
		toState: TypeRegistrationStateClosed, effectiveEnd: "2026-12-15", now: fixedInstant,
	}); err == nil {
		t.Fatal("transitionTypeRegistrationWithEnd on closed store = nil, want error")
	}
	if err := insertTypeStatusRequest(ctx, s.store, TypeStatusRequest{
		Reference: "status-closed", Registration: "missing", TargetRevision: 1,
		PreviousState: TypeRegistrationStateActive, ProposedState: TypeStatusProposalSuspended,
		Reason: "reason", Maker: "maker", DecisionState: TypeStatusRequestPending,
		CreatedAt: fixedInstant, UpdatedAt: fixedInstant,
	}); err == nil {
		t.Fatal("insertTypeStatusRequest on closed store = nil, want error")
	}
	if _, err := loadTypeStatusRequests(ctx, s.store, "reg"); err == nil {
		t.Fatal("loadTypeStatusRequests on closed store = nil, want error")
	}
	if _, _, err := loadTypeStatusRequest(ctx, s.store, "missing", false); err == nil {
		t.Fatal("loadTypeStatusRequest on closed store = nil, want error")
	}
	if _, _, err := loadTypeStatusRequestForRegistration(ctx, s.store, "reg", "missing", false); err == nil {
		t.Fatal("loadTypeStatusRequestForRegistration on closed store = nil, want error")
	}
	if _, err := updateTypeStatusRequestDecision(ctx, s.store, "missing",
		TypeStatusRequestRejected, "actor", "reason", fixedInstant); err == nil {
		t.Fatal("updateTypeStatusRequestDecision on closed store = nil, want error")
	}
	if _, err := pendingTypeStatusRequest(ctx, s.store, "reg"); err == nil {
		t.Fatal("pendingTypeStatusRequest on closed store = nil, want error")
	}
}

func TestR7dStatusHandlerEarlyReturns(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	ctx := t.Context()
	cases := []struct {
		name string
		call func(*httptest.ResponseRecorder, *http.Request)
	}{
		{name: "propose", call: func(rec *httptest.ResponseRecorder, req *http.Request) {
			handler{svc: s.svc}.handleTypeStatusPropose(rec, req)
		}},
		{name: "approve", call: func(rec *httptest.ResponseRecorder, req *http.Request) {
			handler{svc: s.svc}.handleTypeStatusApprove(rec, req)
		}},
		{name: "reject", call: func(rec *httptest.ResponseRecorder, req *http.Request) {
			handler{svc: s.svc}.handleTypeStatusReject(rec, req)
		}},
	}
	for _, tc := range cases {
		rec := httptest.NewRecorder()
		req := httptest.NewRequestWithContext(ctx, http.MethodPost,
			typeStatusRequestsPath("t", "r"), nil)
		tc.call(rec, req)
		assertStatus(t, rec, http.StatusUnauthorized)
	}
}

func TestR7dStatusProposalErrorBranches(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	app := approveBusiness(t, s, "000000101", "Elena", "Echo", "500000.00", []any{})
	tin := app.Taxpayer.TIN
	today := fixedInstant.Format("2006-01-02")
	ref := activateTypes(t, s, tin, today, "vat")["vat"].Reference
	body := proposeStatusBody(t, 1, TypeStatusProposalSuspended, "grounds recorded", nil)

	assertStatus(t, s.request(t, tokenMakerBadOffice, http.MethodPost,
		typeStatusRequestsPath(tin, ref), body, ""), http.StatusForbidden)

	execR7bSQL(t, s, `ALTER TABLE type_registration RENAME TO type_registration_moved`)
	assertStatus(t, s.request(t, tokenMakerA, http.MethodPost,
		typeStatusRequestsPath(tin, ref), body, ""), http.StatusInternalServerError)
	execR7bSQL(t, s, `ALTER TABLE type_registration_moved RENAME TO type_registration`)

	execR7bSQL(t, s, `ALTER TABLE type_registration_status_request RENAME TO type_registration_status_request_moved`)
	assertStatus(t, s.request(t, tokenMakerA, http.MethodPost,
		typeStatusRequestsPath(tin, ref), body, ""), http.StatusInternalServerError)
	execR7bSQL(t, s, `ALTER TABLE type_registration_status_request_moved RENAME TO type_registration_status_request`)

	execR7bSQL(t, s, `ALTER TABLE type_registration_contributor RENAME TO type_registration_contributor_moved`)
	assertStatus(t, s.request(t, tokenMakerA, http.MethodPost,
		typeStatusRequestsPath(tin, ref), body, ""), http.StatusInternalServerError)
	execR7bSQL(t, s, `ALTER TABLE type_registration_contributor_moved RENAME TO type_registration_contributor`)

	installR7bTriggerFailure(t, s, "fail_r7d_status_history", "history_record", ActionTypeStatusProposed)
	assertStatus(t, s.request(t, tokenMakerA, http.MethodPost,
		typeStatusRequestsPath(tin, ref), body, ""), http.StatusInternalServerError)
	execR7bSQL(t, s, `DROP TRIGGER fail_r7d_status_history ON history_record`)

	installR7bTriggerFailure(t, s, "fail_r7d_status_decision", "type_registration_decision", DecisionStatusProposed)
	assertStatus(t, s.request(t, tokenMakerA, http.MethodPost,
		typeStatusRequestsPath(tin, ref), body, ""), http.StatusInternalServerError)
	execR7bSQL(t, s, `DROP TRIGGER fail_r7d_status_decision ON type_registration_decision`)

	installR7bTriggerFailure(t, s, "fail_r7d_status_refusal", "audit_record", "refusal")
	assertStatus(t, s.request(t, tokenOwner, http.MethodPost,
		typeStatusRequestsPath(tin, ref),
		proposeStatusBody(t, 1, TypeStatusProposalClose, "owner cannot close", nil), ""), http.StatusInternalServerError)
	execR7bSQL(t, s, `DROP TRIGGER fail_r7d_status_refusal ON audit_record`)

	if got := typeStatusDecisionAction("unknown"); got != DecisionStatusRejected {
		t.Fatalf("typeStatusDecisionAction unknown = %q, want %q", got, DecisionStatusRejected)
	}
}

func TestR7dStatusDecisionErrorBranches(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	ctx := t.Context()
	app := approveBusiness(t, s, "000000102", "Fay", "Foxtrot", "500000.00", []any{})
	tin := app.Taxpayer.TIN
	today := fixedInstant.Format("2006-01-02")
	ref := activateTypes(t, s, tin, today, "vat")["vat"].Reference
	propose := s.request(t, tokenMakerA, http.MethodPost, typeStatusRequestsPath(tin, ref),
		proposeStatusBody(t, 1, TypeStatusProposalSuspended, "grounds recorded", nil), "")
	assertStatus(t, propose, http.StatusOK)
	statusReq := decodeTypeStatusRequest(t, propose)
	decisionPath := typeStatusDecisionPath(tin, ref, statusReq.Reference, "approve")
	rejectPath := typeStatusDecisionPath(tin, ref, statusReq.Reference, "reject")

	execR7bSQL(t, s, `CREATE FUNCTION fail_r7d_status_update() RETURNS trigger LANGUAGE plpgsql AS $$
	BEGIN
		RAISE EXCEPTION 'forced status update failure';
	END; $$`)
	execR7bSQL(t, s, `CREATE TRIGGER fail_r7d_status_update BEFORE UPDATE ON type_registration_status_request
	FOR EACH ROW EXECUTE FUNCTION fail_r7d_status_update()`)
	assertStatus(t, s.request(t, tokenCheckerA, http.MethodPost, rejectPath,
		actionBody(t, 1, "insufficient"), ""), http.StatusInternalServerError)
	assertStatus(t, s.request(t, tokenCheckerA, http.MethodPost, decisionPath,
		actionBody(t, 1, "verified"), ""), http.StatusInternalServerError)
	execR7bSQL(t, s, `DROP TRIGGER fail_r7d_status_update ON type_registration_status_request`)

	installR7bTriggerFailure(t, s, "fail_r7d_reject_history", "history_record", ActionTypeStatusRejected)
	assertStatus(t, s.request(t, tokenCheckerA, http.MethodPost, rejectPath,
		actionBody(t, 1, "insufficient"), ""), http.StatusInternalServerError)
	execR7bSQL(t, s, `DROP TRIGGER fail_r7d_reject_history ON history_record`)

	installR7bTriggerFailure(t, s, "fail_r7d_reject_decision", "type_registration_decision", DecisionStatusRejected)
	assertStatus(t, s.request(t, tokenCheckerA, http.MethodPost, rejectPath,
		actionBody(t, 1, "insufficient"), ""), http.StatusInternalServerError)
	execR7bSQL(t, s, `DROP TRIGGER fail_r7d_reject_decision ON type_registration_decision`)

	execR7bSQL(t, s, `CREATE FUNCTION fail_r7d_suspension_case_insert() RETURNS trigger LANGUAGE plpgsql AS $$
	BEGIN
		RAISE EXCEPTION 'forced suspension case insert failure';
	END; $$`)
	execR7bSQL(t, s, `CREATE TRIGGER fail_r7d_suspension_case_insert BEFORE INSERT ON suspension_case
	FOR EACH ROW EXECUTE FUNCTION fail_r7d_suspension_case_insert()`)
	assertStatus(t, s.request(t, tokenCheckerA, http.MethodPost, decisionPath,
		actionBody(t, 1, "verified"), ""), http.StatusInternalServerError)
	execR7bSQL(t, s, `DROP TRIGGER fail_r7d_suspension_case_insert ON suspension_case`)
	if got := scalarInt(t, s.store, `SELECT count(*) FROM suspension_case`); got != 0 {
		t.Fatalf("suspension cases after rolled back insert = %d, want 0", got)
	}

	installR7bTriggerFailure(t, s, "fail_r7d_case_open_history", "history_record", ActionSuspensionCaseOpened)
	assertStatus(t, s.request(t, tokenCheckerA, http.MethodPost, decisionPath,
		actionBody(t, 1, "verified"), ""), http.StatusInternalServerError)
	execR7bSQL(t, s, `DROP TRIGGER fail_r7d_case_open_history ON history_record`)

	execR7bSQL(t, s, `UPDATE type_registration SET state = 'suspended' WHERE reference = $1`, ref)
	assertStatus(t, s.request(t, tokenCheckerA, http.MethodPost, decisionPath,
		actionBody(t, 1, "verified"), ""), http.StatusConflict)
	execR7bSQL(t, s, `UPDATE type_registration SET state = 'active' WHERE reference = $1`, ref)

	approve := s.request(t, tokenCheckerA, http.MethodPost, decisionPath,
		actionBody(t, 1, "verified"), "")
	assertStatus(t, approve, http.StatusOK)
	opened := decodeTypeRegistration(t, approve)
	caseRef := requireSuspensionCaseReference(t, opened)
	recordAllSuspensionGatesPassed(t, s, caseRef)

	installR7bTriggerFailure(t, s, "fail_r7d_approve_history", "history_record", ActionTypeRegistrationSuspended)
	if _, err := s.svc.ApproveSuspensionCase(ctx, e3bFinalChecker, "req-r7d-final",
		caseRef, SuspensionCaseDecisionRequest{}); err == nil {
		t.Fatal("final suspension with failing history trigger = nil error, want error")
	}
	execR7bSQL(t, s, `DROP TRIGGER fail_r7d_approve_history ON history_record`)

	installR7bTriggerFailure(t, s, "fail_r7d_approve_decision", "type_registration_decision", DecisionSuspended)
	if _, err := s.svc.ApproveSuspensionCase(ctx, e3bFinalChecker, "req-r7d-final",
		caseRef, SuspensionCaseDecisionRequest{}); err == nil {
		t.Fatal("final suspension with failing decision trigger = nil error, want error")
	}
	execR7bSQL(t, s, `DROP TRIGGER fail_r7d_approve_decision ON type_registration_decision`)

	execR7bSQL(t, s, `ALTER TABLE type_registration_status_request RENAME TO type_registration_status_request_moved`)
	if err := s.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		_, err := resolveTypeStatusReference(ctx, tx, "", statusReq.Reference)
		return err
	}); err == nil {
		t.Fatal("resolveTypeStatusReference with missing table = nil, want error")
	}
	assertStatus(t, s.request(t, tokenCheckerA, http.MethodPost, decisionPath,
		actionBody(t, 1, "verified"), ""), http.StatusInternalServerError)
}

func TestR7dReactivationVerificationAndCloseBeforeStart(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	app := approveBusiness(t, s, "000000103", "Gina", "Golf", "500000.00", []any{})
	tin := app.Taxpayer.TIN
	day0 := fixedInstant
	today := day0.Format("2006-01-02")
	active := activateTypes(t, s, tin, today, "vat")
	reg := active["vat"]
	data := typeActionContext{
		partyInfo: partyRecord{Reference: app.Party, Office: app.Office},
		taxpayer:  TaxpayerSummary{Reference: app.TaxpayerRef},
		reg:       reg,
	}
	verify := func(statusReq TypeStatusRequest, day string) error {
		return s.store.WithTx(t.Context(), func(ctx context.Context, tx pgx.Tx) error {
			return s.svc.verifyTypeStatusReactivation(ctx, tx, data, statusReq, day)
		})
	}
	if err := verify(TypeStatusRequest{}, today); err == nil {
		t.Fatal("verifyTypeStatusReactivation without evidence = nil, want error")
	}
	tomorrow := day0.AddDate(0, 0, 1).Format("2006-01-02")
	if err := verify(TypeStatusRequest{SupportingReference: "CURE", EventDate: tomorrow}, today); err == nil {
		t.Fatal("verifyTypeStatusReactivation with future event date = nil, want error")
	}
	if err := verify(TypeStatusRequest{SupportingReference: "CURE", EventDate: today}, "2099-01-01"); err == nil {
		t.Fatal("verifyTypeStatusReactivation outside pack validity = nil, want error")
	}
	execR7bSQL(t, s, `ALTER TABLE party_profile_version RENAME TO party_profile_version_moved`)
	if err := verify(TypeStatusRequest{SupportingReference: "CURE", EventDate: today}, today); err == nil {
		t.Fatal("verifyTypeStatusReactivation with missing profile table = nil, want error")
	}
	execR7bSQL(t, s, `ALTER TABLE party_profile_version_moved RENAME TO party_profile_version`)

	clock := useMutableClock(t, s)
	clock.Set(day0.AddDate(0, 0, -5))
	before := clock.Now().UTC().Format("2006-01-02")
	propose := s.request(t, tokenMakerA, http.MethodPost, typeStatusRequestsPath(tin, reg.Reference),
		proposeStatusBody(t, 1, TypeStatusProposalClose, "close before start",
			map[string]any{"supporting_reference": "CEASE", "event_date": before,
				"verification": documentaryClosureVerification("CEASE", before)}), "")
	assertStatus(t, propose, http.StatusOK)
	statusReq := decodeTypeStatusRequest(t, propose)
	assertStatus(t, s.request(t, tokenCheckerA, http.MethodPost,
		typeStatusDecisionPath(tin, reg.Reference, statusReq.Reference, "approve"),
		actionBody(t, 1, "verified"), ""), http.StatusConflict)
}
