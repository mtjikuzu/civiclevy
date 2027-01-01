package e2e

import (
	"net/http"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/paymentcontract"
	paymentsmodule "github.com/mtjikuzu/civiclevy/internal/payments"
	simulatedpayments "github.com/mtjikuzu/civiclevy/internal/simulated/payments"
)

const (
	refundCutoverReference    = "REF-REFUND-CUTOVER"
	refundCutoverAmount       = "40000.00"
	refundCutoverCreditMinor  = -4000000
	refundCutoverDueDay       = "2027-01-20"
	refundCutoverStatusFileID = "STATUS-REFUND-CUTOVER"
)

func refundCutoverFacts(t *testing.T, a *app, party *a1sParty) {
	t.Helper()
	a1sApplyHandoff(t, a, party.vat.firstPosting("refund-family-cutover",
		refundCutoverCreditMinor, refundCutoverDueDay))
}

func sendRefundCutoverSimulated(t *testing.T, a *app, account string) {
	t.Helper()
	sendPaymentsMessage(t, a, "refund-cutover-reserve", paymentMessage("refund_reservation_requested", map[string]any{
		"refund_reference":  refundCutoverReference,
		"account_reference": account,
		"amount":            refundCutoverAmount,
	}))
	paymentFamilyDrain(t, a)
	if got := readJSONString(t, a.accountingStore, `SELECT amount_minor::text
		FROM accounting.credit_reservation WHERE reference=$1 AND state='active'`,
		refundCutoverReference); got != "4000000" {
		t.Fatalf("simulated refund reservation amount = %q, want 4000000", got)
	}
}

func assertRefundCutoverSimulatedRefused(t *testing.T, a *app) {
	t.Helper()
	eventType := paymentcontract.TypePrefix + "refund_disbursed"
	before := readJSONCount(t, a.services.PaymentsStore,
		`SELECT count(*) FROM payments.outbox WHERE event_type=$1`, eventType)
	step := "simulated refund_disbursed after switch"
	body := journeyBody(t, step, paymentMessage("refund_disbursed", map[string]any{
		"refund_reference": refundCutoverReference,
		"amount":           refundCutoverAmount,
		"bank_account":     "refunds",
	}))
	resp, err := a.do(t.Context(), http.MethodPost, simulatedpayments.Path,
		testTokenService, body, "refund-cutover-after-switch")
	if err != nil {
		t.Fatalf("%s: %v", step, err)
	}
	problem := journeyProblemResponse(t, step, resp, http.StatusForbidden)
	if len(problem.Errors) != 1 || problem.Errors[0].Reason != paymentFamilySwitched ||
		problem.Errors[0].Pointer != "/family" {
		t.Fatalf("%s problem = %+v", step, problem.Errors)
	}
	after := readJSONCount(t, a.services.PaymentsStore,
		`SELECT count(*) FROM payments.outbox WHERE event_type=$1`, eventType)
	if after != before {
		t.Fatalf("%s appended %d events", step, after-before)
	}
}

func approveRefundCutoverClaim(t *testing.T, a *app) {
	t.Helper()
	base := "/api/v1/refund-claims/" + refundCutoverReference
	recommended := journeyDecodeResponse[paymentsmodule.RefundClaim](t, "recommend adopted refund",
		journeyCall(t, a, "recommend adopted refund", http.MethodPost, base+"/recommendation",
			cast.RefundOfficer.Token, journeyBody(t, "recommend adopted refund", map[string]any{
				"rationale": "The reserved credit and payout destination are verified.",
			})), http.StatusOK)
	if recommended.State != "pending_approval" {
		t.Fatalf("recommended refund = %+v, want pending_approval", recommended)
	}
	approved := journeyDecodeResponse[paymentsmodule.RefundClaim](t, "approve adopted refund",
		journeyCall(t, a, "approve adopted refund", http.MethodPost, base+"/decision",
			cast.RefundApprover.Token, journeyBody(t, "approve adopted refund", map[string]any{
				"decision": "approve", "rationale": "The reservation and destination match the claim.",
			})), http.StatusOK)
	if approved.State != "approved" {
		t.Fatalf("approved refund = %+v, want approved", approved)
	}
	paymentFamilyDrain(t, a)
}

