package e2e

import (
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/accounting"
	"github.com/mtjikuzu/civiclevy/internal/accounting/acctest"
	"github.com/mtjikuzu/civiclevy/internal/api"
	paymentsmodule "github.com/mtjikuzu/civiclevy/internal/payments"
)

const (
	jp09VATAmount          = "500.00"
	jp09ClaimAmount        = "300.00"
	jp09DeferredAmount     = "400.00"
	jp09ZeroAmount         = "0.00"
	jp09SmallAmount        = "10.00"
	jp09ReservedAfterClaim = "200.00"
	jp09HeaderLocation     = "Location"
	jp09ReservationActive  = "active"
	jp09InstructionReserve = "refund_reservation_requested"
	jp09InstructionCancel  = "refund_cancelled"
	jp09StepDraft          = "draft adjustment"
	jp09StepRegisterAgent  = "register representative agent"
	jp09StepOfferMandate   = "offer limited mandate"
	jp09StepVerification   = "record verification outcome"
	jp09StepRecommend      = "recommend claim"
	jp09StepApprove        = "approve claim"
	jp09ClaimPathPrefix    = "/api/v1/refund-claims/"
	jp09AccountsPath       = "/api/v1/taxpayer-accounts/"
	jp09TaxpayersPath      = "/api/v1/taxpayers/"
	jp09ClaimsSuffix       = "/refund-claims"
	jp09AdjustmentsSuffix  = "/adjustments"
	jp09RequestsPrefix     = "/api/v1/accounting-requests/"
	jp09SubmissionSuffix   = "/submission"
	jp09WithdrawalSuffix   = "/withdrawal"
	jp09InstructionsPath   = "/api/v1/payment-instructions?state="
	jp09ReasonLock         = "journal_lock_active"
	jp09ReasonClaimOpen    = "claim_already_open"
	jp09ReasonNetCeiling   = "amount_above_refundable_credit"
	jp09ReasonReservable   = "amount_above_reservable_credit"
	jp09ReasonFloor        = "below_refund_floor"
	jp09ReasonTaxType      = "tax_type_not_refundable"
	jp09ReasonPayout       = "payout_account_unverified"
	jp09ReasonMandate      = "mandate_action_missing"
	jp09ReasonInvalidState = "invalid_state"
	jp09StateSubmitted     = "submitted"
	jp09StateReserved      = "reserved"
	jp09StateVerifying     = "verifying"
	jp09StateWithdrawn     = "withdrawn"
	jp09StateRefused       = "refused"
	jp09StateApproved      = "approved"
	jp09StatePending       = "pending_approval"
	jp09FieldAmount        = "/amount"
	jp09FieldAccount       = "/account"
	jp09DetailRefund       = "The claim was withdrawn after reservation."
	jp09EvidenceDigest     = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
)

type jp09Party struct {
	party    *a1sParty
	owner    string
	tin      string
	taxpayer string
	vat      *a1sRegistration
	income   *a1sRegistration
	paye     *a1sRegistration
	payout   string
}

type jp09Fixture struct {
	t1 *jp09Party
	t2 *jp09Party
	t3 *jp09Party
	t4 *jp09Party
	t5 *jp09Party
}

func TestJP09ClaimRefundUnderLedgerLock(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	jp09WriteEIDAssertions(t, dir)
	a := startPaymentsAppWithEnv(t, "paymentsjp09", nil,
		map[string]string{"CIVICLEVY_EID_DIR": dir})
	f := jp09Setup(t, a)
	jp09AssertRefusals(t, a, f)
	claim := jp09OpenAndReserveClaim(t, a, f.t1)
	jp09AssertClaimRead(t, a, f.t1, claim)
	draft := jp09RefusedAdjustment(t, a, f.t1, claim)
	jp09WithdrawAndReclaim(t, a, f.t1, claim, draft)
	jp09AssertApprovedClaimRefusesWithdrawal(t, a, f.t4)
	jp09AcceptDeferredCredit(t, a, f.t5)
}

