package e2e

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/accounting"
	"github.com/mtjikuzu/civiclevy/internal/accountingcontract"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	paymentsmodule "github.com/mtjikuzu/civiclevy/internal/payments"
)

const (
	jp33Agency          = "example_agency"
	jp33UnlistedAgency  = "unlisted_agency"
	jp33Basis           = "Recovery order issued under the agency's debt statute."
	jp33IDPrefix        = "jp33-"
	jp33RefundT1        = "REF-JP33-T1"
	jp33RefundT2        = "REF-JP33-T2"
	jp33ApprovedT1      = "20000.00"
	jp33ApprovedT2      = "500.00"
	jp33TaxSetOff       = "7500.00"
	jp33ResidualT1      = "12500.00"
	jp33AgencyClaim     = "2000.00"
	jp33AgencyLeft      = "1500.00"
	jp33PayableT1       = "10500.00"
	jp33AgencyPayables  = "2500.00"
	jp33Zero            = "0.00"
	jp33DebtDueDay      = "2026-11-30"
	jp33Rationale       = "The reserved credit and supporting facts were checked."
	jp33ClaimsRoot      = "/api/v1/refund-claims/"
	jp33StateOffsetting = "offsetting"
	jp33StateAwaiting   = "awaiting_funding"
	jp33StateSettled    = "settled_by_set_off"
	jp33StatePaid       = "paid"
	jp33AgencyOffsetMsg = "refund_agency_offset"
	jp33PayableAccount  = "2300"
	jp33AgencyAccount   = "2310"
	jp33ClaimsField     = "claims"
	jp33StatusAccepted  = "ACSC"
	jp33MonthLayout     = "2006-01"
	jp33EvidenceDigest  = "c0ffee00c0ffee00c0ffee00c0ffee00c0ffee00c0ffee00c0ffee00c0ffee00"
)

type jp33Taxpayer struct {
	party  *a1sParty
	refund string
	payout string
}

type jp33Journey struct {
	t      *testing.T
	a      *app
	t1, t2 *jp33Taxpayer
	income *a1sRegistration
	claim1 paymentsmodule.AgencyClaim
	claim2 paymentsmodule.AgencyClaim
	// paidAmount is the payout instruction's amount for T1.
	paidAmount string
}

type jp33JournalView struct {
	Entries []struct {
		Kind              string `json:"kind"`
		BusinessReference string `json:"business_reference"`
		Lines             []struct {
			LedgerAccount string `json:"ledger_account"`
			Side          string `json:"side"`
			Amount        string `json:"amount"`
		} `json:"lines"`
	} `json:"entries"`
}

// TestJP33OffsetAgencyClaimFromRefund proves that, with the pack switch on, an
// approved agency claim is taken from a refund after the tax set-off and before
// funding: the ledger moves the amount to the agency's payable, the notice shows
// it, the payout is the remainder, and with the switch off nothing exists.
func TestJP33OffsetAgencyClaimFromRefund(t *testing.T) {
	t.Parallel()
	j := &jp33Journey{t: t, a: startPaymentsApp(t, "paymentsjp33", nil)}
	j.stepSwitchOffMountsNothing()
	j.setup()
	j.stepRecordAndApproveAgencyClaim()
	j.stepApproveRefundAndOffset()
	j.stepOffsetAppliedAndNotice()
	j.stepFundBatchAndSettle()
	j.stepSmallRefundConsumedByClaim()
	j.assertLedger()
}

func jp33PackAdjust(pack *countrypack.Pack) {
	pack.Payments.Refunds.AgencyOffsets = countrypack.AgencyOffsetsPolicy{
		Enabled: true, AgencyOrder: []string{jp33Agency},
	}
}

