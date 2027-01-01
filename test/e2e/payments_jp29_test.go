package e2e

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/accounting"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/paymentcontract"
	paymentsmodule "github.com/mtjikuzu/civiclevy/internal/payments"
)

const (
	jp29Label         = "paymentsjp29"
	jp29DayTwenty     = "2026-12-20"
	jp29InvoiceDay    = "2026-12-19"
	jp29StaleDay      = "2026-09-16"
	jp29Residency     = "non_resident"
	jp29LicenceEnd    = "2028-12-31"
	jp29EvidenceHash  = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	jp29StatusCreated = "2026-12-20T12:00:00Z"
	jp29Accepted      = "ACSC"
	jp29PaidMessage   = "tourist_refund_paid"
	jp29AmountA       = "240.00"
	jp29AmountB       = "8000.00"
	jp29AmountC       = "600.00"
	jp29AmountD       = "100.00"
	jp29AmountE       = "200.00"
	jp29AmountF       = "300.00"
	jp29AmountSmall   = "100.00"
	jp29AmountTotal   = "600.00"
	jp29StatePointer  = "/state"
	jp29RolesPointer  = "/roles"
	jp29ClaimsPointer = "/claims"
	jp29ReasonNotYet  = "exit_not_validated"
	jp29ReasonPaid    = "claim_already_paid"
	jp29ReasonCap     = "cash_cap_exceeded"
	jp29ReasonCode    = "verification_code_invalid"
	jp29StepPayout    = "record payout"
	jp29StepBatch     = "prepare payout batch"
	jp29StepSign      = "sign payout batch"
	jp29StepReimburse = "request reimbursement"
	jp29StepExit      = "exit check"
	jp29StepInspect   = "record inspection"
	jp29AccountField  = "payout_account_reference"
	jp29EvidenceField = "evidence_sha256"
	jp29RefundsBank   = "refunds"
	jp29PaidEventSQL  = `SELECT count(*) FROM payments.outbox WHERE event_type = $1 AND subject = $2`
	jp29PaidEventID   = `SELECT event_id FROM payments.outbox WHERE event_type = $1 AND subject = $2`
)

// jp29Spec is one claim the journey issues.
type jp29Spec struct {
	Name       string
	Token      string
	Mode       string
	InvoiceDay string
	Amount     string
}

type jp29Claim struct {
	Reference string
	Code      string
	Amount    string
}

type jp29Journey struct {
	party   *a1sParty
	holder  string
	t       *testing.T
	a       *app
	seller  string
	account string
	claims  map[string]jp29Claim
}

// jp29Specs lists claims A to G, the never-checked claim H and the claim X
// that belongs to the second operator.
func jp29Specs() []jp29Spec {
	po, op1 := cast.PaymentsOfficer.Token, cast.RefundOperator.Token
	return []jp29Spec{
		{"A", po, countrypack.TouristRefundPayoutBankTransfer, jp29InvoiceDay, jp29AmountA},
		{"B", po, countrypack.TouristRefundPayoutCard, jp29InvoiceDay, jp29AmountB},
		{"C", po, countrypack.TouristRefundPayoutCashDesk, jp29InvoiceDay, jp29AmountC},
		{"D", op1, countrypack.TouristRefundPayoutOperator, jp29InvoiceDay, jp29AmountD},
		{"E", op1, countrypack.TouristRefundPayoutOperator, jp29InvoiceDay, jp29AmountE},
		{"F", op1, countrypack.TouristRefundPayoutOperator, jp29InvoiceDay, jp29AmountF},
		{"G", po, countrypack.TouristRefundPayoutBankTransfer, jp29StaleDay, jp29AmountSmall},
		{"H", op1, countrypack.TouristRefundPayoutOperator, jp29InvoiceDay, jp29AmountSmall},
		{"X", cast.RefundOperator2.Token, countrypack.TouristRefundPayoutOperator,
			jp29InvoiceDay, jp29AmountSmall},
	}
}