func jp09Setup(t *testing.T, a *app) *jp09Fixture {
	t.Helper()
	f := &jp09Fixture{
		t1: jp09Register(t, a, registrationSetup{
			Kind: "organisation", Applicant: cast.Taxpayer.Token, Profile: jp09OrganisationProfile(),
		}),
		t2: jp09RegisterIndividual(t, a, 2, cast.Taxpayer.Token),
		t3: jp09RegisterIndividual(t, a, 3, cast.Taxpayer.Token),
		t4: jp09RegisterIndividual(t, a, 4, cast.Representative.Token),
		t5: jp09RegisterIndividual(t, a, 5, cast.Representative.Token),
	}
	f.t1.vat = jp09Activate(t, f.t1, a1sVAT, "vat_monthly")
	f.t1.income = jp09Activate(t, f.t1, a1sIncomeTax, "income_annual")
	for index, party := range []*jp09Party{f.t2, f.t3, f.t4, f.t5} {
		if index == 2 {
			party.paye = jp09Activate(t, party, a1sPaye, "paye_monthly")
		}
		party.vat = jp09Activate(t, party, a1sVAT, "vat_monthly")
	}
	jp09Drain(t, a)
	jp09PostCredits(t, a, f)
	jp09CreatePayouts(t, a, f)
	jp09AuthoriseAgent(t, a, f.t1, f.t4)
	jp09Drain(t, a)
	return f
}

func jp09Register(t *testing.T, a *app, setup registrationSetup) *jp09Party {
	t.Helper()
	fx := registerAndApproveTaxpayer(t, a, setup)
	p := a1sNewParty(t, a, fx, setup.Applicant)
	return &jp09Party{
		party: p, owner: setup.Applicant, tin: fx.TIN, taxpayer: p.taxpayerRef,
	}
}

func jp09RegisterIndividual(t *testing.T, a *app, index int, owner string) *jp09Party {
	t.Helper()
	claims := jp09EIDClaims(index)
	profile := eidIndividualProfile(claims, map[string]any{
		"contact": map[string]any{
			"email": fmt.Sprintf("claimant%d@example.test", index),
		},
		"addresses": []any{map[string]any{
			"use": "physical", "first_line": []string{
				"1 Main St", "2 Corrected St", "3 North Road", "2 Other Road", "1 Subsidiary Road",
				"1 Group Road",
			}[index],
			"locality": "Town", "region": "NORTH", "postal_code": "12345", "country": "HOME",
		}},
		"bank_reference": fmt.Sprintf("BANKU%07d", index),
	})
	fx := filingRegisterEIDTaxpayer(t, a, owner, jp09EIDHandle(index), profile)
	p := a1sNewParty(t, a, fx, owner)
	return &jp09Party{
		party: p, owner: owner, tin: fx.TIN, taxpayer: p.taxpayerRef,
	}
}

func jp09EIDHandle(index int) string {
	return fmt.Sprintf("jp09-taxpayer-%d", index)
}

func jp09EIDClaims(index int) map[string]any {
	owner := "principal-applicant-2"
	if index <= 3 {
		owner = "principal-applicant-1"
	}
	claims := eidClaims(fmt.Sprintf("0000000%02d", index),
		[]string{"", "", "Grace", "Alan", "Katherine", "Edsger"}[index],
		[]string{"", "", "Hopper", "Turing", "Johnson", "Dijkstra"}[index],
		[]string{"", "", "1985-05-05", "1984-04-04", "1983-03-03", "1982-02-02"}[index])
	claims["principal"] = owner
	return claims
}

func jp09WriteEIDAssertions(t *testing.T, dir string) {
	t.Helper()
	for index := 2; index <= 5; index++ {
		writeEIDAssertion(t, dir, jp09EIDHandle(index), jp09EIDClaims(index))
	}
}

func jp09Activate(t *testing.T, party *jp09Party, taxType, returnType string) *a1sRegistration {
	t.Helper()
	return a1sActivateType(party.party, taxType, returnType)
}

func jp09PostCredits(t *testing.T, a *app, f *jp09Fixture) {
	t.Helper()
	dueInWeek := testInstant.AddDate(0, 0, 7).Format(time.DateOnly)
	jp09PostCredit(t, a, f.t1, "jp09-t1-credit", -50000, "")
	jp09PostCredit(t, a, f.t2, "jp09-t2-credit", -800, "")
	jp09PostCredit(t, a, f.t3, "jp09-t3-credit", -30000, "")
	jp09PostCredit(t, a, f.t4, "jp09-t4-credit", -15000, "")
	jp09PostCredit(t, a, f.t5, "jp09-t5-credit", -40000, dueInWeek)
	a1sApplyHandoff(t, a, f.t4.paye.firstPosting("jp09-t4-debt", 4000, ""))
}

func jp09PostCredit(t *testing.T, a *app, party *jp09Party, label string, minor int64, dueDay string) {
	t.Helper()
	a1sApplyHandoff(t, a, party.vat.firstPosting(label, minor, dueDay))
}