// stepSwitchOffMountsNothing is step 1: on the reference pack every agency
// claim route answers 404 and the table stays empty, then the journey restarts
// with the switch on.
func (j *jp33Journey) stepSwitchOffMountsNothing() {
	t := j.t
	body := j.claimRequest(jp33Agency, jp33AgencyClaim, jp33Basis)
	body["taxpayer_reference"] = "TPN-NONE"
	resp := j.post(paymentsmodule.AgencyClaimsPath, cast.RefundOfficer.Token, body, "")
	journeyProblemResponse(t, "record claim with the switch off", resp, http.StatusNotFound)
	read := journeyCall(t, j.a, "read claim with the switch off", http.MethodGet,
		paymentsmodule.AgencyClaimsPath+"/agencyclaim-none", cast.RefundOfficer.Token, "")
	journeyProblemResponse(t, "read claim with the switch off", read, http.StatusNotFound)
	decide := j.post(paymentsmodule.AgencyClaimsPath+"/agencyclaim-none/decision",
		cast.RefundOfficer2.Token, map[string]any{"decision": paymentsmodule.AgencyClaimDecisionApprove}, "")
	journeyProblemResponse(t, "decide claim with the switch off", decide, http.StatusNotFound)
	if rows := j.agencyClaimRows(); rows != 0 {
		t.Fatalf("agency claim rows with the switch off = %d, want 0", rows)
	}
	j.a = restartApp(t, j.a, withRestartPack(jp33PackAdjust))
	if !j.a.pack.AgencyOffsetsEnabled() {
		t.Fatal("restarted pack does not enable agency offsets")
	}
}

// agencyClaimRows counts stored agency claims. It is a guard check: no route
// lists them.
func (j *jp33Journey) agencyClaimRows() int64 {
	return readJSONCount(j.t, j.a.services.PaymentsStore, `SELECT count(*) FROM payments.agency_claim`)
}

func (j *jp33Journey) setup() {
	t, a := j.t, j.a
	org := a1sRegisterOrganisation(t, a)
	j.income = a1sActivateType(org, a1sIncomeTax, "income_annual")
	person := a1sRegisterIndividual(t, a)
	drainPaymentsDelivery(t, a)
	j.t1 = &jp33Taxpayer{party: org, refund: jp33RefundT1,
		payout: recordClosurePayoutBy(t, a, org.taxpayerRef, "PAYOUTJP3301",
			paymentsmodule.PayoutAccountStateVerified, org.owner)}
	j.t2 = &jp33Taxpayer{party: person, refund: jp33RefundT2,
		payout: recordClosurePayoutBy(t, a, person.taxpayerRef, "PAYOUTJP3302",
			paymentsmodule.PayoutAccountStateVerified, person.owner)}
	a1sApplyHandoff(t, a, org.vat.firstPosting("jp33-t1-credit", -20000_00, ""))
	a1sApplyHandoff(t, a, j.income.firstPosting("jp33-t1-debt", 7500_00, jp33DebtDueDay))
	a1sApplyHandoff(t, a, person.vat.firstPosting("jp33-t2-credit", -500_00, ""))
	j.reserveAndAdopt([]jp33Reservation{
		{j.t1, jp33ApprovedT1}, {j.t2, jp33ApprovedT2},
	})
}

type jp33Reservation struct {
	taxpayer *jp33Taxpayer
	amount   string
}

// reserveAndAdopt puts the credit claims in Payments the way the refund
// family does after its takeover: the reservations come from the simulated
// sender first, then the family is taken over and each claim adopted.
func (j *jp33Journey) reserveAndAdopt(reservations []jp33Reservation) {
	t := j.t
	for _, r := range reservations {
		sendPaymentsMessage(t, j.a, jp33IDPrefix+"reserve-"+r.taxpayer.refund,
			paymentMessage("refund_reservation_requested", map[string]any{
				"refund_reference": r.taxpayer.refund, "amount": r.amount,
				"account_reference": r.taxpayer.party.vat.accountRef(),
			}))
	}
	drainPaymentsDelivery(t, j.a)
	family := paymentsmodule.SenderFamiliesPath + "/refund"
	journeyStatus(t, "refund family takeover", journeyCall(t, j.a, "refund family takeover",
		http.MethodPost, family+"/takeover", cast.PaymentsOfficer.Token, ""), http.StatusOK)
	for _, r := range reservations {
		adopted := journeyStepRequest(t, j.a, "adopt reserved refund", http.MethodPost, family+"/adoptions",
			cast.PaymentsOfficer.Token, paymentsmodule.SenderFamilyAdoptionRequest{Reference: r.taxpayer.refund})
		journeyStatus(t, "adopt reserved refund", adopted, http.StatusCreated)
		if claim := j.readClaim(r.taxpayer.refund); claim.State != "reserved" || claim.Amount != r.amount {
			t.Fatalf("adopted claim = %+v, want reserved %s", claim, r.amount)
		}
	}
}

