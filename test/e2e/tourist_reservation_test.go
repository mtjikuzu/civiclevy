package e2e

import (
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	paymentsmodule "github.com/mtjikuzu/civiclevy/internal/payments"
	"github.com/mtjikuzu/civiclevy/internal/wiring"
)

func (j *jp29Journey) queueDirect() httpResult {
	j.t.Helper()
	return j.payout("D", map[string]any{jp29AccountField: j.account})
}

func (j *jp29Journey) checkFiles(want int) {
	j.t.Helper()
	files, err := filepath.Glob(filepath.Join(j.a.environment[wiring.PayoutChannelDirEnv], "*.xml"))
	if err != nil {
		j.t.Fatal(err)
	}
	requireJourneyEqual(j.t, "channel files", len(files), want)
}

func (j *jp29Journey) refuseDirectBatch() {
	j.t.Helper()
	j.refused(jp29StepBatch, journeyStepRequest(j.t, j.a, jp29StepBatch, http.MethodPost,
		paymentsmodule.PayoutBatchesPath, cast.TreasuryOfficer.Token,
		map[string]any{"claims": []string{j.claims["D"].Reference}}),
		http.StatusUnprocessableEntity, "/claims/0", "claim_not_queued")
}

func TestTouristOperatorReservesBeforeSignature(t *testing.T) {
	t.Parallel()
	j := newJP29Journey(t)
	r := j.prepareOperatorReimbursement()
	j.refused(jp29StepPayout, j.queueDirect(), http.StatusConflict, jp29StatePointer, "invalid_state")
	j.requireState("D", paymentsmodule.TouristClaimStateExitValidated)
	j.refuseDirectBatch()
	requireJourneyEqual(t, "direct payouts", readJSONCount(t, j.a.services.PaymentsStore,
		`SELECT count(*) FROM payments.tourist_payout`), int64(0))
	requireJourneyEqual(t, "batches", j.batchCount(), 1)
	j.releaseOperatorReimbursement(r)
	assertFrozenPayout(t, j.a, r.PayoutBatchReference)
	j.checkFiles(1)
	finishMoneyJourney(t, j.a)
}

func TestTouristDirectReservesBeforeBatch(t *testing.T) {
	t.Parallel()
	j := newJP29Journey(t)
	j.validateExit("D")
	journeyStatus(t, jp29StepPayout, j.queueDirect(), http.StatusOK)
	journeyStatus(t, jp29StepReimburse, j.reimburse(cast.RefundOperator.Token, j.claims["D"].Reference), http.StatusConflict)
	requireJourneyEqual(t, "batches", j.batchCount(), 0)
	j.checkFiles(0)
	finishMoneyJourney(t, j.a)
}

func TestTouristConcurrentReservations(t *testing.T) {
	t.Parallel()
	j := newJP29Journey(t)
	j.validateExit("D")
	ref := j.claims["D"].Reference
	start := make(chan struct{})
	var wg sync.WaitGroup
	var direct, operator httpResult
	var directErr, operatorErr error
	body := journeyBody(t, jp29StepPayout, map[string]any{jp29AccountField: j.account})
	request := journeyBody(t, jp29StepReimburse, paymentsmodule.CreateOperatorReimbursementRequest{
		PayoutAccountReference: j.account, Claims: []string{ref}})
	wg.Go(func() {
		<-start
		direct, directErr = j.a.do(t.Context(), http.MethodPost, paymentsmodule.TouristClaimsPath+"/"+ref+"/payout",
			cast.PaymentsOfficer.Token, body, "")
	})
	wg.Go(func() {
		<-start
		operator, operatorErr = j.a.do(t.Context(), http.MethodPost, paymentsmodule.OperatorReimbursementsPath,
			cast.RefundOperator.Token, request, "")
	})
	close(start)
	wg.Wait()
	if directErr != nil || operatorErr != nil {
		t.Fatalf("reservation errors: %v, %v", directErr, operatorErr)
	}
	if direct.Status == http.StatusOK {
		journeyStatus(t, jp29StepReimburse, operator, http.StatusConflict)
		j.prepareBatch(cast.TreasuryOfficer.Token, ref)
	} else {
		journeyStatus(t, jp29StepReimburse, operator, http.StatusCreated)
		journeyStatus(t, jp29StepPayout, direct, http.StatusConflict)
	}
	requireJourneyEqual(t, "batches", j.batchCount(), 1)
	finishMoneyJourney(t, j.a)
}