func jp09CreatePayouts(t *testing.T, a *app, f *jp09Fixture) {
	t.Helper()
	verified := paymentsmodule.PayoutAccountStateVerified
	f.t1.payout = recordClosurePayoutBy(t, a, f.t1.taxpayer, "PAYOUTJP0901", verified, f.t1.owner)
	f.t2.payout = recordClosurePayoutBy(t, a, f.t2.taxpayer, "PAYOUTJP0902", verified, f.t2.owner)
	f.t4.payout = recordClosurePayoutBy(t, a, f.t4.taxpayer, "PAYOUTJP0904", verified, f.t4.owner)
	f.t5.payout = recordClosurePayoutBy(t, a, f.t5.taxpayer, "PAYOUTJP0905", verified, f.t5.owner)
}

func jp09AuthoriseAgent(t *testing.T, a *app, client, representative *jp09Party) {
	t.Helper()
	registered := journeyDecodeResponse[mandatesAgent](t, jp09StepRegisterAgent,
		journeyCall(t, a, jp09StepRegisterAgent, http.MethodPost,
			jp09TaxpayersPath+representative.tin+"/representative-agents", representative.owner,
			journeyBody(t, jp09StepRegisterAgent, map[string]any{"kind": "corporate_officer"})),
		http.StatusOK)
	today := testInstant.Format(time.DateOnly)
	until := testInstant.AddDate(0, 0, 30).Format(time.DateOnly)
	offered := journeyDecodeResponse[mandatesMandate](t, jp09StepOfferMandate,
		journeyCall(t, a, jp09StepOfferMandate, http.MethodPost,
			jp09TaxpayersPath+client.tin+"/mandates", client.owner,
			journeyBody(t, jp09StepOfferMandate, map[string]any{
				"representative": registered.Reference,
				"actions":        []string{"read_profile"},
				"tax_types":      []string{a1sVAT},
				"valid_from":     today,
				"valid_until":    until,
			})), http.StatusOK)
	journeyStatus(t, "accept limited mandate", journeyCall(t, a, "accept limited mandate",
		http.MethodPost, jp09TaxpayersPath+client.tin+"/mandates/"+offered.Reference+"/accept",
		representative.owner, "{}"), http.StatusOK)
}

func jp09OrganisationProfile() map[string]any {
	return validOrganisationProfile()
}

func jp09Drain(t *testing.T, a *app) {
	t.Helper()
	start := a.clock.Now()
	defer a.clock.Set(start)
	for range 30 {
		result, err := a.services.DispatchPass(t.Context())
		if err != nil {
			t.Fatalf("delivery pass: %v", err)
		}
		if result.DeadLettered != 0 {
			t.Fatalf("delivery dead-lettered: %+v", result)
		}
		if result.Failed != 0 {
			a.clock.Set(a.clock.Now().Add(time.Minute))
			continue
		}
		if result.Acknowledged == 0 {
			return
		}
	}
	t.Fatal("delivery did not become quiet")
}

func jp09AssertRefusals(t *testing.T, a *app, f *jp09Fixture) {
	t.Helper()
	jp09AssertFloorAndCeilings(t, a, f)
	jp09AssertUnverifiedAndMandate(t, a, f)
}

func jp09AssertFloorAndCeilings(t *testing.T, a *app, f *jp09Fixture) {
	t.Helper()
	resp := jp09Claim(t, a, f.t2.owner, f.t2.vat.accountRef(), f.t2.payout, "8.00", "jp09-t2-floor")
	jp09AssertProblem(t, "T2 floor", resp, http.StatusUnprocessableEntity, jp09FieldAmount, jp09ReasonFloor, "")
	jp09AssertNoClaims(t, a, f.t2)

	resp = jp09Claim(t, a, f.t1.owner, f.t1.vat.accountRef(), f.t1.payout, "600.00", "jp09-t1-reservable")
	jp09AssertCeiling(t, "T1 reservable ceiling", resp, jp09ReasonReservable, jp09VATAmount, jp09VATAmount)
	resp = jp09Claim(t, a, f.t4.owner, f.t4.vat.accountRef(), f.t4.payout, "110.01", "jp09-t4-net")
	jp09AssertCeiling(t, "T4 net ceiling", resp, jp09ReasonNetCeiling, "150.00", "110.00")
	resp = jp09Claim(t, a, f.t5.owner, f.t5.vat.accountRef(), f.t5.payout, jp09DeferredAmount, "jp09-t5-not-due")
	jp09AssertCeiling(t, "T5 not yet due", resp, jp09ReasonNetCeiling, jp09DeferredAmount, jp09ZeroAmount)
	jp09AssertNoClaims(t, a, f.t5)
	resp = jp09Claim(t, a, f.t1.owner, f.t1.income.accountRef(), f.t1.payout, jp09SmallAmount, "jp09-t1-income")
	jp09AssertProblem(t, "T1 income tax", resp, http.StatusUnprocessableEntity, jp09FieldAccount, jp09ReasonTaxType, "")
}