func (j *jp33Journey) claimRequest(agency, amount, basis string) map[string]any {
	return map[string]any{
		"agency": agency, "amount_outstanding": amount, "basis": basis,
		"evidence_sha256": jp33EvidenceDigest,
	}
}

func (j *jp33Journey) post(path, token string, body any, key string) httpResult {
	t := j.t
	t.Helper()
	resp, err := j.a.do(t.Context(), http.MethodPost, path, token, journeyBody(t, path, body), key)
	if err != nil {
		t.Fatalf("post %s: %v", path, err)
	}
	return resp
}

func (j *jp33Journey) recordAgencyClaim(tp *jp33Taxpayer, key string) httpResult {
	body := j.claimRequest(jp33Agency, jp33AgencyClaim, jp33Basis)
	body["taxpayer_reference"] = tp.party.taxpayerRef
	return j.post(paymentsmodule.AgencyClaimsPath, cast.RefundOfficer.Token, body, key)
}

func (j *jp33Journey) decideAgencyClaim(reference, token, decision string) httpResult {
	return j.post(paymentsmodule.AgencyClaimsPath+"/"+reference+"/decision", token,
		paymentsmodule.AgencyClaimDecisionRequest{Decision: decision}, "")
}

func (j *jp33Journey) readAgencyClaim(reference string) paymentsmodule.AgencyClaim {
	t := j.t
	resp := journeyCall(t, j.a, "read agency claim", http.MethodGet,
		paymentsmodule.AgencyClaimsPath+"/"+reference, cast.PaymentsOfficer.Token, "")
	return journeyDecodeResponse[paymentsmodule.AgencyClaim](t, "read agency claim", resp, http.StatusOK)
}

// stepRecordAndApproveAgencyClaim is step 2 with its refusals and replay.
func (j *jp33Journey) stepRecordAndApproveAgencyClaim() {
	t := j.t
	j.agencyClaimRefusals()
	first := j.recordAgencyClaim(j.t1, "jp33-agency-t1")
	claim := journeyDecodeResponse[paymentsmodule.AgencyClaim](t, "record agency claim", first, http.StatusCreated)
	if claim.State != paymentsmodule.AgencyClaimStateProposed || claim.Agency != jp33Agency ||
		claim.AmountOutstanding != jp33AgencyClaim || claim.Basis != jp33Basis ||
		claim.TaxpayerReference != j.t1.party.taxpayerRef || claim.EvidenceSHA256 != jp33EvidenceDigest {
		t.Fatalf("recorded agency claim = %+v", claim)
	}
	replay := j.recordAgencyClaim(j.t1, "jp33-agency-t1")
	if replay.Status != http.StatusCreated || string(replay.Body) != string(first.Body) {
		t.Fatalf("replayed agency claim = %d %s, want the first response %s", replay.Status, replay.Body, first.Body)
	}
	if rows := j.agencyClaimRows(); rows != 1 {
		t.Fatalf("agency claim rows after the replay = %d, want 1", rows)
	}
	own := j.decideAgencyClaim(claim.Reference, cast.RefundOfficer.Token, paymentsmodule.AgencyClaimDecisionApprove)
	jp10RequireProblem(t, "maker approves own agency claim", own, http.StatusForbidden,
		string(domain.ReasonMakerIsApprover), "")
	approved := j.decideAgencyClaim(claim.Reference, cast.RefundOfficer2.Token, paymentsmodule.AgencyClaimDecisionApprove)
	j.claim1 = journeyDecodeResponse[paymentsmodule.AgencyClaim](t, "approve agency claim", approved, http.StatusOK)
	if j.claim1.State != paymentsmodule.AgencyClaimStateActive {
		t.Fatalf("approved agency claim = %+v, want active", j.claim1)
	}
	owner := journeyCall(t, j.a, "owner reads agency claim", http.MethodGet,
		paymentsmodule.AgencyClaimsPath+"/"+claim.Reference, j.t1.party.owner, "")
	journeyProblemResponse(t, "owner reads agency claim", owner, http.StatusNotFound)
}