func TestTouristLostConfirmationKeepsReservation(t *testing.T) {
	t.Parallel()
	p := interruptedOperatorPayout(t, true)
	journeyStatus(t, jp29StepPayout, p.queueDirect(), http.StatusConflict)
	p.applyReport(p.report("RECEIVED", pain002AcceptedStatus, ""))
	p.settle()
	p.checkHandoff("confirmed:0", true)
	p.checkFiles(1)
}

// Recreate the previously possible pair of real frozen files by temporarily
// moving the first reimbursement line to another claim of equal value.
func (j *jp29Journey) moveLine(from, to string) {
	j.t.Helper()
	execAsOwner(j.t, j.a, `UPDATE payments.operator_reimbursement_claim SET claim=$2 WHERE claim=$1`,
		j.claims[from].Reference, j.claims[to].Reference)
}

func (j *jp29Journey) cancelOperatorBatch(batch string) {
	j.t.Helper()
	journeyStatus(j.t, "cancel held batch", journeyStepRequest(j.t, j.a, "cancel held batch", http.MethodPost,
		paymentsmodule.PayoutBatchesPath+"/"+batch+"/cancellation", cast.TreasuryOfficer.Token, nil), http.StatusOK)
}

func TestTouristLegacyOverlapBlocksPreparation(t *testing.T) {
	t.Parallel()
	j := newJP29Journey(t)
	r := j.prepareOperatorReimbursement()
	j.moveLine("D", "H")
	journeyStatus(t, jp29StepPayout, j.queueDirect(), http.StatusOK)
	j.moveLine("H", "D")
	j.refuseDirectBatch()
	j.cancelOperatorBatch(r.PayoutBatchReference)
	finishMoneyJourney(t, j.a)
}

func TestTouristLegacyOverlapBlocksBothSignatures(t *testing.T) {
	t.Parallel()
	for _, first := range []string{"operator", "direct"} {
		t.Run(first, func(t *testing.T) {
			t.Parallel()
			j := newJP29Journey(t)
			r := j.prepareOperatorReimbursement()
			j.moveLine("D", "H")
			journeyStatus(t, jp29StepPayout, j.queueDirect(), http.StatusOK)
			b := j.prepareBatch(cast.TreasuryOfficer.Token, j.claims["D"].Reference)
			j.moveLine("H", "D")
			one, two := r.PayoutBatchReference, b.Reference
			if first == "direct" {
				one, two = two, one
			}
			for _, batch := range []string{one, two} {
				journeyStatus(t, jp29StepSign, j.signBatch(batch, cast.TreasuryOfficer2.Token), http.StatusConflict)
			}
			j.checkFiles(0)
			requireJourneyEqual(t, "handoffs", readJSONCount(t, j.a.services.PaymentsStore, `SELECT count(*) FROM payments.payout_handoff`), int64(0))
			j.cancelOperatorBatch(r.PayoutBatchReference)
			finishMoneyJourney(t, j.a)
		})
	}
}

func TestTouristLegacyPendingHandoffIsHeld(t *testing.T) {
	t.Parallel()
	p := interruptedOperatorPayout(t, false)
	p.moveLine("D", "H")
	journeyStatus(t, jp29StepPayout, p.queueDirect(), http.StatusOK)
	p.moveLine("H", "D")
	journeyStatus(t, "repeat signature", p.signBatch(p.batch, cast.TreasuryOfficer2.Token), http.StatusConflict)
	p.checkHandoff("pending:1", false)
	journeyStatus(t, "conflicting acceptance", p.a.doStatusFile(t, p.report("ACCEPTED", pain002AcceptedStatus, "")), http.StatusConflict)
	p.checkHandoff("pending:1", false)
	p.requireState("D", paymentsmodule.TouristClaimStatePayoutQueued)
	p.applyReport(p.report("REJECTED", "RJCT", ""))
	p.retry()
	p.checkHandoff("confirmed:1", false)
	finishMoneyJourney(t, p.a)
}

