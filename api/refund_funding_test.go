package api

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/auth"
	paymentsmodule "github.com/mtjikuzu/civiclevy/internal/payments"
)

const (
	fundingAPITreasuryRole  = "treasury_officer"
	fundingAPITreasuryToken = "treasury-officer"
	fundingAPIClaimA        = "RFC-A"
	fundingAPIClaimB        = "RFC-B"
	fundingAPIClaimC        = "RFC-C"
	fundingAPITaxpayerA     = "taxpayer-funding-a"
	fundingAPITaxpayerB     = "taxpayer-funding-b"
	fundingAPITaxpayerC     = "taxpayer-funding-c"
	fundingAPIPath          = "/api/v1/refund-fundings"
)

func newRefundFundingEnv(t *testing.T) (*testEnv, string) {
	t.Helper()
	env := newTestEnv(t, map[string]auth.Principal{
		"owner":                 {ID: "principal-owner", Roles: []auth.Role{auth.RoleApplicant}},
		"maker":                 {ID: "principal-maker", Roles: []auth.Role{"payments_officer"}},
		"checker":               {ID: "principal-checker", Roles: []auth.Role{"payments_officer"}},
		"refund-officer":        {ID: "principal-refund-officer", Roles: []auth.Role{paymentsmodule.RoleRefundOfficer}},
		"refund-approver":       {ID: "principal-refund-approver", Roles: []auth.Role{paymentsmodule.RoleRefundApprover}},
		fundingAPITreasuryToken: {ID: "principal-treasury-officer", Roles: []auth.Role{fundingAPITreasuryRole}},
		"treasury-second":       {ID: "principal-treasury-second", Roles: []auth.Role{fundingAPITreasuryRole}},
	})
	seedPaymentTaxpayer(t, env)
	payout := createPayoutForHistory(t, env, "PAYOUT000001")
	if checkPayoutLetterHistory(t, env, payout) != "verified" {
		t.Fatal("funding payout account did not verify")
	}
	return env, payout
}

func seedAPIAwaitingFundingClaim(t *testing.T, env *testEnv, ref, taxpayer, payout string, minor int64) {
	t.Helper()
	_, err := env.payments.Exec(t.Context(), `INSERT INTO payments.refund_claim
		(reference,taxpayer,account_reference,tax_type,payout_account_reference,amount_minor,currency,
		 fractional_digits,intake,state,refund_reference,requested_by,created_at,pack_version,
		 net_residual_minor,voucher_number)
		VALUES ($1,$2,'ACC-API','vat',$3,$4,$5,$6,'claim','awaiting_funding',$1,'principal-owner',$7,$8,$4,$9)`,
		ref, taxpayer, payout, minor, env.pack.Currency, env.pack.FractionalDigits,
		env.clock.Now().UTC(), env.pack.Edition, "VOUCHER-"+ref)
	if err != nil {
		t.Fatalf("seed awaiting funding claim %s: %v", ref, err)
	}
}

func TestRefundFundingAPIQueuesFundedClaimsAndLists(t *testing.T) {
	t.Parallel()
	env, payout := newRefundFundingEnv(t)
	seedAPIAwaitingFundingClaim(t, env, fundingAPIClaimA, fundingAPITaxpayerA, payout, 10000)
	seedAPIAwaitingFundingClaim(t, env, fundingAPIClaimB, fundingAPITaxpayerB, payout, 25000)
	seedAPIAwaitingFundingClaim(t, env, fundingAPIClaimC, fundingAPITaxpayerC, payout, 40000)
	body := `{"claims":["` + fundingAPIClaimA + `","` + fundingAPIClaimB + `"],"total":"350.00"}`
	created := payoutHistoryRequest(t, env, fundingAPITreasuryToken, fundingAPIPath, body, http.StatusCreated)
	var funding paymentsmodule.RefundFunding
	if err := json.Unmarshal([]byte(created), &funding); err != nil || funding.Reference == "" ||
		funding.Total != "350.00" || len(funding.Claims) != 2 ||
		funding.RecordedBy != "principal-treasury-officer" {
		t.Fatalf("funding = %s, %v", created, err)
	}
	assertAPIFundingList(t, env, funding)
	assertAPIFundingClaimStates(t, env)
	again := payoutHistoryRequest(t, env, fundingAPITreasuryToken, fundingAPIPath,
		`{"claims":["`+fundingAPIClaimA+`"]}`, http.StatusUnprocessableEntity)
	if !strings.Contains(again, "claim_not_queued") || !strings.Contains(again, "/claims/0") {
		t.Fatalf("queued claim funding = %s", again)
	}
	payoutHistoryRequest(t, env, "refund-officer", fundingAPIPath, "", http.StatusForbidden)
}

