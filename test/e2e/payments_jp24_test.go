package e2e

import (
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/accounting"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/paymentcontract"
	paymentsmodule "github.com/mtjikuzu/civiclevy/internal/payments"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

// JP24 proves that delay interest is earned per late day, credited by the
// ledger before the payout file, paid in that file, shown on the settlement
// notice and summed in the yearly statement.
//
// The main day sits well after the registrations, so the claims are not
// scored as coming from new registrations, which would send them to audit.
// A taxpayer holds one open claim at a time, so the second late claim is
// opened by the first taxpayer once the first claim is paid, and one yearly
// statement then shows both. The floor, the yearly cap and the second rate are
// pack adjustments; the main figures stay above the floor and under the cap, and
// before the rate changes, so they are unaffected. The variants that need only
// the ledger's arithmetic reserve refunds on the ledger directly.
const (
	jp24Label = "paymentsjp24"
	jp24Year  = 2027
	jp24Clock = "09:00:00"

	jp24AmountOne   = "12500.00"
	jp24AmountTwo   = "1095.00"
	jp24AmountMid   = "7300.00"
	jp24InterestOne = "17.12"
	jp24PayableOne  = "12517.12"
	jp24InterestTwo = "3.00"
	jp24PayableTwo  = "1098.00"
	jp24YearTotal   = "20.12"
	jp24ZeroAmount  = "0.00"

	jp24FloorAmount = "146.00"
	jp24CapFirst    = "34675.00"
	jp24CapSecond   = jp24AmountOne
	jp24RateAmount  = jp24AmountOne
	jp24VariantFund = "50000.00"

	jp24PrepareStep   = "prepare batch"
	jp24RefundField   = "refund_reference"
	jp24AmountField   = "amount"
	jp24ClaimsField   = "claims"
	jp24ClaimsPointer = "/claims"
	jp24ClaimPath     = "/api/v1/refund-claims/"
	jp24BatchSuffix   = "/signature"
	jp24AnswerType    = "io.civiclevy.accounting.refund_interest_credited"
	jp24DueType       = paymentcontract.TypePrefix + paymentcontract.RefundInterestAction
	jp24DisbursedType = paymentcontract.TypePrefix + "refund_disbursed"
	jp24StatusCode    = "ACSC"
)

type jp24Party struct {
	*jp12Party
	payout string
}

type jp24Journey struct {
	t      *testing.T
	a      *app
	clock  *filingClock
	eidDir string
	t1     *jp24Party
	t2     *jp24Party
	t3     *jp24Party
	t5     *jp24Party
	first  paymentsmodule.RefundClaim
	second paymentsmodule.RefundClaim
	middle paymentsmodule.RefundClaim
	late   paymentsmodule.RefundClaim
	batch  paymentsmodule.PayoutBatch
}

func TestJP24PayDelayInterestToTheCent(t *testing.T) {
	t.Parallel()
	j := jp24Setup(t)
	j.assertClaimAges()
	j.stepOneSendsInterestForT1Only()
	j.stepTwoLedgerCreditsTheInterest()
	j.stepThreeSameDayJobSendsNothing()
	j.stepFourBatchUsesThePayable()
	j.stepFiveStatusFileSettles()
	j.stepSixSecondClaimAndStatement()
	j.assertLedgerCheck()
	j.assertVariants()
}

// jp24AdjustPack sets a floor, a yearly cap and a second rate that starts
// after the main script's last day.
func jp24AdjustPack(t *testing.T) func(*countrypack.Pack) {
	t.Helper()
	higher, err := domain.ParseDecimal("0.12", 4)
	if err != nil {
		t.Fatalf("parse second rate: %v", err)
	}
	return func(pack *countrypack.Pack) {
		first := pack.Accounting.Refunds.InterestRates[0]
		second := first
		first.Until = jp24Day(jp24RateChange)
		second.ID = "refund-delay-interest-second"
		second.From = first.Until
		second.Value = higher
		pack.Accounting.Refunds.InterestFloor = "1.00"
		pack.Accounting.Refunds.AnnualCap = "100.00"
		pack.Accounting.Refunds.InterestRates = countrypack.DatedTable[domain.Decimal]{first, second}
	}
}

// Offsets from the main day of the journey.
const (
	jp24FirstOpened   = -45
	jp24FirstAsked    = -44
	jp24FirstAnswered = -34
	jp24FirstApproved = -33
	jp24LateOpened    = -40
	jp24MiddleOpened  = -25
	jp24LateAsked     = 1
	jp24LateAnswered  = 3
	jp24LateApproved  = 4
	jp24MiddleRun     = 10
	jp24SecondOpened  = 11
	jp24SecondRun     = 51
	jp24FloorDay      = 53
	jp24RateChange    = 60
	jp24RateDay       = 61
)

var jp24Base = time.Date(2027, time.August, 16, 0, 0, 0, 0, time.UTC)

func jp24Day(offset int) string {
	return jp24Base.AddDate(0, 0, offset).Format(time.DateOnly)
}

func jp24Setup(t *testing.T) *jp24Journey {
	t.Helper()
	eid := t.TempDir()
	a := startSimulatedPaymentsWithEnv(t, jp24Label, jp24AdjustPack(t),
		map[string]string{"CIVICLEVY_EID_DIR": eid})
	j := &jp24Journey{t: t, a: a, clock: newFilingClock(t, a), eidDir: eid}
	j.registerParties()
	j.grantCredits()
	j.openClaims()
	return j
}

func (j *jp24Journey) registerParties() {
	t, a := j.t, j.a
	eid := j.eidDir
	org := jp12RegisterOrganisation(t, a)
	j.t1 = &jp24Party{jp12Party: org}
	paymentFamilyDrain(t, a)
	j.t2 = &jp24Party{jp12Party: jp12RegisterIndividual(t, a, eid, 1)}
	paymentFamilyDrain(t, a)
	j.t3 = &jp24Party{jp12Party: jp12RegisterIndividual(t, a, eid, 2)}
	paymentFamilyDrain(t, a)
	j.t5 = &jp24Party{jp12Party: jp12RegisterIndividual(t, a, eid, 3)}
	paymentFamilyDrain(t, a)
	for index, party := range []*jp24Party{j.t1, j.t2, j.t3} {
		party.payout = jp12CreatePayout(t, a, party.owner, party.taxpayerRef, party.holder, index+1)
		jp12VerifyPayout(t, a, party.payout)
	}
}

func (j *jp24Journey) grantCredits() {
	t, a := j.t, j.a
	jp24Credit(t, a, "jp24-t1a", j.t1.vat.reference, jp24AmountOne)
	jp24Credit(t, a, "jp24-t1b", j.t1.vat.reference, jp24AmountTwo)
	jp24Credit(t, a, "jp24-t2", j.t2.vat.reference, jp24AmountMid)
	jp24Credit(t, a, "jp24-t3", j.t3.vat.reference, jp24AmountMid)
	jp24Credit(t, a, "jp24-t5", j.t5.vat.reference, jp24VariantFund)
	jp24Credit(t, a, "jp24-t1-rate", j.t1.vat.reference, jp24RateAmount)
	paymentFamilyDrain(t, a)
}

func (j *jp24Journey) at(offset int) {
	j.clock.atLocal(jp24Day(offset), jp24Clock)
}

func (j *jp24Journey) openClaim(party *jp24Party, amount, key string) paymentsmodule.RefundClaim {
	t, a := j.t, j.a
	claim := jp12CreateClaim(t, a, jp12ClaimRequest{
		Owner: party.owner, Account: party.vat.accountRef(), Payout: party.payout,
		Amount: amount, Key: key,
	})
	paymentFamilyDrain(t, a)
	return jp12ReadClaim(t, a, party.owner, claim.Reference)
}

func (j *jp24Journey) approveClaim(party *jp24Party, claim paymentsmodule.RefundClaim) paymentsmodule.RefundClaim {
	t, a := j.t, j.a
	j.decide(claim)
	paymentFamilyDrain(t, a)
	approved := jp12ReadClaim(t, a, party.owner, claim.Reference)
	if approved.State != paymentsmodule.RefundClaimStateAwaitingFunding {
		t.Fatalf("approved claim %s = %+v, want awaiting_funding", claim.Reference, approved)
	}
	return approved
}

func (j *jp24Journey) askAndAnswer(party *jp24Party, claim string, asked, answered int) {
	t, a := j.t, j.a
	j.at(asked)
	resp := journeyStepRequest(t, a, "request information", http.MethodPost,
		jp24ClaimPath+claim+"/information-requests", cast.RefundOfficer.Token,
		map[string]any{"description": "Evidence of the supply."})
	request := journeyDecodeResponse[paymentsmodule.RefundInformationRequest](t,
		"request information", resp, http.StatusCreated)
	j.at(answered)
	reply := journeyStepRequest(t, a, "answer information request", http.MethodPost,
		jp24ClaimPath+claim+"/information-requests/"+strconv.Itoa(request.Number)+"/response",
		party.owner, map[string]any{"evidence_sha256": jp12EvidenceHash})
	journeyStatus(t, "answer information request", reply, http.StatusOK)
}

func (j *jp24Journey) openClaims() {
	j.at(jp24FirstOpened)
	j.first = j.openClaim(j.t1, jp24AmountOne, "jp24-first")
	j.askAndAnswer(j.t1, j.first.Reference, jp24FirstAsked, jp24FirstAnswered)
	j.at(jp24FirstApproved)
	j.first = j.approveClaim(j.t1, j.first)
	j.at(jp24LateOpened)
	j.late = j.openClaim(j.t3, jp24AmountMid, "jp24-late")
	j.at(jp24MiddleOpened)
	j.middle = j.approveClaim(j.t2, j.openClaim(j.t2, jp24AmountMid, "jp24-middle"))
	j.at(0)
}

// decide records the officer's step (a verification outcome for a verifying
// claim, a recommendation for one awaiting approval), shows that the same
// officer cannot also decide, and lets the approver decide.
func (j *jp24Journey) decide(claim paymentsmodule.RefundClaim) {
	t, a := j.t, j.a
	path, body := "/recommendation", map[string]any{"rationale": "Evidence supports this refund."}
	if claim.State == "verifying" {
		path = "/verification-outcome"
		body = map[string]any{"recommendation": "approve", "evidence_sha256": jp12EvidenceHash}
	}
	step := journeyStepRequest(t, a, "record officer step", http.MethodPost,
		jp24ClaimPath+claim.Reference+path, cast.RefundOfficer.Token, body)
	journeyStatus(t, "record officer step", step, http.StatusOK)
	decide := map[string]any{"decision": "approve", "rationale": "Evidence and destination checked."}
	own := journeyStepRequest(t, a, "officer decides own step", http.MethodPost,
		jp24ClaimPath+claim.Reference+"/decision", cast.RefundOfficer.Token, decide)
	problem := journeyProblemResponse(t, "officer decides own step", own, http.StatusForbidden)
	if len(problem.Errors) == 0 || strings.TrimSpace(problem.Errors[0].Reason) == "" {
		t.Fatalf("officer decision refusal = %+v, want a reason", problem)
	}
	decision := journeyStepRequest(t, a, "approve refund claim", http.MethodPost,
		jp24ClaimPath+claim.Reference+"/decision", cast.RefundApprover.Token, decide)
	approved := journeyDecodeResponse[paymentsmodule.RefundClaim](t, "approve refund claim",
		decision, http.StatusOK)
	if approved.State != "approved" {
		t.Fatalf("claim after approval = %+v, want approved", approved)
	}
}

func (j *jp24Journey) readClaim(party *jp24Party, reference string) paymentsmodule.RefundClaim {
	return jp12ReadClaim(j.t, j.a, party.owner, reference)
}

// assertClaimAges proves the setup: the first claim is 45 days old with ten
// paused days, the middle one 25 days old and the late one not yet approved.
func (j *jp24Journey) assertClaimAges() {
	t := j.t
	first := j.readClaim(j.t1, j.first.Reference)
	if first.NetAgeDays != 35 || len(first.Pauses) != 1 ||
		first.Pauses[0].Reason != "information_request" || first.Pauses[0].ClosedAt == nil {
		t.Fatalf("first claim = %+v, want net age 35 with one closed pause", first)
	}
	if middle := j.readClaim(j.t2, j.middle.Reference); middle.NetAgeDays != 25 {
		t.Fatalf("middle claim net age = %d, want 25", middle.NetAgeDays)
	}
	late := j.readClaim(j.t3, j.late.Reference)
	if late.NetAgeDays != 40 || late.State == paymentsmodule.RefundClaimStateAwaitingFunding {
		t.Fatalf("late claim = %+v, want net age 40 and not approved", late)
	}
}

func (j *jp24Journey) runRefundClock(id string) {
	job := paymentsmodule.RefundClock{Store: j.a.services.PaymentsStore, Pack: j.a.pack, Clock: j.a.clock}
	if err := job.RunDaily(j.t.Context(), id); err != nil {
		j.t.Fatalf("run refund clock %s: %v", id, err)
	}
}

func (j *jp24Journey) dueEvents(claim string) []paymentcontract.RefundInterestDueV2 {
	return jp24Payloads[paymentcontract.RefundInterestDueV2](j.t, j.a.services.PaymentsStore,
		`SELECT data FROM payments.outbox WHERE event_type=$1 AND subject=$2 ORDER BY sequence`,
		jp24DueType, claim)
}

// jp24Payloads decodes the data column of every row the query returns.
func jp24Payloads[T any](t *testing.T, st *store.Store, query string, args ...any) []T {
	t.Helper()
	rows, err := st.Query(t.Context(), query, args...)
	if err != nil {
		t.Fatalf("read payloads: %v", err)
	}
	defer rows.Close()
	var out []T
	for rows.Next() {
		var raw []byte
		if err := rows.Scan(&raw); err != nil {
			t.Fatalf("scan payload: %v", err)
		}
		var item T
		if err := json.Unmarshal(raw, &item); err != nil {
			t.Fatalf("decode payload: %v", err)
		}
		out = append(out, item)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

func (j *jp24Journey) totalDueEvents() int64 {
	return readJSONCount(j.t, j.a.services.PaymentsStore,
		`SELECT count(*) FROM payments.outbox WHERE event_type=$1`, jp24DueType)
}

func (j *jp24Journey) assertIntervals(claim string, want ...paymentcontract.RefundInterestInterval) {
	t := j.t
	events := j.dueEvents(claim)
	if len(events) != 1 {
		t.Fatalf("interest instructions for %s = %d, want 1", claim, len(events))
	}
	due := events[0]
	if due.SchemaID != paymentcontract.RefundInterestSchema || due.SchemaVersion != 2 ||
		len(due.Intervals) != len(want) {
		t.Fatalf("interest instruction for %s = %+v, want version 2 with %v", claim, due, want)
	}
	for i, interval := range want {
		if due.Intervals[i] != interval {
			t.Fatalf("interval %d for %s = %+v, want %+v", i, claim, due.Intervals[i], interval)
		}
	}
}

func jp24Span(fromOffset, toOffset int) paymentcontract.RefundInterestInterval {
	return paymentcontract.RefundInterestInterval{From: jp24Day(fromOffset), To: jp24Day(toOffset)}
}

func (j *jp24Journey) stepOneSendsInterestForT1Only() {
	j.at(0)
	j.runRefundClock("jp24-day-one")
	j.assertIntervals(j.first.Reference, jp24Span(-4, 0))
	if got := j.totalDueEvents(); got != 1 {
		j.t.Fatalf("interest instructions on the main day = %d, want only the first claim's", got)
	}
}

func (j *jp24Journey) answers(reference string) []accounting.RefundInterestCredited {
	return jp24Payloads[accounting.RefundInterestCredited](j.t, j.a.accountingStore,
		`SELECT data FROM accounting.outbox WHERE event_type=$1 AND subject=$2 ORDER BY sequence`,
		jp24AnswerType, reference)
}

func (j *jp24Journey) assertAnswer(reference string, days int, interest, payable string) {
	t := j.t
	answers := j.answers(reference)
	if len(answers) != 1 {
		t.Fatalf("interest answers for %s = %d, want 1", reference, len(answers))
	}
	answer := answers[0]
	if answer.DaysOfDelay != days || answer.InterestCredited != interest || answer.Payable != payable {
		t.Fatalf("interest answer for %s = %+v, want %d days, %s interest, %s payable",
			reference, answer, days, interest, payable)
	}
	ledger := refundLedger(t, j.a, reference)
	if ledger.Payable == nil || ledger.Payable.Amount != payable || ledger.Payable.Interest != interest {
		t.Fatalf("ledger payable for %s = %+v, want %s with %s interest", reference, ledger.Payable, payable, interest)
	}
}

// paymentsInterest reads what Payments recorded from the ledger's answer.
func (j *jp24Journey) paymentsInterest(claim string) (int64, int64, int64) {
	var count, payable, interest int64
	err := j.a.services.PaymentsStore.QueryRow(j.t.Context(), `SELECT count(*),
		COALESCE(max((metadata->>'payable_minor')::bigint), 0),
		COALESCE(max((metadata->>'interest_minor')::bigint), 0)
		FROM core.history_record
		WHERE target=$1 AND target_kind='refund_claim' AND action='refund_interest_credited'`,
		claim).Scan(&count, &payable, &interest)
	if err != nil {
		j.t.Fatalf("read Payments interest history: %v", err)
	}
	return count, payable, interest
}

func (j *jp24Journey) stepTwoLedgerCreditsTheInterest() {
	t := j.t
	drainPaymentsDelivery(t, j.a)
	ref := j.first.Reference
	j.assertAnswer(ref, 5, jp24InterestOne, jp24PayableOne)
	count, payable, interest := j.paymentsInterest(ref)
	if count != 1 || payable != 1251712 || interest != 1712 {
		t.Fatalf("Payments interest history = %d/%d/%d, want one record of 12517.12 with 17.12",
			count, payable, interest)
	}
	j.assertInstructionState(ref+":"+jp24Day(0), paymentsmodule.InstructionStateAnswered)
	j.assertAnswerReplayRecordsOnce(ref)
}

// assertAnswerReplayRecordsOnce delivers the ledger's answer a second time.
func (j *jp24Journey) assertAnswerReplayRecordsOnce(reference string) {
	t, a := j.t, j.a
	eventID := readJSONString(t, a.accountingStore,
		`SELECT event_id FROM accounting.outbox WHERE subject=$1 AND event_type=$2`,
		reference, jp24AnswerType)
	redeliverOutboxEvent(t, a, a.accountingStore, "accounting.event_delivery", eventID)
	drainPaymentsDelivery(t, a)
	j.assertAnswer(reference, 5, jp24InterestOne, jp24PayableOne)
	if count, payable, _ := j.paymentsInterest(reference); count != 1 || payable != 1251712 {
		t.Fatalf("Payments interest history after replay = %d/%d, want the single record", count, payable)
	}
}

func (j *jp24Journey) assertInstructionState(reference, state string) {
	t := j.t
	for _, item := range jp12Instructions(t, j.a, state) {
		if item.Message == paymentcontract.RefundInterestAction && item.Reference == reference {
			return
		}
	}
	t.Fatalf("no %s %s instruction for %s", state, paymentcontract.RefundInterestAction, reference)
}

func (j *jp24Journey) stepThreeSameDayJobSendsNothing() {
	before := j.totalDueEvents()
	j.runRefundClock("jp24-day-one-again")
	if after := j.totalDueEvents(); after != before {
		j.t.Fatalf("interest instructions after the second run = %d, want %d", after, before)
	}
	j.assertIntervals(j.first.Reference, jp24Span(-4, 0))
}

// fund records the funding of one claim after showing that its approver
// cannot fund it.
func (j *jp24Journey) fund(claim string) {
	t := j.t
	record := func(token string) httpResult {
		return journeyStepRequest(t, j.a, "record funding", http.MethodPost,
			paymentsmodule.RefundFundingsPath, token, map[string]any{jp24ClaimsField: []string{claim}})
	}
	jp12AssertProblem(t, "approver as funder", record(cast.RefundApprover.Token),
		http.StatusForbidden, jp24ClaimsPointer, "approver_is_funder")
	journeyStatus(t, "fund claim", record(cast.TreasuryOfficer.Token), http.StatusCreated)
}

func (j *jp24Journey) prepare(claims ...string) httpResult {
	return journeyStepRequest(j.t, j.a, jp24PrepareStep, http.MethodPost,
		paymentsmodule.PayoutBatchesPath, cast.TreasuryOfficer.Token,
		map[string]any{jp24ClaimsField: claims})
}

func (j *jp24Journey) stepFourBatchUsesThePayable() {
	t := j.t
	ref := j.first.Reference
	j.fund(ref)
	batch := journeyDecodeResponse[paymentsmodule.PayoutBatch](t, jp24PrepareStep,
		j.prepare(ref), http.StatusCreated)
	j.batch = batch
	if batch.Total != jp24PayableOne || batch.ControlSum != jp24PayableOne ||
		len(batch.Instructions) != 1 || batch.Instructions[0].Amount != jp24PayableOne {
		t.Fatalf("prepared batch = %+v, want one instruction of %s", batch, jp24PayableOne)
	}
	j.assertIntervals(ref, jp24Span(-4, 0))
	j.assertAnswer(ref, 5, jp24InterestOne, jp24PayableOne)
}

func (j *jp24Journey) release() {
	t, a := j.t, j.a
	path := paymentsmodule.PayoutBatchesPath + "/" + j.batch.Reference + jp24BatchSuffix
	own := journeyStepRequest(t, a, "preparer signs", http.MethodPost, path, cast.TreasuryOfficer.Token, nil)
	jp12AssertProblem(t, "preparer signs", own, http.StatusForbidden, "/released_by", "preparer_is_releaser")
	resp := journeyStepRequest(t, a, "second officer signs", http.MethodPost, path,
		cast.TreasuryOfficer2.Token, nil)
	released := journeyDecodeResponse[paymentsmodule.PayoutBatch](t, "second officer signs",
		resp, http.StatusOK)
	if released.State != paymentsmodule.PayoutBatchStateReleased {
		t.Fatalf("released batch = %+v", released)
	}
}

func (j *jp24Journey) loadStatus(messageID, claim string, amountMinor int64, offset int) {
	t := j.t
	file := pain002Status(j.a.pack, pain002Spec{
		MessageID: messageID, CreatedOn: jp24Day(offset) + "T10:00:00Z",
		OriginalMessageID: j.batch.Reference,
		Lines: []paymentFileLine{{
			Reference: claim, AmountMinor: amountMinor, ValueOn: jp24Day(offset), Status: jp24StatusCode,
		}},
	})
	resp := j.a.doStatusFile(t, file)
	loaded := journeyDecodeResponse[paymentsmodule.PayoutStatusFile](t, "load status file",
		resp, http.StatusCreated)
	if !loaded.Applied {
		t.Fatalf("status file %s = %+v, want applied", messageID, loaded)
	}
	repeated := j.a.doStatusFile(t, file)
	jp12AssertProblem(t, "repeat status file", repeated, http.StatusConflict,
		"/file", "status_file_already_loaded")
}

func (j *jp24Journey) disbursed(claim string) paymentcontract.RefundDisbursed {
	var disbursed paymentcontract.RefundDisbursed
	raw := readJSONString(j.t, j.a.services.PaymentsStore,
		`SELECT data::text FROM payments.outbox WHERE event_type=$1 AND subject=$2`,
		jp24DisbursedType, claim)
	if err := json.Unmarshal([]byte(raw), &disbursed); err != nil {
		j.t.Fatalf("decode refund_disbursed for %s: %v", claim, err)
	}
	return disbursed
}

func (j *jp24Journey) settlementNotice(claim string) paymentsmodule.RefundSettledNotified {
	var notice paymentsmodule.RefundSettledNotified
	raw := readJSONString(j.t, j.a.services.PaymentsStore,
		`SELECT data::text FROM payments.outbox WHERE event_type=$1 AND subject=$2`,
		paymentsmodule.RefundSettledNotifiedType, claim)
	if err := json.Unmarshal([]byte(raw), &notice); err != nil {
		j.t.Fatalf("decode settlement notice for %s: %v", claim, err)
	}
	return notice
}

func (j *jp24Journey) assertPaid(party *jp24Party, claim, approved, interest, paid string) {
	t := j.t
	drainPaymentsDelivery(t, j.a)
	if got := j.readClaim(party, claim); got.State != paymentsmodule.RefundClaimStatePaid {
		t.Fatalf("claim %s after the status file = %+v, want paid", claim, got)
	}
	if disbursed := j.disbursed(claim); disbursed.Amount != paid {
		t.Fatalf("refund_disbursed for %s = %+v, want %s", claim, disbursed, paid)
	}
	notice := j.settlementNotice(claim)
	if notice.ApprovedAmount != approved || notice.Interest != interest || notice.AmountPaid != paid {
		t.Fatalf("settlement notice for %s = %+v, want %s + %s = %s", claim, notice, approved, interest, paid)
	}
}

func (j *jp24Journey) stepFiveStatusFileSettles() {
	j.release()
	before := j.totalDueEvents()
	j.loadStatus("JP24-STATUS-1", j.first.Reference, 1251712, 0)
	j.assertPaid(j.t1, j.first.Reference, jp24AmountOne, jp24InterestOne, jp24PayableOne)
	if after := j.totalDueEvents(); after != before {
		j.t.Fatalf("interest instructions after settlement = %d, want %d", after, before)
	}
}

func (j *jp24Journey) stepSixSecondClaimAndStatement() {
	j.pauseLateClaimAndApprove()
	j.runMiddleJob()
	j.openSecondClaim()
	j.holdAnswerAndRefuseBatch()
	j.paySecondClaim()
	j.assertYearlyStatement()
}

// pauseLateClaimAndApprove pauses the late claim for two days inside its late
// period, so the later interest instruction carries two intervals.
func (j *jp24Journey) pauseLateClaimAndApprove() {
	j.askAndAnswer(j.t3, j.late.Reference, jp24LateAsked, jp24LateAnswered)
	j.at(jp24LateApproved)
	j.late = j.approveClaim(j.t3, j.readClaim(j.t3, j.late.Reference))
}

func (j *jp24Journey) runMiddleJob() {
	j.at(jp24MiddleRun)
	j.runRefundClock("jp24-day-ten")
	j.assertIntervals(j.middle.Reference, jp24Span(6, 10))
	j.assertIntervals(j.late.Reference, jp24Span(-9, 0), jp24Span(3, 10))
	drainPaymentsDelivery(j.t, j.a)
	j.assertAnswer(j.middle.Reference, 5, "10.00", "7310.00")
	j.assertAnswer(j.late.Reference, 18, "36.00", "7336.00")
}

func (j *jp24Journey) openSecondClaim() {
	j.at(jp24SecondOpened)
	j.second = j.approveClaim(j.t1, j.openClaim(j.t1, jp24AmountTwo, "jp24-second"))
}

// holdAnswerAndRefuseBatch sends the second claim's interest, holds the
// ledger's answer and shows that a batch cannot be prepared until it arrives.
func (j *jp24Journey) holdAnswerAndRefuseBatch() {
	t := j.t
	ref := j.second.Reference
	j.at(jp24SecondRun)
	j.runRefundClock("jp24-day-fifty-one")
	j.assertIntervals(ref, jp24Span(42, 51))
	j.fund(ref)
	jp12AssertProblem(t, "prepare batch before the answer", j.prepare(ref),
		http.StatusConflict, jp24ClaimsPointer, "interest_pending")
	j.assertInstructionState(ref+":"+jp24Day(jp24SecondRun), paymentsmodule.InstructionStateSent)
	drainPaymentsDelivery(t, j.a)
	j.assertAnswer(ref, 10, jp24InterestTwo, jp24PayableTwo)
	j.assertInstructionState(ref+":"+jp24Day(jp24SecondRun), paymentsmodule.InstructionStateAnswered)
}

func (j *jp24Journey) paySecondClaim() {
	t := j.t
	ref := j.second.Reference
	batch := journeyDecodeResponse[paymentsmodule.PayoutBatch](t, jp24PrepareStep,
		j.prepare(ref), http.StatusCreated)
	j.batch = batch
	if batch.Total != jp24PayableTwo || len(batch.Instructions) != 1 ||
		batch.Instructions[0].Amount != jp24PayableTwo {
		t.Fatalf("second batch = %+v, want one instruction of %s", batch, jp24PayableTwo)
	}
	j.release()
	j.loadStatus("JP24-STATUS-2", ref, 109800, jp24SecondRun)
	j.assertPaid(j.t1, ref, jp24AmountTwo, jp24InterestTwo, jp24PayableTwo)
}

// assertYearlyStatement reads the statement of the taxpayer who received both
// interest amounts and compares it with the ledger's own interest journals.
func (j *jp24Journey) assertYearlyStatement() {
	t := j.t
	path := paymentsmodule.RefundInterestStatementsPath + "?taxpayer_reference=" +
		j.t1.taxpayerRef + "&year=" + strconv.Itoa(jp24Year)
	statement := journeyDecodeResponse[paymentsmodule.RefundInterestStatement](t,
		"yearly interest statement", journeyCall(t, j.a, "yearly interest statement",
			http.MethodGet, path, j.t1.owner, ""), http.StatusOK)
	if statement.TotalInterest != jp24YearTotal || len(statement.Refunds) != 2 ||
		statement.Refunds[0].RefundReference != j.first.Reference ||
		statement.Refunds[0].Interest != jp24InterestOne ||
		statement.Refunds[1].RefundReference != j.second.Reference ||
		statement.Refunds[1].Interest != jp24InterestTwo {
		t.Fatalf("yearly statement = %+v, want %s from both refunds", statement, jp24YearTotal)
	}
	if got := j.ledgerInterest(j.t1, ""); got != jp24YearTotal {
		t.Fatalf("ledger interest journals = %s, want %s", got, jp24YearTotal)
	}
}

// ledgerInterest sums the interest the ledger credited on the account; a
// reference narrows it to the journals of one refund.
func (j *jp24Journey) ledgerInterest(party *jp24Party, reference string) string {
	t := j.t
	path := strings.Replace(accounting.TaxpayerAccountStatementPath, "{account}",
		party.vat.accountRef(), 1) + "?from=" + jp24Day(jp24FirstOpened) + "&to=" + jp24Day(jp24RateDay)
	statement := journeyDecodeResponse[accounting.AccountStatement](t, "account statement",
		journeyCall(t, j.a, "account statement", http.MethodGet, path, cast.LedgerMaker.Token, ""),
		http.StatusOK)
	var total int64
	for _, line := range statement.Lines {
		if line.Kind != "refund_interest" || !strings.Contains(line.BusinessReference, reference) {
			continue
		}
		amount, err := j.a.pack.MoneyMinor(line.Credit)
		if err != nil {
			t.Fatalf("interest line credit %q: %v", line.Credit, err)
		}
		total += amount
	}
	money, err := domain.NewMoney(j.a.pack.Currency, j.a.pack.FractionalDigits, total)
	if err != nil {
		t.Fatal(err)
	}
	return money.String()
}

func (j *jp24Journey) assertLedgerCheck() {
	t := j.t
	for _, item := range []struct{ claim, paid, interest string }{
		{j.first.Reference, jp24PayableOne, jp24InterestOne},
		{j.second.Reference, jp24PayableTwo, jp24InterestTwo},
	} {
		ledger := refundLedger(t, j.a, item.claim)
		if ledger.Payable == nil || ledger.Payable.State != "settled" ||
			ledger.Payable.Amount != item.paid || ledger.Payable.Interest != item.interest ||
			ledger.JournalLock.Held {
			t.Fatalf("ledger for %s = %+v, want %s settled with %s interest",
				item.claim, ledger, item.paid, item.interest)
		}
		if got := j.ledgerInterest(j.t1, item.claim); got != item.interest {
			t.Fatalf("interest journal for %s = %s, want %s", item.claim, got, item.interest)
		}
		j.assertDisbursement(item.claim, item.paid)
	}
}

// assertDisbursement finds the cash journal that cleared the payable.
func (j *jp24Journey) assertDisbursement(claim, amount string) {
	t := j.t
	resp := journeyCall(t, j.a, "read refund cash journal", http.MethodGet,
		"/api/v1/cash-journals/refunds", cast.TreasuryOfficer.Token, "")
	journal := journeyDecodeResponse[jp12CashJournal](t, "read refund cash journal", resp, http.StatusOK)
	for _, line := range journal.Lines {
		if line.Amount != amount {
			continue
		}
		detail := journeyDecodeResponse[jp12JournalView](t, "read disbursement journal",
			journeyCall(t, j.a, "read disbursement journal", http.MethodGet,
				"/api/v1/journals/"+line.Journal, cast.TreasuryOfficer.Token, ""), http.StatusOK)
		if jp24ClearsPayable(detail, claim, amount) {
			return
		}
	}
	t.Fatalf("no cash disbursement clears the payable of %s for %s in %+v", amount, claim, journal.Lines)
}

func jp24ClearsPayable(detail jp12JournalView, claim, amount string) bool {
	for _, entry := range detail.Entries {
		if entry.Kind != "refund" || entry.BusinessReference != "refund_disbursed:"+claim {
			continue
		}
		for _, line := range entry.Lines {
			if line.Side == "debit" && line.LedgerAccount == "2300" && line.Amount == amount {
				return true
			}
		}
	}
	return false
}

// refundWithDelay reserves and approves a refund on the ledger and reports its
// days of delay, then delivers all three messages in order.
func (j *jp24Journey) refundWithDelay(party *jp24Party, reference, amount string, days int) {
	t, a := j.t, j.a
	sendPaymentsMessage(t, a, "jp24-reserve-"+reference, paymentMessage("refund_reservation_requested",
		map[string]any{
			jp24RefundField: reference, "account_reference": party.vat.accountRef(),
			jp24AmountField: amount,
		}))
	sendPaymentsMessage(t, a, "jp24-approve-"+reference, paymentMessage("refund_approved",
		map[string]any{jp24RefundField: reference, jp24AmountField: amount}))
	sendPaymentsMessage(t, a, "jp24-delay-"+reference, paymentMessage(
		paymentcontract.RefundInterestAction,
		map[string]any{jp24RefundField: reference, "days_of_delay": days}))
	drainPaymentsDelivery(t, a)
}

// settle pays the refund out of the ledger's payable so the account's journal
// lock is released for the next refund.
func (j *jp24Journey) settle(reference, amount string) {
	sendPaymentsMessage(j.t, j.a, "jp24-disburse-"+reference, paymentMessage("refund_disbursed",
		map[string]any{jp24RefundField: reference, jp24AmountField: amount, "bank_account": "refunds"}))
	drainPaymentsDelivery(j.t, j.a)
}

// assertVariants proves the floor, the yearly cap and a change of rate with
// refunds reserved straight on the ledger, so each needs no claim of its own.
// An account holds one open refund at a time, so each is paid out in turn.
func (j *jp24Journey) assertVariants() {
	const floorRef, capFirst, capSecond, rateRef = "REF-JP24-FLOOR", "REF-JP24-CAP-1", "REF-JP24-CAP-2", "REF-JP24-RATE"
	j.at(jp24FloorDay)
	j.refundWithDelay(j.t5, floorRef, jp24FloorAmount, 10)
	j.assertAnswer(floorRef, 10, jp24ZeroAmount, jp24FloorAmount)
	if got := j.ledgerInterest(j.t5, floorRef); got != jp24ZeroAmount {
		j.t.Fatalf("interest journal under the floor = %s, want none", got)
	}
	j.settle(floorRef, jp24FloorAmount)

	j.refundWithDelay(j.t5, capFirst, jp24CapFirst, 10)
	j.assertAnswer(capFirst, 10, "95.00", "34770.00")
	j.settle(capFirst, "34770.00")
	j.refundWithDelay(j.t5, capSecond, jp24CapSecond, 5)
	j.assertAnswer(capSecond, 5, "5.00", "12505.00")

	j.at(jp24RateDay)
	j.refundWithDelay(j.t1, rateRef, jp24RateAmount, 4)
	j.assertAnswer(rateRef, 4, "15.07", "12515.07")
}

// Keep the value date fixed across the simulated delay-interest variants.
func jp24Credit(t *testing.T, a *app, label, registration, amount string) {
	t.Helper()
	sendSimulatedCredit(t, a, label, "PAY-JP12-"+label, registration, amount, jp12Day)
}