func newJP29Journey(t *testing.T) *jp29Journey {
	t.Helper()
	a := startPaymentsApp(t, jp29Label, nil)
	party := a1sRegisterIndividual(t, a)
	a.dispatchPass(t)
	j := &jp29Journey{
		t: t, a: a, claims: map[string]jp29Claim{},
		seller: readJSONString(t, a.store,
			`SELECT fin FROM type_registration WHERE reference = $1`, party.vat.reference),
	}
	for _, token := range []string{cast.RefundOperator.Token, cast.RefundOperator2.Token} {
		j.registerOperator(token)
	}
	holder := readJSONString(t, a.store, `SELECT p.display_name FROM party p
		JOIN taxpayer t ON t.party = p.reference WHERE t.reference = $1`, party.taxpayerRef)
	j.party, j.holder = party, holder
	j.account = jp12CreatePayout(t, a, party.owner, party.taxpayerRef, holder, 1)
	j.verifyPayoutAccount()
	for _, spec := range jp29Specs() {
		j.claims[spec.Name] = j.issue(spec)
	}
	a.clock.Set(time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC))
	return j
}

func (j *jp29Journey) registerOperator(token string) {
	j.t.Helper()
	resp := journeyStepRequest(j.t, j.a, "register operator", http.MethodPost,
		paymentsmodule.RefundOperatorsPath, cast.PaymentsOfficer.Token,
		paymentsmodule.CreateRefundOperatorRequest{
			Principal: "principal-" + token, LicenceNumber: "LIC-" + token,
			LicenceValidUntil: jp29LicenceEnd, BondAmount: "1000.00",
			BondExpiresOn: jp29LicenceEnd, Commission: "0.05",
		})
	journeyStatus(j.t, "register operator", resp, http.StatusCreated)
}

// verifyPayoutAccount runs the two-person check: the same officer is refused
// before a second one confirms.
func (j *jp29Journey) verifyPayoutAccount() {
	j.t.Helper()
	path := paymentsmodule.PayoutAccountsPath + "/" + j.account + "/verification"
	letter := paymentsmodule.PayoutAccountVerificationRequest{
		Method: "bank_letter", EvidenceSHA256: strings.Repeat("a", 64),
	}
	journeyStatus(j.t, "record payout letter", journeyStepRequest(j.t, j.a, "record payout letter",
		http.MethodPost, path, cast.PaymentsOfficer.Token, letter), http.StatusOK)
	letter.Decision = paymentsmodule.PayoutAccountStateVerified
	same := journeyStepRequest(j.t, j.a, "same officer confirms", http.MethodPost, path,
		cast.PaymentsOfficer.Token, letter)
	journeyProblem(j.t, "same officer confirms", same, http.StatusForbidden)
	confirmed := journeyDecodeResponse[paymentsmodule.PayoutAccount](j.t, "confirm payout letter",
		journeyStepRequest(j.t, j.a, "confirm payout letter", http.MethodPost, path,
			cast.PaymentsOfficer2.Token, letter), http.StatusOK)
	requireJourneyEqual(j.t, "payout account state", confirmed.State, paymentsmodule.PayoutAccountStateVerified)
}

func (j *jp29Journey) issue(spec jp29Spec) jp29Claim {
	j.t.Helper()
	step := "issue claim " + spec.Name
	body := journeyBody(j.t, step, map[string]any{
		"traveller_document": "TRAVEL-" + spec.Name,
		"planned_departure":  jp29DayTwenty,
		"payout_mode":        spec.Mode,
		"invoices": []any{map[string]any{
			"seller_registration": j.seller, "invoice_number": "JP29-" + spec.Name,
			"invoice_day": spec.InvoiceDay, "spend": spec.Amount, "vat": spec.Amount,
		}},
	})
	claim := journeyDecodeResponse[paymentsmodule.TouristClaim](j.t, step,
		journeyCall(j.t, j.a, step, http.MethodPost, paymentsmodule.TouristClaimsPath, spec.Token, body),
		http.StatusCreated)
	requireJourneyEqual(j.t, step+" state", claim.State, paymentsmodule.TouristClaimStateIssued)
	return jp29Claim{Reference: claim.Reference, Code: claim.VerificationCode, Amount: spec.Amount}
}

