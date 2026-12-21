package registration

import (
	"context"
	"net/http"
	"testing"

	"github.com/jackc/pgx/v5"
)

func createTableRaiseUpdateTrigger(t *testing.T, s *testServer, name, table string) {
	t.Helper()
	execR7bSQL(t, s, `CREATE FUNCTION `+name+`() RETURNS trigger LANGUAGE plpgsql AS $$
	BEGIN
		RAISE EXCEPTION 'forced table update failure';
	END; $$`)
	execR7bSQL(t, s, `CREATE TRIGGER `+name+` BEFORE UPDATE ON `+table+`
	FOR EACH ROW EXECUTE FUNCTION `+name+`()`)
}

func TestR9cTerminalHelperErrorBranches(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	ctx := t.Context()
	app := approveBusiness(t, s, "000000401", "Hana", "Hotel", "500000.00", []any{})
	today := fixedInstant.Format("2006-01-02")
	partyInfo := partyRecord{Reference: app.Party, Kind: "individual", Revision: 1}

	renameTable(t, s, "type_registration", "type_registration_moved")
	if _, err := loadOutstandingLocalRequests(ctx, s.store, app.TaxpayerRef, app.Party); err == nil {
		t.Fatal("loadOutstandingLocalRequests with missing type registrations = nil, want error")
	}
	renameTable(t, s, "type_registration_moved", "type_registration")

	renameTable(t, s, "type_registration_status_request", "type_registration_status_request_moved")
	if _, err := loadOutstandingLocalRequests(ctx, s.store, app.TaxpayerRef, app.Party); err == nil {
		t.Fatal("loadOutstandingLocalRequests with missing type status table = nil, want error")
	}
	renameTable(t, s, "type_registration_status_request_moved", "type_registration_status_request")

	renameTable(t, s, "party_profile_version", "party_profile_version_moved")
	if err := validateTerminalProposalForParty(ctx, s.store, partyInfo, TaxpayerStatusDeceased, today); err == nil {
		t.Fatal("validateTerminalProposalForParty with missing profile table = nil, want error")
	}
	var issues issueList
	if err := addDeceasedPartyIssues(ctx, s.store, partyInfo, today, &issues); err == nil {
		t.Fatal("addDeceasedPartyIssues with missing profile table = nil, want error")
	}
	if err := s.svc.verifyParentTerminalRequest(ctx, s.store, partyInfo,
		TaxpayerStatusRequest{ProposedState: TaxpayerStatusDeceased, SupportingReference: "P", EventDate: today}, today); err == nil {
		t.Fatal("verifyParentTerminalRequest with missing profile table = nil, want error")
	}
	renameTable(t, s, "party_profile_version_moved", "party_profile_version")

	renameTable(t, s, "type_registration", "type_registration_moved")
	err := s.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		return s.svc.closeTypesForTerminal(ctx, tx, terminalTypesInput{taxpayerRef: app.TaxpayerRef, actor: "actor", office: "A",
			closeReason: "close", cancelReason: "cancel", now: fixedInstant, today: today, requestID: "req-close-load-error", cancelPending: true})
	})
	if err == nil {
		t.Fatal("closeTypesForTerminal with missing registration table = nil, want error")
	}
	renameTable(t, s, "type_registration_moved", "type_registration")

	s.store.Close()
	if err := requireActiveTaxpayerForAmendment(ctx, s.store, app.Party); err == nil {
		t.Fatal("requireActiveTaxpayerForAmendment on closed store = nil, want error")
	}
}

