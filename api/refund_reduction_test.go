package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/accounting"
	"github.com/mtjikuzu/civiclevy/internal/accounting/acctest"
	"github.com/mtjikuzu/civiclevy/internal/payments"
)

const (
	originalRefund = "1000.00"
	reducedRefund  = "600.00"
)

func TestRefundReductionKeepsJournalLockAndApprovesLowerReservation(t *testing.T) {
	t.Parallel()
	env, payout := newRefundEnv(t)
	postRefundAssessment(t, env, "CREDIT", -1000_00, refundDay, false)
	body := requestRefund(t, env, payout, originalRefund, http.StatusCreated)
	var claim payments.RefundClaim
	if err := json.Unmarshal([]byte(body), &claim); err != nil {
		t.Fatal(err)
	}
	dispatchRefund(t, env)
	base := "/api/v1/refund-claims/" + claim.Reference
	payoutHistoryRequest(t, env, "refund-officer", base+"/verification-outcome",
		`{"recommendation":"reduce","evidence_sha256":"0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"}`, http.StatusOK)
	decide := func(amount string, status int) string {
		return payoutHistoryRequest(t, env, "refund-approver", base+"/decision",
			fmt.Sprintf(`{"decision":"reduce","amount":%q,"rationale":"Evidence supports less."}`, amount), status)
	}
	for _, amount := range []string{"1000.01", originalRefund, "9.99", "", "1.001"} {
		problem := decide(amount, http.StatusUnprocessableEntity)
		if !strings.Contains(problem, `"pointer":"/amount"`) || !strings.Contains(problem, "reduced_amount_invalid") {
			t.Fatalf("invalid reduction to %q = %s", amount, problem)
		}
	}
	assertRefundClaimView(t, decide("600", http.StatusOK), "reducing", "", 0)
	assertJournalBlockedDuringReduction(t, env, claim.AccountReference)
	dispatchRefund(t, env)
	read := payoutHistoryRequest(t, env, "owner", base, "", http.StatusOK)
	var after payments.RefundClaim
	if err := json.Unmarshal([]byte(read), &after); err != nil || after.Reference != claim.Reference ||
		after.Amount != reducedRefund || after.ReservableCredit != "400.00" {
		t.Fatalf("after reduction = %s, %v", read, err)
	}
	assertReducedReservation(t, env, claim.Reference)
}

func assertJournalBlockedDuringReduction(t *testing.T, env *testEnv, account string) {
	t.Helper()
	var credit string
	err := env.ledger.QueryRow(t.Context(), `INSERT INTO registration_view
		SELECT registration_reference,tax_type,taxpayer_reference,'A','active','active',1
		FROM taxpayer_account WHERE account_reference=$1
		RETURNING (SELECT 'CRED-'||id FROM credit)`, account).Scan(&credit)
	if err != nil {
		t.Fatal(err)
	}
	payload := acctest.New(t).OfficerRequest("", 1000)
	payload["lines"].([]acctest.Payload)[0]["credit_reference"] = credit
	raw, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	const maker = "journal-maker"
	body := payoutHistoryRequest(t, env, maker, "/api/v1/taxpayer-accounts/"+account+"/adjustments", string(raw), http.StatusOK)
	var draft accounting.Request
	if err := json.Unmarshal([]byte(body), &draft); err != nil {
		t.Fatal(err)
	}
	problem := payoutHistoryRequest(t, env, maker, accounting.RequestsPath+draft.Reference+"/submission",
		`{"revision":1}`, http.StatusConflict)
	if !strings.Contains(problem, "journal_lock_active") {
		t.Fatalf("journal submission = %s", problem)
	}
}

func assertReducedReservation(t *testing.T, env *testEnv, ref string) {
	t.Helper()
	var reserved int64
	err := env.ledger.QueryRow(t.Context(), `SELECT sum(amount_minor) FROM credit_reservation
		WHERE reference=$1 AND state='active'`, ref).Scan(&reserved)
	if err != nil || reserved != 600_00 {
		t.Fatalf("reserved = %d, %v", reserved, err)
	}
	var approved, reduced int
	err = env.payments.QueryRow(t.Context(), `SELECT
		count(*) FILTER (WHERE event_type='io.civiclevy.payments.refund_approved' AND data->>'amount'=$2),
		count(*) FILTER (WHERE event_type='io.civiclevy.payments.refund_claim_decided' AND data->>'outcome'='reduced')
		FROM payments.outbox WHERE subject=$1 AND data->>'refund_reference'=$1`, ref, reducedRefund).Scan(&approved, &reduced)
	if err != nil || approved != 1 || reduced != 1 {
		t.Fatalf("approved=%d reduced=%d, %v", approved, reduced, err)
	}
}