func (j *jp29Journey) refused(step string, resp httpResult, status int, pointer, reason string) {
	j.t.Helper()
	problem := journeyProblemResponse(j.t, step, resp, status)
	for _, issue := range problem.Errors {
		if issue.Pointer == pointer && issue.Reason == reason {
			return
		}
	}
	j.t.Fatalf("%s: errors = %+v, want %s at %s", step, problem.Errors, reason, pointer)
}

func (j *jp29Journey) exitCheck(token, name, code string) httpResult {
	j.t.Helper()
	body := journeyBody(j.t, jp29StepExit, map[string]any{
		"verification_code": code, "residency_rule": jp29Residency,
	})
	path := paymentsmodule.TouristClaimsPath + "/" + j.claims[name].Reference + "/exit-checks"
	return journeyCall(j.t, j.a, jp29StepExit, http.MethodPost, path, token, body)
}

func (j *jp29Journey) validateExit(name string) paymentsmodule.TouristClaim {
	j.t.Helper()
	return journeyDecodeResponse[paymentsmodule.TouristClaim](j.t, jp29StepExit,
		j.exitCheck(cast.CustomsOfficer.Token, name, j.claims[name].Code), http.StatusOK)
}

func (j *jp29Journey) payout(name string, body map[string]any) httpResult {
	j.t.Helper()
	path := paymentsmodule.TouristClaimsPath + "/" + j.claims[name].Reference + "/payout"
	return journeyCall(j.t, j.a, jp29StepPayout, http.MethodPost, path, cast.PaymentsOfficer.Token,
		journeyBody(j.t, jp29StepPayout, body))
}

func (j *jp29Journey) readClaim(name string) paymentsmodule.TouristClaim {
	j.t.Helper()
	path := paymentsmodule.TouristClaimsPath + "/" + j.claims[name].Reference
	return journeyDecodeResponse[paymentsmodule.TouristClaim](j.t, "read claim "+name,
		journeyCall(j.t, j.a, "read claim "+name, http.MethodGet, path, cast.PaymentsOfficer.Token, ""),
		http.StatusOK)
}

func (j *jp29Journey) requireState(name, want string) {
	j.t.Helper()
	requireJourneyEqual(j.t, "claim "+name+" state", j.readClaim(name).State, want)
}

// TestJP29ValidateExitAndPayEachMode follows tourist claims from the customs
// exit check to payment by bank transfer, card, cash desk and operator
// reimbursement, and then compares the ledger with what Payments shows.
func TestJP29ValidateExitAndPayEachMode(t *testing.T) {
	t.Parallel()
	j := newJP29Journey(t)
	j.validateExitByCode()
	j.inspectHighValueClaim()
	j.payBankTransferByBatch()
	j.payCardAndCashDesk()
	j.reimburseOperator()
	j.expireStaleClaims()
	j.ledgerAgreesWithPayments()
}

// Step 1, with the wrong code, the operator and the outside-window refusals.
func (j *jp29Journey) validateExitByCode() {
	j.t.Helper()
	j.refused("wrong code", j.exitCheck(cast.CustomsOfficer.Token, "A", "WRONG-CODE"),
		http.StatusUnprocessableEntity, "/verification_code", jp29ReasonCode)
	j.refused("operator exit check", j.exitCheck(cast.RefundOperator.Token, "A", j.claims["A"].Code),
		http.StatusForbidden, jp29RolesPointer, "operator_cannot_validate")
	j.requireState("A", paymentsmodule.TouristClaimStateIssued)
	validated := j.validateExit("A")
	requireJourneyEqual(j.t, "A after exit check", validated.State, paymentsmodule.TouristClaimStateExitValidated)
	j.refused("stale purchase", j.exitCheck(cast.CustomsOfficer.Token, "G", j.claims["G"].Code),
		http.StatusConflict, "/departure", "departure_outside_window")
	j.requireState("G", paymentsmodule.TouristClaimStateRejectedBorder)
}

