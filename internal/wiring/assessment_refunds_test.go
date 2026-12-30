package wiring

import (
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/accounting/acctest"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/payments"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

const assessmentPayoutID = "PAYOUT000001"

func assessmentCredit(t *testing.T, minor int64, due string, held bool) (*Services, *store.Store) {
	t.Helper()
	services, registry, ledger, pack := paymentNoticeServices(t)
	policy := pack.Payments.Refunds.TaxTypes["vat"]
	policy.IntakeMode = payments.RefundIntakeAssessment
	pack.Payments.Refunds.TaxTypes["vat"] = policy
	fixture := acctest.New(t)
	fixture.Clock = clock.NewFixedClock(services.Clock.Now())
	fixture.Pack = pack
	movements, err := accountingMovements(ledger, fixture.Clock, pack)
	if err != nil {
		t.Fatal(err)
	}
	credit := fixture.Handoff("RETURN-CREDIT", -minor)
	credit["refund_verify_hold"] = held
	setDueDates(credit, due)
	postPaymentsLedgerHandoff(t, ledger, fixture, movements, credit)
	return services, registry
}

func runAssessmentRefunds(t *testing.T, job payments.AssessmentRefunds) {
	t.Helper()
	if err := job.RunDaily(t.Context(), "daily"); err != nil {
		t.Fatal(err)
	}
}

func assertAssessmentClaim(t *testing.T, db *store.Store, state string, amount int64, reservations, holds int) {
	t.Helper()
	var total, matching, requests, waiting int
	err := db.QueryRow(t.Context(), `SELECT count(*),
		count(*) FILTER (WHERE c.intake='assessment' AND c.state=$1 AND c.amount_minor=$2
			AND c.requested_by=$3 AND h.actor=$3 AND h.next_state=c.state),
		(SELECT count(*) FROM payments.refund_reservation),
		(SELECT count(*) FROM payments.refund_verification v
			JOIN core.history_record vh ON vh.target=v.reference AND vh.actor=$3 AND vh.metadata ? 'job_run'
			JOIN payments.refund_clock_pause p ON p.id=v.pause_id AND p.closed_at IS NULL
			WHERE v.state='open')
		FROM payments.refund_claim c LEFT JOIN core.history_record h
			ON h.target=c.reference AND h.action='refund_claim_opened' AND h.metadata ? 'job_run'`, state, amount, payments.Source).Scan(&total, &matching, &requests, &waiting)
	if err != nil || total != 1 || matching != 1 || requests != reservations || waiting != holds {
		t.Fatalf("claims=%d matching=%d requests=%d waiting=%d err=%v", total, matching, requests, waiting, err)
	}
}

func TestAssessmentRefundOpensOnceOnDueDay(t *testing.T) {
	t.Parallel()
	services, _ := assessmentCredit(t, 250_00, "2026-12-16", false)
	job := services.AssessmentRefunds
	verifyNoticeAccount(t, noticePayoutService(services, job.Pack), assessmentPayoutID)
	runAssessmentRefunds(t, job)
	var count int
	if err := job.Store.QueryRow(t.Context(), "SELECT count(*) FROM payments.refund_claim").Scan(&count); err != nil || count != 0 {
		t.Fatalf("before due day claims=%d err=%v", count, err)
	}
	job.Clock = clock.NewFixedClock(job.Clock.Now().AddDate(0, 0, 1))
	for range 2 {
		runAssessmentRefunds(t, job)
		assertAssessmentClaim(t, job.Store, "submitted", 250_00, 1, 0)
	}
	assertPaymentsJobRuns(t, job.Store, job.Name(), 3)
}

func TestAssessmentRefundCarriesSmallCreditOnceWithoutReserving(t *testing.T) {
	t.Parallel()
	services, _ := assessmentCredit(t, 4_00, "2026-12-15", false)
	job := services.AssessmentRefunds
	verifyNoticeAccount(t, noticePayoutService(services, job.Pack), assessmentPayoutID)
	for range 2 {
		runAssessmentRefunds(t, job)
	}
	assertAssessmentClaim(t, job.Store, "carried_forward", 4_00, 0, 0)
	page, err := job.Ledger.ReservableAccounts(t.Context(), "", 50)
	if err != nil || len(page.Accounts) != 1 || page.Accounts[0].Credit.Reservable != "4.00" {
		t.Fatalf("remaining credit = %+v, %v", page, err)
	}
}

func TestAssessmentRefundRequestsDestinationOnceAndWaitsOnHold(t *testing.T) {
	t.Parallel()
	services, registry := assessmentCredit(t, 250_00, "2026-12-15", true)
	job := services.AssessmentRefunds
	for range 2 {
		runAssessmentRefunds(t, job)
		assertNoticeDispatch(t, services.Dispatcher)
	}
	assertOwnerNotice(t, registry, "payout_account_required", "payout account")
	verifyNoticeAccount(t, noticePayoutService(services, job.Pack), assessmentPayoutID)
	job.Clock = clock.NewFixedClock(job.Clock.Now().Add(24 * time.Hour))
	runAssessmentRefunds(t, job)
	assertAssessmentClaim(t, job.Store, "verifying", 250_00, 0, 1)
}