func paidWithDirectInstruction(t *testing.T) (*jp29Journey, paymentsmodule.PayoutBatch) {
	t.Helper()
	j := newJP29Journey(t)
	r := j.prepareOperatorReimbursement()
	j.releaseOperatorReimbursement(r)
	p := operatorPayout{j, r.Reference, r.PayoutBatchReference, j.a.environment[wiring.PayoutChannelDirEnv]}
	p.settle()
	j.moveLine("D", "H")
	ref := j.claims["D"].Reference
	execAsOwner(t, j.a, `UPDATE payments.tourist_claim SET state='exit_validated' WHERE reference=$1`, ref)
	journeyStatus(t, jp29StepPayout, j.queueDirect(), http.StatusOK)
	b := j.prepareBatch(cast.TreasuryOfficer.Token, ref)
	journeyStatus(t, jp29StepSign, j.signBatch(b.Reference, cast.TreasuryOfficer2.Token), http.StatusOK)
	j.moveLine("H", "D")
	execAsOwner(t, j.a, `UPDATE payments.tourist_claim SET state='paid' WHERE reference=$1`, ref)
	return j, b
}

func TestTouristDirectSettlementCannotUseOperatorPayment(t *testing.T) {
	t.Parallel()
	j, b := paidWithDirectInstruction(t)
	report := pain002Status(j.a.pack, pain002Spec{MessageID: "D-SETTLED", OriginalMessageID: b.Reference,
		CreatedOn: "2026-12-20T13:15:00Z", GroupStatus: jp29Accepted,
		Lines: []paymentFileLine{{Reference: b.Instructions[0].EndToEndID, AmountMinor: 10000, ValueOn: jp29DayTwenty, Status: jp29Accepted}}})
	journeyStatus(t, "conflicting settlement", j.a.doStatusFile(t, report), http.StatusConflict)
	requireJourneyEqual(t, "direct state", readJSONString(t, j.a.services.PaymentsStore,
		`SELECT state FROM payments.payout_instruction WHERE batch_reference=$1`, b.Reference), "sent")
	j.assertPaidAnnouncements("D")
	// Reconcile the extra route with explicit evidence of nonpayment.
	rejection := pain002Status(j.a.pack, pain002Spec{MessageID: "D-REJECTED", OriginalMessageID: b.Reference,
		CreatedOn: "2026-12-20T13:30:00Z", GroupStatus: "RJCT",
		Lines: []paymentFileLine{{Reference: b.Instructions[0].EndToEndID, AmountMinor: 10000, ValueOn: jp29DayTwenty, Status: "RJCT"}}})
	journeyStatus(t, "reject direct payment", j.a.doStatusFile(t, rejection), http.StatusCreated)
	finishMoneyJourney(t, j.a)
}

func TestTouristDrainDetectsDoubleSettlement(t *testing.T) {
	t.Parallel()
	const scenario = "CIVICLEVY_TEST_DOUBLE_SETTLEMENT"
	if os.Getenv(scenario) != "" {
		j, b := paidWithDirectInstruction(t)
		execAsOwner(t, j.a, `UPDATE payments.payout_instruction SET state='settled' WHERE batch_reference=$1`, b.Reference)
		finishMoneyJourney(t, j.a)
		return
	}
	binary, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(t.Context(), binary, "-test.run=^TestTouristDrainDetectsDoubleSettlement$")
	cmd.Env = append(os.Environ(), scenario+"=1")
	out, err := cmd.CombinedOutput()
	for _, want := range []string{"2 live payout routes", "settled 20000, ledger credits 10000", "queued direct payout"} {
		if err == nil || !strings.Contains(string(out), want) {
			t.Fatalf("missing %q from drain failure: %v %s", want, err, out)
		}
	}
}