// Step 2: a high value claim waits for its inspection.
func (j *jp29Journey) inspectHighValueClaim() {
	j.t.Helper()
	checked := j.validateExitState("B")
	requireJourneyEqual(j.t, "B after exit check", checked, paymentsmodule.TouristClaimStateInspectionRequired)
	j.refused("payout before inspection", j.payout("B", map[string]any{jp29EvidenceField: jp29EvidenceHash}),
		http.StatusConflict, jp29StatePointer, "inspection_pending")
	path := paymentsmodule.TouristClaimsPath + "/" + j.claims["B"].Reference + "/inspection"
	passed := journeyDecodeResponse[paymentsmodule.TouristClaim](j.t, jp29StepInspect,
		journeyCall(j.t, j.a, jp29StepInspect, http.MethodPost, path, cast.CustomsOfficer.Token,
			journeyBody(j.t, jp29StepInspect, map[string]any{"decision": "passed"})), http.StatusOK)
	requireJourneyEqual(j.t, "B after inspection", passed.State, paymentsmodule.TouristClaimStateExitValidated)
}

func (j *jp29Journey) validateExitState(name string) string {
	j.t.Helper()
	return journeyDecodeResponse[paymentsmodule.TouristClaim](j.t, jp29StepExit,
		j.exitCheck(cast.CustomsOfficer.Token, name, j.claims[name].Code), http.StatusOK).State
}

func (j *jp29Journey) prepareBatch(preparer string, refs ...string) paymentsmodule.PayoutBatch {
	j.t.Helper()
	return journeyDecodeResponse[paymentsmodule.PayoutBatch](j.t, jp29StepBatch,
		journeyStepRequest(j.t, j.a, jp29StepBatch, http.MethodPost, paymentsmodule.PayoutBatchesPath,
			preparer, map[string]any{"claims": refs}), http.StatusCreated)
}

func (j *jp29Journey) signBatch(reference, officer string) httpResult {
	j.t.Helper()
	return journeyStepRequest(j.t, j.a, jp29StepSign, http.MethodPost,
		paymentsmodule.PayoutBatchesPath+"/"+reference+"/signature", officer, nil)
}

// Step 3: the payout joins a batch, a second officer signs and the status
// file settles it.
func (j *jp29Journey) payBankTransferByBatch() {
	j.t.Helper()
	j.refused("payout of a claim never checked", j.payout("H", map[string]any{
		jp29AccountField: j.account}), http.StatusConflict, jp29StatePointer, jp29ReasonNotYet)
	queued := journeyDecodeResponse[paymentsmodule.TouristClaim](j.t, jp29StepPayout,
		j.payout("A", map[string]any{jp29AccountField: j.account}), http.StatusOK)
	requireJourneyEqual(j.t, "A after payout request", queued.State, paymentsmodule.TouristClaimStatePayoutQueued)
	batch := j.prepareBatch(cast.TreasuryOfficer.Token, j.claims["A"].Reference)
	requireJourneyEqual(j.t, "batch total", batch.Total, jp29AmountA)
	j.refused("preparer signs", j.signBatch(batch.Reference, cast.TreasuryOfficer.Token),
		http.StatusForbidden, "/released_by", "preparer_is_releaser")
	released := journeyDecodeResponse[paymentsmodule.PayoutBatch](j.t, jp29StepSign,
		j.signBatch(batch.Reference, cast.TreasuryOfficer2.Token), http.StatusOK)
	requireJourneyEqual(j.t, "released batch", released.State, paymentsmodule.PayoutBatchStateReleased)
	j.requireState("A", paymentsmodule.TouristClaimStatePayoutQueued)
	j.settleByStatusFile(released)
	j.requireState("A", paymentsmodule.TouristClaimStatePaid)
	j.refused("second payout of A", j.payout("A", map[string]any{jp29AccountField: j.account}),
		http.StatusConflict, jp29StatePointer, jp29ReasonPaid)
	j.assertPaidAnnouncements("A")
}

