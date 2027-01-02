package e2e

import (
	"fmt"
	"net/http"
	"testing"
	"time"

	paymentsmodule "github.com/mtjikuzu/civiclevy/internal/payments"
)

func TestBankEvidenceInexactReturn(t *testing.T) {
	t.Parallel()
	for _, minor := range []int64{100, 90001} {
		t.Run(fmt.Sprint(minor), func(t *testing.T) {
			t.Parallel()
			f := jp13Setup(t)
			f.a.clock.Set(time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC))
			statement := jp13ReturnStatement(f.t3.claimRef, jp13ReturnDay, minor, jp13BankReason)
			loadBankFile(t, f.a, cast.TreasuryOfficer.Token, jp13PayoutAccount, statement)
			drainPaymentsDelivery(t, f.a)
			jp13AssertInstruction(t, f, f.t3.claimRef, "settled")
			jp13AssertClaimState(t, f, f.t3.claimRef, paymentsmodule.RefundClaimStatePaid)
			requireJourneyEqual(t, "held return", readJSONCount(t, f.a.services.PaymentsStore,
				`SELECT count(*) FROM payments.bank_line WHERE amount_minor=$1 AND outcome='unmatched'
                AND reason='amount_differs' AND payment_reference IS NULL AND return_claim_reference=$2`, -minor, f.t3.claimRef), int64(1))
			requireJourneyEqual(t, "refund recalls", readJSONCount(t, f.a.services.PaymentsStore,
				`SELECT count(*) FROM payments.instruction WHERE message='refund_recalled'`), int64(0))
		})
	}
}

func uploadEvidence(t *testing.T, f *jp13Fixture, spec pain002Spec, currency string) paymentsmodule.PayoutStatusFile {
	t.Helper()
	spec.OriginalMessageID = f.batch
	spec.CreatedOn = "2026-12-15T12:02:00Z"
	pack := *f.a.pack
	if currency != "" {
		pack.Payments.Payouts.FileCurrency = currency
	}
	return journeyDecodeResponse[paymentsmodule.PayoutStatusFile](t, jp13StepStatus, f.a.doStatusFile(t, pain002Status(&pack, spec)), http.StatusCreated)
}

func TestBankEvidenceHeldLines(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, group, currency, reason string
		amount                        int64
		codes                         []string
	}{
		{"short", "", "", "amount_differs", 30049, []string{"ACSC"}},
		{"foreign", "", "USD", "currency_mismatch", 30050, []string{"ACSC"}},
		{"wrong rejection", "", "", "amount_differs", 30051, []string{"RJCT"}},
		{"settled first", "", "", "duplicate_end_to_end_id", 30050, []string{"ACSC", "RJCT"}},
		{"rejected first", "", "", "duplicate_end_to_end_id", 30050, []string{"RJCT", "ACSC"}},
		{"group rejected", "RJCT", "", "group_status_conflict", 30050, []string{"ACSC"}},
		{"group settled", "ACSC", "", "group_status_conflict", 30050, []string{"RJCT"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := jp13Setup(t)
			spec := pain002Spec{GroupStatus: tc.group}
			for _, code := range tc.codes {
				spec.Lines = append(spec.Lines, paymentFileLine{Reference: f.t2.claimRef, AmountMinor: tc.amount, Status: code})
			}
			file := uploadEvidence(t, f, spec, tc.currency)
			if file.Applied || len(file.Holds) != len(tc.codes) {
				t.Errorf("expected each line held, got %+v", file)
			}
			for i, hold := range file.Holds {
				requireJourneyEqual(t, "held line", hold.LineNumber, i+1)
				requireJourneyEqual(t, "held instruction", hold.EndToEndID, f.t2.claimRef)
				requireJourneyEqual(t, "hold reason", hold.Reason, tc.reason)
			}
			jp13AssertInstruction(t, f, f.t2.claimRef, "sent")
			requireJourneyEqual(t, "stored held lines", readJSONCount(t, f.a.services.PaymentsStore,
				`SELECT count(*) FROM payments.payout_status_file_line WHERE file_reference=$1 AND hold_reason=$2`,
				file.Reference, tc.reason), int64(len(tc.codes)))
		})
	}
}

