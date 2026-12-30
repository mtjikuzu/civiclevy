package api

import (
	"encoding/json"
	"strings"
	"testing"
)

const (
	verificationMaker   = "verification-maker"
	verificationChecker = "verification-checker"
	releaseDecision     = `{"revision":1,"decision":"release","evidence_sha256":"0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"}`
)

func TestRestoredCreditWithoutFlagPausesRefund(t *testing.T) {
	t.Parallel()
	env, payout := newRefundEnv(t)
	postRefundAssessment(t, env, "RESTORED", -40000, refundDay, true)
	waitingVerification(t, env, payout)
}

func waitingVerification(t *testing.T, env *testEnv, payout string) string {
	t.Helper()
	body := requestRefund(t, env, payout, reservationAmount, 201)
	var claim struct {
		State        string
		Verification string `json:"verification_reference"`
		Pause        string `json:"pause_reason"`
	}
	if err := json.Unmarshal([]byte(body), &claim); err != nil || claim.State != "verifying" ||
		claim.Pause != "filing_hold" || claim.Verification == "" {
		t.Fatalf("waiting claim = %s", body)
	}
	var waiting bool
	err := env.payments.QueryRow(t.Context(), `SELECT EXISTS (SELECT FROM payments.refund_verification
		WHERE reference=$1 AND state='open') AND NOT EXISTS (SELECT FROM payments.outbox)`, claim.Verification).Scan(&waiting)
	if err != nil || !waiting {
		t.Fatalf("verification without reservation = %t, %v", waiting, err)
	}
	return "/api/v1/refund-verifications/" + claim.Verification
}

func observeRefundVerificationHistory(t *testing.T) bool {
	t.Helper()
	env, payout := newRefundEnv(t)
	postRefundAssessment(t, env, "VERIFY", -40000, refundDay, true)
	path := waitingVerification(t, env, payout)
	payoutHistoryRequest(t, env, "owner", path, "", 403)
	payoutHistoryRequest(t, env, verificationMaker, path, "", 200)
	decision := path + "/decision"
	payoutHistoryRequest(t, env, verificationMaker, decision, releaseDecision, 200)
	const approve = `{"revision":2,"decision":"approve"}`
	body := payoutHistoryRequest(t, env, verificationMaker, decision, approve, 403)
	if !strings.Contains(body, "maker_is_approver") {
		t.Fatal(body)
	}
	payoutHistoryRequest(t, env, verificationChecker, decision, approve, 200)
	var rows int
	err := env.db.QueryRow(t.Context(), `SELECT count(*) FROM history_record
		WHERE target_kind='refund_verification' AND next_state IN ('pending_approval','releasing')`).Scan(&rows)
	if err != nil {
		t.Fatal(err)
	}
	dispatchRefund(t, env)
	dispatchRefund(t, env)
	var ref string
	if err := env.payments.QueryRow(t.Context(), `SELECT reference FROM payments.refund_claim WHERE state='reserved'`).Scan(&ref); err != nil {
		t.Fatal(err)
	}
	assertLedgerReservation(t, env, ref)
	return rows == 2
}

func TestRefundVerificationDocumented(t *testing.T) {
	t.Parallel()
	_, ops := validateDocument(t)
	for _, route := range []string{"GET /api/v1/refund-verifications/{}", "POST /api/v1/refund-verifications/{}/decision"} {
		if _, ok := ops[route]; !ok {
			t.Errorf("missing route %s", route)
		}
	}
}
