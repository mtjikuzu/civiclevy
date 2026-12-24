package registration

import (
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/countrypack"
)

func riskRefundProfile() map[string]any {
	profile := validOrganisation()
	profile["import_intent"] = true
	profile["export_intent"] = false
	profile["expected_refund"] = "50000.00"
	return profile
}

func riskBothReasonsProfile() map[string]any {
	profile := riskRefundProfile()
	profile["incorporation_date"] = "2026-12-01"
	profile["annual_turnover"] = "0.00"
	profile["employee_count"] = 0
	return profile
}

func riskGrant(t *testing.T, s *testServer) *countrypack.Grant {
	t.Helper()
	for i := range s.pack.Grants {
		grant := &s.pack.Grants[i]
		if grant.Recipient == riskRecipient && grant.Purpose == riskPurpose {
			return grant
		}
	}
	t.Fatal("risk grant missing from pack")
	return nil
}

func readRiskDelivery(t *testing.T, s *testServer, eventReference string) RiskDelivery {
	t.Helper()
	delivery, found, err := loadRiskDelivery(t.Context(), s.store, eventReference, false)
	if err != nil {
		t.Fatalf("load risk delivery: %v", err)
	}
	if !found {
		t.Fatalf("risk delivery %s missing", eventReference)
	}
	return delivery
}

func readRiskAttempts(t *testing.T, s *testServer, eventReference string) []RiskDeliveryAttempt {
	t.Helper()
	rows, err := s.store.Query(t.Context(),
		`SELECT id, event_reference, attempt_number, outcome, reason,
		        basis_reference, receipt_reference, attempted_at, next_retry
		 FROM review_delivery_attempt WHERE event_reference = $1 ORDER BY attempt_number`, eventReference)
	if err != nil {
		t.Fatalf("query risk attempts: %v", err)
	}
	defer rows.Close()
	out := make([]RiskDeliveryAttempt, 0)
	for rows.Next() {
		var attempt RiskDeliveryAttempt
		if err := rows.Scan(&attempt.ID, &attempt.EventReference, &attempt.AttemptNumber,
			&attempt.Outcome, &attempt.Reason, &attempt.BasisReference,
			&attempt.ReceiptReference, &attempt.AttemptedAt, &attempt.NextRetry); err != nil {
			t.Fatalf("scan risk attempt: %v", err)
		}
		out = append(out, attempt)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate risk attempts: %v", err)
	}
	return out
}

func readReceiverReasons(t *testing.T, s *testServer, eventReference string) []string {
	t.Helper()
	var reasons []string
	if err := s.store.QueryRow(t.Context(),
		`SELECT review_reasons FROM joint_risk_receiver_event WHERE event_reference = $1`,
		eventReference).Scan(&reasons); err != nil {
		t.Fatalf("load receiver event: %v", err)
	}
	return reasons
}

func restartRiskService(s *testServer) *Service {
	return NewService(s.store, s.pack, s.dupSvc, testAllocator{svc: s.tinSvc}, s.writer, s.svc.clock,
		defaultFilingOptions()...)
}

// runRiskRetryPass runs the retry pass the event-delivery loop runs on every
// poll (DispatchDueRiskDeliveries, wired in cmd/civiclevy) on svc.
func runRiskRetryPass(t *testing.T, svc *Service) {
	t.Helper()
	if err := svc.DispatchDueRiskDeliveries(t.Context()); err != nil {
		t.Fatalf("risk delivery retry pass: %v", err)
	}
}

func riskAttemptCount(t *testing.T, s *testServer, eventReference string) int64 {
	t.Helper()
	return scalarInt(t, s.store, `SELECT count(*) FROM review_delivery_attempt WHERE event_reference = $1`, eventReference)
}

func assertDeliveryAttempt(t *testing.T, delivery RiskDelivery, wantState string, wantAttempts int,
	wantReason string) {
	t.Helper()
	if delivery.State != wantState || delivery.Attempts != wantAttempts {
		t.Fatalf("delivery state=%s attempts=%d, want state=%s attempts=%d",
			delivery.State, delivery.Attempts, wantState, wantAttempts)
	}
	if delivery.WithholdingReason != wantReason {
		t.Fatalf("delivery withholding reason = %q, want %q",
			delivery.WithholdingReason, wantReason)
	}
}

