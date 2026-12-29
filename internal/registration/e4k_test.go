package registration

import (
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/outbox"
)

func TestE4kVATClosureRequiresVerifiedCurrentAccountBeforeReservation(t *testing.T) {
	t.Parallel()
	fx := newE4cFixture(t, "000000971", "Rita", "Lake")
	// A verified profile token alone cannot authorize a refund.
	fx.s.svc.payoutAccounts = testPayoutAccount(false)
	const ref = "CESS-E4K-1"
	verification := documentaryClosureVerification(ref, "2026-06-18")
	rec := fx.s.request(t, tokenMakerA, http.MethodPost, typeStatusRequestsPath(fx.app.Taxpayer.TIN, fx.vat.Reference),
		proposeStatusBody(t, 1, TypeStatusProposalClose, "type cessation", map[string]any{
			"supporting_reference": ref, "event_date": "2026-06-18", "verification": verification,
		}), "")
	assertStatus(t, rec, http.StatusUnprocessableEntity)
	if !strings.Contains(rec.Body.String(), bankReferencePointer) || !strings.Contains(rec.Body.String(), DeregistrationReasonPayoutAccount) {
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
	fx.s.svc.payoutAccounts = testPayoutAccount(false)
	seedBalance(t, fx.s, fx.vat.Reference, creditBalance("50.00"))
	e4cRunDaily(t, fx, "daily-e4k-2")
	r4cAssertGate(t, e4cClearance(t, fx, req.Reference), SuspensionCheckBalances, SuspensionCheckFailed, DeregistrationReasonPayoutAccount)
	if got := scalarInt(t, fx.s.store, `SELECT count(*) FROM deregistration_refund_request`); got != 0 {
		t.Fatalf("refund requests = %d", got)
	}
	assertE4kRefundCount(t, fx, 0)
}

func TestE4kVerifiedAccountRoutesCreditOnceAcrossTwoChecks(t *testing.T) {
	t.Parallel()
	fx := newE4cFixture(t, "000000973", "Tim", "Lake")
	e5aExec(t, fx.s, `UPDATE party_profile_version SET profile=profile-'bank_reference' WHERE party=$1`, fx.app.Party)
	seedBalance(t, fx.s, fx.vat.Reference, creditBalance("50.00"))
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
	fx.s.svc.payoutAccounts = testPayoutAccount(false)
	seedBalance(t, fx.s, fx.vat.Reference, creditBalance("50.00"))
	req := e4cProposeDeregistration(t, fx, "CESS-E4K-4")
	r4cAssertGate(t, e4cClearance(t, fx, req.Reference), SuspensionCheckBalances, SuspensionCheckFailed, DeregistrationReasonPayoutAccount)
	assertE4kRefundCount(t, fx, 0)
}

func TestSuspensionChecksPayoutOnlyForRefunds(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		route   string
		port    PayoutAccountPort
		allowed bool
		err     error
	}{
		{SuspensionRouteCollection, nil, true, nil},
		{"", nil, true, nil},
		{SuspensionRouteRefund, nil, false, domain.ErrUnavailable},
		{SuspensionRouteRefund, testPayoutAccount(false), false, nil},
		{SuspensionRouteRefund, testPayoutAccount(true), true, nil},
	} {
		svc := Service{payoutAccounts: tc.port}
		decision := BalanceRouteDecision{Route: tc.route}
		got, err := svc.canRouteSuspensionBalance(t.Context(), decision, "taxpayer")
		if got != tc.allowed || !errors.Is(err, tc.err) {
			t.Errorf("route %q with port %v = %t, %v, want %t, %v", tc.route, tc.port, got, err, tc.allowed, tc.err)
		}
	}
}
