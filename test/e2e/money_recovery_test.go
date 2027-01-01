package e2e

import (
	"bytes"
	"net/http"
	"net/url"
	"os"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/delivery"
	"github.com/mtjikuzu/civiclevy/internal/filing"
	paymentsmodule "github.com/mtjikuzu/civiclevy/internal/payments"
	"github.com/mtjikuzu/civiclevy/internal/wiring"
)

func TestPaidRefundFollowsCurrentOffice(t *testing.T) {
	t.Parallel()
	a := epStartApp(t, "paid-transfer")
	p, claim := approvedFiledRefund(t, a)
	paySingleClaim(t, a, p.owner, claim.Reference, mpCredit, epDueDay)
	transfer := a1sApproveTransfer(t, a, a1sOpenRelocation(t, a, p))
	a.finishDelivery(t)

	check := func(step, projected string, wantA, wantB int) {
		t.Helper()
		assertLedgerOfficeScope(t, p, step, projected, wantA, wantB)
		for token, want := range map[string]int{cast.RefundOfficer.Token: wantA, cast.RefundOfficerOther.Token: wantB} {
			resp := journeyCall(t, a, step, http.MethodGet, a1sTaxpayersPath+p.taxpayerRef+"/refund-claims", token, "")
			if err := expectStatus(step+" "+token, resp, want); err != nil {
				t.Error(err)
			}
			if resp.Status == http.StatusOK {
				rows := journeyDecodeResponse[[]paymentsmodule.RefundClaimSummary](t, step, resp, http.StatusOK)
				if len(rows) != 1 || rows[0].Reference != claim.Reference || rows[0].State != paymentsmodule.RefundClaimStatePaid {
					t.Fatalf("%s: claims = %+v", step, rows)
				}
			}
		}
	}
	check("handed over", "A", 200, 404)
	// Individual reads have role grants independent of the list's office scope.
	for _, suffix := range []string{"", "/risk-score"} {
		path := "/api/v1/refund-claims/" + claim.Reference + suffix
		journeyStatus(t, "other office", journeyCall(t, a, "read by reference", http.MethodGet, path, cast.RefundOfficerOther.Token, ""), 200)
	}
	acceptMoneyTransfer(t, a, transfer)
	check("accepted", "A", 404, 200)
	a.clock.Set(a.clock.Now().Add(24 * time.Hour))
	check("delayed", "A", 404, 200)
	a.finishDelivery(t)
	check("delivered", "B", 404, 200)
	finishMoneyJourney(t, a)
}

func acceptMoneyTransfer(t *testing.T, a *app, transfer a1sTransferCase) {
	t.Helper()
	resp := journeyCall(t, a, "accept transfer", http.MethodPost,
		j52TransferPath(transfer.Reference, "accept"), testTokenSupervisorB, "")
	journeyStatus(t, "accept transfer", resp, http.StatusOK)
}

func assertFrozenPayout(t *testing.T, a *app, batch string) {
	t.Helper()
	var frozen []byte
	if err := a.services.PaymentsStore.QueryRow(t.Context(), `SELECT file_bytes FROM payments.payout_batch WHERE reference=$1`, batch).Scan(&frozen); err != nil {
		t.Fatal(err)
	}
	if len(frozen) == 0 || !bytes.Equal(jp12ChannelFile(t, a.environment[wiring.PayoutChannelDirEnv], batch), frozen) {
		t.Fatal("channel file differs from frozen payout")
	}
}

