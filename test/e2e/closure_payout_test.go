package e2e

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/payments"
	"github.com/mtjikuzu/civiclevy/internal/registration"
)

func verifyClosurePayout(t *testing.T, a *app, taxpayer string) {
	t.Helper()
	recordClosurePayoutBy(t, a, taxpayer, "PAYOUT000001", payments.PayoutAccountStateVerified, testTokenApplicant1)
}

func recordClosurePayout(t *testing.T, a *app, taxpayer, identifier, want string) {
	t.Helper()
	recordClosurePayoutBy(t, a, taxpayer, identifier, want, testTokenApplicant1)
}

func recordClosurePayoutBy(t *testing.T, a *app, taxpayer, identifier, want, owner string) string {
	t.Helper()
	holder := readJSONString(t, a.store, `SELECT p.display_name FROM party p JOIN taxpayer t ON t.party=p.reference WHERE t.reference=$1`, taxpayer)
	create := payments.CreatePayoutAccountRequest{
		TaxpayerReference: taxpayer, AccountIdentifier: identifier, HolderName: holder, StepUpProof: registration.DefaultOneTimeCode,
	}
	response := j30Post(t, a, owner, payments.PayoutAccountsPath, create)
	account := journeyDecodeResponse[payments.PayoutAccount](t, "create payout account", response, http.StatusCreated)
	path := payments.PayoutAccountsPath + "/" + account.Reference + "/verification"
	letter := payments.PayoutAccountVerificationRequest{Method: "bank_letter", EvidenceSHA256: strings.Repeat("a", 64)}
	journeyStatus(t, "record letter", j30Post(t, a, "payments-maker", path, letter), http.StatusOK)
	letter.Decision = payments.PayoutAccountStateVerified
	confirmed := j30Post(t, a, "payments-checker", path, letter)
	account = journeyDecodeResponse[payments.PayoutAccount](t, "confirm letter", confirmed, http.StatusOK)
	requireJourneyEqual(t, "payout state", account.State, want)
	return account.Reference
}

func TestClosureCreditRechecksPayoutDuringReplacement(t *testing.T) {
	t.Parallel()
	a := a1sStartApp(t, "closure-payout", testInstant)
	party := a1sRegisterIndividual(t, a)
	a.syncFiling(t)
	a1sApplyHandoff(t, a, party.vat.firstPosting(a1sKindCredit, -10000, ""))
	verifyClosurePayout(t, a, party.taxpayerRef)
	ref, clearance := a1tProposeDeregistration(t, a, party.tin, "CESS-PAYOUT")
	gate := a1tBalanceGate(t, clearance)
	requireJourneyEqual(t, "verified payout", gate.Reason, registration.DeregistrationReasonCreditRefundPending)
	requireJourneyEqual[any](t, "refund route", gate.Detail[a1sRoute], a1sRefundRoute)

	recordClosurePayout(t, a, party.taxpayerRef, "PAYOUT000002", payments.PayoutAccountStateCoolingOff)
	j30DailyRun(t, a, testInstant.Format(time.DateOnly))
	clearance, err := a.services.Registration.GetDeregistrationClearance(t.Context(), ref)
	if err != nil {
		t.Fatal(err)
	}
	gate = a1tBalanceGate(t, clearance)
	requireJourneyEqual(t, "cooling replacement", gate.Reason, registration.DeregistrationReasonPayoutAccount)
	requireJourneyEqual(t, "blocked refund", gate.Outcome, registration.SuspensionCheckFailed)
	if _, routed := gate.Detail[a1sRoute]; routed {
		t.Fatalf("refund routed during cooling: %+v", gate)
	}
	a.finishDelivery(t)
}
