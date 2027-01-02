package e2e

import (
	"net/http"
	"os"
	"sync"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	paymentsmodule "github.com/mtjikuzu/civiclevy/internal/payments"
	"github.com/mtjikuzu/civiclevy/internal/wiring"
)

type operatorPayout struct {
	*jp29Journey
	ref, batch, dir string
}

func interruptedOperatorPayout(t *testing.T, lostConfirmation bool) operatorPayout {
	t.Helper()
	j := newJP29Journey(t)
	r := j.prepareOperatorReimbursement()
	p := operatorPayout{j, r.Reference, r.PayoutBatchReference, j.a.environment[wiring.PayoutChannelDirEnv]}
	if lostConfirmation {
		execAsOwner(t, j.a, `CREATE FUNCTION fail_confirmation() RETURNS trigger LANGUAGE plpgsql AS $$
			BEGIN RAISE EXCEPTION 'lost confirmation'; END; $$;
			CREATE TRIGGER fail_confirmation BEFORE UPDATE ON payments.payout_handoff
			FOR EACH ROW WHEN (NEW.state='confirmed') EXECUTE FUNCTION fail_confirmation()`)
		j.releaseOperatorReimbursement(r)
		execAsOwner(t, j.a, `DROP TRIGGER fail_confirmation ON payments.payout_handoff; DROP FUNCTION fail_confirmation()`)
		p.checkHandoff("pending:0", true)
	} else {
		if err := os.Chmod(p.dir, 0o555); err != nil {
			t.Fatal(err)
		}
		j.releaseOperatorReimbursement(r)
		if err := os.Chmod(p.dir, 0o750); err != nil {
			t.Fatal(err)
		}
		p.checkHandoff("pending:1", false)
	}
	return p
}

func (p operatorPayout) checkHandoff(want string, file bool) {
	p.t.Helper()
	requireJourneyEqual(p.t, "handoff and attempts", readJSONString(p.t, p.a.services.PaymentsStore,
		`SELECT state || ':' || attempts FROM payments.payout_handoff WHERE batch_reference=$1`, p.batch), want)
	if file {
		assertFrozenPayout(p.t, p.a, p.batch)
	} else if jp12ChannelFile(p.t, p.dir, p.batch) != nil {
		p.t.Fatal("unexpected channel file")
	}
}

func (p operatorPayout) report(id, group, code string) []byte {
	return p.reportIn(p.a.pack, id, group, code)
}

// reportIn builds the bank report with the file currency of pack, so a test
// can send a report the bank wrote in a currency the frozen batch never used.
func (p operatorPayout) reportIn(pack *countrypack.Pack, id, group, code string) []byte {
	spec := pain002Spec{MessageID: id, OriginalMessageID: p.batch, CreatedOn: jp29StatusCreated, GroupStatus: group}
	if code != "" {
		spec.CreatedOn = "2026-12-20T13:00:00Z"
		spec.Lines = []paymentFileLine{{Reference: p.ref, Status: code, AmountMinor: 60000, ValueOn: jp29DayTwenty}}
	}
	return pain002Status(pack, spec)
}

func (p operatorPayout) applyReport(data []byte) {
	p.t.Helper()
	file := journeyDecodeResponse[paymentsmodule.PayoutStatusFile](p.t, "operator report",
		p.a.doStatusFile(p.t, data), http.StatusCreated)
	requireJourneyEqual(p.t, "report applied", file.Applied, true)
}

func (p operatorPayout) retry() {
	p.t.Helper()
	if err := p.a.services.PaymentsJobs.RunHourly(p.t.Context(), paymentsmodule.JobPayoutHandoff, p.a.clock.Now().UTC()); err != nil {
		p.t.Fatal(err)
	}
}