func (j *jp33Journey) agencyClaimRefusals() {
	t := j.t
	unknown := j.claimRequest(jp33UnlistedAgency, jp33AgencyClaim, jp33Basis)
	unknown["taxpayer_reference"] = j.t1.party.taxpayerRef
	jp10RequireProblem(t, "unlisted agency", j.post(paymentsmodule.AgencyClaimsPath, cast.RefundOfficer.Token, unknown, ""),
		http.StatusUnprocessableEntity, "agency_unknown", "/agency")
	noBasis := j.claimRequest(jp33Agency, jp33AgencyClaim, " ")
	noBasis["taxpayer_reference"] = j.t1.party.taxpayerRef
	jp10RequireProblem(t, "claim without basis", j.post(paymentsmodule.AgencyClaimsPath, cast.RefundOfficer.Token, noBasis, ""),
		http.StatusUnprocessableEntity, "basis_required", "/basis")
	if rows := j.agencyClaimRows(); rows != 0 {
		t.Fatalf("agency claim rows after refusals = %d, want 0", rows)
	}
}

func (j *jp33Journey) readClaim(reference string) paymentsmodule.RefundClaim {
	t := j.t
	t.Helper()
	resp := journeyCall(t, j.a, "read claim "+reference, http.MethodGet, jp33ClaimsRoot+reference,
		cast.RefundOfficer.Token, "")
	return journeyDecodeResponse[paymentsmodule.RefundClaim](t, "read claim "+reference, resp, http.StatusOK)
}

// approveRefund recommends the claim, refuses the maker's own decision and
// approves it as the refund approver. It returns once the approval is stored,
// before any event is delivered.
func (j *jp33Journey) approveRefund(reference string) {
	t := j.t
	recommended := j.post(jp33ClaimsRoot+reference+"/recommendation", cast.RefundOfficer.Token,
		map[string]any{"rationale": jp33Rationale}, "")
	journeyStatus(t, "recommend claim", recommended, http.StatusOK)
	vote := map[string]any{"decision": "approve", "rationale": jp33Rationale}
	same := j.post(jp33ClaimsRoot+reference+"/decision", cast.RefundOfficer.Token, vote, "")
	jp10RequireProblem(t, "maker approves own recommendation", same, http.StatusForbidden,
		string(domain.ReasonMakerIsApprover), "")
	approved := j.post(jp33ClaimsRoot+reference+"/decision", cast.RefundApprover.Token, vote, "")
	claim := journeyDecodeResponse[paymentsmodule.RefundClaim](t, "approve claim", approved, http.StatusOK)
	if claim.State != "approved" {
		t.Fatalf("approved claim = %+v", claim)
	}
}

// deliverUntil steps production delivery one pass at a time until the claim
// reaches the state, so the journey can look at the claim before the next
// event is delivered.
func (j *jp33Journey) deliverUntil(reference, state string) paymentsmodule.RefundClaim {
	t := j.t
	for range 20 {
		if claim := j.readClaim(reference); claim.State == state {
			return claim
		}
		j.a.dispatchPass(t)
	}
	t.Fatalf("claim %s did not reach %s", reference, state)
	return paymentsmodule.RefundClaim{}
}

// stepApproveRefundAndOffset is step 3: refund_ready shows the tax set-off and
// the residual, and one agency offset instruction is sent.
func (j *jp33Journey) stepApproveRefundAndOffset() {
	t := j.t
	j.approveRefund(jp33RefundT1)
	claim := j.deliverUntil(jp33RefundT1, jp33StateOffsetting)
	if claim.NetResidual != jp33ResidualT1 || len(claim.SetOffs) != 1 ||
		claim.SetOffs[0].Amount != jp33TaxSetOff || claim.VoucherNumber == "" {
		t.Fatalf("T1 claim at refund_ready = %+v, want set-off %s and residual %s", claim, jp33TaxSetOff, jp33ResidualT1)
	}
	if got := j.agencyOffsetAmounts(jp33RefundT1); len(got) != 1 || got[0] != 2000_00 {
		t.Fatalf("agency offset instructions for T1 = %v minor, want one of 200000", got)
	}
	sent := j.sentInstructions(jp33AgencyOffsetMsg)
	if len(sent) != 1 || sent[0].Reference != j.claim1.Reference {
		t.Fatalf("sent agency offset instructions = %+v, want one for %s", sent, j.claim1.Reference)
	}
	if offsets := refundLedger(t, j.a, jp33RefundT1); offsets.Payable == nil ||
		offsets.Payable.Amount != jp33ResidualT1 {
		t.Fatalf("ledger payable before the offset = %+v, want %s", offsets.Payable, jp33ResidualT1)
	}
}

