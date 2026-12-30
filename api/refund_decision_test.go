package api

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	paymentsmodule "github.com/mtjikuzu/civiclevy/internal/payments"
)

func TestRefundApprovalBandsAndDecisionThroughHTTP(t *testing.T) {
	t.Parallel()
	const bandedAmount = "60000.00"
	env, payout := newRefundEnv(t)
	postRefundAssessment(t, env, "CREDIT", -6000000, refundDay, false)
	claimBody := requestRefund(t, env, payout, bandedAmount, http.StatusCreated)
	var claim paymentsmodule.RefundClaim
	if err := json.Unmarshal([]byte(claimBody), &claim); err != nil || claim.State != "submitted" {
		t.Fatalf("claim = %s", claimBody)
	}
	dispatchRefund(t, env)
	base := "/api/v1/refund-claims/" + claim.Reference
	outcome := payoutHistoryRequest(t, env, "refund-officer", base+"/verification-outcome",
		`{"recommendation":"approve","evidence_sha256":"0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"}`, http.StatusOK)
	assertRefundClaimView(t, outcome, "pending_approval", "refund_approver", 1)
	maker := payoutHistoryRequest(t, env, "refund-officer", base+"/decision",
		`{"decision":"approve","rationale":"Self approval."}`, http.StatusForbidden)
	if !strings.Contains(maker, "maker_is_approver") {
		t.Fatalf("maker problem = %s", maker)
	}
	first := payoutHistoryRequest(t, env, "refund-approver", base+"/decision",
		`{"decision":"approve","rationale":"Amount and destination checked."}`, http.StatusOK)
	assertRefundClaimView(t, first, "pending_approval", "supervisor", 1)
	read := payoutHistoryRequest(t, env, "owner", base, "", http.StatusOK)
	assertRefundClaimView(t, read, "pending_approval", "supervisor", 1)
	repeat := payoutHistoryRequest(t, env, "refund-approver", base+"/decision",
		`{"decision":"approve","rationale":"Repeat vote."}`, http.StatusConflict)
	if !strings.Contains(repeat, "already_voted") {
		t.Fatalf("repeat problem = %s", repeat)
	}
	wrongRole := payoutHistoryRequest(t, env, "maker", base+"/decision",
		`{"decision":"approve","rationale":"Wrong role."}`, http.StatusForbidden)
	if !strings.Contains(wrongRole, "role_not_in_band") {
		t.Fatalf("wrong role problem = %s", wrongRole)
	}
	final := payoutHistoryRequest(t, env, "supervisor", base+"/decision",
		`{"decision":"approve","rationale":"Second level checked."}`, http.StatusOK)
	assertRefundClaimView(t, final, "approved", "", 0)
	assertApprovedRefundOutbox(t, env, claim.Reference, bandedAmount)
}

func assertRefundClaimView(t *testing.T, body, state, nextRole string, remaining int) {
	t.Helper()
	var claim paymentsmodule.RefundClaim
	if err := json.Unmarshal([]byte(body), &claim); err != nil {
		t.Fatalf("decode claim: %v; body=%s", err, body)
	}
	if claim.State != state || claim.NextRole != nextRole || claim.Remaining != remaining {
		t.Fatalf("claim state=%q next_role=%q remaining=%d, want %q %q %d; body=%s",
			claim.State, claim.NextRole, claim.Remaining, state, nextRole, remaining, body)
	}
}

func assertApprovedRefundOutbox(t *testing.T, env *testEnv, ref, amount string) {
	t.Helper()
	var dataRef, dataAmount string
	err := env.payments.QueryRow(t.Context(), `SELECT data->>'refund_reference', data->>'amount'
		FROM payments.outbox WHERE event_type='io.civiclevy.payments.refund_approved' AND subject=$1`, ref).
		Scan(&dataRef, &dataAmount)
	if err != nil || dataRef != ref || dataAmount != amount {
		t.Fatalf("refund_approved outbox = %q %q, %v", dataRef, dataAmount, err)
	}
	var decided int
	err = env.payments.QueryRow(t.Context(), `SELECT count(*) FROM payments.outbox
		WHERE event_type='io.civiclevy.payments.refund_claim_decided' AND subject=$1`, ref).Scan(&decided)
	if err != nil || decided != 2 {
		t.Fatalf("refund_claim_decided events = %d, %v", decided, err)
	}
	var stored int
	err = env.payments.QueryRow(t.Context(), `SELECT count(*)
		FROM payments.refund_claim_decision WHERE claim_reference=$1 AND length(btrim(rationale)) > 0`, ref).
		Scan(&stored)
	if err != nil || stored != 2 {
		t.Fatalf("stored decisions = %d, %v", stored, err)
	}
}