func (p operatorPayout) checkEffects(paid bool) {
	t, a := p.t, p.a
	t.Helper()
	finishMoneyJourney(t, a)
	path := paymentsmodule.OperatorReimbursementsPath + "/" + p.ref
	got := journeyDecodeResponse[paymentsmodule.OperatorReimbursement](t, "read reimbursement",
		journeyCall(t, a, "read reimbursement", http.MethodGet, path, cast.PaymentsOfficer.Token, ""), http.StatusOK)
	state, claimState, count := paymentsmodule.OperatorReimbursementStatePending, paymentsmodule.TouristClaimStateExitValidated, 0
	if paid {
		state, claimState, count = paymentsmodule.OperatorReimbursementStateConfirmed, paymentsmodule.TouristClaimStatePaid, 1
	}
	requireJourneyEqual(t, "reimbursement state", got.State, state)
	requireJourneyEqual(t, "reimbursement revision", got.Revision, 1+count)
	requireJourneyEqual(t, "confirmations", readJSONCount(t, a.store,
		`SELECT count(*) FROM history_record WHERE action='operator_reimbursement_confirmed' AND target=$1`, p.ref), int64(count))
	journals := p.ledgerTouristRefunds()
	for _, name := range []string{"D", "E", "F"} {
		claim := p.claims[name]
		p.requireState(name, claimState)
		requireJourneyEqual(t, name+" paid events", readJSONCount(t, a.services.PaymentsStore,
			jp29PaidEventSQL, paymentsmodule.TouristClaimPaidType, claim.Reference), int64(count))
		requireJourneyEqual(t, name+" instructions", readJSONCount(t, a.services.PaymentsStore,
			`SELECT count(*) FROM payments.instruction WHERE message=$1 AND reference=$2`, jp29PaidMessage, claim.Reference), int64(count))
		requireJourneyEqual(t, name+" journals", len(journals[claim.Reference]), count)
		if paid {
			requireJourneyEqual(t, name+" amount", journals[claim.Reference][0], claim.Amount)
		}
	}
}

func TestOperatorPayoutBankReceipt(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, handoff string
		lost          bool
	}{
		{"no write", "confirmed:1", false},
		{"lost confirmation", "confirmed:0", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			p := interruptedOperatorPayout(t, tc.lost)
			receipt := p.report("RECEIVED", pain002AcceptedStatus, "")
			p.applyReport(receipt)
			p.checkEffects(true)
			p.refused("duplicate receipt", p.a.doStatusFile(t, receipt), http.StatusConflict, "/file", "status_file_already_loaded")
			journeyStatus(t, "repeat signature", p.signBatch(p.batch, cast.TreasuryOfficer2.Token), http.StatusConflict)
			p.retry()
			p.checkHandoff(tc.handoff, tc.lost)
			p.settle()
		})
	}
}

func (p operatorPayout) settle() {
	p.t.Helper()
	p.applyReport(p.report("SETTLED", jp29Accepted, jp29Accepted))
	path := paymentsmodule.PayoutBatchesPath + "/" + p.batch
	batch := journeyDecodeResponse[paymentsmodule.PayoutBatch](p.t, "operator batch",
		journeyCall(p.t, p.a, "operator batch", http.MethodGet, path, cast.TreasuryOfficer.Token, ""), http.StatusOK)
	requireJourneyEqual(p.t, "batch state", batch.State, paymentsmodule.PayoutBatchStateSettled)
	requireJourneyEqual(p.t, "instruction state", batch.Instructions[0].State, paymentsmodule.PayoutInstructionStateSettled)
	p.checkEffects(true)
}

func TestOperatorPayoutChannelRetryThenSettlement(t *testing.T) {
	t.Parallel()
	p := interruptedOperatorPayout(t, false)
	p.retry()
	p.checkHandoff("confirmed:2", true)
	p.checkEffects(true)
	p.settle()
}

func TestOperatorPayoutConcurrentSettlement(t *testing.T) {
	t.Parallel()
	p := interruptedOperatorPayout(t, false)
	var wg sync.WaitGroup
	var results [2]httpResult
	var errs [2]error
	for i, id := range []string{"BANK-A", "BANK-B"} {
		wg.Go(func() {
			results[i], errs[i] = p.a.do(t.Context(), http.MethodPost, paymentsmodule.PayoutStatusFilesPath,
				cast.TreasuryOfficer.Token, string(p.report(id, jp29Accepted, jp29Accepted)), "")
		})
	}
	wg.Wait()
	var applied int
	for i, result := range results {
		if errs[i] != nil {
			t.Fatal(errs[i])
		}
		if journeyDecodeResponse[paymentsmodule.PayoutStatusFile](t, "concurrent report", result, http.StatusCreated).Applied {
			applied++
		}
	}
	requireJourneyEqual(t, "reports applied", applied, 1)
	p.retry()
	p.checkHandoff("confirmed:1", false)
	p.checkEffects(true)
}