// agencyOffsetAmounts reads the pinned offset plan, which no route shows.
func (j *jp33Journey) agencyOffsetAmounts(refund string) []int64 {
	t := j.t
	rows, err := j.a.services.PaymentsStore.Query(t.Context(),
		`SELECT amount_minor FROM payments.agency_offset WHERE refund_reference=$1 ORDER BY amount_minor`, refund)
	if err != nil {
		t.Fatalf("read agency offsets: %v", err)
	}
	defer rows.Close()
	var out []int64
	for rows.Next() {
		var minor int64
		if err := rows.Scan(&minor); err != nil {
			t.Fatalf("scan agency offset: %v", err)
		}
		out = append(out, minor)
	}
	return out
}

func (j *jp33Journey) sentInstructions(message string) []paymentsmodule.Instruction {
	t := j.t
	resp := journeyCall(t, j.a, "read sent instructions", http.MethodGet,
		paymentsmodule.InstructionsPath+"?state=sent", cast.PaymentsOfficer.Token, "")
	var out []paymentsmodule.Instruction
	for _, item := range journeyDecodeResponse[[]paymentsmodule.Instruction](t, "read sent instructions", resp, http.StatusOK) {
		if item.Message == message {
			out = append(out, item)
		}
	}
	return out
}

// stepOffsetAppliedAndNotice is step 4 and its replay: the ledger's answer
// leaves the claim awaiting funding for what remains, the agency claim
// satisfied, and the notice lists both deductions.
func (j *jp33Journey) stepOffsetAppliedAndNotice() {
	t := j.t
	drainPaymentsDelivery(t, j.a)
	claim := j.readClaim(jp33RefundT1)
	if claim.State != jp33StateAwaiting || claim.NetResidual != jp33PayableT1 || len(claim.SetOffs) != 1 {
		t.Fatalf("T1 claim after refund_offset_applied = %+v, want awaiting funding for %s", claim, jp33PayableT1)
	}
	agency := j.readAgencyClaim(j.claim1.Reference)
	if agency.State != paymentsmodule.AgencyClaimStateSatisfied || agency.AmountOutstanding != jp33Zero {
		t.Fatalf("agency claim after the offset = %+v, want satisfied", agency)
	}
	notice := j.setOffNotice(jp33RefundT1)
	if notice.NetResidual != jp33PayableT1 || len(notice.SetOffs) != 1 ||
		notice.SetOffs[0].Amount != jp33TaxSetOff || len(notice.AgencyOffsets) != 1 ||
		notice.AgencyOffsets[0] != (paymentsmodule.AgencyOffset{
			AgencyCode: jp33Agency, AgencyClaimReference: j.claim1.Reference,
			Amount: jp33AgencyClaim, Basis: jp33Basis,
		}) {
		t.Fatalf("refund_set_off_notified = %+v, want the tax set-off and the agency offset", notice)
	}
	ledger := refundLedger(t, j.a, jp33RefundT1)
	if ledger.Payable == nil || ledger.Payable.Amount != jp33PayableT1 || ledger.Payable.State != "raised" {
		t.Fatalf("ledger payable after the offset = %+v, want %s raised", ledger.Payable, jp33PayableT1)
	}
	if got := j.accountClosing(jp33PayableAccount); got != jp33PayableT1 {
		t.Fatalf("refund payable account before the payout = %s, want %s", got, jp33PayableT1)
	}
	j.replayOffsetApplied(claim)
}

