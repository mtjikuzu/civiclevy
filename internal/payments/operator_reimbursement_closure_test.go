package payments

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/paymentcontract"
)

const closureTestReason = "bank rejected the file; re-request after correcting the account"

func closureBody(reason string) string {
	raw, _ := json.Marshal(CloseOperatorReimbursementRequest{Reason: reason})
	return string(raw)
}

func (rt *operatorReimbursementRuntime) closePath(reference string) string {
	return OperatorReimbursementsPath + "/" + reference + "/closure"
}

func (rt *operatorReimbursementRuntime) closeAs(t *testing.T, actor auth.Principal,
	reference, key, body string,
) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, rt.closePath(reference),
		strings.NewReader(body))
	req = req.WithContext(auth.WithPrincipal(req.Context(), actor))
	req.Header.Set("Content-Type", "application/json")
	if key != "" {
		req.Header.Set("Idempotency-Key", key)
	}
	rec := httptest.NewRecorder()
	rt.handler.ServeHTTP(rec, req)
	return rec
}

func (rt *operatorReimbursementRuntime) closeReimbursement(t *testing.T, reference string) OperatorReimbursement {
	t.Helper()
	rec := rt.closeAs(t, fundingOfficer(payoutReleaseTestActor), reference, "", closureBody(closureTestReason))
	if rec.Code != http.StatusOK {
		t.Fatalf("close reimbursement = %d %s", rec.Code, rec.Body)
	}
	var view OperatorReimbursement
	if err := json.Unmarshal(rec.Body.Bytes(), &view); err != nil {
		t.Fatal(err)
	}
	return view
}

func (rt *operatorReimbursementRuntime) unreleasedLines(t *testing.T, reference string) int {
	t.Helper()
	return returnedOutcomeTestCount(t, rt.store, `SELECT count(*) FROM payments.operator_reimbursement_claim
		WHERE reimbursement=$1 AND NOT released`, reference)
}

func (rt *operatorReimbursementRuntime) claimState(t *testing.T, claim string) string {
	t.Helper()
	var state string
	if err := rt.store.QueryRow(t.Context(),
		`SELECT state FROM payments.tourist_claim WHERE reference=$1`, claim).Scan(&state); err != nil {
		t.Fatal(err)
	}
	return state
}

// A bank rejection before confirmation leaves the reimbursement pending with
// its claims reserved. Closing it releases the claims for a fresh request.
func TestCloseRejectedOperatorReimbursement(t *testing.T) {
	t.Parallel()
	rt := newOperatorReimbursementRuntime(t)
	view, claim, _ := rt.interruptRelease(t)
	rt.applyOperatorReports(t, view, payoutStatusRejectedCode, "")
	if got := rt.unreleasedLines(t, view.Reference); got != 1 {
		t.Fatalf("reserved lines after rejection = %d", got)
	}

	closed := rt.closeReimbursement(t, view.Reference)
	if closed.State != OperatorReimbursementStateCancelled || closed.Revision != view.Revision+1 ||
		closed.PayoutInstructionState != PayoutInstructionStateFailed || closed.ConfirmedAt != nil {
		t.Fatalf("closed view = %+v", closed)
	}
	if rt.unreleasedLines(t, view.Reference) != 0 || rt.claimState(t, claim.Reference) != TouristClaimStateExitValidated {
		t.Fatal("closure left the claim reserved or changed its state")
	}
	if countClaimsPaid(t, rt, claim.Reference) != 0 || countTouristRefundInstructions(t, rt, claim.Reference) != 0 {
		t.Fatal("closure moved money")
	}
	record := returnedOutcomeTestCount(t, rt.store, `SELECT count(*) FROM history_record
		WHERE target=$1 AND action='operator_reimbursement_closed' AND reason=$2 AND actor=$3
		  AND previous_state='pending' AND next_state='cancelled'`,
		view.Reference, closureTestReason, payoutReleaseTestActor)
	if record != 1 {
		t.Fatalf("closure audit records = %d", record)
	}

	again := rt.closeReimbursement(t, view.Reference)
	if again.State != OperatorReimbursementStateCancelled || again.Revision != closed.Revision {
		t.Fatalf("repeated closure = %+v", again)
	}
	if got := returnedOutcomeTestCount(t, rt.store, `SELECT count(*) FROM history_record
		WHERE target=$1 AND action='operator_reimbursement_closed'`, view.Reference); got != 1 {
		t.Fatalf("repeated closure wrote %d audit records", got)
	}

	replacement := rt.create(t, claim.Reference)
	if replacement.Reference == view.Reference || replacement.State != OperatorReimbursementStatePending {
		t.Fatalf("re-request = %+v", replacement)
	}
}