func TestOperatorPayoutRejection(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, group, line string }{
		{"group", "RJCT", ""},
		{"line", "ACCP", "RJCT"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			p := interruptedOperatorPayout(t, false)
			p.applyReport(p.report("REJECTED", tc.group, tc.line))
			p.retry()
			journeyStatus(t, "repeat signature", p.signBatch(p.batch, cast.TreasuryOfficer2.Token), http.StatusConflict)
			p.checkHandoff("confirmed:1", false)
			p.checkEffects(false)
			p.refused(jp29StepReimburse, p.reimburse(cast.RefundOperator.Token, p.claims["D"].Reference),
				http.StatusConflict, jp29ClaimsPointer, "invalid_state")
			requireJourneyEqual(t, "rejected instruction", readJSONString(t, p.a.services.PaymentsStore,
				`SELECT state FROM payments.payout_instruction WHERE batch_reference=$1`, p.batch), paymentsmodule.PayoutInstructionStateFailed)
			requireJourneyEqual(t, "bank rejection evidence", readJSONCount(t, p.a.store,
				`SELECT count(*) FROM history_record WHERE target=$1 AND action='payout_instruction_failed' AND reason LIKE 'RJCT%'`, p.batch+":"+p.ref), int64(1))
			journeyStatus(t, jp29StepPayout, p.queueDirect(), http.StatusConflict)
			late := journeyDecodeResponse[paymentsmodule.PayoutStatusFile](t, "late settlement",
				p.a.doStatusFile(t, p.report("LATE", jp29Accepted, jp29Accepted)), http.StatusCreated)
			requireJourneyEqual(t, "late settlement applied", late.Applied, false)
			path := paymentsmodule.OperatorReimbursementsPath + "/" + p.ref
			got := journeyDecodeResponse[paymentsmodule.OperatorReimbursement](t, "read rejected reimbursement", journeyCall(t, p.a, "read rejected reimbursement",
				http.MethodGet, path, cast.PaymentsOfficer.Token, ""), http.StatusOK)
			requireJourneyEqual(t, "reported rejection", got.PayoutInstructionState, paymentsmodule.PayoutInstructionStateFailed)
			p.checkEffects(false)
		})
	}
}