func jp09AssertNoClaims(t *testing.T, a *app, party *jp09Party) {
	t.Helper()
	if items := jp09Claims(t, a, party); len(items) != 0 {
		t.Fatalf("claims stored for %s = %+v", party.taxpayer, items)
	}
}

func jp09AssertUnverifiedAndMandate(t *testing.T, a *app, f *jp09Fixture) {
	t.Helper()
	resp := jp09Claim(t, a, f.t3.owner, f.t3.vat.accountRef(), "", jp09SmallAmount, "jp09-t3-payout")
	jp09AssertProblem(t, "T3 payout", resp, http.StatusConflict, "", jp09ReasonPayout, "")
	jp09AssertNoClaims(t, a, f.t3)
	resp = jp09Claim(t, a, cast.Representative.Token, f.t1.vat.accountRef(), f.t1.payout, jp09SmallAmount, "jp09-agent")
	jp09AssertProblem(t, "agent mandate", resp, http.StatusForbidden, "", jp09ReasonMandate, "")
}

func jp09Claim(t *testing.T, a *app, token, account, payout, amount, key string) httpResult {
	t.Helper()
	body := journeyBody(t, "claim refund", map[string]any{
		"amount": amount, "payout_account_reference": payout,
	})
	resp, err := a.do(t.Context(), http.MethodPost,
		jp09AccountsPath+account+jp09ClaimsSuffix, token, body, key)
	if err != nil {
		t.Fatalf("claim refund: %v", err)
	}
	return resp
}

func jp09OpenAndReserveClaim(t *testing.T, a *app, party *jp09Party) paymentsmodule.RefundClaim {
	t.Helper()
	account := party.vat.accountRef()
	resp := jp09Claim(t, a, party.owner, account, party.payout, jp09ClaimAmount, "jp09-t1-claim")
	journeyStatus(t, "open refund claim", resp, http.StatusCreated)
	claim := journeyDecodeResponse[paymentsmodule.RefundClaim](t, "open refund claim", resp, http.StatusCreated)
	if !strings.HasPrefix(claim.Reference, "RFC-") || claim.State != jp09StateSubmitted ||
		claim.Amount != jp09ClaimAmount || resp.Header.Get(jp09HeaderLocation) == "" {
		t.Fatalf("opened claim = %+v, header=%v", claim, resp.Header)
	}
	replay := jp09Claim(t, a, party.owner, account, party.payout, jp09ClaimAmount, "jp09-t1-claim")
	if snapshotBody(replay) != snapshotBody(resp) ||
		replay.Header.Get(jp09HeaderLocation) != resp.Header.Get(jp09HeaderLocation) {
		t.Fatalf("claim replay = %d %s location=%s", replay.Status, replay.Body, replay.Header.Get(jp09HeaderLocation))
	}
	if got := len(jp09Claims(t, a, party)); got != 1 {
		t.Fatalf("claims after replay = %d, want 1", got)
	}
	jp09Drain(t, a)
	claim = jp09ReadClaim(t, a, party.owner, claim.Reference)
	// The ledger records the reservation; risk scoring may route the reserved
	// claim to verifying in the same answer that confirms it.
	if claim.State != jp09StateReserved && claim.State != jp09StateVerifying {
		t.Fatalf("claim after reservation = %+v", claim)
	}
	jp09AssertReservationInstruction(t, a, claim.Reference)
	jp09AssertLedgerReservation(t, a, party, claim.Reference)
	resp = jp09Claim(t, a, party.owner, account, party.payout, jp09SmallAmount, "jp09-t1-second")
	jp09AssertProblem(t, "second claim while open", resp,
		http.StatusConflict, "", jp09ReasonClaimOpen, "")
	return claim
}

func jp09Claims(t *testing.T, a *app, party *jp09Party) []paymentsmodule.RefundClaimSummary {
	t.Helper()
	resp := journeyCall(t, a, "list refund claims", http.MethodGet,
		jp09TaxpayersPath+party.taxpayer+jp09ClaimsSuffix, party.owner, "")
	return journeyDecodeResponse[[]paymentsmodule.RefundClaimSummary](t, "list refund claims",
		resp, http.StatusOK)
}

func jp09ReadClaim(t *testing.T, a *app, token, reference string) paymentsmodule.RefundClaim {
	t.Helper()
	resp := journeyCall(t, a, "read refund claim", http.MethodGet,
		jp09ClaimPathPrefix+reference, token, "")
	return journeyDecodeResponse[paymentsmodule.RefundClaim](t, "read refund claim", resp, http.StatusOK)
}

