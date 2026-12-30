package api

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/payments"
)

const refundWithdrawalOwner = "owner"

func withdrawRefundClaim(t *testing.T, env *testEnv, token, ref string, status int) string {
	t.Helper()
	return payoutHistoryRequest(t, env, token, "/api/v1/refund-claims/"+ref+"/withdrawal", "{}", status)
}

func TestRefundWithdrawalReleasesReservationAfterLedgerAnswer(t *testing.T) {
	t.Parallel()
	env, payout := newRefundEnv(t)
	postRefundAssessment(t, env, "WITHDRAW-FREE", -40000, refundDay, false)
	claim := submitRefund(t, env, payout)
	dispatchRefund(t, env)
	var reserved payments.RefundClaim
	if err := json.Unmarshal([]byte(payoutHistoryRequest(t, env, refundWithdrawalOwner,
		"/api/v1/refund-claims/"+claim.Reference, "", 200)), &reserved); err != nil || reserved.State != "reserved" {
		t.Fatalf("reserved claim = %+v, %v", reserved, err)
	}
	withdrawn := withdrawRefundClaim(t, env, refundWithdrawalOwner, claim.Reference, http.StatusOK)
	if !strings.Contains(withdrawn, `"state":"withdrawn"`) {
		t.Fatalf("withdrawn = %s", withdrawn)
	}
	assertRefundWithdrawalEvents(t, env, claim.Reference, "withdrawn")
	body := requestRefund(t, env, payout, reservationAmount, http.StatusConflict)
	if !strings.Contains(body, "claim_already_open") {
		t.Fatalf("pending cancellation claim = %s", body)
	}
	dispatchRefund(t, env)
	dispatchRefund(t, env)
	assertLedgerReservationReleased(t, env, claim.Reference)
	replacement := submitRefund(t, env, payout)
	dispatchRefund(t, env)
	assertLedgerReservationFor(t, env, replacement.Reference)
	var pending bool
	err := env.payments.QueryRow(t.Context(), `SELECT cancellation_pending FROM payments.refund_claim WHERE reference=$1`, claim.Reference).Scan(&pending)
	if err != nil || pending {
		t.Fatalf("cancellation pending = %t, %v", pending, err)
	}
}

func assertRefundWithdrawalEvents(t *testing.T, env *testEnv, ref, state string) {
	t.Helper()
	var cancelled, decided, valid int
	err := env.payments.QueryRow(t.Context(), `SELECT
		count(*) FILTER (WHERE event_type='io.civiclevy.payments.refund_cancelled' AND subject=$1),
		count(*) FILTER (WHERE event_type=$2 AND subject=$1),
		count(*) FILTER (WHERE event_type=$2 AND subject=$1
			AND data->>'schema_id'=$3 AND data->>'state'=$4 AND data->>'claim_reference'=$1)
		FROM payments.outbox`, ref, payments.RefundClaimDecidedType, payments.SchemaRefundClaimDecided, state).Scan(&cancelled, &decided, &valid)
	if err != nil || cancelled != 1 || decided != 1 || valid != 1 {
		t.Fatalf("events cancelled=%d decided=%d valid=%d err=%v", cancelled, decided, valid, err)
	}
}

func assertLedgerReservationReleased(t *testing.T, env *testEnv, ref string) {
	t.Helper()
	var active, released int64
	err := env.ledger.QueryRow(t.Context(), `SELECT
		coalesce(sum(amount_minor) FILTER (WHERE state='active'),0),
		count(*) FILTER (WHERE state='released') FROM credit_reservation WHERE reference=$1`, ref).Scan(&active, &released)
	if err != nil || active != 0 || released == 0 {
		t.Fatalf("released reservation active=%d released=%d err=%v", active, released, err)
	}
}

func assertLedgerReservationFor(t *testing.T, env *testEnv, ref string) {
	t.Helper()
	var total int64
	if err := env.ledger.QueryRow(t.Context(), `SELECT coalesce(sum(amount_minor),0)
		FROM credit_reservation WHERE reference=$1 AND state='active'`, ref).Scan(&total); err != nil || total != 30000 {
		t.Fatalf("new reservation total = %d, %v", total, err)
	}
}

func TestRefundWithdrawalOfVerifyingClaimIsImmediate(t *testing.T) {
	t.Parallel()
	env, payout := newRefundEnv(t)
	postRefundAssessment(t, env, "WITHDRAW-FREE", -25000, refundDay, false)
	postRefundAssessment(t, env, "WITHDRAW-HELD", -10000, refundDay, true)
	body := requestRefund(t, env, payout, reservationAmount, http.StatusCreated)
	var claim payments.RefundClaim
	if err := json.Unmarshal([]byte(body), &claim); err != nil || claim.State != "verifying" {
		t.Fatalf("verifying claim = %s", body)
	}
	withdrawn := withdrawRefundClaim(t, env, refundWithdrawalOwner, claim.Reference, http.StatusOK)
	if !strings.Contains(withdrawn, `"state":"withdrawn"`) {
		t.Fatalf("withdrawn = %s", withdrawn)
	}
	var cancelled, decided int
	err := env.payments.QueryRow(t.Context(), `SELECT
		(SELECT count(*) FROM payments.outbox WHERE event_type='io.civiclevy.payments.refund_cancelled' AND subject=$1),
		(SELECT count(*) FROM payments.outbox WHERE event_type=$2 AND subject=$1)`,
		claim.Reference, payments.RefundClaimDecidedType).Scan(&cancelled, &decided)
	if err != nil || cancelled != 0 || decided != 1 {
		t.Fatalf("cancelled=%d decided=%d err=%v", cancelled, decided, err)
	}
	replacementBody := requestRefund(t, env, payout, reservationAmount, http.StatusCreated)
	var replacement payments.RefundClaim
	if err := json.Unmarshal([]byte(replacementBody), &replacement); err != nil || replacement.State != "verifying" {
		t.Fatalf("replacement = %s", replacementBody)
	}
	var oldState, newState string
	err = env.payments.QueryRow(t.Context(), `SELECT
		(SELECT state FROM payments.refund_verification WHERE claim_reference=$1),
		(SELECT state FROM payments.refund_verification WHERE claim_reference=$2 AND state='open')`,
		claim.Reference, replacement.Reference).Scan(&oldState, &newState)
	if err != nil || oldState != "released" || newState != "open" {
		t.Fatalf("verification old=%q new=%q err=%v", oldState, newState, err)
	}
}

func TestRefundWithdrawalRefusesClosedClaim(t *testing.T) {
	t.Parallel()
	env, payout := newRefundEnv(t)
	postRefundAssessment(t, env, "WITHDRAW-CLOSED", -40000, refundDay, false)
	claim := submitRefund(t, env, payout)
	if _, err := env.payments.Exec(t.Context(), `UPDATE payments.refund_claim
		SET state='refused', refusal_reason='refund_hold_active' WHERE reference=$1`, claim.Reference); err != nil {
		t.Fatal(err)
	}
	body := withdrawRefundClaim(t, env, refundWithdrawalOwner, claim.Reference, http.StatusConflict)
	if !strings.Contains(body, "invalid_state") {
		t.Fatalf("closed claim withdrawal = %s", body)
	}
}