func assertNextRetry(t *testing.T, delivery RiskDelivery, want time.Time) {
	t.Helper()
	if delivery.NextRetry == nil || !delivery.NextRetry.Equal(want) {
		t.Fatalf("delivery next retry = %v, want %v", delivery.NextRetry, want)
	}
}

func TestCommittedTriggersProduceOneLogicalEventWithBothReasons(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	acceptNewCompany(t, s, "00001234", "Example Holdings Ltd", "2026-12-01")
	approved := approveNewProfile(t, s, "organisation", riskBothReasonsProfile())
	if approved.Risk == nil || !approved.Risk.IsReview() {
		t.Fatalf("approved risk = %+v", approved.Risk)
	}
	if !hasRiskReason(approved.Risk.Reasons, countrypack.ReasonNewImporterExpectedRefund) ||
		!hasRiskReason(approved.Risk.Reasons, countrypack.ReasonPossibleShellCompany) {
		t.Fatalf("risk reasons = %v, want both triggers", approved.Risk.Reasons)
	}
	if approved.RiskDelivery == nil {
		t.Fatal("application did not expose one review delivery")
	}
	delivery := *approved.RiskDelivery
	assertDeliveryAttempt(t, delivery, riskDeliveryAcknowledged, 1, "")
	if len(delivery.Reasons) != 2 ||
		!hasRiskReason(delivery.Reasons, countrypack.ReasonNewImporterExpectedRefund) ||
		!hasRiskReason(delivery.Reasons, countrypack.ReasonPossibleShellCompany) {
		t.Fatalf("logical event reasons = %v, want both reasons", delivery.Reasons)
	}
	if delivery.EventReference == "" || delivery.TraderID != approved.Taxpayer.TIN {
		t.Fatalf("delivery identity = %+v, taxpayer=%+v", delivery, approved.Taxpayer)
	}
	if got := scalarInt(t, s.store, `SELECT count(*) FROM review_delivery WHERE subject = $1`, approved.Party); got != 1 {
		t.Fatalf("logical delivery rows = %d, want 1", got)
	}
	if got := scalarInt(t, s.store,
		`SELECT count(*) FROM joint_risk_receiver_event WHERE event_reference = $1`, delivery.EventReference); got != 1 {
		t.Fatalf("receiver logical event rows = %d, want 1", got)
	}
	if reasons := readReceiverReasons(t, s, delivery.EventReference); !slices.Equal(reasons, delivery.Reasons) {
		t.Fatalf("receiver reasons = %v, want %v", reasons, delivery.Reasons)
	}
	attempts := readRiskAttempts(t, s, delivery.EventReference)
	if len(attempts) != 1 || attempts[0].Outcome != riskDeliveryAcknowledged ||
		attempts[0].ReceiptReference != delivery.ReceiptReference {
		t.Fatalf("delivery attempts = %+v, receipt=%q", attempts, delivery.ReceiptReference)
	}
	if got := scalarInt(t, s.store,
		`SELECT count(*) FROM review_delivery_receipt WHERE event_reference = $1 AND receipt_reference = $2`,
		delivery.EventReference, delivery.ReceiptReference); got != 1 {
		t.Fatalf("receipt rows = %d, want 1", got)
	}
}

func TestRolledBackRegistrationCreatesNoDelivery(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	acceptNewCompany(t, s, "00009999", "Example Rollback Ltd", "2026-11-20")
	profile := riskBothReasonsProfile()
	profile["company_number"] = "00009999"
	profile["registered_name"] = "Example Rollback Ltd"
	profile["incorporation_date"] = "2026-11-20"
	draft := createDraft(t, s, tokenOwner, "organisation", "full", profile)
	assertStatus(t, submitDraft(t, s, tokenOwner, draft.Reference, 1, ""), http.StatusOK)
	if _, err := s.store.Exec(t.Context(), `CREATE FUNCTION fail_risk_segmentation() RETURNS trigger LANGUAGE plpgsql AS $$
		BEGIN RAISE EXCEPTION 'forced segmentation failure'; END; $$`); err != nil {
		t.Fatalf("create rollback failure function: %v", err)
	}
	if _, err := s.store.Exec(t.Context(), `CREATE TRIGGER fail_risk_segmentation BEFORE INSERT ON segmentation_decision
		FOR EACH ROW EXECUTE FUNCTION fail_risk_segmentation()`); err != nil {
		t.Fatalf("create rollback failure trigger: %v", err)
	}
	revision := 1
	if _, err := s.svc.Approve(t.Context(), checkerAPrincipal, "req-rollback-risk", draft.Reference,
		ApproveRequest{Revision: &revision}); err == nil {
		t.Fatal("approval with forced post-risk failure succeeded")
	}
	for _, table := range []string{
		"review_delivery", "review_delivery_attempt", "review_delivery_receipt",
		"joint_risk_receiver_event", "risk_assessment", "party", "taxpayer",
	} {
		if got := scalarInt(t, s.store, `SELECT count(*) FROM `+table); got != 0 {
			t.Fatalf("table %s rows after rollback = %d, want 0", table, got)
		}
	}
}