func TestBankEvidenceEarlierSettlement(t *testing.T) {
	t.Parallel()
	f := jp13Setup(t)
	file := jp13LoadStatus(t, f, "EARLIER", jp13Day+"T12:00:00Z", []paymentFileLine{
		{Reference: f.t2.claimRef, AmountMinor: 30050, Status: jp13StatusSettled},
	})
	requireJourneyEqual(t, "earlier settlement applied", file.Applied, true)
	drainPaymentsDelivery(t, f.a)
	jp13AssertInstruction(t, f, f.t2.claimRef, "settled")
	jp13AssertClaimState(t, f, f.t2.claimRef, paymentsmodule.RefundClaimStatePaid)
}

func TestBankEvidenceRecorded(t *testing.T) {
	t.Parallel()
	f := jp13Setup(t)
	jp13StepOne(t, f)
	requireJourneyEqual(t, "reconcilable rejection", readJSONCount(t, f.a.services.PaymentsStore,
		`SELECT count(*) FROM payments.payout_status_file_line l JOIN payments.payout_status_file f
        ON f.reference=l.file_reference WHERE f.message_id=$1 AND f.group_status='PART'
        AND l.end_to_end_id=$2 AND l.status='RJCT' AND l.reason='AC04'
        AND l.amount_minor=1250000 AND l.currency=$3 AND l.hold_reason IS NULL`,
		jp13StatusStep1, f.t1.claimRef, f.a.pack.Payments.Payouts.FileCurrency), int64(1))
}

func TestBankEvidenceSettlementAfterFailure(t *testing.T) {
	t.Parallel()
	f := jp13Setup(t)
	path := jp13Replace(paymentsmodule.PayoutInstructionOutcomePath, "instruction", f.t1.claimRef)
	journeyStatus(t, jp13StepOutcome, journeyStepRequest(t, f.a, jp13StepOutcome, http.MethodPost, path,
		cast.TreasuryOfficer.Token, map[string]any{"outcome": "failed", "reason": jp13BankReason}), http.StatusOK)
	drainPaymentsDelivery(t, f.a)
	jp13AssertClaimState(t, f, f.t1.claimRef, paymentsmodule.RefundClaimStateReturned)
	file := uploadEvidence(t, f, pain002Spec{Lines: []paymentFileLine{
		{Reference: f.t1.claimRef, AmountMinor: 1250000, Status: jp13StatusSettled},
	}}, "")
	if file.Applied || len(file.Holds) != 1 || file.Holds[0].Reason != "settlement_after_failure" {
		t.Errorf("expected settlement contradiction, got %+v", file)
	}
	jp13AssertInstruction(t, f, f.t1.claimRef, "failed")
	other := recordClosurePayoutBy(t, f.a, f.t1.taxpayer, "PAYOUT000009", paymentsmodule.PayoutAccountStateVerified, f.t1.token)
	resp := jp09Claim(t, f.a, f.t1.token, f.t1.vatAccount, other, jp13C1Amount, "reclaim-after-contradiction")
	journeyConflict(t, "reclaim held credit", resp, "/account", "refund_hold_active")
	requireJourneyEqual(t, "no disbursement", readJSONCount(t, f.a.services.PaymentsStore,
		`SELECT count(*) FROM payments.instruction WHERE reference=$1 AND message='refund_disbursed'`, f.t1.claimRef), int64(0))
}