func jp09AssertReservationInstruction(t *testing.T, a *app, reference string) {
	t.Helper()
	items := jp09Instructions(t, a, "answered")
	matches := 0
	for _, item := range items {
		if item.Message == jp09InstructionReserve && item.Reference == reference {
			matches++
		}
	}
	if matches != 1 {
		t.Fatalf("reservation instructions for %s = %d, want 1", reference, matches)
	}
}

func jp09Instructions(t *testing.T, a *app, state string) []paymentsmodule.Instruction {
	t.Helper()
	resp := journeyCall(t, a, "list payment instructions", http.MethodGet,
		jp09InstructionsPath+state, cast.PaymentsOfficer.Token, "")
	return journeyDecodeResponse[[]paymentsmodule.Instruction](t, "list payment instructions",
		resp, http.StatusOK)
}

func jp09AssertLedgerReservation(t *testing.T, a *app, party *jp09Party, reference string) {
	t.Helper()
	ledger := refundLedger(t, a, reference)
	if ledger.Reservation == nil || ledger.Reservation.State != jp09ReservationActive ||
		ledger.Reservation.Amount != jp09ClaimAmount || len(ledger.Reservation.Credits) != 1 ||
		ledger.Payable != nil || len(ledger.SetOffs) != 0 || !ledger.JournalLock.Held ||
		ledger.JournalLock.Taxpayer != party.taxpayer || ledger.JournalLock.Request == "" {
		t.Fatalf("refund ledger %s = %+v", reference, ledger)
	}
	reservable := jp09Reservable(t, a, party.vat.accountRef())
	if reservable.Reservable != jp09ReservedAfterClaim || reservable.Free != jp09ReservedAfterClaim || reservable.Held != jp09ZeroAmount {
		t.Fatalf("reservable credit = %+v, want 200.00 free", reservable)
	}
	balance := ledgerBalance(t, a, party.vat.reference)
	if balance.ReservedCredit != jp09ClaimAmount || balance.AvailableCredit != jp09ReservedAfterClaim {
		t.Fatalf("VAT balance = %+v, want 300.00 reserved and 200.00 available", balance)
	}
}

func jp09Reservable(t *testing.T, a *app, account string) accounting.ReservableCredit {
	t.Helper()
	credit, err := (accounting.ReservableCreditQuery{Store: a.accountingStore, Pack: a.pack}).
		ReservableCredit(t.Context(), account)
	if err != nil {
		t.Fatalf("read reservable credit %s: %v", account, err)
	}
	return credit
}

func jp09AssertClaimRead(t *testing.T, a *app, party *jp09Party, claim paymentsmodule.RefundClaim) {
	t.Helper()
	detail := jp09ReadClaim(t, a, party.owner, claim.Reference)
	if detail.Amount != jp09ClaimAmount || detail.State != claim.State ||
		detail.DueDay != "2027-01-14" || detail.NetAgeDays != 0 {
		t.Fatalf("claim detail = %+v", detail)
	}
	items := jp09Claims(t, a, party)
	if len(items) != 1 || items[0].Reference != claim.Reference ||
		items[0].Amount != jp09ClaimAmount || items[0].State != claim.State ||
		items[0].AgeDays != 0 {
		t.Fatalf("claim list = %+v", items)
	}
	jp09AssertClaimReadReplay(t, a, party.owner, claim.Reference)
}

func jp09AssertClaimReadReplay(t *testing.T, a *app, token, reference string) {
	t.Helper()
	before := journeyCall(t, a, "read claim before answer replay", http.MethodGet,
		jp09ClaimPathPrefix+reference, token, "")
	journeyStatus(t, "read claim before answer replay", before, http.StatusOK)
	jp09RedeliverRefundReserved(t, a, reference)
	jp09Drain(t, a)
	after := journeyCall(t, a, "read claim after answer replay", http.MethodGet,
		jp09ClaimPathPrefix+reference, token, "")
	journeyStatus(t, "read claim after answer replay", after, http.StatusOK)
	if snapshotBody(after) != snapshotBody(before) {
		t.Fatalf("claim changed on refund_reserved replay:\nbefore=%s\nafter=%s", before.Body, after.Body)
	}
	ledger := refundLedger(t, a, reference)
	if ledger.Reservation == nil || ledger.Reservation.State != jp09ReservationActive ||
		ledger.Reservation.Amount != jp09ClaimAmount {
		t.Fatalf("reservation after answer replay = %+v", ledger)
	}
}

func jp09RedeliverRefundReserved(t *testing.T, a *app, reference string) {
	t.Helper()
	eventID := readJSONString(t, a.accountingStore,
		`SELECT event_id FROM accounting.outbox WHERE subject=$1 AND event_type=$2`,
		reference, "io.civiclevy.accounting.refund_reserved")
	redeliverOutboxEvent(t, a, a.accountingStore, "accounting.event_delivery", eventID)
}

