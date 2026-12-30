package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/accounting"
	"github.com/mtjikuzu/civiclevy/internal/accounting/acctest"
)

func newRefundEnv(t *testing.T) (*testEnv, string) {
	t.Helper()
	env, payout := verifiedPayoutForHistory(t)
	if err := accounting.LoadChart(t.Context(), env.ledger, env.pack.Accounting.Chart); err != nil {
		t.Fatal(err)
	}
	return env, payout
}

func postRefundAssessment(t *testing.T, env *testEnv, ref string, minor int64, due string, held bool) {
	t.Helper()
	f := acctest.New(t)
	f.Taxpayer = "taxpayer-payout"
	payload := f.Handoff(ref, minor)
	payload["due_date"], payload["statutory_due_date"] = due, due
	payload["refund_verify_hold"] = held
	if minor > 0 {
		payload["tax_type"], payload["return_type"] = "paye", "paye_monthly"
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	hasRule := func(kind string) bool {
		for _, rule := range env.pack.Accounting.PostingRules {
			if rule.Kind == kind {
				return true
			}
		}
		return false
	}
	service, err := accounting.NewService(hasRule, accounting.AssessmentHandler(env.pack, env.clock), accounting.AllocationHandler())
	if err != nil {
		t.Fatal(err)
	}
	intake := accounting.HandoffIntake{Pack: env.pack, Clock: env.clock}
	err = env.ledger.WithTx(t.Context(), func(ctx context.Context, tx pgx.Tx) error {
		result, err := intake.Apply(ctx, tx, raw, service.PostAssessment)
		if result.Refusal != "" {
			return fmt.Errorf("assessment refusal %s", result.Refusal)
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
}

func refundClaimPath(t *testing.T, env *testEnv) string {
	t.Helper()
	var account string
	if err := env.ledger.QueryRow(t.Context(), `SELECT account_reference FROM taxpayer_account WHERE tax_type='vat'`).Scan(&account); err != nil {
		t.Fatal(err)
	}
	return "/api/v1/taxpayer-accounts/" + account + "/refund-claims"
}

func requestRefund(t *testing.T, env *testEnv, payout, amount string, status int) string {
	t.Helper()
	body := fmt.Sprintf(`{"amount":%q,"payout_account_reference":%q}`, amount, payout)
	return payoutHistoryRequest(t, env, "owner", refundClaimPath(t, env), body, status)
}

func TestRefundClaimExcludesCreditUntilDueDay(t *testing.T) {
	t.Parallel()
	env, payout := newRefundEnv(t)
	postRefundAssessment(t, env, "NEXT-WEEK", -15000, "2026-12-22", false)
	body := requestRefund(t, env, payout, "10.00", http.StatusUnprocessableEntity)
	if !strings.Contains(body, "amount_above_refundable_credit") || !strings.Contains(body, "150.00") || !strings.Contains(body, "refundable_net_credit=0.00") {
		t.Fatalf("future credit = %s", body)
	}
}

func observeRefundClaimHistory(t *testing.T) bool {
	t.Helper()
	env, payout := newRefundEnv(t)
	postRefundAssessment(t, env, "CREDIT", -15000, "2026-02-10", false)
	postRefundAssessment(t, env, "DEBT", 4000, "2026-02-11", false)
	for amount, reason := range map[string]string{"9.99": "below_refund_floor", "110.01": "amount_above_refundable_credit"} {
		if body := requestRefund(t, env, payout, amount, 422); !strings.Contains(body, reason) {
			t.Fatalf("refund %s = %s", amount, body)
		}
	}
	body := requestRefund(t, env, payout, "110.00", 201)
	var claim struct {
		Reference  string
		State      string
		Amount     string
		Reservable string `json:"reservable_credit"`
		Net        string `json:"refundable_net_credit"`
	}
	if err := json.Unmarshal([]byte(body), &claim); err != nil || claim.Reference == "" || claim.State != "submitted" ||
		claim.Amount != "110.00" || claim.Reservable != "150.00" || claim.Net != "110.00" {
		t.Fatalf("claim = %s", body)
	}
	postRefundAssessment(t, env, "SECOND-DEBT", 1000, "2026-02-12", false)
	read := payoutHistoryRequest(t, env, "owner", "/api/v1/refund-claims/"+claim.Reference, "", 200)
	claim.Amount, claim.Net = "", ""
	if err := json.Unmarshal([]byte(read), &claim); err != nil || claim.Amount != "110.00" || claim.Net != "100.00" {
		t.Fatalf("read after debt changed = %s", read)
	}
	var count int
	err := env.db.QueryRow(t.Context(), `SELECT count(*) FROM history_record WHERE target_kind='refund_claim' AND target=$1 AND next_state='submitted'`, claim.Reference).Scan(&count)
	if err != nil {
		t.Fatal(err)
	}
	return count == 1
}

func observeRefundClaimWithdrawalHistory(t *testing.T) bool {
	t.Helper()
	env, payout := newRefundEnv(t)
	postRefundAssessment(t, env, "WITHDRAW-HISTORY", -15000, "2026-02-10", false)
	body := requestRefund(t, env, payout, "110.00", http.StatusCreated)
	var claim struct {
		Reference string
	}
	if json.Unmarshal([]byte(body), &claim) != nil || claim.Reference == "" {
		t.Fatalf("claim = %s", body)
	}
	withdrawRefundClaim(t, env, "owner", claim.Reference, http.StatusOK)
	var count int
	if err := env.db.QueryRow(t.Context(), `SELECT count(*) FROM history_record
		WHERE target_kind='refund_claim' AND target=$1 AND action='refund_claim_withdrawn'`,
		claim.Reference).Scan(&count); err != nil {
		t.Fatal(err)
	}
	return count == 1
}

func TestRefundClaimWaitsForHeldLotWithoutReservation(t *testing.T) {
	t.Parallel()
	env, payout := newRefundEnv(t)
	postRefundAssessment(t, env, "FREE", -25000, "2026-02-10", false)
	postRefundAssessment(t, env, "HELD", -10000, "2026-02-10", true)
	body := requestRefund(t, env, payout, "400.00", 422)
	for _, want := range []string{"amount_above_reservable_credit", "reservable_credit=350.00", "held_credit=100.00", "refundable_net_credit=350.00"} {
		if !strings.Contains(body, want) {
			t.Fatalf("missing %s in %s", want, body)
		}
	}
	if body = requestRefund(t, env, payout, "300.00", 201); !strings.Contains(body, `"state":"verifying"`) {
		t.Fatalf("claim = %s", body)
	}
	var credit string
	var sent bool
	err := env.payments.QueryRow(t.Context(), `SELECT credit_reference, EXISTS(SELECT 1 FROM payments.outbox)
		FROM payments.refund_claim WHERE state='verifying'`).Scan(&credit, &sent)
	if err != nil || sent || credit == "" {
		t.Fatalf("waiting credit %q, sent %t, err %v", credit, sent, err)
	}
	var claim struct{ Reference string }
	if err := json.Unmarshal([]byte(body), &claim); err != nil {
		t.Fatal(err)
	}
	assertRefundWaitAndRelease(t, env, claim.Reference)
}
