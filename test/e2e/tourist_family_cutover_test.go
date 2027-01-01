package e2e

import (
	"net/http"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/paymentcontract"
	paymentsmodule "github.com/mtjikuzu/civiclevy/internal/payments"
	simulatedpayments "github.com/mtjikuzu/civiclevy/internal/simulated/payments"
	"github.com/mtjikuzu/civiclevy/internal/wiring"
)

const (
	touristCutoverFamily          = "tourist_refund"
	touristCutoverPaidMessage     = "tourist_refund_paid"
	touristCutoverPaidType        = paymentcontract.TypePrefix + touristCutoverPaidMessage
	touristCutoverClaimAmount     = "240.00"
	touristCutoverSimulatedAmount = "1.00"
	touristCutoverPayingAccount   = "refunds"
	touristCutoverDocument        = "TRAVEL-1234"
	touristCutoverDeparture       = "2026-12-20"
	touristCutoverInvoiceDay      = "2026-12-10"
	touristCutoverInvoiceNumber   = "TC-INV-1"
	touristCutoverResidency       = "non_resident"
	touristCutoverEvidence        = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
)

func touristCutoverIssueClaim(t *testing.T, a *app, seller string) paymentsmodule.TouristClaim {
	t.Helper()
	step := "issue tourist claim"
	body := journeyBody(t, step, map[string]any{
		"traveller_document": touristCutoverDocument,
		"planned_departure":  touristCutoverDeparture,
		"payout_mode":        countrypack.TouristRefundPayoutCard,
		"invoices": []any{map[string]any{
			"seller_registration": seller,
			"invoice_number":      touristCutoverInvoiceNumber,
			"invoice_day":         touristCutoverInvoiceDay,
			"spend":               touristCutoverClaimAmount,
			"vat":                 touristCutoverClaimAmount,
		}},
	})
	resp := journeyCall(t, a, step, http.MethodPost, paymentsmodule.TouristClaimsPath,
		cast.RefundOperator.Token, body)
	return journeyDecodeResponse[paymentsmodule.TouristClaim](t, step, resp, http.StatusCreated)
}

func touristCutoverValidateExit(t *testing.T, a *app, claim paymentsmodule.TouristClaim) {
	t.Helper()
	step := "validate tourist exit"
	body := journeyBody(t, step, map[string]any{
		"verification_code": claim.VerificationCode,
		"residency_rule":    touristCutoverResidency,
	})
	path := paymentsmodule.TouristClaimsPath + "/" + claim.Reference + "/exit-checks"
	resp := journeyCall(t, a, step, http.MethodPost, path, cast.CustomsOfficer.Token, body)
	validated := journeyDecodeResponse[paymentsmodule.TouristClaim](t, step, resp, http.StatusOK)
	if validated.State != paymentsmodule.TouristClaimStateExitValidated {
		t.Fatalf("claim after exit check = %+v, want exit_validated", validated)
	}
}

func touristCutoverTakeover(t *testing.T, a *app, family string) {
	t.Helper()
	step := "take over " + family
	path := paymentsmodule.SenderFamiliesPath + "/" + family + "/takeover"
	resp := journeyCall(t, a, step, http.MethodPost, path, cast.PaymentsOfficer.Token, "")
	familyView := journeyDecodeResponse[paymentsmodule.SenderFamily](t, step, resp, http.StatusOK)
	if familyView.Family != family || familyView.State != paymentsmodule.SenderFamilyStateReal ||
		familyView.Revision != 2 || familyView.SwitchedAt == nil {
		t.Fatalf("%s = %+v, want real at revision 2 with switched_at", step, familyView)
	}
}

func touristCutoverAssertSimulatedRefused(t *testing.T, a *app) {
	t.Helper()
	before := readJSONCount(t, a.services.PaymentsStore,
		`SELECT count(*) FROM payments.outbox WHERE event_type = $1`, touristCutoverPaidType)
	step := "simulated tourist refund after switch"
	body := journeyBody(t, step, paymentMessage(touristCutoverPaidMessage, map[string]any{
		"claim_reference": "CLM-AFTER-SWITCH",
		"amount":          touristCutoverSimulatedAmount,
		"bank_account":    touristCutoverPayingAccount,
	}))
	resp, err := a.do(t.Context(), http.MethodPost, simulatedpayments.Path,
		testTokenService, body, "tourist-cutover-after-switch")
	if err != nil {
		t.Fatalf("%s: %v", step, err)
	}
	problem := journeyProblemResponse(t, step, resp, http.StatusForbidden)
	if len(problem.Errors) != 1 || problem.Errors[0].Reason != paymentFamilySwitched ||
		problem.Errors[0].Pointer != "/family" {
		t.Fatalf("%s problem = %+v", step, problem.Errors)
	}
	after := readJSONCount(t, a.services.PaymentsStore,
		`SELECT count(*) FROM payments.outbox WHERE event_type = $1`, touristCutoverPaidType)
	if after != before {
		t.Fatalf("%s appended %d events", step, after-before)
	}
}

