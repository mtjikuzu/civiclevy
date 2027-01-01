package e2e

import (
	"net/http"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/payments"
)

func (j *jp29Journey) releaseDirect() payments.PayoutBatch {
	j.t.Helper()
	journeyStatus(j.t, jp29StepPayout, j.payout("A", map[string]any{jp29AccountField: j.account}), http.StatusOK)
	b := j.prepareBatch(cast.TreasuryOfficer.Token, j.claims["A"].Reference)
	return journeyDecodeResponse[payments.PayoutBatch](j.t, jp29StepSign, j.signBatch(b.Reference, cast.TreasuryOfficer2.Token), http.StatusOK)
}

func (j *jp29Journey) bankReport(batch payments.PayoutBatch, code string) {
	j.t.Helper()
	var lines []paymentFileLine
	for _, i := range batch.Instructions {
		amount, err := j.a.pack.MoneyMinor(i.Amount)
		if err != nil {
			j.t.Fatal(err)
		}
		lines = append(lines, paymentFileLine{Reference: i.EndToEndID, Status: code, AmountMinor: amount, ValueOn: jp29DayTwenty})
	}
	content := pain002Status(j.a.pack, pain002Spec{MessageID: "BANK-" + batch.Reference, OriginalMessageID: batch.Reference, CreatedOn: jp29StatusCreated, Lines: lines})
	file := journeyDecodeResponse[payments.PayoutStatusFile](j.t, "bank report", j.a.doStatusFile(j.t, content), http.StatusCreated)
	requireJourneyEqual(j.t, "report applied", file.Applied, true)
}

func (j *jp29Journey) writeBack(ref string) {
	j.t.Helper()
	path := jp13Replace(payments.PayoutInstructionOutcomePath, "instruction", ref)
	body := payments.PayoutOutcomeRequest{Outcome: payments.PayoutOutcomeWrittenBack, Reason: "bank return"}
	record := func() httpResult {
		return journeyStepRequest(j.t, j.a, jp13StepOutcome, http.MethodPost, path, cast.TreasuryOfficer.Token, body)
	}
	got := journeyDecodeResponse[payments.PayoutInstruction](j.t, jp13StepOutcome, record(), http.StatusOK)
	requireJourneyEqual(j.t, "recalled line", got.State, payments.PayoutInstructionStateRecalled)
	journeyStatus(j.t, "duplicate return", record(), http.StatusConflict)
}

func (j *jp29Journey) checkCash(kind string, want int64) {
	j.t.Helper()
	drainPaymentsDelivery(j.t, j.a)
	requireJourneyEqual(j.t, "net bank credit for "+kind, readJSONCount(j.t, j.a.accountingStore, `
 SELECT coalesce(sum(CASE WHEN l.side='credit' THEN l.amount_minor ELSE -l.amount_minor END),0)::bigint
 FROM ledger_entry e JOIN ledger_line l ON l.entry_id=e.id
 WHERE l.bank_account<>'' AND (e.kind=$1 OR (e.kind=$1||'_reversal' AND e.reverses_entry_id IS NOT NULL))`, kind), want)
}

func TestPayoutRecoveryTourist(t *testing.T) {
	t.Parallel()
	for _, code := range []string{"RJCT", jp29Accepted} {
		t.Run(code, func(t *testing.T) {
			t.Parallel()
			j := newJP29Journey(t)
			j.validateExit("A")
			batch := j.releaseDirect()
			j.bankReport(batch, code)
			ref := batch.Instructions[0].EndToEndID
			if code == jp29Accepted {
				j.checkCash("tourist_refund", 24000)
				j.writeBack(ref)
			}
			j.checkCash("tourist_refund", 0)
			j.requireState("A", payments.TouristClaimStateExitValidated)
			j.checkFiles(1)
			retry := j.releaseDirect()
			if retry.Instructions[0].EndToEndID == ref {
				t.Fatal("retry reused the bank reference")
			}
			j.bankReport(retry, jp29Accepted)
			path := jp13Replace(payments.PayoutInstructionOutcomePath, "instruction", j.claims["A"].Reference)
			request := payments.PayoutOutcomeRequest{Outcome: payments.PayoutOutcomeWrittenBack}
			journeyStatus(t, "return for first attempt", journeyStepRequest(t, j.a, jp13StepOutcome,
				http.MethodPost, path, cast.TreasuryOfficer.Token, request), http.StatusConflict)
			j.requireState("A", payments.TouristClaimStatePaid)
			j.checkCash("tourist_refund", 24000)
			finishMoneyJourney(t, j.a)
		})
	}
}