func TestRetryAfterLostAcknowledgementAndRestartIsIdempotent(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	mc := useMutableClock(t, s)
	s.svc.riskReceiver.set(riskDeliveryFaultAck)
	approved := approveNewProfile(t, s, "organisation", riskRefundProfile())
	if approved.RiskDelivery == nil {
		t.Fatal("review delivery missing after approval")
	}
	first := *approved.RiskDelivery
	assertDeliveryAttempt(t, first, riskDeliveryPending, 1, "")
	assertNextRetry(t, first, fixedInstant.Add(60*time.Second))
	if first.ReceiptReference != "" || first.AcknowledgedAt != nil {
		t.Fatalf("lost acknowledgement recorded as receipt: %+v", first)
	}
	r12bAssertLostAcknowledgedState(t, s, first.EventReference)

	restarted := restartRiskService(s)
	mc.Set(fixedInstant.Add(60 * time.Second))
	r12bAssertRetryProcessedOnce(t, s, restarted, first)
	r12bAssertRetryIdempotent(t, s, restarted, first.EventReference)
}

func r12bAssertLostAcknowledgedState(t *testing.T, s *testServer, eventRef string) {
	t.Helper()
	if got := scalarInt(t, s.store,
		`SELECT count(*) FROM joint_risk_receiver_event WHERE event_reference = $1`, eventRef); got != 1 {
		t.Fatalf("receiver events after lost ack = %d, want 1", got)
	}
	if got := scalarInt(t, s.store, `SELECT count(*) FROM review_delivery_receipt`); got != 0 {
		t.Fatalf("receipt rows after lost ack = %d, want 0", got)
	}
	firstAttempts := readRiskAttempts(t, s, eventRef)
	if len(firstAttempts) != 1 || firstAttempts[0].Outcome != riskDeliveryFailed ||
		firstAttempts[0].Reason != "acknowledgement_lost" {
		t.Fatalf("lost ack attempts = %+v", firstAttempts)
	}
}

func r12bAssertRetryProcessedOnce(t *testing.T, s *testServer, restarted *Service, first RiskDelivery) {
	t.Helper()
	runRiskRetryPass(t, restarted)
	final := readRiskDelivery(t, s, first.EventReference)
	assertDeliveryAttempt(t, final, riskDeliveryAcknowledged, 2, "")
	if final.EventReference != first.EventReference || final.ReceiptReference == "" {
		t.Fatalf("retried logical identity/receipt = %+v", final)
	}
	if final.NextRetry != nil || final.AcknowledgedAt == nil ||
		!final.AcknowledgedAt.Equal(fixedInstant.Add(60*time.Second)) {
		t.Fatalf("acknowledged delivery schedule = %+v", final)
	}
	if got := scalarInt(t, s.store,
		`SELECT count(*) FROM mutation_audit WHERE target = $1 AND action = 'risk_delivery_attempted' AND actor = $2`,
		first.EventReference, retryDispatcher.ID); got != 1 {
		t.Fatalf("retry pass delivery audit rows = %d, want 1", got)
	}
	if got := scalarInt(t, s.store,
		`SELECT count(*) FROM joint_risk_receiver_event WHERE event_reference = $1`, first.EventReference); got != 1 {
		t.Fatalf("receiver events after retry = %d, want 1", got)
	}
	if got := scalarInt(t, s.store, `SELECT count(*) FROM joint_risk_receiver_event`); got != 1 {
		t.Fatalf("total receiver events after retry = %d, want 1", got)
	}
	if reasons := readReceiverReasons(t, s, first.EventReference); !slices.Equal(reasons, first.Reasons) {
		t.Fatalf("receiver reasons after retry = %v, want %v", reasons, first.Reasons)
	}
	attempts := readRiskAttempts(t, s, first.EventReference)
	if len(attempts) != 2 || attempts[0].Outcome != riskDeliveryFailed ||
		attempts[1].Outcome != riskDeliveryAcknowledged ||
		attempts[1].ReceiptReference != final.ReceiptReference {
		t.Fatalf("attempts after retry = %+v", attempts)
	}
	if got := scalarInt(t, s.store,
		`SELECT count(*) FROM review_delivery_receipt WHERE event_reference = $1 AND receipt_reference = $2`,
		first.EventReference, final.ReceiptReference); got != 1 {
		t.Fatalf("receipt rows after retry = %d, want 1", got)
	}
}

