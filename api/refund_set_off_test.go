package api

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/accounting"
	"github.com/mtjikuzu/civiclevy/internal/payments"
)

const setOffAmount = "20000.00"

func approveWithOtherDebt(t *testing.T, debt int64, disputed bool) refundClaimListResponse {
	t.Helper()
	env, payout := newRefundEnv(t)
	postRefundAssessment(t, env, "CREDIT", -20000_00-debt, refundDay, false)
	postRefundAssessment(t, env, "DEBT", debt, refundDay, false)
	body := requestRefund(t, env, payout, setOffAmount, http.StatusCreated)
	var claim payments.RefundClaim
	if err := json.Unmarshal([]byte(body), &claim); err != nil {
		t.Fatal(err)
	}
	dispatchRefund(t, env)
	base := "/api/v1/refund-claims/" + claim.Reference
	payoutHistoryRequest(t, env, "refund-officer", base+"/verification-outcome",
		`{"recommendation":"approve","evidence_sha256":"0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"}`, http.StatusOK)
	decision := payoutHistoryRequest(t, env, "refund-approver", base+"/decision",
		`{"decision":"approve","rationale":"Reservation checked."}`, http.StatusOK)
	assertRefundClaimView(t, decision, "approved", "", 0)
	if disputed {
		holdRefundDebt(t, env)
	}
	dispatchRefund(t, env)
	list := payoutHistoryRequest(t, env, "owner", "/api/v1/taxpayers/taxpayer-payout/refund-claims", "", http.StatusOK)
	var items []refundClaimListResponse
	if err := json.Unmarshal([]byte(list), &items); err != nil || len(items) != 1 {
		t.Fatalf("claim list = %s, %v", list, err)
	}
	return items[0]
}

func holdRefundDebt(t *testing.T, env *testEnv) {
	t.Helper()
	var account string
	if err := env.ledger.QueryRow(t.Context(), `SELECT account_reference FROM taxpayer_account WHERE tax_type='paye'`).Scan(&account); err != nil {
		t.Fatal(err)
	}
	holds := accounting.Holds{Store: env.ledger, Pack: env.pack, Clock: env.clock}
	_, err := holds.Place(t.Context(), accounting.HoldPlacement{
		Source: "urn:civiclevy:audit", Reference: "DISPUTE-1", Kind: "dispute",
		Account: account, Liability: ledgerPayeLiability(t, env), EffectiveFrom: env.clock.Now(),
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestRefundReadySetsOffAnotherTaxAndQueuesResidual(t *testing.T) {
	t.Parallel()
	item := approveWithOtherDebt(t, 7500_00, false)
	if item.State != "awaiting_funding" || item.Amount != setOffAmount || item.Residual != "12500.00" ||
		len(item.SetOffs) != 1 || item.SetOffs[0].TaxType != "paye" || item.SetOffs[0].Amount != "7500.00" ||
		item.Payout == nil || item.Payout.Amount != item.Residual {
		t.Fatalf("partial set-off = %+v", item)
	}
}

func TestRefundReadyFullySettledHasNoPayout(t *testing.T) {
	t.Parallel()
	item := approveWithOtherDebt(t, 20000_00, false)
	if item.State != "settled_by_set_off" || item.Residual != "0.00" || len(item.SetOffs) != 1 ||
		item.SetOffs[0].Amount != setOffAmount || item.Payout != nil {
		t.Fatalf("full set-off = %+v", item)
	}
}

func TestRefundReadyOmitsDebtUnderDispute(t *testing.T) {
	t.Parallel()
	item := approveWithOtherDebt(t, 7500_00, true)
	if item.State != "awaiting_funding" || item.Residual != setOffAmount || len(item.SetOffs) != 0 {
		t.Fatalf("disputed debt = %+v", item)
	}
}