// A bank return after settlement has already reversed the credit. Closing
// releases the claims once Accounting has answered the reversal.
func TestCloseReturnedOperatorReimbursement(t *testing.T) {
	t.Parallel()
	rt := newOperatorReimbursementRuntime(t)
	view, claim, _ := rt.interruptRelease(t)
	rt.applyOperatorReports(t, view, "ACCP", "ACSC")
	assertReimbursementConfirmed(t, rt, view.Reference, claim.Reference)
	consumer := NewAnswerConsumer(rt.store, rt.clock, nil)
	if err := consumeApplied(t.Context(), consumer, "paid", touristRefundPaidMessage, claim.Reference); err != nil {
		t.Fatal(err)
	}
	outcomes := NewPayoutOutcomeService(PayoutStatusDeps{Store: rt.store, Pack: rt.pack, Clock: rt.clock})
	officer := fundingOfficer(payoutReleaseTestActor)
	if _, err := outcomes.RecordOutcome(t.Context(), officer, "return", view.Reference,
		PayoutOutcomeRequest{Outcome: PayoutOutcomeRecalled}); err != nil {
		t.Fatal(err)
	}
	if countClaimsPaid(t, rt, claim.Reference) != 0 {
		t.Fatal("claim still paid after the return")
	}

	rec := rt.closeAs(t, officer, view.Reference, "", closureBody(closureTestReason))
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), string(domain.ReasonInvalidState)) {
		t.Fatalf("close before the reversal is answered = %d %s", rec.Code, rec.Body)
	}
	if rt.unreleasedLines(t, view.Reference) != 1 {
		t.Fatal("closure released a claim whose credit reversal is unanswered")
	}

	if err := consumeApplied(t.Context(), consumer, "reversed", paymentcontract.TouristReversalAction, claim.Reference); err != nil {
		t.Fatal(err)
	}
	closed := rt.closeReimbursement(t, view.Reference)
	if closed.State != OperatorReimbursementStateCancelled || closed.ConfirmedAt != nil ||
		closed.PayoutInstructionState != PayoutInstructionStateRecalled {
		t.Fatalf("closed view = %+v", closed)
	}
	if rt.claimState(t, claim.Reference) != TouristClaimStateExitValidated || rt.unreleasedLines(t, view.Reference) != 0 {
		t.Fatal("closure left the returned claim reserved")
	}
	replacement := rt.create(t, claim.Reference)
	if replacement.State != OperatorReimbursementStatePending {
		t.Fatalf("re-request after return = %+v", replacement)
	}
}