func jp09RefusedAdjustment(t *testing.T, a *app, party *jp09Party,
	claim paymentsmodule.RefundClaim,
) accounting.Request {
	t.Helper()
	credit := jp09CreditReference(t, a, party.vat.accountRef())
	payload := acctest.New(t).OfficerRequest("", 1000)
	payload["lines"].([]acctest.Payload)[0]["credit_reference"] = credit
	resp := journeyCall(t, a, jp09StepDraft, http.MethodPost,
		jp09AccountsPath+party.vat.accountRef()+jp09AdjustmentsSuffix, cast.LedgerMaker.Token,
		journeyBody(t, jp09StepDraft, payload))
	draft := journeyDecodeResponse[accounting.Request](t, jp09StepDraft, resp, http.StatusOK)
	if draft.Reference == "" || draft.Kind != "adjustment" || draft.State != "draft" ||
		draft.Taxpayer != party.taxpayer {
		t.Fatalf("adjustment draft = %+v", draft)
	}
	lock := refundLedger(t, a, claim.Reference).JournalLock
	resp = jp09SubmitAdjustment(t, a, draft.Reference)
	jp09AssertProblem(t, "locked adjustment", resp, http.StatusConflict, "", jp09ReasonLock, lock.Request)
	return draft
}

func jp09CreditReference(t *testing.T, a *app, account string) string {
	t.Helper()
	resp := journeyCall(t, a, "read account credits", http.MethodGet,
		jp09AccountsPath+account+"/credits", cast.LedgerMaker.Token, "")
	credits := journeyDecodeResponse[[]accounting.CreditSummary](t, "read account credits",
		resp, http.StatusOK)
	if len(credits) != 1 || credits[0].CreditReference == "" || credits[0].Granted != jp09VATAmount {
		t.Fatalf("account credits = %+v", credits)
	}
	return credits[0].CreditReference
}

func jp09SubmitAdjustment(t *testing.T, a *app, reference string) httpResult {
	t.Helper()
	return journeyCall(t, a, "submit adjustment", http.MethodPost,
		jp09RequestsPrefix+reference+jp09SubmissionSuffix, cast.LedgerMaker.Token, `{"revision":1}`)
}

func jp09WithdrawAndReclaim(t *testing.T, a *app, party *jp09Party,
	claim paymentsmodule.RefundClaim, draft accounting.Request,
) {
	t.Helper()
	withdrawn := journeyDecodeResponse[paymentsmodule.RefundClaim](t, "withdraw claim",
		journeyCall(t, a, "withdraw claim", http.MethodPost,
			jp09ClaimPathPrefix+claim.Reference+jp09WithdrawalSuffix, party.owner, "{}"),
		http.StatusOK)
	if withdrawn.State != jp09StateWithdrawn {
		t.Fatalf("withdrawn claim = %+v", withdrawn)
	}
	jp09AssertCancellationPending(t, a, party, claim.Reference)
	a.dispatchPass(t)
	jp09AssertClaimOpenConflict(t, a, party)
	jp09Drain(t, a)
	jp09AssertCancellationAnswered(t, a, claim.Reference)
	jp09AssertCreditReleased(t, a, party, claim.Reference)

	accepted := journeyDecodeResponse[accounting.Request](t, "accept adjustment",
		jp09SubmitAdjustment(t, a, draft.Reference), http.StatusOK)
	if accepted.Reference != draft.Reference || accepted.State != jp09StatePending {
		t.Fatalf("accepted journal = %+v", accepted)
	}
	resp := jp09Claim(t, a, party.owner, party.vat.accountRef(), party.payout,
		jp09ClaimAmount, "jp09-t1-reclaim")
	journeyStatus(t, "reclaim after withdrawal", resp, http.StatusCreated)
	reclaimed := journeyDecodeResponse[paymentsmodule.RefundClaim](t, "reclaim after withdrawal",
		resp, http.StatusCreated)
	jp09Drain(t, a)
	jp09AssertJournalLockedRefusal(t, a, party, reclaimed.Reference, accepted.Reference)
}

func jp09AssertCancellationPending(t *testing.T, a *app, party *jp09Party, reference string) {
	t.Helper()
	jp09AssertInstructionState(t, a, jp09InstructionCancel, reference, "sent")
	items := jp09Claims(t, a, party)
	if len(items) != 1 || items[0].Reference != reference || items[0].State != jp09StateWithdrawn {
		t.Fatalf("claims after withdrawal = %+v", items)
	}
}