func (j *jp29Journey) settleByStatusFile(batch paymentsmodule.PayoutBatch) {
	j.t.Helper()
	line := paymentFileLine{
		Reference: batch.Instructions[0].EndToEndID, AmountMinor: 24000,
		ValueOn: jp29DayTwenty, Status: jp29Accepted,
	}
	content := pain002Status(j.a.pack, pain002Spec{
		MessageID: "JP29-STATUS-1", CreatedOn: jp29StatusCreated,
		OriginalMessageID: batch.Reference, Lines: []paymentFileLine{line},
	})
	file := journeyDecodeResponse[paymentsmodule.PayoutStatusFile](j.t, "load status file",
		j.a.doStatusFile(j.t, content), http.StatusCreated)
	if !file.Applied {
		j.t.Fatalf("status file was not applied: %+v", file)
	}
	again := j.a.doStatusFile(j.t, content)
	j.refused("status file again", again, http.StatusConflict, "/file", "status_file_already_loaded")
}

// assertPaidAnnouncements requires one tourist_refund_paid message and one
// tourist_claim_paid event for the claim.
func (j *jp29Journey) assertPaidAnnouncements(name string) {
	j.t.Helper()
	reference := j.claims[name].Reference
	for _, eventType := range []string{
		paymentcontract.TypePrefix + jp29PaidMessage, paymentsmodule.TouristClaimPaidType,
	} {
		requireJourneyEqual(j.t, name+" "+eventType,
			readJSONCount(j.t, j.a.services.PaymentsStore, jp29PaidEventSQL, eventType, reference), int64(1))
	}
}

// Step 4 and the cash cap: a card credit is confirmed at once, and a cash
// payout above the cap is refused.
func (j *jp29Journey) payCardAndCashDesk() {
	j.t.Helper()
	paid := journeyDecodeResponse[paymentsmodule.TouristClaim](j.t, jp29StepPayout,
		j.payout("B", map[string]any{jp29EvidenceField: jp29EvidenceHash}), http.StatusOK)
	requireJourneyEqual(j.t, "B after card credit", paid.State, paymentsmodule.TouristClaimStatePaid)
	j.assertPaidAnnouncements("B")
	requireJourneyEqual(j.t, "C after exit check", j.validateExitState("C"),
		paymentsmodule.TouristClaimStateExitValidated)
	j.refused("cash above the cap", j.payout("C", map[string]any{jp29EvidenceField: jp29EvidenceHash}),
		http.StatusConflict, "/amount", jp29ReasonCap)
	j.requireState("C", paymentsmodule.TouristClaimStateExitValidated)
}

func (j *jp29Journey) reimburse(token string, refs ...string) httpResult {
	j.t.Helper()
	return journeyStepRequest(j.t, j.a, jp29StepReimburse, http.MethodPost,
		paymentsmodule.OperatorReimbursementsPath, token,
		paymentsmodule.CreateOperatorReimbursementRequest{PayoutAccountReference: j.account, Claims: refs})
}

func (j *jp29Journey) batchCount() int {
	j.t.Helper()
	list := journeyDecodeResponse[[]paymentsmodule.PayoutBatchSummary](j.t, "list payout batches",
		journeyCall(j.t, j.a, "list payout batches", http.MethodGet, paymentsmodule.PayoutBatchesPath,
			cast.TreasuryOfficer.Token, ""), http.StatusOK)
	return len(list)
}