// replayOffsetApplied delivers refund_offset_applied a second time.
func (j *jp33Journey) replayOffsetApplied(before paymentsmodule.RefundClaim) {
	t := j.t
	eventID := readJSONString(t, j.a.accountingStore,
		`SELECT event_id FROM accounting.outbox WHERE event_type=$1 AND subject=$2`,
		accountingcontract.EventType(accountingcontract.ActionRefundOffsetApplied), jp33RefundT1)
	redeliverOutboxEvent(t, j.a, j.a.accountingStore, "accounting.event_delivery", eventID)
	drainPaymentsDelivery(t, j.a)
	if rows := j.agencyOffsetAmounts(jp33RefundT1); len(rows) != 1 {
		t.Fatalf("agency offset rows after redelivery = %v, want one", rows)
	}
	after := j.readClaim(jp33RefundT1)
	if after.Revision != before.Revision || after.State != before.State || after.NetResidual != before.NetResidual {
		t.Fatalf("T1 claim after redelivery = %+v, want unchanged %+v", after, before)
	}
	if got := j.agencyClaimOutstanding(j.claim1.Reference); got != jp33Zero {
		t.Fatalf("agency claim outstanding after redelivery = %s, want %s", got, jp33Zero)
	}
}

func (j *jp33Journey) agencyClaimOutstanding(reference string) string {
	return j.readAgencyClaim(reference).AmountOutstanding
}

// setOffNotice decodes the committed notice; no route exposes its payload.
func (j *jp33Journey) setOffNotice(reference string) paymentsmodule.RefundSetOffNotified {
	t := j.t
	var raw []byte
	err := j.a.services.PaymentsStore.QueryRow(t.Context(),
		`SELECT data FROM payments.outbox WHERE event_type=$1 AND subject=$2`,
		paymentsmodule.RefundSetOffNotifiedType, reference).Scan(&raw)
	if err != nil {
		t.Fatalf("read refund_set_off_notified for %s: %v", reference, err)
	}
	var notice paymentsmodule.RefundSetOffNotified
	if err := json.Unmarshal(raw, &notice); err != nil {
		t.Fatalf("decode refund_set_off_notified: %v", err)
	}
	return notice
}

// stepFundBatchAndSettle is step 5: the payout is what remains after both
// deductions.
func (j *jp33Journey) stepFundBatchAndSettle() {
	t := j.t
	claims := map[string]any{jp33ClaimsField: []string{jp33RefundT1}}
	approver := j.post(paymentsmodule.RefundFundingsPath, cast.RefundApprover.Token, claims, "")
	jp10RequireProblem(t, "approver funds", approver, http.StatusForbidden, "approver_is_funder", "/claims")
	funded := j.post(paymentsmodule.RefundFundingsPath, cast.TreasuryOfficer.Token, claims, "")
	funding := journeyDecodeResponse[paymentsmodule.RefundFunding](t, "record funding", funded, http.StatusCreated)
	if funding.Total != jp33PayableT1 {
		t.Fatalf("funding = %+v, want total %s", funding, jp33PayableT1)
	}
	prepared := j.post(paymentsmodule.PayoutBatchesPath, cast.TreasuryOfficer.Token, claims, "")
	batch := journeyDecodeResponse[paymentsmodule.PayoutBatch](t, "prepare batch", prepared, http.StatusCreated)
	if batch.InstructionCount != 1 || batch.Total != jp33PayableT1 ||
		batch.Instructions[0].ClaimReference != jp33RefundT1 || batch.Instructions[0].Amount != jp33PayableT1 {
		t.Fatalf("prepared batch = %+v, want one instruction for %s", batch, jp33PayableT1)
	}
	j.paidAmount = batch.Instructions[0].Amount
	path := paymentsmodule.PayoutBatchesPath + "/" + batch.Reference + "/signature"
	own := j.post(path, cast.TreasuryOfficer.Token, nil, "")
	jp10RequireProblem(t, "preparer signs", own, http.StatusForbidden, "preparer_is_releaser", "/released_by")
	signed := j.post(path, cast.TreasuryOfficer2.Token, nil, "")
	journeyDecodeResponse[paymentsmodule.PayoutBatch](t, "sign batch", signed, http.StatusOK)
	status := pain002Status(j.a.pack, pain002Spec{
		MessageID: "JP33-STATUS-1", CreatedOn: j.a.clock.Now().UTC().Format("2006-01-02T15:04:05Z"),
		OriginalMessageID: batch.Reference,
		Lines: []paymentFileLine{{
			Reference: jp33RefundT1, AmountMinor: 10500_00,
			ValueOn: j.a.clock.Now().UTC().Format("2006-01-02"), Status: jp33StatusAccepted,
		}},
	})
	loaded := journeyDecodeResponse[paymentsmodule.PayoutStatusFile](t, "load status file",
		j.a.doStatusFile(t, status), http.StatusCreated)
	if !loaded.Applied {
		t.Fatalf("status file = %+v, want applied", loaded)
	}
	drainPaymentsDelivery(t, j.a)
	if claim := j.readClaim(jp33RefundT1); claim.State != jp33StatePaid {
		t.Fatalf("T1 claim after settlement = %+v, want paid", claim)
	}
	j.assertSettledNotice()
}