func (j *jp29Journey) challenge() *jp19Journey {
	j.t.Helper()
	v := &jp19Journey{t: j.t, a: j.a, t3: jp19Party{owner: j.party.owner, taxpayer: j.party.taxpayerRef}}
	v.good = v.startChallenge(jp19IdentT3Good, "deposit")
	return v
}

func TestPayoutRecoveryDeposit(t *testing.T) {
	t.Parallel()
	for _, code := range []string{"RJCT", jp29Accepted} {
		t.Run(code, func(t *testing.T) {
			t.Parallel()
			j := newJP29Journey(t)
			j.validateExit("A")
			v := j.challenge()
			v.batch = j.releaseDirect()
			account := v.good.account.Reference
			line := v.depositFor(account)
			j.bankReport(v.batch, code)
			if code == jp29Accepted {
				j.writeBack(line.EndToEndID)
			}
			j.checkCash("verification_deposit", 0)
			v.requireState(v.good.account, payments.PayoutAccountStateRejected)
			v.decode(v.verification(account, v.t3.owner, payments.PayoutAccountVerificationRequest{Method: jp19MethodMicro}))
			requireJourneyEqual(t, "new challenge", v.paymentsCount(`SELECT count(*) FROM payments.payout_account_check
    WHERE account=$1 AND state='pending' AND reference<>$2`, account, line.VerificationDepositReference), int64(1))
			j.validateExit("D")
			journeyStatus(t, jp29StepPayout, j.queueDirect(), http.StatusOK)
			b := j.prepareBatch(cast.TreasuryOfficer.Token, j.claims["D"].Reference)
			v.batch = journeyDecodeResponse[payments.PayoutBatch](t, jp29StepSign, j.signBatch(b.Reference, cast.TreasuryOfficer2.Token), http.StatusOK)
			fresh := v.depositFor(account)
			if fresh.EndToEndID == line.EndToEndID {
				t.Fatal("new challenge reused the bank reference")
			}
			j.bankReport(v.batch, jp29Accepted)
			amount, err := j.a.pack.MoneyMinor(fresh.Amount)
			if err != nil {
				t.Fatal(err)
			}
			j.checkCash("verification_deposit", amount)
			finishMoneyJourney(t, j.a)
		})
	}
}

func TestPayoutRecoverySuperseded(t *testing.T) {
	t.Parallel()
	j := newJP29Journey(t)
	j.validateExit("A")
	v := j.challenge()
	v.batch = j.releaseDirect()
	reject := j.prepareOperatorReimbursement()
	j.releaseOperatorReimbursement(reject)
	replacement := jp12CreatePayout(t, j.a, j.party.owner, j.party.taxpayerRef, j.holder, 2)
	v.verifyByLetter(replacement)
	v.setDay(jp19Day12)
	v.runCooling()
	v.requireState(payments.PayoutAccount{Reference: j.account}, payments.PayoutAccountStateSuperseded)
	j.bankReport(v.batch, jp29Accepted)
	j.requireState("A", payments.TouristClaimStatePaid)
	amount, err := j.a.pack.MoneyMinor(v.depositFor(v.good.account.Reference).Amount)
	if err != nil {
		t.Fatal(err)
	}
	j.checkCash("verification_deposit", amount)
	j.writeBack(j.claims["A"].Reference)
	p := operatorPayout{jp29Journey: j, ref: reject.Reference, batch: reject.PayoutBatchReference}
	p.applyReport(p.report("REJECTED", "", "RJCT"))
	j.checkCash("tourist_refund", 0)
	finishMoneyJourney(t, j.a)
}

func (j *jp29Journey) readReimbursement(ref string) payments.OperatorReimbursement {
	j.t.Helper()
	path := payments.OperatorReimbursementsPath + "/" + ref
	return journeyDecodeResponse[payments.OperatorReimbursement](j.t, "reimbursement", journeyCall(j.t, j.a, "read reimbursement", http.MethodGet, path, cast.PaymentsOfficer.Token, ""), http.StatusOK)
}