func r12bAssertRetryIdempotent(t *testing.T, s *testServer, restarted *Service, eventReference string) {
	t.Helper()
	runRiskRetryPass(t, restarted)
	if got := riskAttemptCount(t, s, eventReference); got != 2 {
		t.Fatalf("attempts after repeated retry pass = %d, want 2", got)
	}
	if got := scalarInt(t, s.store, `SELECT count(*) FROM joint_risk_receiver_event`); got != 1 {
		t.Fatalf("receiver events after repeated retry = %d, want 1", got)
	}
}

func TestRevokedAuthorityBlocksRetryUntilRestored(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	mc := useMutableClock(t, s)
	s.svc.riskReceiver.set(CheckOutcomeUnavailable)
	approved := approveNewProfile(t, s, "organisation", riskRefundProfile())
	if approved.RiskDelivery == nil {
		t.Fatal("review delivery missing after approval")
	}
	eventReference := approved.RiskDelivery.EventReference
	assertDeliveryAttempt(t, *approved.RiskDelivery, riskDeliveryPending, 1, "")
	s.svc.riskReceiver.set("")
	grant := riskGrant(t, s)
	grant.Enabled = false
	retryDue := fixedInstant.Add(60 * time.Second)
	mc.Set(retryDue)
	r12bAssertRevokedRetryWithheld(t, s, eventReference, retryDue)

	grant.Enabled = true
	restoredDue := retryDue.Add(300 * time.Second)
	mc.Set(restoredDue)
	r12bAssertRestoredRetryAcknowledges(t, s, eventReference)
}

func r12bAssertRevokedRetryWithheld(t *testing.T, s *testServer, eventReference string, retryDue time.Time) {
	t.Helper()
	runRiskRetryPass(t, s.svc)
	withheld := readRiskDelivery(t, s, eventReference)
	assertDeliveryAttempt(t, withheld, riskDeliveryWithheld, 2, "disabled")
	if withheld.WithheldAt == nil || !withheld.WithheldAt.Equal(retryDue) {
		t.Fatalf("withheld_at = %v, want %v", withheld.WithheldAt, retryDue)
	}
	assertNextRetry(t, withheld, retryDue.Add(300*time.Second))
	if withheld.ReceiptReference != "" || withheld.AcknowledgedAt != nil {
		t.Fatalf("withheld delivery recorded acknowledgement: %+v", withheld)
	}
	if got := scalarInt(t, s.store, `SELECT count(*) FROM joint_risk_receiver_event`); got != 0 {
		t.Fatalf("receiver events while withheld = %d, want 0", got)
	}
	if got := scalarInt(t, s.store, `SELECT count(*) FROM review_delivery_receipt`); got != 0 {
		t.Fatalf("receipts while withheld = %d, want 0", got)
	}
	count := scalarInt(t, s.store,
		`SELECT count(*) FROM review_delivery_attempt WHERE event_reference = $1 AND attempt_number = 2 AND outcome = 'withheld' AND reason = 'disabled'`,
		eventReference)
	if count != 1 {
		t.Fatalf("withheld attempt rows = %d, want 1", count)
	}
	if got := scalarInt(t, s.store,
		`SELECT count(*) FROM history_record WHERE target = 'exchange:risk' AND action = 'exchange_dispatch' AND outcome = 'withheld' AND reason = 'disabled'`); got != 1 {
		t.Fatalf("withheld dispatch history rows = %d, want 1", got)
	}
}