func payRefundCutoverClaim(t *testing.T, a *app) {
	t.Helper()
	journeyDecodeResponse[paymentsmodule.RefundFunding](t, "fund adopted refund",
		journeyCall(t, a, "fund adopted refund", http.MethodPost, paymentsmodule.RefundFundingsPath,
			cast.TreasuryOfficer.Token, journeyBody(t, "fund adopted refund", map[string]any{
				"claims": []string{refundCutoverReference},
			})), http.StatusCreated)
	batch := journeyDecodeResponse[paymentsmodule.PayoutBatch](t, "prepare refund payout",
		journeyCall(t, a, "prepare refund payout", http.MethodPost, paymentsmodule.PayoutBatchesPath,
			cast.TreasuryOfficer.Token, journeyBody(t, "prepare refund payout", map[string]any{
				"claims": []string{refundCutoverReference},
			})), http.StatusCreated)
	released := journeyDecodeResponse[paymentsmodule.PayoutBatch](t, "release refund payout",
		journeyCall(t, a, "release refund payout", http.MethodPost,
			paymentsmodule.PayoutBatchesPath+"/"+batch.Reference+"/signature",
			cast.TreasuryOfficer2.Token, ""), http.StatusOK)
	if released.State != paymentsmodule.PayoutBatchStateReleased {
		t.Fatalf("released payout batch = %+v, want released", released)
	}
	// The adopted reservation can be reduced by set-off before release.
	payable := refundLedger(t, a, refundCutoverReference).Payable
	if payable == nil || len(released.Instructions) != 1 || released.Instructions[0].Amount != payable.Amount {
		t.Fatalf("released instructions = %+v, want ledger payable %+v", released.Instructions, payable)
	}
	status := pain002Status(a.pack, pain002Spec{
		MessageID: refundCutoverStatusFileID, CreatedOn: "2026-12-15T12:05:00Z",
		OriginalMessageID: batch.Reference,
		Lines: []paymentFileLine{{
			Reference: refundCutoverReference, AmountMinor: jp20Minor(t, payable.Amount),
			Status: "ACSC", ValueOn: "2026-12-15",
		}},
	})
	loaded := journeyDecodeResponse[paymentsmodule.PayoutStatusFile](t, "settle refund payout",
		journeyCall(t, a, "settle refund payout", http.MethodPost,
			paymentsmodule.PayoutStatusFilesPath, cast.TreasuryOfficer.Token, string(status)),
		http.StatusCreated)
	if !loaded.Applied || loaded.BatchReference != batch.Reference {
		t.Fatalf("loaded payout status = %+v", loaded)
	}
	paymentFamilyDrain(t, a)
}

func TestRefundFamilyTakeoverAdoptsReservedRefundAndSettlesOnce(t *testing.T) {
	t.Parallel()
	a := startSimulatedPayments(t, "refundfamilycutover", nil)
	party := a1sRegisterIndividual(t, a)
	a.dispatchPass(t)
	refundCutoverFacts(t, a, party)
	verifyClosurePayout(t, a, party.taxpayerRef)
	sendRefundCutoverSimulated(t, a, party.vat.accountRef())

	family := journeyDecodeResponse[paymentsmodule.SenderFamily](t, "refund family takeover",
		journeyCall(t, a, "refund family takeover", http.MethodPost,
			paymentsmodule.SenderFamiliesPath+"/refund/takeover",
			cast.PaymentsOfficer.Token, ""), http.StatusOK)
	if family.Family != "refund" || family.State != paymentsmodule.SenderFamilyStateReal {
		t.Fatalf("refund family takeover = %+v, want real", family)
	}
	adoption := journeyDecodeResponse[paymentsmodule.SenderFamilyAdoption](t, "refund adoption",
		journeyCall(t, a, "refund adoption", http.MethodPost,
			paymentsmodule.SenderFamiliesPath+"/refund/adoptions", cast.PaymentsOfficer.Token,
			`{"reference":"`+refundCutoverReference+`"}`), http.StatusCreated)
	if adoption.Family != "refund" || adoption.Reference != refundCutoverReference {
		t.Fatalf("refund adoption = %+v", adoption)
	}
	assertRefundCutoverSimulatedRefused(t, a)
	claim := journeyDecodeResponse[paymentsmodule.RefundClaim](t, "read adopted refund",
		journeyCall(t, a, "read adopted refund", http.MethodGet,
			"/api/v1/refund-claims/"+refundCutoverReference, cast.RefundOfficer.Token, ""),
		http.StatusOK)
	if claim.Reference != refundCutoverReference || claim.State != "reserved" ||
		claim.Amount != refundCutoverAmount {
		t.Fatalf("adopted refund claim = %+v, want reserved %s", claim, refundCutoverAmount)
	}
	approveRefundCutoverClaim(t, a)
	payRefundCutoverClaim(t, a)
	claim = journeyDecodeResponse[paymentsmodule.RefundClaim](t, "read paid refund",
		journeyCall(t, a, "read paid refund", http.MethodGet,
			"/api/v1/refund-claims/"+refundCutoverReference, cast.RefundOfficer.Token, ""),
		http.StatusOK)
	if claim.State != "paid" {
		t.Fatalf("refund claim after payment = %+v, want paid", claim)
	}
	settlement := `WHERE kind='refund' AND business_reference=$1`
	reference := "refund_disbursed:" + refundCutoverReference
	if got := readJSONCount(t, a.accountingStore,
		`SELECT count(*) FROM accounting.ledger_entry `+settlement, reference); got != 1 {
		t.Fatalf("ledger settlements for %s = %d, want 1", refundCutoverReference, got)
	}
	paymentFamilyDrain(t, a)
	if got := readJSONCount(t, a.accountingStore,
		`SELECT count(*) FROM accounting.ledger_entry `+settlement, reference); got != 1 {
		t.Fatalf("ledger settlements after redelivery = %d, want 1", got)
	}
}