func TestPayoutRecoveryOperator(t *testing.T) {
	t.Parallel()
	for _, code := range []string{"RJCT", jp29Accepted} {
		t.Run(code, func(t *testing.T) {
			t.Parallel()
			j := newJP29Journey(t)
			r := j.prepareOperatorReimbursement()
			j.releaseOperatorReimbursement(r)
			p := operatorPayout{jp29Journey: j, ref: r.Reference, batch: r.PayoutBatchReference}
			p.checkEffects(true)
			p.applyReport(p.report("BANK", "", code))
			if code == jp29Accepted {
				j.writeBack(r.Reference)
			}
			j.checkCash("tourist_refund", 0)
			got := j.readReimbursement(r.Reference)
			requireJourneyEqual(t, "reimbursement", got.State, payments.OperatorReimbursementStatePending)
			for _, name := range []string{"D", "E", "F"} {
				j.requireState(name, payments.TouristClaimStateExitValidated)
			}
			journeyStatus(t, "still reserved", j.queueDirect(), http.StatusConflict)
			finishMoneyJourney(t, j.a)
		})
	}
}

func TestPayoutRecoveryCancellation(t *testing.T) {
	t.Parallel()
	j := newJP29Journey(t)
	r := j.prepareOperatorReimbursement()
	path := jp13Replace(payments.PayoutBatchCancellationPath, "batch", r.PayoutBatchReference)
	journeyStatus(t, "cancel", journeyStepRequest(t, j.a, "cancel", http.MethodPost, path, cast.TreasuryOfficer.Token, nil), http.StatusOK)
	got := j.readReimbursement(r.Reference)
	requireJourneyEqual(t, "original lines", len(got.Claims), 3)
	requireJourneyEqual(t, "cancelled reimbursement", got.State, "cancelled")
	refs := []string{j.claims["D"].Reference, j.claims["E"].Reference, j.claims["F"].Reference}
	next := journeyDecodeResponse[payments.OperatorReimbursement](t, "retry", j.reimburse(cast.RefundOperator.Token, refs...), http.StatusCreated)
	j.refused("reserved", j.reimburse(cast.RefundOperator.Token, refs...), http.StatusConflict, jp29ClaimsPointer, "invalid_state")
	j.releaseOperatorReimbursement(next)
	finishMoneyJourney(t, j.a)
}

func TestPayoutRecoveryRefundReplacement(t *testing.T) {
	t.Parallel()
	f := jp13Setup(t)
	v := jp19Journey{t: t, a: f.a}
	for n, party := range []jp13Taxpayer{f.t1, f.t2} {
		recordClosurePayoutBy(t, f.a, party.taxpayer, []string{jp19IdentSecond, jp19IdentT2Second}[n], payments.PayoutAccountStateCoolingOff, party.token)
	}
	v.setDay(jp19Day12)
	v.runCooling()
	for _, party := range []jp13Taxpayer{f.t1, f.t2} {
		v.requireState(payments.PayoutAccount{Reference: party.payoutRef}, payments.PayoutAccountStateSuperseded)
	}
	jp13LoadStatus(t, f, jp13StatusStep1, "2027-01-12T12:05:00Z", []paymentFileLine{
		{Reference: f.t1.claimRef, AmountMinor: 1250000, Status: jp13StatusRejected, Reason: jp13BankReason, ValueOn: jp13Day},
		{Reference: f.t2.claimRef, AmountMinor: 30050, Status: jp13StatusSettled, ValueOn: jp13Day},
	})
	drainPaymentsDelivery(t, f.a)
	jp13AssertClaimState(t, f, f.t2.claimRef, payments.RefundClaimStatePaid)
	j := jp29Journey{t: t, a: f.a}
	j.writeBack(f.t2.claimRef)
	finishMoneyJourney(t, f.a)
	for _, party := range []jp13Taxpayer{f.t1, f.t2} {
		jp13AssertClaimState(t, f, party.claimRef, payments.RefundClaimStateReturned)
		v.requireState(payments.PayoutAccount{Reference: party.payoutRef}, payments.PayoutAccountStateSuperseded)
	}
}

func TestPayoutRecoveryLegacyFailureCannotReuseBankID(t *testing.T) {
	t.Parallel()
	j := newJP29Journey(t)
	j.validateExit("D")
	journeyStatus(t, jp29StepPayout, j.queueDirect(), http.StatusOK)
	b := j.prepareBatch(cast.TreasuryOfficer.Token, j.claims["D"].Reference)
	journeyStatus(t, jp29StepSign, j.signBatch(b.Reference, cast.TreasuryOfficer2.Token), http.StatusOK)
	// Earlier versions recorded the failure without retiring the queued payment.
	if _, err := j.a.services.PaymentsStore.Exec(t.Context(), `UPDATE payments.payout_instruction
		SET state='failed' WHERE batch_reference=$1`, b.Reference); err != nil {
		t.Fatal(err)
	}
	j.refuseDirectBatch()
	j.checkFiles(1)
	finishMoneyJourney(t, j.a)
}
