package registration

import (
	"encoding/json"
	"net/http"
	"testing"
)

func ownerClosurePath(fx *e4bFixture) string {
	return "/api/v1/taxpayers/" + fx.app.Taxpayer.TIN + "/closure-requests"
}

const ownerProposalBody = `{"ground":"closure","event_date":"2026-06-18"}`

func proposeOwnerClosure(t *testing.T, fx *e4bFixture) string {
	t.Helper()
	rec := fx.s.request(t, tokenOwner, http.MethodPost, ownerClosurePath(fx), ownerProposalBody, "")
	assertStatus(t, rec, http.StatusOK)
	var view struct {
		Reference, Channel string
		State              string `json:"decision_state"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &view); err != nil || view.Reference == "" || view.Channel != ownerClosureChannel || view.State != "pending" {
		t.Fatalf("proposal: %s", rec.Body)
	}
	return view.Reference
}

func TestE4jOwnerClosureReservesUntilOfficerConfirmsAndIndependentCheckerApproves(t *testing.T) {
	t.Parallel()
	fx := newE4bFixture(t, "000000921", "Lea", "Lake")
	ref := proposeOwnerClosure(t, fx)
	e4bAssertLocked(t, fx, ref)
	requireRows(t, fx.s, "pending owner-channel case", 1,
		`SELECT count(*) FROM taxpayer_status_request WHERE reference=$1 AND channel='owner' AND maker='principal-owner' AND decision_state='pending' AND proposed_state='deregistered'`, ref)
	requireRows(t, fx.s, "proposal history", 1,
		`SELECT count(*) FROM history_record WHERE target=$1 AND action='taxpayer_status_proposed' AND actor='principal-owner' AND channel='self_service' AND next_state='active'`, fx.app.TaxpayerRef)
	tin := fx.app.Taxpayer.TIN
	path := taxpayerStatusDecisionPath(tin, ref, "approve")
	body := actionBody(t, 1, "confirmed closure")
	assertStatus(t, fx.s.request(t, tokenCheckerA, http.MethodPost, path, body, ""), http.StatusConflict)
	confirm := fx.s.request(t, tokenMakerCheckerA, http.MethodPost, deregistrationVerificationPath(tin, ref), mustJSON(t, documentaryClosureVerification("PROOF-1", "2026-06-18")), "")
	assertStatus(t, confirm, http.StatusOK)
	assertStatus(t, fx.s.request(t, tokenMakerCheckerA, http.MethodPost, path, body, ""), http.StatusForbidden)
	assertStatus(t, fx.s.request(t, tokenOwner, http.MethodPost, path, body, ""), http.StatusForbidden)
	if scalarInt(t, fx.s.store, `SELECT count(*) FROM taxpayer WHERE reference=$1 AND status='active'`, fx.app.TaxpayerRef) != 1 {
		t.Fatal("status changed before approval")
	}
	rec := fx.s.request(t, tokenCheckerA, http.MethodPost, path, body, "")
	assertStatus(t, rec, http.StatusOK)
	if decodeTaxpayerStatusView(t, rec).Status != TaxpayerStatusDeregistered {
		t.Fatal("approval did not close taxpayer")
	}
	assertStatus(t, fx.s.request(t, tokenOwner, http.MethodPost, ownerClosurePath(fx)+"/"+ref+"/withdraw", body, ""), http.StatusConflict)
	// The officer confirmed once, the independent checker decided, and the late
	// withdrawal changed nothing.
	requireRows(t, fx.s, "approved case decided by the independent checker", 1,
		`SELECT count(*) FROM taxpayer_status_request WHERE reference=$1 AND decision_state='approved' AND decided_by='principal-checker-a' AND 'principal-maker-checker-a' = ANY(confirming_officers) AND cardinality(confirming_officers)=1`, ref)
	requireRows(t, fx.s, "stored closed status", 1,
		`SELECT count(*) FROM taxpayer WHERE reference=$1 AND status='deregistered'`, fx.app.TaxpayerRef)
	requireRows(t, fx.s, "withdrawal history", 0,
		`SELECT count(*) FROM history_record WHERE target=$1 AND action='taxpayer_status_withdrawn'`, fx.app.TaxpayerRef)
}

func TestE4jOwnerSeesOnlyTheirBlockedPeriod(t *testing.T) {
	t.Parallel()
	fx := newE4bFixture(t, "000000922", "Ann", "Ash")
	WithSuspensionFilingPort(fx.filing)(fx.s.svc)
	fx.filing.SeedUnpostedReturn(fx.app.TaxpayerRef, "vat", UnpostedReturn{Obligation: "vat-2026-06", TaxType: "vat"})
	ref := proposeOwnerClosure(t, fx)
	rec := fx.s.request(t, tokenOwner, http.MethodGet, ownerClosurePath(fx), "", "")
	assertStatus(t, rec, http.StatusOK)
	var views []map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &views); err != nil || len(views) != 1 || views[0]["reference"] != ref {
		t.Fatalf("list: %s", rec.Body)
	}
	for key := range views[0] {
		switch key {
		case "reference", "channel", "ground", "event_date", "decision_state", "blockers":
		default:
			t.Errorf("unexpected field %s", key)
		}
	}
	if got := mustJSON(t, views[0]["blockers"]); got != `["File the outstanding return for vat-2026-06."]` {
		t.Fatalf("blockers: %s", got)
	}
	// The reading is a read: the case stays pending, the taxpayer stays active
	// and no other request exists.
	requireRows(t, fx.s, "stored requests", 1, `SELECT count(*) FROM taxpayer_status_request WHERE reference=$1 AND decision_state='pending'`, ref)
	requireRows(t, fx.s, "all stored requests", 1, `SELECT count(*) FROM taxpayer_status_request`)
	requireRows(t, fx.s, "taxpayer status", 1, `SELECT count(*) FROM taxpayer WHERE reference=$1 AND status='active'`, fx.app.TaxpayerRef)
}

func TestE4jOwnerWithdrawsTwiceReleasesReservationAndRestoresFilingOnce(t *testing.T) {
	t.Parallel()
	fx := newE4bFixture(t, "000000923", "Lee", "Hill")
	ref := proposeOwnerClosure(t, fx)
	dispatchClosure(t, fx.s)
	if len(fx.filing.FinalPeriodInstructions()) != 1 {
		t.Fatal("missing final period")
	}
	requireStoredFilingInstructionCount(t, fx.filing, fx.s.store, FilingInstructionTruncate,
		ref, fx.app.TaxpayerRef, "", 1)
	for range 2 {
		rec := fx.s.request(t, tokenOwner, http.MethodPost, ownerClosurePath(fx)+"/"+ref+"/withdraw", actionBody(t, 1, "continuing"), "")
		assertStatus(t, rec, http.StatusOK)
	}
	e4bAssertUnlocked(t, fx)
	dispatchClosure(t, fx.s)
	if len(fx.filing.RestoreInstructions()) != 1 {
		t.Fatal("expected one restoration")
	}
	requireStoredFilingInstructionCount(t, fx.filing, fx.s.store, FilingInstructionTruncate,
		ref, fx.app.TaxpayerRef, "", 1)
	requireStoredFilingInstructionCount(t, fx.filing, fx.s.store, FilingInstructionRestore,
		ref, fx.app.TaxpayerRef, "", 1)
	requireRows(t, fx.s, "cancelled case", 1,
		`SELECT count(*) FROM taxpayer_status_request WHERE reference=$1 AND decision_state='cancelled' AND decided_by='principal-owner' AND decision_reason='continuing'`, ref)
	requireRows(t, fx.s, "withdrawal history", 1,
		`SELECT count(*) FROM history_record WHERE target=$1 AND action='taxpayer_status_withdrawn' AND actor='principal-owner' AND reason='continuing'`, fx.app.TaxpayerRef)
	requireRows(t, fx.s, "taxpayer status", 1, `SELECT count(*) FROM taxpayer WHERE reference=$1 AND status='active'`, fx.app.TaxpayerRef)
}

func TestE4jOnlyOwnerCanManageOwnDeclaration(t *testing.T) {
	t.Parallel()
	fx := newE4bFixture(t, "000000924", "Jo", "Oak")
	path := ownerClosurePath(fx)
	assertStatus(t, fx.s.request(t, tokenOwner, http.MethodPost, path, "{", ""), http.StatusBadRequest)
	assertStatus(t, fx.s.request(t, tokenOwner, http.MethodGet, "/api/v1/taxpayers/invalid/closure-requests", "", ""), http.StatusUnprocessableEntity)
	for _, token := range []string{tokenOther, tokenMakerA} {
		code := http.StatusNotFound
		if token == tokenMakerA {
			code = http.StatusForbidden
		}
		assertStatus(t, fx.s.request(t, token, http.MethodPost, path, ownerProposalBody, ""), code)
		assertStatus(t, fx.s.request(t, token, http.MethodGet, path, "", ""), code)
	}
	for _, body := range []string{`{}`, `{"ground":"closure"}`, `{"ground":"death","event_date":"2026-06-18"}`} {
		assertStatus(t, fx.s.request(t, tokenOwner, http.MethodPost, path, body, ""), http.StatusUnprocessableEntity)
	}
	ref := proposeOwnerClosure(t, fx)
	withdraw := path + "/" + ref + "/withdraw"
	assertStatus(t, fx.s.request(t, tokenOwner, http.MethodPost, withdraw, "{", ""), http.StatusBadRequest)
	assertStatus(t, fx.s.request(t, tokenOwner, http.MethodPost, path+"/unknown/withdraw", actionBody(t, 1, "stop"), ""), http.StatusNotFound)
	assertStatus(t, fx.s.request(t, tokenOther, http.MethodPost, withdraw, actionBody(t, 1, "stop"), ""), http.StatusNotFound)
	assertStatus(t, fx.s.request(t, tokenOwner, http.MethodPost, withdraw, actionBody(t, 2, "stop"), ""), http.StatusConflict)
	e4bAssertLocked(t, fx, ref)
	// Every refused call left no case behind and nothing was withdrawn. Only the
	// one valid proposal is stored and recorded.
	requireRows(t, fx.s, "stored requests", 1, `SELECT count(*) FROM taxpayer_status_request WHERE reference=$1 AND decision_state='pending'`, ref)
	requireRows(t, fx.s, "all stored requests", 1, `SELECT count(*) FROM taxpayer_status_request`)
	requireRows(t, fx.s, "proposal history", 1, `SELECT count(*) FROM history_record WHERE target=$1 AND action='taxpayer_status_proposed'`, fx.app.TaxpayerRef)
	requireRows(t, fx.s, "withdrawal history", 0, `SELECT count(*) FROM history_record WHERE action='taxpayer_status_withdrawn'`)
}

func TestE4jOwnerCannotReadOrWithdrawOfficerProposal(t *testing.T) {
	t.Parallel()
	fx := newE4bFixture(t, "000000925", "Mo", "Fir")
	r := e4bProposeDeregistration(t, fx, "OFFICER-E4J")
	path := ownerClosurePath(fx)
	rec := fx.s.request(t, tokenOwner, http.MethodGet, path, "", "")
	assertStatus(t, rec, http.StatusOK)
	if rec.Body.String() != "[]\n" {
		t.Fatalf("unexpected list %q", rec.Body)
	}
	assertStatus(t, fx.s.request(t, tokenOwner, http.MethodPost, path+"/"+r.Reference+"/withdraw", actionBody(t, 1, "stop"), ""), http.StatusNotFound)
	requireRows(t, fx.s, "officer case still pending", 1, `SELECT count(*) FROM taxpayer_status_request WHERE reference=$1 AND channel='staff' AND decision_state='pending'`, r.Reference)
	requireRows(t, fx.s, "withdrawal history", 0, `SELECT count(*) FROM history_record WHERE action='taxpayer_status_withdrawn'`)
}

func TestE4jBlockersOmitInternalDetails(t *testing.T) {
	t.Parallel()
	gates := []DeregistrationGate{
		{Kind: SuspensionCheckOpenCases, Detail: map[string]any{"references": []string{"private"}}},
		{Kind: SuspensionCheckBalances, Reason: DeregistrationReasonCreditRefundPending},
		{Kind: SuspensionCheckBalances, Reason: DeregistrationReasonDebitAboveTolerance},
		{Kind: SuspensionCheckUnpostedReturns, Detail: map[string]any{"returns": []any{map[string]any{"filed": true, "obligation": "June", "officer": "private"}}}},
	}
	if got := mustJSON(t, ownerBlockers(gates)); got != `["Open cases must be resolved.","Your refund must be settled.","Your outstanding balance must be settled.","Your return for June is awaiting processing."]` {
		t.Fatalf("blockers: %s", got)
	}
}