func jp09AssertClaimOpenConflict(t *testing.T, a *app, party *jp09Party) {
	t.Helper()
	resp := jp09Claim(t, a, party.owner, party.vat.accountRef(), party.payout,
		jp09ClaimAmount, "jp09-t1-held-answer")
	jp09AssertProblem(t, "claim while cancellation pending", resp,
		http.StatusConflict, "", jp09ReasonClaimOpen, "")
}

func jp09AssertCancellationAnswered(t *testing.T, a *app, reference string) {
	t.Helper()
	jp09AssertInstructionState(t, a, jp09InstructionCancel, reference, "answered")
	ledger := refundLedger(t, a, reference)
	if ledger.Reservation == nil || ledger.Reservation.State != "released" ||
		ledger.JournalLock.Held {
		t.Fatalf("withdrawn refund ledger = %+v", ledger)
	}
}

func jp09AssertCreditReleased(t *testing.T, a *app, party *jp09Party, reference string) {
	t.Helper()
	reservable := jp09Reservable(t, a, party.vat.accountRef())
	if reservable.Reservable != jp09VATAmount || reservable.Free != jp09VATAmount ||
		reservable.Held != jp09ZeroAmount {
		t.Fatalf("reservable credit after withdrawal = %+v, want %s free", reservable, jp09VATAmount)
	}
	balance := ledgerBalance(t, a, party.vat.reference)
	if balance.ReservedCredit != jp09ZeroAmount || balance.AvailableCredit != jp09VATAmount {
		t.Fatalf("VAT balance after withdrawal of %s = %+v, want %s available", reference, balance, jp09VATAmount)
	}
}

func jp09AssertJournalLockedRefusal(t *testing.T, a *app, party *jp09Party,
	reference, holder string,
) {
	t.Helper()
	resp := journeyCall(t, a, "read refused claim", http.MethodGet,
		jp09ClaimPathPrefix+reference, party.owner, "")
	jp09AssertProblem(t, "read refused claim", resp, http.StatusConflict, "", jp09ReasonLock, holder)
	items := jp09Claims(t, a, party)
	if len(items) != 2 || items[1].Reference != reference || items[1].State != jp09StateRefused {
		t.Fatalf("claims after journal refusal = %+v", items)
	}
	jp09AssertInstructionState(t, a, jp09InstructionReserve, reference, jp09StateRefused)
	found := false
	for _, item := range jp09Instructions(t, a, "refused") {
		if item.Message == jp09InstructionReserve && item.Reference == reference &&
			item.Reason == jp09ReasonLock {
			found = true
		}
	}
	if !found {
		t.Fatalf("refused instruction for %s does not name %s", reference, jp09ReasonLock)
	}
}

func jp09AssertInstructionState(t *testing.T, a *app, message, reference, state string) {
	t.Helper()
	found := false
	for _, item := range jp09Instructions(t, a, state) {
		if item.Message == message && item.Reference == reference && item.State == state {
			found = true
		}
	}
	if !found {
		t.Fatalf("instruction %s %s not in state %s", message, reference, state)
	}
}

func jp09AssertApprovedClaimRefusesWithdrawal(t *testing.T, a *app, party *jp09Party) {
	t.Helper()
	account := party.vat.accountRef()
	body := journeyBody(t, "concurrent claim", map[string]any{
		"amount": "110.00", "payout_account_reference": party.payout,
	})
	type claimResult struct {
		resp httpResult
		err  error
	}
	start := make(chan struct{})
	results := make(chan claimResult, 2)
	for _, key := range []string{"jp09-t4-a", "jp09-t4-b"} {
		go func(key string) {
			<-start
			resp, err := a.do(t.Context(), http.MethodPost,
				jp09AccountsPath+account+jp09ClaimsSuffix, party.owner, body, key)
			results <- claimResult{resp: resp, err: err}
		}(key)
	}
	close(start)
	left, right := <-results, <-results
	for _, got := range []claimResult{left, right} {
		if got.err != nil {
			t.Fatalf("concurrent claim: %v", got.err)
		}
	}
	first, second := left.resp, right.resp
	var claim paymentsmodule.RefundClaim
	if second.Status == http.StatusCreated {
		first, second = second, first
	}
	journeyStatus(t, "concurrent claim winner", first, http.StatusCreated)
	journeyDecode(t, "concurrent claim winner", first, &claim)
	jp09AssertProblem(t, "concurrent claim loser", second,
		http.StatusConflict, "", jp09ReasonClaimOpen, "")
	jp09Drain(t, a)
	current := jp09ReadClaim(t, a, party.owner, claim.Reference)
	switch current.State {
	case jp09StateVerifying:
		journeyStatus(t, jp09StepVerification, journeyCall(t, a, jp09StepVerification,
			http.MethodPost, jp09ClaimPathPrefix+claim.Reference+"/verification-outcome",
			cast.RefundOfficer.Token, journeyBody(t, jp09StepVerification, map[string]any{
				"recommendation": "approve", "evidence_sha256": jp09EvidenceDigest,
			})), http.StatusOK)
	case jp09StateReserved:
		journeyStatus(t, jp09StepRecommend, journeyCall(t, a, jp09StepRecommend, http.MethodPost,
			jp09ClaimPathPrefix+claim.Reference+"/recommendation", cast.RefundOfficer.Token,
			journeyBody(t, jp09StepRecommend, map[string]any{"rationale": jp09DetailRefund})),
			http.StatusOK)
	}
	approved := journeyDecodeResponse[paymentsmodule.RefundClaim](t, jp09StepApprove,
		journeyCall(t, a, jp09StepApprove, http.MethodPost,
			jp09ClaimPathPrefix+claim.Reference+"/decision", cast.RefundApprover.Token,
			journeyBody(t, jp09StepApprove, map[string]any{
				"decision": "approve", "rationale": jp09DetailRefund,
			})), http.StatusOK)
	if approved.State != jp09StateApproved {
		t.Fatalf("approved claim = %+v", approved)
	}
	resp := journeyCall(t, a, "withdraw approved claim", http.MethodPost,
		jp09ClaimPathPrefix+claim.Reference+jp09WithdrawalSuffix, party.owner, "{}")
	jp09AssertProblem(t, "withdraw approved claim", resp,
		http.StatusConflict, "", jp09ReasonInvalidState, "")
}