func touristCutoverAssertPaidClaimConflict(t *testing.T, a *app, claim paymentsmodule.TouristClaim) {
	t.Helper()
	step := "real tourist payout after simulated"
	body := journeyBody(t, step, map[string]any{"evidence_sha256": touristCutoverEvidence})
	path := paymentsmodule.TouristClaimsPath + "/" + claim.Reference + "/payout"
	resp := journeyCall(t, a, step, http.MethodPost, path, cast.PaymentsOfficer.Token, body)
	paid := journeyDecodeResponse[paymentsmodule.TouristClaim](t, step, resp, http.StatusOK)
	if paid.State != paymentsmodule.TouristClaimStatePaid {
		t.Fatalf("claim after real payout = %+v, want paid", paid)
	}
	paymentFamilyDrain(t, a)
	entries := readJSONCount(t, a.accountingStore, `SELECT count(*) FROM ledger_entry
		WHERE source = $1 AND kind = 'tourist_refund' AND business_reference = $2`,
		paymentcontract.Source, claim.Reference)
	if entries != 1 {
		t.Fatalf("ledger tourist entries for %s = %d, want 1", claim.Reference, entries)
	}
	refusals := readJSONCount(t, a.accountingStore, `SELECT count(*) FROM instruction_refusal
		WHERE source = $1 AND message = $2 AND reference = $3
		  AND reason = 'instruction_reference_conflict'`,
		paymentcontract.Source, touristCutoverPaidMessage, claim.Reference)
	if refusals != 1 {
		t.Fatalf("ledger tourist refusals for %s = %d, want 1", claim.Reference, refusals)
	}
	amounts := readJSONCount(t, a.services.PaymentsStore, `SELECT count(DISTINCT data->>'amount')
		FROM payments.outbox WHERE event_type = $1 AND subject = $2`,
		touristCutoverPaidType, claim.Reference)
	if amounts != 2 {
		t.Fatalf("tourist payouts for %s used %d amounts, want 2", claim.Reference, amounts)
	}
}

func TestTouristFamilyTakeoverRefusesSimulatedAndChangedClaimPayout(t *testing.T) {
	t.Parallel()
	a := startSimulatedPayments(t, "touristfamilycutover", nil)
	seller := a1sRegisterIndividual(t, a)
	a.dispatchPass(t)
	sellerFIN := readJSONString(t, a.store,
		`SELECT fin FROM type_registration WHERE reference = $1`, seller.vat.reference)
	claim := touristCutoverIssueClaim(t, a, sellerFIN)
	touristCutoverValidateExit(t, a, claim)
	sendPaymentsMessage(t, a, "tourist-cutover-simulated-paid",
		paymentMessage(touristCutoverPaidMessage, map[string]any{
			"claim_reference": claim.Reference,
			"amount":          touristCutoverSimulatedAmount,
			"bank_account":    touristCutoverPayingAccount,
		}))
	paymentFamilyDrain(t, a)
	if entries := readJSONCount(t, a.accountingStore, `SELECT count(*) FROM ledger_entry
		WHERE source = $1 AND kind = 'tourist_refund' AND business_reference = $2`,
		paymentcontract.Source, claim.Reference); entries != 1 {
		t.Fatalf("simulated tourist entries = %d, want 1", entries)
	}
	touristCutoverTakeover(t, a, touristCutoverFamily)
	touristCutoverAssertSimulatedRefused(t, a)
	touristCutoverAssertPaidClaimConflict(t, a, claim)
}

func TestAllSenderFamiliesTakenOverLeaveNoWorkInFlight(t *testing.T) {
	t.Parallel()
	a := startPaymentsApp(t, "allfamilycutover", nil)
	paymentFamilyBackfill(t, a)
	wantFamilies := paymentcontract.SenderFamilies()
	for _, family := range wantFamilies {
		touristCutoverTakeover(t, a, family)
	}
	resp := journeyCall(t, a, "list sender families", http.MethodGet,
		paymentsmodule.SenderFamiliesPath, cast.PaymentsOfficer.Token, "")
	listed := journeyDecodeResponse[[]paymentsmodule.SenderFamily](t, "list sender families",
		resp, http.StatusOK)
	if len(listed) != len(wantFamilies) {
		t.Fatalf("sender families = %+v, want %d", listed, len(wantFamilies))
	}
	for index, family := range listed {
		if family.Family != wantFamilies[index] ||
			family.State != paymentsmodule.SenderFamilyStateReal {
			t.Fatalf("sender family %d = %+v, want real %s", index, family, wantFamilies[index])
		}
	}
	work, err := wiring.NewLedgerFacts(a.accountingStore, a.pack).
		WorkInFlight(t.Context(), paymentcontract.Source)
	if err != nil || len(work) != 0 {
		t.Fatalf("work in flight after all families real = %+v, %v", work, err)
	}
}