func TestCloseOperatorReimbursementRefusals(t *testing.T) {
	t.Parallel()
	rt := newOperatorReimbursementRuntime(t)
	queued := rt.create(t, rt.validatedClaim(t, "INV-Q", "100.00").Reference)
	sent, _, _ := rt.interruptRelease(t)
	confirmedClaim := rt.validatedClaim(t, "INV-C", "100.00")
	confirmed := rt.create(t, confirmedClaim.Reference)
	rt.batches.channel = &releaseTestChannel{}
	if _, err := rt.batches.Release(t.Context(), fundingOfficer(payoutReleaseTestActor), "release-c",
		confirmed.PayoutBatchReference); err != nil {
		t.Fatal(err)
	}
	rt.applyOperatorReports(t, confirmed, "ACCP", "ACSC")
	officer := fundingOfficer(payoutReleaseTestActor)
	for _, tc := range []struct {
		name, reference string
	}{
		{"prepared payout", queued.Reference},
		{"payout awaiting the bank", sent.Reference},
		{"confirmed reimbursement", confirmed.Reference},
	} {
		rec := rt.closeAs(t, officer, tc.reference, "", closureBody(closureTestReason))
		if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), string(domain.ReasonInvalidState)) {
			t.Fatalf("%s = %d %s", tc.name, rec.Code, rec.Body)
		}
	}
	if rt.unreleasedLines(t, queued.Reference) != 1 || rt.unreleasedLines(t, sent.Reference) != 1 ||
		rt.unreleasedLines(t, confirmed.Reference) != 1 {
		t.Fatal("a refused closure released a claim")
	}
	if rec := rt.closeAs(t, officer, "ORR-999999", "", closureBody(closureTestReason)); rec.Code != http.StatusNotFound {
		t.Fatalf("unknown reimbursement = %d", rec.Code)
	}
}

func TestCloseOperatorReimbursementAccess(t *testing.T) {
	t.Parallel()
	rt := newOperatorReimbursementRuntime(t)
	view, _, _ := rt.interruptRelease(t)
	rt.applyOperatorReports(t, view, payoutStatusRejectedCode, "")
	for name, actor := range map[string]auth.Principal{
		"operator":         rt.operatorAct,
		"payments officer": {ID: "officer-1", Roles: []auth.Role{RolePaymentsOfficer}},
	} {
		rec := rt.closeAs(t, actor, view.Reference, "", closureBody(closureTestReason))
		if rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), string(domain.ReasonRoleMissing)) {
			t.Fatalf("%s = %d %s", name, rec.Code, rec.Body)
		}
	}
	anonymous := httptest.NewRequestWithContext(t.Context(), http.MethodPost, rt.closePath(view.Reference),
		strings.NewReader(closureBody(closureTestReason)))
	rec := httptest.NewRecorder()
	rt.handler.ServeHTTP(rec, anonymous)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("anonymous = %d", rec.Code)
	}
	get := httptest.NewRequestWithContext(t.Context(), http.MethodGet, rt.closePath(view.Reference), nil)
	get = get.WithContext(auth.WithPrincipal(get.Context(), fundingOfficer(payoutReleaseTestActor)))
	rec = httptest.NewRecorder()
	rt.handler.ServeHTTP(rec, get)
	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("GET closure = %d", rec.Code)
	}
	if rt.unreleasedLines(t, view.Reference) != 1 {
		t.Fatal("a refused caller released a claim")
	}
}

func TestCloseOperatorReimbursementRequiresReason(t *testing.T) {
	t.Parallel()
	rt := newOperatorReimbursementRuntime(t)
	view, _, _ := rt.interruptRelease(t)
	rt.applyOperatorReports(t, view, payoutStatusRejectedCode, "")
	officer := fundingOfficer(payoutReleaseTestActor)
	for name, body := range map[string]string{
		"missing":  `{}`,
		"blank":    closureBody("   "),
		"too long": closureBody(strings.Repeat("x", operatorReimbursementReasonMax+1)),
	} {
		rec := rt.closeAs(t, officer, view.Reference, "", body)
		if rec.Code != http.StatusUnprocessableEntity || !strings.Contains(rec.Body.String(), operatorReimbursementReasonPointer) {
			t.Fatalf("%s reason = %d %s", name, rec.Code, rec.Body)
		}
	}
	if rec := rt.closeAs(t, officer, view.Reference, "", `{"reason":`); rec.Code != http.StatusBadRequest {
		t.Fatalf("malformed body = %d", rec.Code)
	}
	if rt.unreleasedLines(t, view.Reference) != 1 {
		t.Fatal("an invalid closure released a claim")
	}
}