func jp09AcceptDeferredCredit(t *testing.T, a *app, party *jp09Party) {
	t.Helper()
	a.clock.Set(testInstant.AddDate(0, 0, 7))
	resp := jp09Claim(t, a, party.owner, party.vat.accountRef(), party.payout, jp09DeferredAmount, "jp09-t5-due")
	journeyStatus(t, "claim due credit", resp, http.StatusCreated)
	claim := journeyDecodeResponse[paymentsmodule.RefundClaim](t, "claim due credit",
		resp, http.StatusCreated)
	jp09Drain(t, a)
	current := jp09ReadClaim(t, a, party.owner, claim.Reference)
	if current.State == jp09StateSubmitted {
		t.Fatalf("due credit claim stayed submitted: %+v", current)
	}
	ledger := refundLedger(t, a, claim.Reference)
	if ledger.Reservation == nil || ledger.Reservation.State != jp09ReservationActive ||
		ledger.Reservation.Amount != jp09DeferredAmount {
		t.Fatalf("due credit reservation = %+v", ledger)
	}
	reservable := jp09Reservable(t, a, party.vat.accountRef())
	if reservable.Reservable != jp09ZeroAmount || reservable.Free != jp09ZeroAmount {
		t.Fatalf("due credit reservable = %+v, want zero", reservable)
	}
}

func jp09AssertProblem(t *testing.T, step string, resp httpResult,
	status int, pointer, reason, detail string,
) {
	t.Helper()
	if err := checkProblem(step, resp, status); err != nil {
		t.Fatal(err)
	}
	var problem api.Problem
	if err := decodeBody(step, resp, &problem); err != nil {
		t.Fatal(err)
	}
	for _, issue := range problem.Errors {
		if (pointer == "" || issue.Pointer == pointer) &&
			(reason == "" || issue.Reason == reason) &&
			issue.Detail != "" && (detail == "" || strings.Contains(issue.Detail, detail)) {
			return
		}
	}
	t.Fatalf("%s: errors = %+v, want pointer=%q reason=%q detail=%q",
		step, problem.Errors, pointer, reason, detail)
}

func jp09AssertCeiling(t *testing.T, step string, resp httpResult,
	reason, reservable, net string,
) {
	t.Helper()
	if err := checkProblem(step, resp, http.StatusUnprocessableEntity); err != nil {
		t.Fatal(err)
	}
	var problem api.Problem
	if err := decodeBody(step, resp, &problem); err != nil {
		t.Fatal(err)
	}
	for _, issue := range problem.Errors {
		if issue.Pointer != jp09FieldAmount || issue.Reason != reason {
			continue
		}
		for _, want := range []string{
			"reservable_credit=" + reservable, "held_credit=0.00", "refundable_net_credit=" + net,
		} {
			if !strings.Contains(issue.Detail, want) {
				t.Fatalf("%s: detail %q does not contain %q", step, issue.Detail, want)
			}
		}
		return
	}
	t.Fatalf("%s: errors = %+v, want %s at %s", step, problem.Errors, reason, jp09FieldAmount)
}