func TestSettlementStopsPendingPayoutThroughClosure(t *testing.T) {
	t.Parallel()
	a := epStartApp(t, "payout-evidence")
	p, claim := approvedFiledRefund(t, a)
	dir := a.environment[wiring.PayoutChannelDirEnv]
	if err := os.Chmod(dir, 0o555); err != nil {
		t.Fatal(err)
	}
	prepared := releaseSingleClaim(t, a, claim.Reference, mpCredit)
	batch := prepared.Reference
	requireJourneyEqual(t, "failed channel attempt", readJSONCount(t, a.services.PaymentsStore,
		`SELECT count(*) FROM payments.payout_handoff WHERE batch_reference=$1 AND state='pending' AND attempts=1 AND last_error<>''`, batch), int64(1))
	if jp12ChannelFile(t, dir, batch) != nil {
		t.Fatal("file written despite read-only directory")
	}
	settleSingleClaim(t, a, p.owner, prepared, epDueDay)
	assertHandoff := func(step string) {
		t.Helper()
		got := readJSONString(t, a.services.PaymentsStore, `SELECT state || ':' || attempts FROM payments.payout_handoff WHERE batch_reference=$1`, batch)
		if got != "confirmed:1" || jp12ChannelFile(t, dir, batch) != nil {
			t.Errorf("%s: handoff %s, want bank confirmation after one failed write and no channel file", step, got)
		}
	}
	repeatSignature := func() {
		t.Helper()
		again := journeyStepRequest(t, a, "repeat signature", http.MethodPost,
			paymentsmodule.PayoutBatchesPath+"/"+batch+"/signature", cast.TreasuryOfficer2.Token, nil)
		jp12AssertProblem(t, "repeat signature", again, http.StatusConflict, "/state", "batch_already_released")
	}
	repeatSignature()
	assertHandoff("settled")
	closeSettledAccount(t, p, testTokenMakerA, testTokenCheckerA)
	assertHandoff("closed")
	if err := os.Chmod(dir, 0o750); err != nil {
		t.Fatal(err)
	}
	repeatSignature()
	if err := a.services.PaymentsJobs.RunHourly(t.Context(), paymentsmodule.JobPayoutHandoff, a.clock.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	assertHandoff("after retry")
	finishMoneyJourney(t, a)
}

type failedPosting struct {
	id, subject, destination, handle string
}

func TestPostingRecoveryFollowsCurrentOffice(t *testing.T) {
	t.Parallel()
	a := epStartApp(t, "posting-transfer")
	p := a1sRegisterIndividual(t, a)
	a.finishDelivery(t)
	execAsOwner(t, a, `CREATE FUNCTION reject_posting() RETURNS trigger LANGUAGE plpgsql AS $$
		BEGIN RAISE EXCEPTION 'receiver offline'; END; $$;
		CREATE TRIGGER reject_ack BEFORE UPDATE ON filing.liability_handoff FOR EACH ROW
		WHEN (NEW.state='acknowledged') EXECUTE FUNCTION reject_posting();
		CREATE TRIGGER reject_fact BEFORE INSERT ON payments.liability_fact FOR EACH ROW EXECUTE FUNCTION reject_posting()`)
	_, ref := submitCleanVAT(t, a, p.owner, p.vat.reference, "failed-posting")
	for range 6 {
		a.runDispatchPass(t)
		a.clock.Set(a.clock.Now().Add(3 * time.Minute))
	}
	execAsOwner(t, a, `DROP TRIGGER reject_ack ON filing.liability_handoff; DROP TRIGGER reject_fact ON payments.liability_fact`)
	requireJourneyEqual(t, "dead letters", readJSONCount(t, a.accountingStore, `SELECT count(*) FROM accounting.event_dead_letter WHERE recovered_at IS NULL`), int64(2))
	const handoff = `SELECT state FROM filing.liability_handoff WHERE "return"=$1`
	requireJourneyEqual(t, "before replay", readJSONString(t, a.filingStore, handoff, ref), filing.HandoffStateRequested)
	requireJourneyEqual(t, "posted", mpReturnLiabilities(t, a), "open:0")
	ack := readFailedPosting(t, a, "filing")
	fact := readFailedPosting(t, a, "payments-liability-facts")
	// Filing must acknowledge the return before Registry can approve relocation.
	ack.requeue(t, a, "supervisor-a", testTokenSupervisorB)
	a.finishDelivery(t)
	requireJourneyEqual(t, "after replay", readJSONString(t, a.filingStore, handoff, ref), filing.HandoffStateAcknowledged)
	transfer := a1sApproveTransfer(t, a, a1sOpenRelocation(t, a, p))
	a.finishDelivery(t)
	fact.check(t, a, "supervisor-a", testTokenSupervisorB, 3)
	acceptMoneyTransfer(t, a, transfer)
	assertLedgerOfficeScope(t, p, "before projection", "A", 404, 200)
	ack.check(t, a, testTokenSupervisorB, "supervisor-a", 4)
	fact.requeue(t, a, testTokenSupervisorB, "supervisor-a")
	a.finishDelivery(t)
	assertLedgerOfficeScope(t, p, "after projection", "B", 404, 200)
	for _, l := range []failedPosting{ack, fact} {
		l.check(t, a, testTokenSupervisorB, "supervisor-a", 4)
		requireJourneyEqual(t, "successful recovery", readJSONCount(t, a.store, `SELECT count(*) FROM core.history_record WHERE action='delivery_requeued' AND metadata->>'event_id'=$1`, l.id), int64(1))
	}
	requireJourneyEqual(t, "single posting", mpReturnLiabilities(t, a), "open:0")
	finishMoneyJourney(t, a)
}

func readFailedPosting(t *testing.T, a *app, dest string) failedPosting {
	t.Helper()
	var l failedPosting
	if err := a.accountingStore.QueryRow(t.Context(), `SELECT event_id,subject,destination,'accounting:' || id
		FROM accounting.event_dead_letter WHERE destination=$1 AND recovered_at IS NULL`, dest).Scan(&l.id, &l.subject, &l.destination, &l.handle); err != nil {
		t.Fatal(err)
	}
	return l
}

func (l failedPosting) requeue(t *testing.T, a *app, owner, other string) {
	t.Helper()
	l.check(t, a, owner, other, 3)
	path := delivery.Path + "/dead-letters/" + l.handle + "/requeue"
	for _, step := range []struct {
		token string
		want  int
	}{{other, 404}, {owner, 200}, {owner, 404}} {
		resp := journeyCall(t, a, "requeue", http.MethodPost, path, step.token, "")
		journeyStatus(t, l.id+" "+step.token, resp, step.want)
	}
}

func (l failedPosting) check(t *testing.T, a *app, owner, other string, attempts int) {
	t.Helper()
	for _, filter := range []string{"subject=" + url.QueryEscape(l.subject), "destination=" + l.destination} {
		for _, token := range []string{owner, other} {
			resp := journeyCall(t, a, "delivery status", http.MethodGet, delivery.Path+"?"+filter, token, "")
			status := journeyDecodeResponse[delivery.StatusView](t, "delivery status", resp, http.StatusOK)
			if found := l.visible(t, status.Deliveries, attempts); found != (token == owner) {
				t.Errorf("%s %s %s: visible=%v, owner=%s", token, filter, l.id, found, owner)
			}
		}
	}
}

func (l failedPosting) visible(t *testing.T, rows []delivery.View, attempts int) bool {
	t.Helper()
	for _, row := range rows {
		if row.EventID != l.id || row.Destination != l.destination {
			continue
		}
		requireJourneyEqual(t, "attempts", len(row.Attempts), attempts)
		if attempts == 3 && (row.DeadLetter == nil || row.DeadLetter.Handle != l.handle) {
			t.Fatalf("missing recovery handle: %+v", row)
		}
		if attempts == 4 && (row.State != delivery.StateAcknowledged || row.Attempts[3].Outcome != delivery.OutcomeAcknowledged || row.DeadLetter != nil) {
			t.Fatalf("replay did not resolve the letter: %+v", row)
		}
		return true
	}
	return false
}
