package registration

import (
	"net/http"
	"strings"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/outbox"
)

func TestE4kVATClosureRequiresVerifiedCurrentAccountBeforeReservation(t *testing.T) {
	t.Parallel()
	fx := newE4cFixture(t, "000000971", "Rita", "Lake")
	// The original account passed verification. Its replacement has not.
	e5aExec(t, fx.s, `UPDATE party_profile_version SET profile=jsonb_set(profile,'{bank_reference}','"replacement"') WHERE party=$1`, fx.app.Party)
	const ref = "CESS-E4K-1"
	verification := documentaryClosureVerification(ref, "2026-06-18")
	rec := fx.s.request(t, tokenMakerA, http.MethodPost, typeStatusRequestsPath(fx.app.Taxpayer.TIN, fx.vat.Reference),
		proposeStatusBody(t, 1, TypeStatusProposalClose, "type cessation", map[string]any{
			"supporting_reference": ref, "event_date": "2026-06-18", "verification": verification,
		}), "")
	assertStatus(t, rec, http.StatusUnprocessableEntity)
	if !strings.Contains(rec.Body.String(), bankReferencePointer) || !strings.Contains(rec.Body.String(), "verified_payout_account_required") {
		t.Fatalf("missing payout issue: %s", rec.Body)
	}
	parent := proposeWithVerification(t, fx.s, fx.app.Taxpayer.TIN, TaxpayerStatusDeregistered, ref, "2026-06-18", verification)
	assertStatus(t, parent, http.StatusUnprocessableEntity)
	if got := scalarInt(t, fx.s.store, `SELECT count(*) FROM registration_reservation WHERE holder_kind='closure'`); got != 0 {
		t.Fatalf("closure reservations = %d", got)
	}
}

func TestE4kRemovedAccountBlocksDailyCreditWithoutRouting(t *testing.T) {
	t.Parallel()
	fx := newE4cFixture(t, "000000972", "Sam", "Lake")
	req := e4cProposeDeregistration(t, fx, "CESS-E4K-2")
	e5aExec(t, fx.s, `UPDATE party_profile_version SET profile=profile-'bank_reference' WHERE party=$1`, fx.app.Party)
	fx.balances.SeedBalance(TaxTypeBalance{TaxType: "vat", Amount: "50.00", Kind: BalanceKindCredit})
	e4cRunDaily(t, fx, "daily-e4k-2")
	r4cAssertGate(t, e4cClearance(t, fx, req.Reference), SuspensionCheckBalances, SuspensionCheckFailed, "verified_payout_account_required")
	if got := scalarInt(t, fx.s.store, `SELECT count(*) FROM deregistration_refund_request`); got != 0 {
		t.Fatalf("refund requests = %d", got)
	}
	assertE4kRefundCount(t, fx, 0)
}

func TestE4kVerifiedAccountRoutesCreditOnceAcrossTwoChecks(t *testing.T) {
	t.Parallel()
	fx := newE4cFixture(t, "000000973", "Tim", "Lake")
	fx.balances.SeedBalance(TaxTypeBalance{TaxType: "vat", Amount: "50.00", Kind: BalanceKindCredit})
	e4cProposeDeregistration(t, fx, "CESS-E4K-3")
	e4cRunDaily(t, fx, "daily-e4k-3")
	assertE4kRefundCount(t, fx, 1)
}

func assertE4kRefundCount(t *testing.T, fx *e4cFixture, want int64) {
	t.Helper()
	if got := e4cTaskCount(t, fx, DeregistrationTaskDestinationAccounting, DeregistrationTaskActionRefund); got != want {
		t.Fatalf("refund tasks = %d, want %d", got, want)
	}
	if got := scalarInt(t, fx.s.store, `SELECT count(*) FROM domain_events_outbox WHERE event_type=$1`, outbox.RefundClearanceEventType); got != want {
		t.Fatalf("refund events = %d, want %d", got, want)
	}
}

func TestE4kPackControlsProposalButAnyCreditRequiresOwnershipEvidence(t *testing.T) {
	t.Parallel()
	fx := newE4cFixture(t, "000000974", "Ella", "Lake")
	fx.s.pack.Taxes.RefundTypes = []string{}
	e5aExec(t, fx.s, `DELETE FROM verification_check WHERE application=$1 AND provider='bank'`, fx.app.Reference)
	fx.balances.SeedBalance(TaxTypeBalance{TaxType: "vat", Amount: "50.00", Kind: BalanceKindCredit})
	req := e4cProposeDeregistration(t, fx, "CESS-E4K-4")
	r4cAssertGate(t, e4cClearance(t, fx, req.Reference), SuspensionCheckBalances, SuspensionCheckFailed, DeregistrationReasonPayoutAccount)
	assertE4kRefundCount(t, fx, 0)
}