// Step 5: one instruction carries the three claims of the operator.
func (j *jp29Journey) prepareOperatorReimbursement() paymentsmodule.OperatorReimbursement {
	j.t.Helper()
	for _, name := range []string{"D", "E", "F"} {
		requireJourneyEqual(j.t, name+" after exit check", j.validateExitState(name),
			paymentsmodule.TouristClaimStateExitValidated)
	}
	op1, d, e, f := cast.RefundOperator.Token, j.claims["D"].Reference, j.claims["E"].Reference,
		j.claims["F"].Reference
	batches := j.batchCount()
	j.refused("unvalidated claim listed", j.reimburse(op1, d, j.claims["H"].Reference),
		http.StatusConflict, jp29ClaimsPointer+"/1", jp29ReasonNotYet)
	j.refused("other operator's claim listed", j.reimburse(op1, d, j.claims["X"].Reference),
		http.StatusForbidden, jp29ClaimsPointer+"/1", "not_claim_operator")
	requireJourneyEqual(j.t, "batches after refused requests", j.batchCount(), batches)
	j.requireState("D", paymentsmodule.TouristClaimStateExitValidated)

	created := journeyDecodeResponse[paymentsmodule.OperatorReimbursement](j.t, jp29StepReimburse,
		j.reimburse(op1, d, e, f), http.StatusCreated)
	requireJourneyEqual(j.t, "reimbursement total", created.Total, jp29AmountTotal)
	requireJourneyEqual(j.t, "reimbursement state", created.State, paymentsmodule.OperatorReimbursementStatePending)
	return created
}

func (j *jp29Journey) releaseOperatorReimbursement(created paymentsmodule.OperatorReimbursement) {
	j.t.Helper()
	released := journeyDecodeResponse[paymentsmodule.PayoutBatch](j.t, jp29StepSign,
		j.signBatch(created.PayoutBatchReference, cast.TreasuryOfficer2.Token), http.StatusOK)
	if len(released.Instructions) != 1 || released.Instructions[0].Amount != jp29AmountTotal ||
		released.Instructions[0].State != paymentsmodule.PayoutInstructionStateSent {
		j.t.Fatalf("released reimbursement batch = %+v, want one sent instruction of %s",
			released, jp29AmountTotal)
	}
}

func (j *jp29Journey) reimburseOperator() {
	j.t.Helper()
	j.releaseOperatorReimbursement(j.prepareOperatorReimbursement())
	for _, name := range []string{"D", "E", "F"} {
		j.requireState(name, paymentsmodule.TouristClaimStatePaid)
		j.assertPaidAnnouncements(name)
	}
	j.refused("reimbursement of paid claims", j.reimburse(cast.RefundOperator.Token, j.claims["D"].Reference), http.StatusConflict,
		jp29ClaimsPointer+"/0", jp29ReasonPaid)
}

// Step 6: claims still waiting past the window expire and nothing else moves.
func (j *jp29Journey) expireStaleClaims() {
	j.t.Helper()
	j.a.clock.Set(time.Date(2027, 3, 22, 12, 0, 0, 0, time.UTC))
	job := paymentsmodule.TouristExpiry{Store: j.a.services.PaymentsStore, Pack: j.a.pack, Clock: j.a.clock}
	if err := job.RunDaily(j.t.Context(), "jp29"); err != nil {
		j.t.Fatalf("run tourist expiry: %v", err)
	}
	for _, name := range []string{"H", "X"} {
		j.requireState(name, paymentsmodule.TouristClaimStateExpired)
	}
	for _, name := range []string{"A", "B", "D", "E", "F"} {
		j.requireState(name, paymentsmodule.TouristClaimStatePaid)
	}
	j.requireState("C", paymentsmodule.TouristClaimStateExitValidated)
	j.requireState("G", paymentsmodule.TouristClaimStateRejectedBorder)
}

type jp29JournalView struct {
	Entries []struct {
		Kind              string `json:"kind"`
		BusinessReference string `json:"business_reference"`
		Lines             []struct {
			Side        string `json:"side"`
			Amount      string `json:"amount"`
			BankAccount string `json:"bank_account"`
		} `json:"lines"`
	} `json:"entries"`
}