func r12bAssertRestoredRetryAcknowledges(t *testing.T, s *testServer, eventReference string) {
	t.Helper()
	runRiskRetryPass(t, s.svc)
	final := readRiskDelivery(t, s, eventReference)
	assertDeliveryAttempt(t, final, riskDeliveryAcknowledged, 3, "")
	if final.EventReference != eventReference || final.WithheldAt != nil || final.NextRetry != nil {
		t.Fatalf("restored delivery = %+v", final)
	}
	if got := scalarInt(t, s.store,
		`SELECT count(*) FROM joint_risk_receiver_event WHERE event_reference = $1`, eventReference); got != 1 {
		t.Fatalf("receiver events after restore = %d, want 1", got)
	}
	if got := scalarInt(t, s.store, `SELECT count(*) FROM joint_risk_receiver_event`); got != 1 {
		t.Fatalf("total receiver events after restore = %d, want 1", got)
	}
	attempts := readRiskAttempts(t, s, eventReference)
	if len(attempts) != 3 || attempts[1].Outcome != riskDeliveryWithheld ||
		attempts[2].Outcome != riskDeliveryAcknowledged {
		t.Fatalf("attempt sequence after restore = %+v", attempts)
	}
}

func TestRiskDeliveryRecordsRetryTimesAndReceipts(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	mc := useMutableClock(t, s)
	s.svc.riskReceiver.set(CheckOutcomeUnavailable)
	approved := approveNewProfile(t, s, "organisation", riskRefundProfile())
	eventReference := approved.RiskDelivery.EventReference
	assertNextRetry(t, *approved.RiskDelivery, fixedInstant.Add(60*time.Second))

	firstDue := fixedInstant.Add(60 * time.Second)
	mc.Set(firstDue)
	r12bAssertRetryPending(t, s, eventReference, "retry-1", 2, firstDue.Add(300*time.Second))

	secondDue := firstDue.Add(300 * time.Second)
	mc.Set(secondDue)
	r12bAssertRetryPending(t, s, eventReference, "retry-2", 3, secondDue.Add(1800*time.Second))

	thirdDue := secondDue.Add(1800 * time.Second)
	mc.Set(thirdDue.Add(-time.Second))
	r12bAssertNoEarlyRetry(t, s, eventReference)
	s.svc.riskReceiver.set("")
	mc.Set(thirdDue)
	r12bAssertFinalRetryAcknowledges(t, s, eventReference, thirdDue)
}

func r12bAssertRetryPending(t *testing.T, s *testServer, eventReference, requestID string,
	wantAttempts int, wantNext time.Time) {
	t.Helper()
	runRiskRetryPass(t, s.svc)
	requireEqual(t, requestID+" attempts", riskAttemptCount(t, s, eventReference), int64(wantAttempts))
	delivery := readRiskDelivery(t, s, eventReference)
	assertDeliveryAttempt(t, delivery, riskDeliveryPending, wantAttempts, "")
	assertNextRetry(t, delivery, wantNext)
}

func r12bAssertNoEarlyRetry(t *testing.T, s *testServer, eventReference string) {
	t.Helper()
	runRiskRetryPass(t, s.svc)
	requireEqual(t, "attempts after early retry pass", riskAttemptCount(t, s, eventReference), int64(3))
	assertDeliveryAttempt(t, readRiskDelivery(t, s, eventReference), riskDeliveryPending, 3, "")
}

func r12bAssertFinalRetryAcknowledges(t *testing.T, s *testServer, eventReference string, thirdDue time.Time) {
	t.Helper()
	runRiskRetryPass(t, s.svc)
	final := readRiskDelivery(t, s, eventReference)
	assertDeliveryAttempt(t, final, riskDeliveryAcknowledged, 4, "")
	if final.NextRetry != nil || final.ReceiptReference == "" ||
		final.AcknowledgedAt == nil || !final.AcknowledgedAt.Equal(thirdDue) {
		t.Fatalf("final delivery = %+v", final)
	}
	attempts := readRiskAttempts(t, s, eventReference)
	if len(attempts) != 4 {
		t.Fatalf("attempt count = %d, want 4", len(attempts))
	}
	for i := 0; i < 3; i++ {
		if attempts[i].Outcome != riskDeliveryFailed || attempts[i].NextRetry == nil {
			t.Fatalf("failed attempt %d = %+v", i+1, attempts[i])
		}
	}
	if attempts[1].NextRetry == nil || !attempts[1].NextRetry.Equal(fixedInstant.Add(60*time.Second).Add(300*time.Second)) ||
		attempts[2].NextRetry == nil || !attempts[2].NextRetry.Equal(fixedInstant.Add(60*time.Second).Add(300*time.Second).Add(1800*time.Second)) {
		t.Fatalf("recorded retry times = %+v", attempts[:3])
	}
	if attempts[3].Outcome != riskDeliveryAcknowledged || attempts[3].ReceiptReference != final.ReceiptReference ||
		attempts[3].BasisReference == "" {
		t.Fatalf("acknowledged attempt = %+v", attempts[3])
	}
	if got := scalarInt(t, s.store,
		`SELECT count(*) FROM review_delivery_receipt WHERE event_reference = $1 AND receipt_reference = $2 AND acknowledged_at = $3`,
		eventReference, final.ReceiptReference, thirdDue); got != 1 {
		t.Fatalf("receipt rows = %d, want 1", got)
	}
}

