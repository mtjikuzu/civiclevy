package api

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/payments"
)

func TestRefundRiskScoreRoutesGreenClaimToSystemApproval(t *testing.T) {
	t.Parallel()
	env, payout := newRefundEnv(t)
	if _, err := env.db.Exec(t.Context(), `UPDATE taxpayer SET registered_on='2024-03-01'
		WHERE reference='taxpayer-payout'`); err != nil {
		t.Fatalf("age taxpayer registration: %v", err)
	}
	postRefundAssessment(t, env, "FREE", -40000, refundDay, false)
	path := refundClaimPath(t, env)
	account := strings.TrimSuffix(strings.TrimPrefix(path, "/api/v1/taxpayer-accounts/"), "/refund-claims")
	_, err := env.payments.Exec(t.Context(), `INSERT INTO payments.refund_claim
		(reference, taxpayer, account_reference, tax_type, payout_account_reference,
		 amount_minor, currency, fractional_digits, intake, state, refusal_reason,
		 requested_by, created_at, pack_version, revision)
		VALUES ('RFC-EARLIER', 'taxpayer-payout', $1, 'vat', $2, 1000, $3, $4,
		 'claim', 'refused', 'journal_lock_active', 'owner', $5, $6, 1)`,
		account, payout, env.pack.Currency, env.pack.FractionalDigits,
		env.clock.Now().Add(-48*time.Hour), env.pack.Edition)
	if err != nil {
		t.Fatalf("seed earlier claim: %v", err)
	}
	claim := submitRefund(t, env, payout)
	dispatchRefund(t, env)
	read := payoutHistoryRequest(t, env, "owner", "/api/v1/refund-claims/"+claim.Reference, "", http.StatusOK)
	if !strings.Contains(read, `"state":"approved"`) || !strings.Contains(read, `"approved_by_system":true`) {
		t.Fatalf("approved claim = %s", read)
	}
	var instructionState string
	err = env.payments.QueryRow(t.Context(), `SELECT state FROM payments.instruction
		WHERE message='refund_approved' AND reference=$1`, claim.Reference).Scan(&instructionState)
	if err != nil || instructionState != payments.InstructionStateSent {
		t.Fatalf("refund_approved instruction = %q, %v", instructionState, err)
	}
	body := payoutHistoryRequest(t, env, "maker",
		"/api/v1/refund-claims/"+claim.Reference+"/risk-score", "", http.StatusOK)
	var score payments.RefundRiskScore
	if err := json.Unmarshal([]byte(body), &score); err != nil || score.Lane != "green" ||
		score.PackVersion != env.pack.Edition || len(score.Rules) != 5 {
		t.Fatalf("risk score = %+v, %v; body %s", score, err, body)
	}
	foundRegistered := false
	for _, rule := range score.Rules {
		if rule.Kind == "" || rule.Weight <= 0 || rule.Fact == "" {
			t.Fatalf("rule = %+v", rule)
		}
		if rule.Kind == "new_registration" && strings.Contains(rule.Fact, "registered_on=2024-03-01") {
			foundRegistered = true
		}
	}
	if !foundRegistered {
		t.Fatalf("risk score did not use registry registration day: %+v", score.Rules)
	}
	payoutHistoryRequest(t, env, "owner",
		"/api/v1/refund-claims/"+claim.Reference+"/risk-score", "", http.StatusForbidden)
}