// ledgerTouristRefunds reads the tourist refund journals through the ledger's
// cash journal of the refund account, keyed by claim.
func (j *jp29Journey) ledgerTouristRefunds() map[string][]string {
	j.t.Helper()
	path := strings.Replace(accounting.CashJournalPath, "{bank_account}", jp29RefundsBank, 1)
	cash := journeyDecodeResponse[struct {
		Lines []struct {
			Journal string `json:"journal_reference"`
		} `json:"lines"`
	}](j.t, "refund cash journal", journeyCall(j.t, j.a, "refund cash journal", http.MethodGet, path,
		cast.TreasuryOfficer.Token, ""), http.StatusOK)
	out := map[string][]string{}
	for _, line := range cash.Lines {
		j.collectTouristRefunds(line.Journal, out)
	}
	return out
}

// collectTouristRefunds adds the refund account credits of one journal's
// tourist refund entries to out.
func (j *jp29Journey) collectTouristRefunds(journal string, out map[string][]string) {
	j.t.Helper()
	detail := journeyDecodeResponse[jp29JournalView](j.t, "read journal", journeyCall(j.t, j.a,
		"read journal", http.MethodGet, "/api/v1/journals/"+journal, cast.TreasuryOfficer.Token, ""),
		http.StatusOK)
	for _, entry := range detail.Entries {
		if entry.Kind != accounting.TouristRefundKind {
			continue
		}
		for _, posting := range entry.Lines {
			if posting.Side == "credit" && posting.BankAccount == jp29RefundsBank {
				out[entry.BusinessReference] = append(out[entry.BusinessReference], posting.Amount)
			}
		}
	}
}

// ledgerAgreesWithPayments compares the ledger's tourist refund journals with
// the amounts Payments shows, to the cent, and replays A's message.
func (j *jp29Journey) ledgerAgreesWithPayments() {
	j.t.Helper()
	drainPaymentsDelivery(j.t, j.a)
	before := j.ledgerTouristRefunds()
	eventID := readJSONString(j.t, j.a.services.PaymentsStore, jp29PaidEventID,
		paymentcontract.TypePrefix+jp29PaidMessage, j.claims["A"].Reference)
	redeliverOutboxEvent(j.t, j.a, j.a.services.PaymentsStore, "payments.event_delivery", eventID)
	drainPaymentsDelivery(j.t, j.a)
	after := j.ledgerTouristRefunds()
	requireJourneyEqual(j.t, "journals for A after the replay", len(after[j.claims["A"].Reference]), 1)
	requireJourneyEqual(j.t, "claims with a journal after the replay", len(after), len(before))
	for _, name := range []string{"A", "B", "D", "E", "F"} {
		want := j.readClaim(name).Invoices[0].VAT
		got := after[j.claims[name].Reference]
		requireJourneyEqual(j.t, "journals for "+name, len(got), 1)
		requireJourneyEqual(j.t, "journal amount for "+name, got[0], want)
	}
	requireJourneyEqual(j.t, "claims with a journal", len(after), 5)
	requireJourneyEqual(j.t, "operator journals total", j.sum(
		after[j.claims["D"].Reference][0], after[j.claims["E"].Reference][0], after[j.claims["F"].Reference][0]),
		jp29AmountTotal)
}

func (j *jp29Journey) sum(amounts ...string) string {
	j.t.Helper()
	var total int64
	for _, amount := range amounts {
		money, err := j.a.pack.Money(amount)
		if err != nil {
			j.t.Fatalf("parse %s: %v", amount, err)
		}
		total += money.MinorUnits()
	}
	money, err := domain.NewMoney(j.a.pack.Currency, j.a.pack.FractionalDigits, total)
	if err != nil {
		j.t.Fatalf("format total: %v", err)
	}
	return money.String()
}