func (j *jp33Journey) assertSettledNotice() {
	t := j.t
	var raw []byte
	err := j.a.services.PaymentsStore.QueryRow(t.Context(),
		`SELECT data FROM payments.outbox WHERE event_type=$1 AND subject=$2`,
		paymentsmodule.RefundSettledNotifiedType, jp33RefundT1).Scan(&raw)
	if err != nil {
		t.Fatalf("read refund settled notice: %v", err)
	}
	var notice paymentsmodule.RefundSettledNotified
	if err := json.Unmarshal(raw, &notice); err != nil {
		t.Fatalf("decode refund settled notice: %v", err)
	}
	if notice.ApprovedAmount != jp33ApprovedT1 || notice.AmountPaid != jp33PayableT1 ||
		len(notice.SetOffs) != 1 || notice.SetOffs[0].Amount != jp33TaxSetOff ||
		len(notice.AgencyOffsets) != 1 || notice.AgencyOffsets[0].Amount != jp33AgencyClaim ||
		notice.AgencyOffsets[0].Basis != jp33Basis {
		t.Fatalf("settlement notice = %+v", notice)
	}
}

// stepSmallRefundConsumedByClaim is step 6: a refund smaller than the claim is
// taken whole and the claim keeps the rest.
func (j *jp33Journey) stepSmallRefundConsumedByClaim() {
	t := j.t
	created := journeyDecodeResponse[paymentsmodule.AgencyClaim](t, "record agency claim for T2",
		j.recordAgencyClaim(j.t2, "jp33-agency-t2"), http.StatusCreated)
	approved := j.decideAgencyClaim(created.Reference, cast.RefundOfficer2.Token, paymentsmodule.AgencyClaimDecisionApprove)
	j.claim2 = journeyDecodeResponse[paymentsmodule.AgencyClaim](t, "approve agency claim for T2", approved, http.StatusOK)
	j.approveRefund(jp33RefundT2)
	drainPaymentsDelivery(t, j.a)
	claim := j.readClaim(jp33RefundT2)
	if claim.State != jp33StateSettled || claim.NetResidual != jp33Zero || len(claim.SetOffs) != 0 {
		t.Fatalf("T2 claim after the offset = %+v, want settled by set-off with no residual", claim)
	}
	agency := j.readAgencyClaim(j.claim2.Reference)
	if agency.State != paymentsmodule.AgencyClaimStateActive || agency.AmountOutstanding != jp33AgencyLeft {
		t.Fatalf("T2 agency claim = %+v, want active with %s outstanding", agency, jp33AgencyLeft)
	}
	notice := j.setOffNotice(jp33RefundT2)
	if len(notice.AgencyOffsets) != 1 || notice.AgencyOffsets[0].Amount != jp33ApprovedT2 {
		t.Fatalf("T2 notice = %+v, want one agency offset of %s", notice, jp33ApprovedT2)
	}
}