func TestR9cTerminalServiceTriggerBranches(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	ctx := t.Context()
	app := approveBusiness(t, s, "000000402", "Iris", "India", "500000.00", []any{})
	tin := app.Taxpayer.TIN
	today := fixedInstant.Format("2006-01-02")
	active := activateTypes(t, s, tin, today, "vat")
	vat := active["vat"]
	future := fixedInstant.AddDate(0, 0, 5).Format("2006-01-02")
	pending := createLaterTypeBatch(t, s, tokenOwner, tin,
		map[string]any{"type": "paye", "requested_start": future}).Registrations[0]

	propose := s.request(t, tokenMakerA, http.MethodPost, typeStatusRequestsPath(tin, vat.Reference),
		proposeStatusBody(t, 1, TypeStatusProposalSuspended, "grounds recorded", nil), "")
	assertStatus(t, propose, http.StatusOK)
	statusReq := decodeTypeStatusRequest(t, propose)
	if statusReq.DecisionState != TypeStatusRequestPending {
		t.Fatalf("pending status request = %+v", statusReq)
	}

	closeTerminal := func(requestID string) error {
		return s.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
			return s.svc.closeTypesForTerminal(ctx, tx, terminalTypesInput{taxpayerRef: app.TaxpayerRef, actor: "actor", office: "A",
				closeReason: "close", cancelReason: "cancel", now: fixedInstant, today: today, requestID: requestID, cancelPending: true})
		})
	}

	createTableRaiseUpdateTrigger(t, s, "fail_r9c_status_update", "type_registration_status_request")
	if err := closeTerminal("req-close-status-update"); err == nil {
		t.Fatal("closeTypesForTerminal with failing status update = nil, want error")
	}
	dropTrigger(t, s, "fail_r9c_status_update", "type_registration_status_request")

	withTriggerFailure(t, s, "fail_r9c_status_history", "history_record", ActionTypeStatusCancelled, func() {
		if err := closeTerminal("req-close-status-history"); err == nil {
			t.Error("closeTypesForTerminal with failing status history = nil, want error")
		}
	})
	withTriggerFailure(t, s, "fail_r9c_status_decision", "type_registration_decision", DecisionStatusCancelled, func() {
		if err := closeTerminal("req-close-status-decision"); err == nil {
			t.Error("closeTypesForTerminal with failing status decision = nil, want error")
		}
	})

	createRaiseUpdateTrigger(t, s, "fail_r9c_type_update")
	if err := closeTerminal("req-close-active-update"); err == nil {
		t.Fatal("closeTypesForTerminal with failing active update = nil, want error")
	}
	dropTrigger(t, s, "fail_r9c_type_update", "type_registration")

	withTriggerFailure(t, s, "fail_r9c_pending_history", "history_record", ActionTypeRegistrationWithdrawn, func() {
		if err := closeTerminal("req-close-pending-history"); err == nil {
			t.Error("closeTypesForTerminal with failing pending history = nil, want error")
		}
	})

	createRaiseUpdateTrigger(t, s, "fail_r9c_pending_update")
	if err := s.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		return s.svc.cancelPendingTypeForTerminal(ctx, tx, terminalTypeInput{reg: pending, actor: "actor", office: "A",
			reason: "cancel", now: fixedInstant, requestID: "req-cancel-pending-update"})
	}); err == nil {
		t.Fatal("cancelPendingTypeForTerminal with failing transition = nil, want error")
	}
	dropTrigger(t, s, "fail_r9c_pending_update", "type_registration")

	draft := createDraft(t, s, tokenOwner, "individual", "full", validIndividual())
	createTableRaiseUpdateTrigger(t, s, "fail_r9c_app_update", "party_application")
	originalDuplicate := s.svc.duplicate
	s.svc.duplicate = nil
	err := s.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		return s.svc.cancelTerminalApplication(ctx, tx,
			terminalApplicationInput{app: Application{Reference: draft.Reference, Revision: 1, State: StateDraft, Office: "A", PackVersion: "EXAMPLE-1"},
				actor: "actor", office: "A", reason: "reason", now: fixedInstant, requestID: "req-cancel-app-update"})
	})
	s.svc.duplicate = originalDuplicate
	if err == nil {
		t.Fatal("cancelTerminalApplication with failing application update = nil, want error")
	}
}

func TestR9cParentDeceasedDecisionProfileError(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	app := approveBusiness(t, s, "000000403", "Juno", "Juliet", "500000.00", []any{})
	tin := app.Taxpayer.TIN
	today := fixedInstant.Format("2006-01-02")
	propose := s.request(t, tokenMakerA, http.MethodPost, taxpayerStatusRequestsPath(tin),
		proposeTerminalBody(t, 1, TaxpayerStatusDeceased, "confirmed death", "DEATH-403", today), "")
	assertStatus(t, propose, http.StatusOK)
	statusReq := decodeTaxpayerStatusRequest(t, propose)

	renameTable(t, s, "party_profile_version", "party_profile_version_moved")
	assertStatus(t, s.request(t, tokenCheckerA, http.MethodPost,
		taxpayerStatusDecisionPath(tin, statusReq.Reference, "approve"),
		actionBody(t, 1, "verified"), ""), http.StatusInternalServerError)
}

func TestR9cParentDeregistrationGuardErrors(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	app := approveBusiness(t, s, "000000404", "Kira", "Kilo", "500000.00", []any{})
	tin := app.Taxpayer.TIN
	today := fixedInstant.Format("2006-01-02")
	propose := s.request(t, tokenMakerA, http.MethodPost, taxpayerStatusRequestsPath(tin),
		proposeTerminalBody(t, 1, TaxpayerStatusDeregistered, "cessation", "CESS-404", today), "")
	assertStatus(t, propose, http.StatusOK)
	statusReq := decodeTaxpayerStatusRequest(t, propose)
	decisionPath := taxpayerStatusDecisionPath(tin, statusReq.Reference, "approve")

	renameTable(t, s, "type_registration", "type_registration_moved")
	assertStatus(t, s.request(t, tokenCheckerA, http.MethodPost, decisionPath,
		actionBody(t, 1, "verified"), ""), http.StatusInternalServerError)
	renameTable(t, s, "type_registration_moved", "type_registration")

	amendment := createAmendment(t, s,
		withAddress(individualWith("000000404", "Kira", "Kilo"), "5 Blocking Road"))
	withTriggerFailure(t, s, "fail_r9c_block_history", "history_record", ActionTaxpayerClosureBlocked, func() {
		assertStatus(t, s.request(t, tokenCheckerA, http.MethodPost, decisionPath,
			actionBody(t, 1, "verified"), ""), http.StatusInternalServerError)
	})
	withTriggerFailure(t, s, "fail_r9c_block_decision", "taxpayer_status_decision", DecisionClosureBlocked, func() {
		assertStatus(t, s.request(t, tokenCheckerA, http.MethodPost, decisionPath,
			actionBody(t, 1, "verified"), ""), http.StatusInternalServerError)
	})
	if got := scalarString(t, s.store, `SELECT state FROM party_application WHERE reference = $1`,
		amendment.Reference); got != StateDraft {
		t.Fatalf("blocking amendment state = %q, want draft", got)
	}
}