func TestCloseOperatorReimbursementReplaysIdempotencyKey(t *testing.T) {
	t.Parallel()
	rt := newOperatorReimbursementRuntime(t)
	view, _, _ := rt.interruptRelease(t)
	rt.applyOperatorReports(t, view, payoutStatusRejectedCode, "")
	officer := fundingOfficer(payoutReleaseTestActor)
	first := rt.closeAs(t, officer, view.Reference, "close-1", closureBody(closureTestReason))
	second := rt.closeAs(t, officer, view.Reference, "close-1", closureBody(closureTestReason))
	if first.Code != http.StatusOK || second.Code != http.StatusOK || first.Body.String() != second.Body.String() {
		t.Fatalf("replay = %d %s then %d %s", first.Code, first.Body, second.Code, second.Body)
	}
	if got := returnedOutcomeTestCount(t, rt.store, `SELECT count(*) FROM history_record
		WHERE target=$1 AND action='operator_reimbursement_closed'`, view.Reference); got != 1 {
		t.Fatalf("replay wrote %d audit records", got)
	}
}

func TestCloseOperatorReimbursementRefusesInconsistentClaims(t *testing.T) {
	t.Parallel()
	rt := newOperatorReimbursementRuntime(t)
	view, claim, _ := rt.interruptRelease(t)
	rt.applyOperatorReports(t, view, payoutStatusRejectedCode, "")
	if _, err := rt.store.Exec(t.Context(), `UPDATE payments.tourist_claim SET state='paid' WHERE reference=$1`,
		claim.Reference); err != nil {
		t.Fatal(err)
	}
	rec := rt.closeAs(t, fundingOfficer(payoutReleaseTestActor), view.Reference, "", closureBody(closureTestReason))
	if rec.Code != http.StatusConflict || rt.unreleasedLines(t, view.Reference) != 1 {
		t.Fatalf("inconsistent claim = %d %s", rec.Code, rec.Body)
	}
}

func TestCloseOperatorReimbursementUnavailable(t *testing.T) {
	t.Parallel()
	var svc *OperatorReimbursementService
	if _, err := svc.Close(t.Context(), fundingOfficer("x"), "request", "ORR-1",
		CloseOperatorReimbursementRequest{Reason: closureTestReason}); err == nil {
		t.Fatal("nil service closed a reimbursement")
	}
	rt := newOperatorReimbursementRuntime(t)
	if _, err := rt.svc.Close(t.Context(), auth.Principal{}, "request", "ORR-1",
		CloseOperatorReimbursementRequest{Reason: closureTestReason}); err == nil {
		t.Fatal("closed without a principal")
	}
	if _, err := rt.svc.Close(t.Context(), fundingOfficer(payoutReleaseTestActor), "request", "  ",
		CloseOperatorReimbursementRequest{Reason: closureTestReason}); err == nil {
		t.Fatal("closed a blank reference")
	}
}

// The database allows only a withdrawn instruction to leave the reimbursement
// without a live payout, and closing must not guess at that state.
func TestCloseOperatorReimbursementRefusesMissingPayout(t *testing.T) {
	t.Parallel()
	rt := newOperatorReimbursementRuntime(t)
	view, _, _ := rt.interruptRelease(t)
	rt.applyOperatorReports(t, view, payoutStatusRejectedCode, "")
	if _, err := rt.store.Exec(t.Context(), `UPDATE payments.payout_instruction SET state='withdrawn'
		WHERE operator_reimbursement_reference=$1`, view.Reference); err != nil {
		t.Fatal(err)
	}
	rec := rt.closeAs(t, fundingOfficer(payoutReleaseTestActor), view.Reference, "", closureBody(closureTestReason))
	if rec.Code != http.StatusConflict || rt.unreleasedLines(t, view.Reference) != 1 {
		t.Fatalf("missing payout = %d %s", rec.Code, rec.Body)
	}
}