// assertLedger is the ledger check: the ledger's journals and accounts agree
// with Payments to the cent. One journal per claim moved the offset from the
// refund payable to the agency's payable, the payable is empty after the
// payout, and set-offs, offsets and the amount paid sum to the approved amount.
func (j *jp33Journey) assertLedger() {
	t := j.t
	t1 := refundLedger(t, j.a, jp33RefundT1)
	if t1.Payable == nil || t1.Payable.Amount != jp33PayableT1 || t1.Payable.State != "settled" ||
		len(t1.SetOffs) != 1 || t1.SetOffs[0].Amount != jp33TaxSetOff {
		t.Fatalf("T1 ledger = %+v, want %s settled after a %s set-off", t1, jp33PayableT1, jp33TaxSetOff)
	}
	if got := j.accountClosing(jp33PayableAccount); got != jp33Zero {
		t.Fatalf("refund payable account after the payout = %s, want %s", got, jp33Zero)
	}
	agencyClosing, moved := j.agencyJournals()
	if agencyClosing != jp33AgencyPayables {
		t.Fatalf("agency payable account = %s, want %s", agencyClosing, jp33AgencyPayables)
	}
	if moved[j.claim1.Reference] != jp33AgencyClaim || moved[j.claim2.Reference] != jp33ApprovedT2 || len(moved) != 2 {
		t.Fatalf("agency offset journals = %v, want %s and %s", moved, jp33AgencyClaim, jp33ApprovedT2)
	}
	paid := j.minor(j.paidAmount) + j.minor(moved[j.claim1.Reference])
	for _, line := range t1.SetOffs {
		paid += j.minor(line.Amount)
	}
	if paid != j.minor(jp33ApprovedT1) {
		t.Fatalf("set-offs, offsets and the amount paid sum to %d minor, want %s", paid, jp33ApprovedT1)
	}
}

func (j *jp33Journey) minor(amount string) int64 {
	value, err := j.a.pack.Money(amount)
	if err != nil {
		j.t.Fatalf("parse %q: %v", amount, err)
	}
	return value.MinorUnits()
}

// inquiry reads one ledger account for the current month after the period
// totals catch up with every journal.
func (j *jp33Journey) inquiry(code string) inquiryResponse {
	t := j.t
	worker, err := accounting.NewJobWorker(t.Context(), j.a.accountingStore, j.a.clock)
	if err != nil {
		t.Fatalf("ledger worker: %v", err)
	}
	if err := worker.ExtendPeriodTotals(t.Context(), j.a.pack); err != nil {
		t.Fatalf("extend period totals: %v", err)
	}
	path := "/api/v1/ledger-accounts/" + code + "/ledger?journals=true&period=" +
		j.a.clock.Now().UTC().Format(jp33MonthLayout)
	resp := journeyCall(t, j.a, "ledger inquiry "+code, http.MethodGet, path, cast.LedgerMaker.Token, "")
	return journeyDecodeResponse[inquiryResponse](t, "ledger inquiry "+code, resp, http.StatusOK)
}

func (j *jp33Journey) accountClosing(code string) string {
	months := j.inquiry(code).Months
	return months[len(months)-1].Closing
}

// agencyJournals returns the agency payable's closing balance and, for each
// agency claim, the amount its journal moved from the refund payable to the
// agency's payable.
func (j *jp33Journey) agencyJournals() (string, map[string]string) {
	t := j.t
	agency := j.inquiry(jp33AgencyAccount)
	moved := make(map[string]string, len(agency.Journals))
	for _, journal := range agency.Journals {
		resp := journeyCall(t, j.a, "read journal", http.MethodGet,
			"/api/v1/journals/"+journal.Reference, cast.LedgerMaker.Token, "")
		view := journeyDecodeResponse[jp33JournalView](t, "read journal", resp, http.StatusOK)
		if len(view.Entries) != 1 || view.Entries[0].Kind != "refund_agency_offset" ||
			len(view.Entries[0].Lines) != 2 {
			t.Fatalf("agency journal %s = %+v, want one refund_agency_offset entry", journal.Reference, view)
		}
		entry := view.Entries[0]
		debit, credit := entry.Lines[0], entry.Lines[1]
		if debit.LedgerAccount != jp33PayableAccount || debit.Side != "debit" ||
			credit.LedgerAccount != jp33AgencyAccount || credit.Side != "credit" || debit.Amount != credit.Amount {
			t.Fatalf("agency journal %s lines = %+v, want payable debit and agency credit", journal.Reference, entry.Lines)
		}
		moved[entry.BusinessReference] = debit.Amount
	}
	return agency.Months[len(agency.Months)-1].Closing, moved
}