func TestBankEvidenceHeldOperatorStopsDelivery(t *testing.T) {
	t.Parallel()
	p := interruptedOperatorPayout(t, false)
	data := pain002Status(p.a.pack, pain002Spec{OriginalMessageID: p.batch, GroupStatus: pain002AcceptedStatus,
		Lines: []paymentFileLine{{Reference: p.ref, Status: jp13StatusSettled, AmountMinor: 1}}})
	file := journeyDecodeResponse[paymentsmodule.PayoutStatusFile](t, jp13StepStatus, p.a.doStatusFile(t, data), http.StatusCreated)
	// Only the pending handoff changed. A different report with the same
	// discrepancy must retain the hold without confirming anything twice.
	if !file.Applied || len(file.Holds) != 1 || file.Holds[0].Reason != "amount_differs" {
		t.Fatalf("operator hold = %+v", file)
	}
	again := journeyDecodeResponse[paymentsmodule.PayoutStatusFile](t, jp13StepStatus,
		p.a.doStatusFile(t, append(data, '\n')), http.StatusCreated)
	if again.Applied || len(again.Holds) != 1 || again.Holds[0].Reason != "amount_differs" {
		t.Fatalf("repeated operator hold = %+v", again)
	}
	p.retry()
	p.checkHandoff("confirmed:1", false)
	p.checkEffects(false)
}

// TestBankEvidenceForeignCurrencyDoesNotSettle sends a bank report whose
// amounts are in a currency the frozen instruction never used. The line is
// held and nothing is paid, and the bank's later report in the right currency
// still settles the same instruction.
func TestBankEvidenceForeignCurrencyDoesNotSettle(t *testing.T) {
	t.Parallel()
	f := jp13Setup(t)
	line := paymentFileLine{Reference: f.t2.claimRef, AmountMinor: 30050, Status: jp13StatusSettled}
	file := uploadEvidence(t, f, pain002Spec{MessageID: "FOREIGN", Lines: []paymentFileLine{line}}, "USD")
	if file.Applied || len(file.Holds) != 1 || file.Holds[0].Reason != "currency_mismatch" {
		t.Fatalf("foreign currency report = %+v, want one currency_mismatch hold", file)
	}
	drainPaymentsDelivery(t, f.a)
	jp13AssertInstruction(t, f, f.t2.claimRef, "sent")
	requireJourneyEqual(t, "settlement journals", readJSONCount(t, f.a.services.PaymentsStore,
		`SELECT count(*) FROM payments.instruction WHERE reference=$1 AND message='refund_disbursed'`, f.t2.claimRef), int64(0))

	exact := jp13LoadStatus(t, f, "RIGHT-CURRENCY", jp13Day+"T12:10:00Z", []paymentFileLine{line})
	requireJourneyEqual(t, "exact report applied", exact.Applied, true)
	drainPaymentsDelivery(t, f.a)
	jp13AssertInstruction(t, f, f.t2.claimRef, "settled")
	jp13AssertClaimState(t, f, f.t2.claimRef, paymentsmodule.RefundClaimStatePaid)
}

// TestOperatorPayoutForeignCurrencyReport sends the bank's settlement for an
// operator reimbursement in a currency the frozen batch never used. The line
// is held and no claim is paid, and the report in the right currency settles
// the whole reimbursement afterwards.
func TestOperatorPayoutForeignCurrencyReport(t *testing.T) {
	t.Parallel()
	p := interruptedOperatorPayout(t, false)
	foreignPack := *p.a.pack
	foreignPack.Payments.Payouts.FileCurrency = "USD"
	file := journeyDecodeResponse[paymentsmodule.PayoutStatusFile](t, jp13StepStatus,
		p.a.doStatusFile(t, p.reportIn(&foreignPack, "FOREIGN", jp29Accepted, jp29Accepted)), http.StatusCreated)
	if len(file.Holds) != 1 || file.Holds[0].Reason != "currency_mismatch" {
		t.Fatalf("foreign currency operator report = %+v, want one currency_mismatch hold", file)
	}
	p.checkEffects(false)
	p.settle()
}