// A treasury officer closes a rejected reimbursement through the API. The
// drain check then has nothing left to reconcile and the operator can ask
// for its claims again.
func TestOperatorPayoutRejectionClosure(t *testing.T) {
	t.Parallel()
	p := interruptedOperatorPayout(t, false)
	p.applyReport(p.report("REJECTED", "RJCT", ""))
	before := p.a.unreconciledOperatorRejections(t.Context(), t)
	if len(before) != 1 || before[0] != p.ref {
		t.Fatalf("unreconciled before closure = %v, want [%s]", before, p.ref)
	}

	path := paymentsmodule.OperatorReimbursementsPath + "/" + p.ref + "/closure"
	reason := paymentsmodule.CloseOperatorReimbursementRequest{Reason: "bank rejected the file"}
	for name, token := range map[string]string{
		"operator": cast.RefundOperator.Token, "payments officer": cast.PaymentsOfficer.Token,
	} {
		journeyStatus(t, name+" closes", journeyStepRequest(t, p.a, "close", http.MethodPost, path, token, reason),
			http.StatusForbidden)
	}
	p.refused("closure without a reason", journeyStepRequest(t, p.a, "close", http.MethodPost, path,
		cast.TreasuryOfficer2.Token, paymentsmodule.CloseOperatorReimbursementRequest{}),
		http.StatusUnprocessableEntity, "/reason", "required")

	closed := journeyDecodeResponse[paymentsmodule.OperatorReimbursement](t, "close", journeyStepRequest(t, p.a,
		"close", http.MethodPost, path, cast.TreasuryOfficer2.Token, reason), http.StatusOK)
	requireJourneyEqual(t, "closed state", closed.State, paymentsmodule.OperatorReimbursementStateCancelled)
	requireJourneyEqual(t, "closed revision", closed.Revision, 2)
	requireJourneyEqual(t, "closed instruction", closed.PayoutInstructionState, paymentsmodule.PayoutInstructionStateFailed)
	repeated := journeyDecodeResponse[paymentsmodule.OperatorReimbursement](t, "close again", journeyStepRequest(t, p.a,
		"close again", http.MethodPost, path, cast.TreasuryOfficer2.Token, reason), http.StatusOK)
	requireJourneyEqual(t, "repeated revision", repeated.Revision, closed.Revision)
	requireJourneyEqual(t, "closure audit records", readJSONCount(t, p.a.store,
		`SELECT count(*) FROM history_record WHERE target=$1 AND action='operator_reimbursement_closed'
		 AND reason=$2 AND previous_state='pending' AND next_state='cancelled'`,
		p.ref, reason.Reason), int64(1))
	requireJourneyEqual(t, "unreconciled after closure",
		len(p.a.unreconciledOperatorRejections(t.Context(), t)), 0)
	finishMoneyJourney(t, p.a)
	requireJourneyEqual(t, "ledger journals after closure", len(p.ledgerTouristRefunds()), 0)
	for _, name := range []string{"D", "E", "F"} {
		p.requireState(name, paymentsmodule.TouristClaimStateExitValidated)
		requireJourneyEqual(t, name+" paid instructions", readJSONCount(t, p.a.services.PaymentsStore,
			`SELECT count(*) FROM payments.instruction WHERE message=$1 AND reference=$2`,
			jp29PaidMessage, p.claims[name].Reference), int64(0))
	}
	again := journeyDecodeResponse[paymentsmodule.OperatorReimbursement](t, "re-request",
		p.reimburse(cast.RefundOperator.Token, p.claims["D"].Reference, p.claims["E"].Reference, p.claims["F"].Reference),
		http.StatusCreated)
	requireJourneyEqual(t, "re-requested state", again.State, paymentsmodule.OperatorReimbursementStatePending)
	if again.Reference == p.ref {
		t.Fatal("re-request reused the closed reimbursement")
	}
}

func TestOperatorPayoutReceiptRollback(t *testing.T) {
	t.Parallel()
	p := interruptedOperatorPayout(t, false)
	execAsOwner(t, p.a, `CREATE FUNCTION fail_reimbursement() RETURNS trigger LANGUAGE plpgsql AS $$
		BEGIN RAISE EXCEPTION 'confirmation unavailable'; END; $$;
		CREATE TRIGGER fail_reimbursement BEFORE UPDATE ON payments.operator_reimbursement
		FOR EACH ROW EXECUTE FUNCTION fail_reimbursement()`)
	receipt := p.report("RECEIVED", pain002AcceptedStatus, "")
	journeyStatus(t, "failed confirmation", p.a.doStatusFile(t, receipt), http.StatusInternalServerError)
	p.checkHandoff("pending:1", false)
	requireJourneyEqual(t, "status files after rollback", readJSONCount(t, p.a.services.PaymentsStore,
		`SELECT count(*) FROM payments.payout_status_file WHERE batch_reference=$1`, p.batch), int64(0))
	p.checkEffects(false)
	execAsOwner(t, p.a, `DROP TRIGGER fail_reimbursement ON payments.operator_reimbursement; DROP FUNCTION fail_reimbursement()`)
	p.applyReport(receipt)
	p.checkEffects(true)
}

func TestOperatorPayoutRecoverAcceptedBatch(t *testing.T) {
	t.Parallel()
	p := interruptedOperatorPayout(t, false)
	// Model a receipt committed before operator completion was part of the import.
	execAsOwner(t, p.a, `UPDATE payments.payout_handoff SET state='confirmed',confirmed_at=created_at WHERE batch_reference=$1`, p.batch)
	execAsOwner(t, p.a, `UPDATE payments.payout_batch SET state='accepted',revision=revision+1 WHERE reference=$1`, p.batch)
	p.retry()
	p.checkHandoff("confirmed:1", false)
	p.checkEffects(true)
}