func TestRiskDeliveryWithholdingIsRecordedOnImmediateAttempt(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	grant := riskGrant(t, s)
	grant.Enabled = false
	approved := approveNewProfile(t, s, "organisation", riskRefundProfile())
	if approved.RiskDelivery == nil {
		t.Fatal("review delivery missing after approval")
	}
	delivery := *approved.RiskDelivery
	assertDeliveryAttempt(t, delivery, riskDeliveryWithheld, 1, "disabled")
	if delivery.WithheldAt == nil || !delivery.WithheldAt.Equal(fixedInstant) {
		t.Fatalf("withheld at = %v, want %v", delivery.WithheldAt, fixedInstant)
	}
	assertNextRetry(t, delivery, fixedInstant.Add(60*time.Second))
	if delivery.ReceiptReference != "" || delivery.AcknowledgedAt != nil {
		t.Fatalf("withheld delivery has receipt: %+v", delivery)
	}
	if got := scalarInt(t, s.store, `SELECT count(*) FROM joint_risk_receiver_event`); got != 0 {
		t.Fatalf("receiver events with withheld authority = %d, want 0", got)
	}
	if got := scalarInt(t, s.store, `SELECT count(*) FROM review_delivery_receipt`); got != 0 {
		t.Fatalf("receipt rows with withheld authority = %d, want 0", got)
	}
	if got := scalarInt(t, s.store,
		`SELECT count(*) FROM risk_assessment WHERE subject = $1 AND band = 'review'`, approved.Party); got != 1 {
		t.Fatalf("risk assessment rows after withholding = %d, want 1", got)
	}
	attempts := readRiskAttempts(t, s, delivery.EventReference)
	if len(attempts) != 1 || attempts[0].Outcome != riskDeliveryWithheld ||
		attempts[0].Reason != "disabled" || attempts[0].NextRetry == nil {
		t.Fatalf("withheld attempt = %+v", attempts)
	}
}

func TestLightCompletionWithoutFinancialsCreatesNoDelivery(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	rec := s.request(t, tokenOwner, http.MethodPost, lightPath, mustJSON(t, lightEntry()), "")
	assertStatus(t, rec, http.StatusOK)
	pending := decodeApp(t, rec)
	approveRec := s.request(t, tokenCheckerA, http.MethodPost, approvePath(pending.Reference), approveBody(t, 1), "")
	assertStatus(t, approveRec, http.StatusOK)
	approved := decodeApp(t, approveRec)
	if approved.Pass == nil || approved.Risk == nil || approved.Risk.IsReview() || approved.RiskDelivery != nil {
		t.Fatalf("light approval pass=%+v risk=%+v delivery=%+v", approved.Pass, approved.Risk, approved.RiskDelivery)
	}
	if got := scalarInt(t, s.store, `SELECT count(*) FROM review_delivery`); got != 0 {
		t.Fatalf("light review delivery rows = %d, want 0", got)
	}
}

func TestStandardRiskCreatesNoDelivery(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	approved := approveNewProfile(t, s, "individual", validIndividual())
	if approved.Risk == nil || approved.Risk.IsReview() || approved.RiskDelivery != nil {
		t.Fatalf("standard approval = risk=%+v delivery=%+v", approved.Risk, approved.RiskDelivery)
	}
	for _, table := range []string{
		"review_delivery", "review_delivery_attempt", "review_delivery_receipt",
		"joint_risk_receiver_event",
	} {
		if got := scalarInt(t, s.store, `SELECT count(*) FROM `+table); got != 0 {
			t.Fatalf("table %s rows for standard risk = %d, want 0", table, got)
		}
	}
}