func assertAPIFundingList(t *testing.T, env *testEnv, want paymentsmodule.RefundFunding) {
	t.Helper()
	listed := payoutHistoryRequest(t, env, fundingAPITreasuryToken, fundingAPIPath, "", http.StatusOK)
	var list []paymentsmodule.RefundFunding
	if err := json.Unmarshal([]byte(listed), &list); err != nil || len(list) != 1 ||
		list[0].Reference != want.Reference || list[0].Total != want.Total ||
		len(list[0].Claims) != len(want.Claims) {
		t.Fatalf("funding list = %s, %v", listed, err)
	}
}

func assertAPIFundingClaimStates(t *testing.T, env *testEnv) {
	t.Helper()
	for ref, want := range map[string]string{
		fundingAPIClaimA: paymentsmodule.RefundClaimStateQueued,
		fundingAPIClaimB: paymentsmodule.RefundClaimStateQueued,
		fundingAPIClaimC: paymentsmodule.RefundClaimStateAwaitingFunding,
	} {
		var state string
		err := env.payments.QueryRow(t.Context(), `SELECT state FROM payments.refund_claim WHERE reference=$1`, ref).
			Scan(&state)
		if err != nil || state != want {
			t.Fatalf("claim %s state = %q, want %q, err %v", ref, state, want, err)
		}
	}
}

func TestRefundFundingAPIRejectsApproverAsFunder(t *testing.T) {
	t.Parallel()
	env, payout := newRefundFundingEnv(t)
	seedAPIAwaitingFundingClaim(t, env, fundingAPIClaimA, fundingAPITaxpayerA, payout, 10000)
	seedFundingApprovalDecision(t, env, fundingAPIClaimA)
	rejected := payoutHistoryRequest(t, env, fundingAPITreasuryToken, fundingAPIPath,
		`{"claims":["`+fundingAPIClaimA+`"]}`, http.StatusForbidden)
	if !strings.Contains(rejected, "approver_is_funder") {
		t.Fatalf("approver refusal = %s", rejected)
	}
	var state string
	err := env.payments.QueryRow(t.Context(), `SELECT state FROM payments.refund_claim WHERE reference=$1`,
		fundingAPIClaimA).Scan(&state)
	if err != nil || state != paymentsmodule.RefundClaimStateAwaitingFunding {
		t.Fatalf("claim after refusal = %q, %v", state, err)
	}
	var fundings int
	if err := env.payments.QueryRow(t.Context(), `SELECT count(*) FROM payments.refund_funding`).
		Scan(&fundings); err != nil || fundings != 0 {
		t.Fatalf("fundings after refusal = %d, %v", fundings, err)
	}
}

func seedFundingApprovalDecision(t *testing.T, env *testEnv, claim string) {
	t.Helper()
	var approvalID int64
	err := env.payments.QueryRow(t.Context(), `INSERT INTO payments.approval
		(target_kind,target_reference,maker,state,pinned_schedule)
		VALUES ('refund',$1,'principal-someone','open','{}'::jsonb)
		RETURNING id`, claim).Scan(&approvalID)
	if err != nil {
		t.Fatalf("seed approval: %v", err)
	}
	_, err = env.payments.Exec(t.Context(), `INSERT INTO payments.refund_claim_decision
		(claim_reference,approval_id,actor,role,decision,rationale,decided_at)
		VALUES ($1,$2,'principal-treasury-officer','refund_approver','approve','Checked.',now())`,
		claim, approvalID)
	if err != nil {
		t.Fatalf("seed decision: %v", err)
	}
}

func observeRefundFundingHistory(t *testing.T) bool {
	t.Helper()
	env, payout := newRefundFundingEnv(t)
	seedAPIAwaitingFundingClaim(t, env, fundingAPIClaimA, fundingAPITaxpayerA, payout, 10000)
	payoutHistoryRequest(t, env, fundingAPITreasuryToken, fundingAPIPath,
		`{"claims":["`+fundingAPIClaimA+`"]}`, http.StatusCreated)
	var rows, queued int
	err := env.db.QueryRow(t.Context(), `SELECT
		(SELECT count(*) FROM history_record WHERE target_kind='refund_funding' AND action='refund_funding_recorded'),
		(SELECT count(*) FROM history_record WHERE target_kind='refund_claim' AND action='refund_claim_queued')`).
		Scan(&rows, &queued)
	if err != nil {
		t.Fatal(err)
	}
	return rows == 1 && queued == 1
}
