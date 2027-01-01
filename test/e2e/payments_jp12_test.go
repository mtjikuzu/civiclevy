package e2e

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/paymentcontract"
	paymentsmodule "github.com/mtjikuzu/civiclevy/internal/payments"
	"github.com/mtjikuzu/civiclevy/internal/registration"
	"github.com/mtjikuzu/civiclevy/internal/wiring"
)

const (
	jp12Day                = "2027-01-05"
	jp12ClaimDueDay        = "2027-02-04"
	jp12MainPayoutFile     = "jp12_payout_file.xml"
	jp12StatusCreatedOne   = "2027-01-05T10:00:00Z"
	jp12StatusCreatedTwo   = "2027-01-05T10:05:00Z"
	jp12StatusCreatedOld   = "2027-01-05T09:30:00Z"
	jp12StatusAccepted     = "ACSC"
	jp12StatusPending      = "PDNG"
	jp12ClaimAmountOne     = "20000.00"
	jp12ClaimResidualOne   = "12500.00"
	jp12ClaimAmountTwo     = "300.50"
	jp12ClaimAmountThree   = "900.00"
	jp12ClosureCredit      = "150.00"
	jp12FundingTotal       = "12800.50"
	jp12ZeroAmount         = "0.00"
	jp12SetOffAmount       = "7500.00"
	jp12EvidenceHash       = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	jp12PayoutPrefix       = "PAYOUT000"
	jp12TaxpayersPath      = "/api/v1/taxpayers/"
	jp12ReturnsPath        = "/api/v1/returns/"
	jp12RefundClaimsPath   = "/refund-claims"
	jp12RefundVatSuffix    = "-refund-vat"
	jp12ClaimsField        = "claims"
	jp12ClaimsPointer      = "/claims"
	jp12FilePart           = "/file"
	jp12DeregistrationKind = paymentsmodule.RefundIntakeDeregistration
)

type jp12Party struct {
	*a1sParty
	holder string
	income *a1sRegistration
}

type jp12Journey struct {
	bank       *jp20World
	t          *testing.T
	a          *app
	channelDir string
	eidDir     string
	t1         *jp12Party
	t2         *jp12Party
	t3         *jp12Party
	t4         *jp12Party
	t1Payout   string
	t2Payout   string
	t3Payout   string
	t4Payout   string
	t4Case     string
	t4Claim    string
	c1         paymentsmodule.RefundClaim
	c2         paymentsmodule.RefundClaim
	c3         paymentsmodule.RefundClaim
	batch      paymentsmodule.PayoutBatch
	golden     []byte
}

type jp12ClaimRequest struct {
	Owner    string
	Account  string
	Payout   string
	Amount   string
	Residual string
	Key      string
}

type jp12JournalView struct {
	Entries []struct {
		Source            string `json:"source"`
		Kind              string `json:"kind"`
		BusinessReference string `json:"business_reference"`
		EffectiveOn       string `json:"effective_on"`
		Lines             []struct {
			LedgerAccount string `json:"ledger_account"`
			Side          string `json:"side"`
			Amount        string `json:"amount"`
			BankAccount   string `json:"bank_account"`
		} `json:"lines"`
	} `json:"entries"`
}

type jp12CashLine struct {
	Journal    string    `json:"journal_reference"`
	RecordedAt time.Time `json:"recorded_at"`
	Amount     string    `json:"amount"`
}

type jp12CashJournal struct {
	Lines []jp12CashLine `json:"lines"`
}

func TestJP12FundSignSettlePayoutFile(t *testing.T) {
	t.Parallel()
	j := jp12Setup(t)
	j.assertFunding()
	j.assertPreparedBatchAndFile()
	j.assertReleaseRefusalsAndHandoff()
	j.assertC2StatusAndReplay()
	j.assertC1StatusAndNotice()
	j.assertClosureRefund()
	j.assertReadbackOpensOneClaim()
	j.assertNotYetDueStopsClosure()
	j.assertLedgerAndPayables()
	finishMoneyJourney(t, j.a)
}

func jp12StartApp(t *testing.T) (*app, string, string) {
	t.Helper()
	dir := t.TempDir()
	eidDir := t.TempDir()
	env := map[string]string{
		wiring.PayoutChannelDirEnv: dir,
		"CIVICLEVY_EID_DIR":        eidDir,
	}
	adjust := func(pack *countrypack.Pack) {
		acceptCamtCollections(pack)
		pack.Payments.Payouts.MaxInstructions = 2
	}
	a := startRealPayments(t, "paymentsjp12", adjust, env)
	return a, dir, eidDir
}

func jp12Setup(t *testing.T) *jp12Journey {
	t.Helper()
	a, dir, eidDir := jp12StartApp(t)
	j := &jp12Journey{t: t, a: a, bank: &jp20World{a: a}, channelDir: dir, eidDir: eidDir}
	j.setupParties()
	j.setupPayouts()
	j.setupLedgerAndClaims()
	return j
}

func (j *jp12Journey) setupParties() {
	t, a := j.t, j.a
	j.t1 = jp12RegisterOrganisation(t, a)
	paymentFamilyDrain(t, a)
	j.t2 = jp12RegisterIndividual(t, a, j.eidDir, 1)
	paymentFamilyDrain(t, a)
	j.t3 = jp12RegisterIndividual(t, a, j.eidDir, 2)
	paymentFamilyDrain(t, a)
	j.t4 = jp12RegisterIndividual(t, a, j.eidDir, 3)
	paymentFamilyDrain(t, a)
}

func (j *jp12Journey) setupPayouts() {
	t, a := j.t, j.a
	j.t1Payout = jp12CreatePayout(t, a, j.t1.owner, j.t1.taxpayerRef, j.t1.holder, 1)
	j.t2Payout = jp12CreatePayout(t, a, j.t2.owner, j.t2.taxpayerRef, j.t2.holder, 2)
	j.t3Payout = jp12CreatePayout(t, a, j.t3.owner, j.t3.taxpayerRef, j.t3.holder, 3)
	j.t4Payout = jp12CreatePayout(t, a, j.t4.owner, j.t4.taxpayerRef, j.t4.holder, 4)
	for _, account := range []string{
		j.t1Payout, j.t2Payout, j.t3Payout, j.t4Payout,
	} {
		jp12VerifyPayout(t, a, account)
	}
}

func (j *jp12Journey) setupLedgerAndClaims() {
	t, a := j.t, j.a
	newFilingClock(t, a).atLocal(jp12Day, "09:00:00")
	jp12DailyWork(t, a)
	fileIncomeReturn(t, j.t1.income, "91666.67", jp12SetOffAmount)
	j.bank.creditAccount(t, j.t1.a1sParty, "PAY-JP12-T1", jp12ClaimAmountOne)
	j.bank.creditAccount(t, j.t2.a1sParty, "PAY-JP12-T2", jp12ClaimAmountTwo)
	j.bank.creditAccount(t, j.t3.a1sParty, "PAY-JP12-T3", jp12ClaimAmountThree)
	j.bank.creditAccount(t, j.t4.a1sParty, "PAY-JP12-T4", jp12ClosureCredit)
	paymentFamilyDrain(t, a)
	requests := []jp12ClaimRequest{
		{Owner: j.t1.owner, Account: j.t1.vat.accountRef(), Payout: j.t1Payout,
			Amount: jp12ClaimAmountOne, Residual: jp12ClaimResidualOne, Key: "jp12-c1"},
		{Owner: j.t2.owner, Account: j.t2.vat.accountRef(), Payout: j.t2Payout,
			Amount: jp12ClaimAmountTwo, Residual: jp12ClaimAmountTwo, Key: "jp12-c2"},
		{Owner: j.t3.owner, Account: j.t3.vat.accountRef(), Payout: j.t3Payout,
			Amount: jp12ClaimAmountThree, Residual: jp12ClaimAmountThree, Key: "jp12-c3"},
	}
	created := make([]paymentsmodule.RefundClaim, 0, len(requests))
	for _, request := range requests {
		created = append(created, jp12CreateClaim(t, a, request))
	}
	paymentFamilyDrain(t, a)
	for _, claim := range created {
		jp12SubmitApproval(t, a, claim.Reference)
	}
	paymentFamilyDrain(t, a)
	j.c1 = jp12AssertAwaitingFunding(t, a, requests[0], created[0].Reference)
	j.c2 = jp12AssertAwaitingFunding(t, a, requests[1], created[1].Reference)
	j.c3 = jp12AssertAwaitingFunding(t, a, requests[2], created[2].Reference)
}

func jp12CreateClaim(t *testing.T, a *app, in jp12ClaimRequest) paymentsmodule.RefundClaim {
	t.Helper()
	path := "/api/v1/taxpayer-accounts/" + in.Account + jp12RefundClaimsPath
	raw := journeyBody(t, "open claim", map[string]any{
		"amount": in.Amount, "payout_account_reference": in.Payout,
	})
	resp, err := a.do(t.Context(), http.MethodPost, path, in.Owner, raw, in.Key)
	if err != nil {
		t.Fatalf("open claim: %v", err)
	}
	return journeyDecodeResponse[paymentsmodule.RefundClaim](t, "open claim", resp, http.StatusCreated)
}

func jp12AssertAwaitingFunding(t *testing.T, a *app, in jp12ClaimRequest,
	reference string,
) paymentsmodule.RefundClaim {
	t.Helper()
	claim := jp12ReadClaim(t, a, in.Owner, reference)
	if claim.State != paymentsmodule.RefundClaimStateAwaitingFunding ||
		claim.Amount != in.Amount || claim.NetResidual != in.Residual {
		t.Fatalf("approved claim = %+v, want awaiting_funding %s residual %s",
			claim, in.Amount, in.Residual)
	}
	return claim
}

func jp12RegisterOrganisation(t *testing.T, a *app) *jp12Party {
	t.Helper()
	profile := validOrganisationProfile()
	profile["financial_year_end"] = "12-31"
	fx := registerAndApproveTaxpayer(t, a, registrationSetup{
		Kind: "organisation", Applicant: testTokenApplicant2, Profile: profile,
	})
	p := &a1sParty{
		t: t, a: a, owner: testTokenApplicant2, tin: fx.TIN,
		taxpayerRef: readJSONString(t, a.store, `SELECT reference FROM taxpayer WHERE tin = $1`, fx.TIN),
	}
	registrations := jp12ActivateOrganisationTypes(t, a, p)
	p.vat = registrations[countrypack.TaxTypeVAT]
	return &jp12Party{
		a1sParty: p, holder: "Example Holdings Ltd", income: registrations[countrypack.TaxTypeIncome],
	}
}

func jp12ActivateOrganisationTypes(t *testing.T, a *app, p *a1sParty) map[string]*a1sRegistration {
	t.Helper()
	today := a.clock.Now().UTC().Format(time.DateOnly)
	requested := journeyStepRequest(t, a, "request organisation tax types", http.MethodPost,
		jp12TaxpayersPath+p.tin+"/tax-types", p.owner, map[string]any{
			"selections": []any{
				map[string]any{"type": countrypack.TaxTypeVAT, "requested_start": today, "voluntary": true},
				map[string]any{"type": countrypack.TaxTypeIncome, "requested_start": today},
			},
		})
	batch := journeyDecodeResponse[typeRegistrationBatch](t, "request organisation tax types",
		requested, http.StatusOK)
	if len(batch.Registrations) != 2 {
		t.Fatalf("organisation tax type batch = %+v, want two registrations", batch)
	}
	out := make(map[string]*a1sRegistration, 2)
	for _, pending := range batch.Registrations {
		approved := journeyCall(t, a, "approve "+pending.Type, http.MethodPost,
			jp12TaxpayersPath+p.tin+"/tax-types/"+pending.Reference+"/approve",
			testTokenCheckerA, mustApprove(1))
		var active typeRegistration
		journeyDecode(t, "approve "+pending.Type, approved, &active)
		if approved.Status != http.StatusOK || active.State != "active" {
			t.Fatalf("approve %s = %d %+v", pending.Type, approved.Status, active)
		}
		returnType := "vat_monthly"
		if pending.Type == countrypack.TaxTypeIncome {
			returnType = "income_annual"
		}
		out[pending.Type] = &a1sRegistration{
			party: p, taxType: pending.Type, returnType: returnType, reference: active.Reference,
		}
	}
	return out
}

func jp12RegisterIndividual(t *testing.T, a *app, eidDir string, index int) *jp12Party {
	t.Helper()
	given, family := jp12Names(index)
	document := fmt.Sprintf("000000%03d", index)
	owner := testTokenApplicant1
	if index%2 == 0 {
		owner = testTokenApplicant2
	}
	claims := eidClaims(document, given, family, fmt.Sprintf("1990-01-%02d", index))
	claims["principal"] = "principal-" + owner
	handle := fmt.Sprintf("jp12-person-%d", index)
	writeEIDAssertion(t, eidDir, handle, claims)
	profile := eidIndividualProfile(claims, map[string]any{
		"contact": map[string]any{
			"email": fmt.Sprintf("jp12-person%d@example.test", index),
			"phone": jp12Phone(index),
		},
		"addresses": []any{map[string]any{
			"use": "physical", "first_line": jp12Address(index), "locality": "Town",
			"region": "NORTH", "postal_code": "12345", "country": "HOME",
		}},
		"bank_reference": fmt.Sprintf("BANKU%07d", index),
	})
	fx := filingRegisterEIDTaxpayer(t, a, owner, handle, profile)
	p := &a1sParty{
		t: t, a: a, owner: owner, tin: fx.TIN,
	}
	p.taxpayerRef = readJSONString(t, a.store, `SELECT reference FROM taxpayer WHERE tin = $1`, fx.TIN)
	p.vat = a1sActivateType(p, countrypack.TaxTypeVAT, "vat_monthly")
	return &jp12Party{a1sParty: p, holder: given + " " + family}
}

func jp12Names(index int) (string, string) {
	names := [][2]string{
		{"Grace", "Hopper"},
		{"Alan", "Turing"},
		{"Edsger", "Dijkstra"},
		{"Barbara", "Liskov"},
		{"Margaret", "Hamilton"},
	}
	if index < 1 || index > len(names) {
		return "Example", fmt.Sprintf("Person%d", index)
	}
	return names[index-1][0], names[index-1][1]
}

func jp12Phone(index int) string {
	phones := []string{"+12345678", "+12345679", "+19876543"}
	return phones[(index-1)%len(phones)]
}

func jp12Address(index int) string {
	addresses := []string{"1 Main St", "2 Corrected St", "3 North Road", "1 Subsidiary Road", "1 Group Road"}
	return addresses[(index-1)%len(addresses)]
}

func jp12PayoutIdentifier(index int) string {
	return fmt.Sprintf("%s%03d", jp12PayoutPrefix, index)
}

func jp12CreatePayout(t *testing.T, a *app, owner, taxpayer, holder string, index int) string {
	t.Helper()
	create := paymentsmodule.CreatePayoutAccountRequest{
		TaxpayerReference: taxpayer, AccountIdentifier: jp12PayoutIdentifier(index),
		HolderName: holder, StepUpProof: registration.DefaultOneTimeCode,
	}
	resp := journeyStepRequest(t, a, "create payout account", http.MethodPost,
		paymentsmodule.PayoutAccountsPath, owner, create)
	account := journeyDecodeResponse[paymentsmodule.PayoutAccount](t, "create payout account",
		resp, http.StatusCreated)
	return account.Reference
}

func jp12VerifyPayout(t *testing.T, a *app, account string) {
	t.Helper()
	path := paymentsmodule.PayoutAccountsPath + "/" + account + "/verification"
	letter := paymentsmodule.PayoutAccountVerificationRequest{
		Method: "bank_letter", EvidenceSHA256: strings.Repeat("a", 64),
	}
	resp := journeyStepRequest(t, a, "record payout letter", http.MethodPost, path,
		cast.PaymentsOfficer.Token, letter)
	journeyStatus(t, "record payout letter", resp, http.StatusOK)
	letter.Decision = paymentsmodule.PayoutAccountStateVerified
	resp = journeyStepRequest(t, a, "confirm payout letter", http.MethodPost, path,
		cast.PaymentsOfficer2.Token, letter)
	accountView := journeyDecodeResponse[paymentsmodule.PayoutAccount](t,
		"confirm payout letter", resp, http.StatusOK)
	if accountView.State != paymentsmodule.PayoutAccountStateVerified {
		t.Fatalf("payout account state = %q, want verified", accountView.State)
	}
}

func jp12DailyWork(t *testing.T, a *app) {
	t.Helper()
	resp := journeyStepRequest(t, a, "daily work", http.MethodPost, "/api/v1/due-work",
		testTokenService, map[string]any{"date": jp12Day})
	journeyStatus(t, "daily work", resp, http.StatusOK)
}

func fileIncomeReturn(t *testing.T, income *a1sRegistration, taxable, due string) {
	t.Helper()
	party := income.party
	a := party.a
	obligation := filingOpenObligation(t, a, party.owner, income.reference)
	opened := filingOpenReturn(t, a, party.owner, obligation.Reference)
	fields := map[string]any{
		"box_01_taxable_income": taxable,
		"box_02_tax_due":        due,
	}
	saved := journeyStepRequest(t, a, "save income draft", http.MethodPut,
		jp12ReturnsPath+opened.Reference+"/draft", party.owner,
		map[string]any{"revision": 1, "fields": fields})
	journeyStatus(t, "save income draft", saved, http.StatusOK)
	submitted := a.filingSubmitCall(t, "file income return", http.MethodPost,
		jp12ReturnsPath+opened.Reference+"/submission", party.owner,
		`{"acknowledged_warnings":[]}`, "income-"+opened.Reference)
	journeyStatus(t, "file income return", submitted, http.StatusCreated)
}

// Account orders can be reused for additional unallocated collections.
func (w *jp20World) creditAccount(t *testing.T, p *a1sParty, entry, amount string) {
	t.Helper()
	account := p.vat.accountRef()
	var reference string
	for _, order := range jp02AccountOrders(t, w.a, account) {
		if order.Kind == paymentsmodule.PaymentOrderKindAccount && order.State == paymentsmodule.PaymentOrderStateIssued {
			reference = order.Reference
		}
	}
	if reference == "" {
		reference = jp01CreateAccountOrder(t, w.a, p.owner, account)
	}
	w.payOrder(t, reference, entry, jp20Minor(t, amount))
	w.a.finishDelivery(t)
}

func jp12ApproveVerifyingClaim(t *testing.T, a *app, owner, reference string) paymentsmodule.RefundClaim {
	t.Helper()
	jp12SubmitApproval(t, a, reference)
	paymentFamilyDrain(t, a)
	return jp12ReadClaim(t, a, owner, reference)
}

func jp12SubmitApproval(t *testing.T, a *app, reference string) {
	t.Helper()
	approved := reviewClaim(t, a, reference)
	if approved.State != "approved" {
		t.Fatalf("claim after approval = %+v, want approved", approved)
	}
}

func reviewClaim(t *testing.T, a *app, reference string) paymentsmodule.RefundClaim {
	t.Helper()
	base := "/api/v1/refund-claims/" + reference
	outcome := journeyStepRequest(t, a, "record verification outcome", http.MethodPost,
		base+"/verification-outcome", cast.RefundOfficer.Token,
		map[string]any{"recommendation": "approve", "evidence_sha256": jp12EvidenceHash})
	journeyDecodeResponse[paymentsmodule.RefundClaim](t, "record verification outcome",
		outcome, http.StatusOK)
	return approveClaim(t, a, reference, cast.RefundApprover.Token)
}

func approveClaim(t *testing.T, a *app, reference, token string) paymentsmodule.RefundClaim {
	t.Helper()
	base := "/api/v1/refund-claims/" + reference
	decision := journeyStepRequest(t, a, "approve refund claim", http.MethodPost,
		base+"/decision", token,
		map[string]any{"decision": "approve", "rationale": "Evidence and destination checked."})
	return journeyDecodeResponse[paymentsmodule.RefundClaim](t, "approve refund claim", decision, http.StatusOK)
}

func jp12ReadClaim(t *testing.T, a *app, token, reference string) paymentsmodule.RefundClaim {
	t.Helper()
	resp := journeyCall(t, a, "read claim", http.MethodGet,
		"/api/v1/refund-claims/"+reference, token, "")
	return journeyDecodeResponse[paymentsmodule.RefundClaim](t, "read claim", resp, http.StatusOK)
}

func jp12ClaimIntake(t *testing.T, a *app, reference string) (string, string, string, string) {
	t.Helper()
	var intake, caseRef, registryRef, regRef string
	err := a.services.PaymentsStore.QueryRow(t.Context(), `SELECT intake,case_reference,
		refund_reference,registration_reference FROM payments.refund_claim WHERE reference=$1`,
		reference).Scan(&intake, &caseRef, &registryRef, &regRef)
	if err != nil {
		t.Fatal(err)
	}
	return intake, caseRef, registryRef, regRef
}

func jp12AssertProblem(t *testing.T, step string, resp httpResult, status int, pointer, reason string) {
	t.Helper()
	problem := journeyProblemResponse(t, step, resp, status)
	for _, issue := range problem.Errors {
		if issue.Pointer == pointer && issue.Reason == reason && strings.TrimSpace(issue.Detail) != "" {
			return
		}
	}
	t.Fatalf("%s: errors = %+v, want %s %s with detail", step, problem.Errors, pointer, reason)
}

func (j *jp12Journey) assertFunding() {
	t, a := j.t, j.a
	fund := func(token string, claims []string, total string) httpResult {
		body := map[string]any{jp12ClaimsField: claims}
		if total != "" {
			body["total"] = total
		}
		return journeyStepRequest(t, a, "record funding", http.MethodPost,
			paymentsmodule.RefundFundingsPath, token, body)
	}
	refusal := fund(cast.RefundApprover.Token, []string{j.c1.Reference}, jp12ClaimResidualOne)
	jp12AssertProblem(t, "approver as funder", refusal, http.StatusForbidden, jp12ClaimsPointer, "approver_is_funder")
	funded := fund(cast.TreasuryOfficer.Token,
		[]string{j.c1.Reference, j.c2.Reference}, jp12FundingTotal)
	funding := journeyDecodeResponse[paymentsmodule.RefundFunding](t, "record funding",
		funded, http.StatusCreated)
	if funding.Total != jp12FundingTotal || len(funding.Claims) != 2 {
		t.Fatalf("funding = %+v, want total %s for two claims", funding, jp12FundingTotal)
	}
	for _, item := range []struct {
		claim paymentsmodule.RefundClaim
		owner string
	}{{j.c1, j.t1.owner}, {j.c2, j.t2.owner}} {
		read := jp12ReadClaim(t, a, item.owner, item.claim.Reference)
		if read.State != paymentsmodule.RefundClaimStateQueued {
			t.Fatalf("funded claim %s state = %q, want queued", item.claim.Reference, read.State)
		}
	}
	c3 := jp12ReadClaim(t, a, j.t3.owner, j.c3.Reference)
	if c3.State != paymentsmodule.RefundClaimStateAwaitingFunding ||
		c3.NetAgeDays != 0 || c3.DueDay != jp12ClaimDueDay {
		t.Fatalf("unfunded claim = %+v, want awaiting_funding aged zero days due %s",
			c3, jp12ClaimDueDay)
	}
	again := fund(cast.TreasuryOfficer.Token, []string{j.c1.Reference}, "")
	jp12AssertProblem(t, "funding a queued claim", again,
		http.StatusUnprocessableEntity, "/claims/0", "claim_not_queued")
}

func (j *jp12Journey) assertPreparedBatchAndFile() {
	t, a := j.t, j.a
	funded := journeyStepRequest(t, a, "fund third claim", http.MethodPost,
		paymentsmodule.RefundFundingsPath, cast.TreasuryOfficer.Token,
		map[string]any{jp12ClaimsField: []string{j.c3.Reference}})
	journeyStatus(t, "fund third claim", funded, http.StatusCreated)
	tooLarge := journeyStepRequest(t, a, "prepare oversized batch", http.MethodPost,
		paymentsmodule.PayoutBatchesPath, cast.TreasuryOfficer.Token,
		map[string]any{jp12ClaimsField: []string{j.c1.Reference, j.c2.Reference, j.c3.Reference}})
	jp12AssertProblem(t, "prepare oversized batch", tooLarge,
		http.StatusUnprocessableEntity, jp12ClaimsPointer, "batch_too_large")
	prepared := journeyStepRequest(t, a, "prepare batch", http.MethodPost,
		paymentsmodule.PayoutBatchesPath, cast.TreasuryOfficer.Token,
		map[string]any{jp12ClaimsField: []string{j.c1.Reference, j.c2.Reference}})
	batch := journeyDecodeResponse[paymentsmodule.PayoutBatch](t, "prepare batch",
		prepared, http.StatusCreated)
	j.batch = batch
	if batch.State != paymentsmodule.PayoutBatchStatePrepared ||
		batch.InstructionCount != 2 || batch.ControlSum != jp12FundingTotal ||
		batch.Total != jp12FundingTotal || len(batch.Instructions) != 2 ||
		batch.Instructions[0].ClaimReference != j.c1.Reference ||
		batch.Instructions[0].Amount != jp12ClaimResidualOne ||
		batch.Instructions[1].ClaimReference != j.c2.Reference ||
		batch.Instructions[1].Amount != jp12ClaimAmountTwo {
		t.Fatalf("prepared batch = %+v", batch)
	}
	path := paymentsmodule.PayoutBatchesPath + "/" + batch.Reference + jp12FilePart
	first := journeyCall(t, a, "read payout file", http.MethodGet, path,
		cast.TreasuryOfficer.Token, "")
	second := journeyCall(t, a, "read payout file again", http.MethodGet, path,
		cast.TreasuryOfficer.Token, "")
	golden, err := os.ReadFile(filepath.Join("testdata", jp12MainPayoutFile))
	if err != nil {
		t.Fatalf("read golden payout file: %v", err)
	}
	j.golden = golden
	if first.Status != http.StatusOK || first.Header.Get("X-Content-SHA256") != batch.FileSHA256 ||
		first.Header.Get("X-Instruction-Count") != "2" ||
		first.Header.Get("X-Control-Sum") != jp12FundingTotal ||
		string(first.Body) != string(golden) || string(second.Body) != string(golden) {
		t.Fatalf("payout file response = %d headers %v body %s",
			first.Status, first.Header, first.Body)
	}
	secondBatch := journeyStepRequest(t, a, "second batch with C1", http.MethodPost,
		paymentsmodule.PayoutBatchesPath, cast.TreasuryOfficer.Token,
		map[string]any{jp12ClaimsField: []string{j.c1.Reference}})
	jp12AssertProblem(t, "second batch with C1", secondBatch,
		http.StatusUnprocessableEntity, "/claims/0", "claim_not_queued")
}

func (j *jp12Journey) assertReleaseRefusalsAndHandoff() {
	t, a := j.t, j.a
	path := paymentsmodule.PayoutBatchesPath + "/" + j.batch.Reference + "/signature"
	own := journeyStepRequest(t, a, "preparer signs", http.MethodPost, path,
		cast.TreasuryOfficer.Token, nil)
	jp12AssertProblem(t, "preparer signs", own,
		http.StatusForbidden, "/released_by", "preparer_is_releaser")
	approver := journeyStepRequest(t, a, "approver signs", http.MethodPost, path,
		cast.RefundApprover.Token, nil)
	jp12AssertProblem(t, "approver signs", approver,
		http.StatusForbidden, jp12ClaimsPointer, "approver_is_releaser")
	jp12TamperPayoutFile(t, a, j.batch.Reference, []byte("<tampered-payout-file/>"))
	tampered := journeyStepRequest(t, a, "sign tampered file", http.MethodPost, path,
		cast.TreasuryOfficer2.Token, nil)
	jp12AssertProblem(t, "sign tampered file", tampered,
		http.StatusConflict, jp12FilePart, "digest_mismatch")
	if jp12ChannelFile(t, j.channelDir, j.batch.Reference) != nil {
		t.Fatal("tampered file was handed over")
	}
	jp12TamperPayoutFile(t, a, j.batch.Reference, j.golden)
	if err := os.Chmod(j.channelDir, 0o555); err != nil {
		t.Fatal(err)
	}
	released := journeyStepRequest(t, a, "second officer signs", http.MethodPost, path,
		cast.TreasuryOfficer2.Token, nil)
	if err := os.Chmod(j.channelDir, 0o750); err != nil {
		t.Fatal(err)
	}
	batch := journeyDecodeResponse[paymentsmodule.PayoutBatch](t, "second officer signs",
		released, http.StatusOK)
	if batch.State != paymentsmodule.PayoutBatchStateReleased ||
		batch.Signature == "" || batch.SigningKeyID == "" ||
		string(batch.ReleasedBy) != "principal-"+cast.TreasuryOfficer2.Token ||
		len(batch.Instructions) != 2 ||
		batch.Instructions[0].State != paymentsmodule.PayoutInstructionStateSent ||
		batch.Instructions[1].State != paymentsmodule.PayoutInstructionStateSent {
		t.Fatalf("released batch = %+v", batch)
	}
	if data := jp12ChannelFile(t, j.channelDir, j.batch.Reference); data != nil {
		t.Fatalf("channel received file before retry: %s", data)
	}
	if err := a.services.PaymentsJobs.RunHourly(t.Context(),
		paymentsmodule.JobPayoutHandoff, a.clock.Now().UTC()); err != nil {
		t.Fatalf("run payout handoff retry: %v", err)
	}
	if data := jp12ChannelFile(t, j.channelDir, j.batch.Reference); string(data) != string(j.golden) {
		t.Fatalf("channel file = %q, want golden file", data)
	}
	if names := jp12ChannelNames(t, j.channelDir, j.batch.Reference); len(names) != 1 {
		t.Fatalf("channel files for batch = %v, want one", names)
	}
	again := journeyStepRequest(t, a, "sign again", http.MethodPost, path,
		cast.TreasuryOfficer2.Token, nil)
	jp12AssertProblem(t, "sign again", again,
		http.StatusConflict, "/state", "batch_already_released")
	if names := jp12ChannelNames(t, j.channelDir, j.batch.Reference); len(names) != 1 {
		t.Fatalf("channel files after repeated sign = %v, want one", names)
	}
}

func (j *jp12Journey) assertC2StatusAndReplay() {
	t, a := j.t, j.a
	status := pain002Status(a.pack, pain002Spec{
		MessageID: "JP12-STATUS-1", CreatedOn: jp12StatusCreatedOne,
		OriginalMessageID: j.batch.Reference,
		Lines: []paymentFileLine{{
			Reference: j.c2.Reference, AmountMinor: 30050,
			ValueOn: jp12Day, Status: jp12StatusAccepted,
		}},
	})
	j.loadStatusFile(status, true)
	batch := j.readBatch()
	if batch.State != paymentsmodule.PayoutBatchStatePartSettled {
		t.Fatalf("batch after partial status = %+v, want part_settled", batch)
	}
	jp12AssertInstructionState(t, batch, j.c1.Reference, paymentsmodule.PayoutInstructionStateSent)
	jp12AssertInstructionState(t, batch, j.c2.Reference, paymentsmodule.PayoutInstructionStateSettled)
	paymentFamilyDrain(t, a)
	if claim := jp12ReadClaim(t, a, j.t2.owner, j.c2.Reference); claim.State != paymentsmodule.RefundClaimStatePaid {
		t.Fatalf("C2 claim after settlement = %+v, want paid", claim)
	}
	jp12AssertSentInstruction(t, a, "refund_disbursed", j.c2.Reference)
	j.assertStatusFileRefusals(status)
	jp12FileVATReturn(t, a, j.t2)
}

func jp12FileVATReturn(t *testing.T, a *app, party *jp12Party) {
	t.Helper()
	obligation := filingOpenObligation(t, a, party.owner, party.vat.reference)
	opened := filingSaveCleanDraft(t, a, party.owner, obligation.Reference)
	submitted := a.filingSubmitCall(t, "file VAT return for not yet due case", http.MethodPost,
		jp12ReturnsPath+opened.Reference+"/submission", party.owner,
		`{"acknowledged_warnings":[]}`, "jp12-t2-vat")
	journeyStatus(t, "file VAT return for not yet due case", submitted, http.StatusCreated)
	paymentFamilyDrain(t, a)
}

func (j *jp12Journey) assertStatusFileRefusals(first []byte) {
	t, a := j.t, j.a
	malformed := a.doStatusFile(t, []byte("<not-xml"))
	jp12AssertProblem(t, "malformed status file", malformed,
		http.StatusUnprocessableEntity, jp12FilePart, "status_file_malformed")
	unknown := pain002Status(a.pack, pain002Spec{
		MessageID: "JP12-STATUS-UNKNOWN", CreatedOn: "2027-01-05T10:01:00Z",
		OriginalMessageID: j.batch.Reference,
		Lines: []paymentFileLine{{
			Reference: "RFC-JP12-UNKNOWN", AmountMinor: 30050,
			ValueOn: jp12Day, Status: jp12StatusAccepted,
		}},
	})
	unknownResp := a.doStatusFile(t, unknown)
	jp12AssertProblem(t, "unknown end to end", unknownResp,
		http.StatusUnprocessableEntity, jp12FilePart, "end_to_end_unknown")
	repeated := a.doStatusFile(t, first)
	jp12AssertProblem(t, "repeat status file", repeated,
		http.StatusConflict, jp12FilePart, "status_file_already_loaded")
}

func (j *jp12Journey) assertC1StatusAndNotice() {
	t, a := j.t, j.a
	status := pain002Status(a.pack, pain002Spec{
		MessageID: "JP12-STATUS-2", CreatedOn: jp12StatusCreatedTwo,
		OriginalMessageID: j.batch.Reference,
		Lines: []paymentFileLine{{
			Reference: j.c1.Reference, AmountMinor: 1250000,
			ValueOn: jp12Day, Status: jp12StatusAccepted,
		}},
	})
	j.loadStatusFile(status, true)
	batch := j.readBatch()
	if batch.State != paymentsmodule.PayoutBatchStateSettled {
		t.Fatalf("batch after final status = %+v, want settled", batch)
	}
	paymentFamilyDrain(t, a)
	if claim := jp12ReadClaim(t, a, j.t1.owner, j.c1.Reference); claim.State != paymentsmodule.RefundClaimStatePaid {
		t.Fatalf("C1 claim after settlement = %+v, want paid", claim)
	}
	jp12AssertSettlementNotice(t, a, j.c1.Reference)
	j.assertOldStatusFileIgnored()
}

func (j *jp12Journey) assertOldStatusFileIgnored() {
	t, a := j.t, j.a
	before := jp12InstructionCount(t, a)
	old := pain002Status(a.pack, pain002Spec{
		MessageID: "JP12-STATUS-OLD", CreatedOn: jp12StatusCreatedOld,
		OriginalMessageID: j.batch.Reference,
		Lines: []paymentFileLine{{
			Reference: j.c2.Reference, AmountMinor: 30050,
			ValueOn: jp12Day, Status: jp12StatusPending,
		}},
	})
	j.loadStatusFile(old, false)
	batch := j.readBatch()
	jp12AssertInstructionState(t, batch, j.c2.Reference, paymentsmodule.PayoutInstructionStateSettled)
	if claim := jp12ReadClaim(t, a, j.t2.owner, j.c2.Reference); claim.State != paymentsmodule.RefundClaimStatePaid {
		t.Fatalf("C2 claim after old status = %+v, want paid", claim)
	}
	if after := jp12InstructionCount(t, a); after != before {
		t.Fatalf("instructions after old status = %d, want %d", after, before)
	}
}

func (j *jp12Journey) assertClosureRefund() {
	t, a := j.t, j.a
	caseRef, clearance := a1tProposeDeregistration(t, a, j.t4.tin, "CESS-JP12-T4")
	gate := a1tBalanceGate(t, clearance)
	if gate.Reason != registration.DeregistrationReasonCreditRefundPending {
		t.Fatalf("T4 balance gate = %+v, want credit_refund_pending", gate)
	}
	j.t4Case = caseRef
	paymentFamilyDrain(t, a)
	claimRef := j.assertRegistryClaimOpened()
	j.t4Claim = claimRef
	jp12AssertDuplicateRegistryTask(t, a, j.t4Case, j.t4.vat.reference)
	approved := jp12ApproveVerifyingClaim(t, a, j.t4.owner, claimRef)
	if approved.State != paymentsmodule.RefundClaimStateAwaitingFunding ||
		approved.Amount != jp12ClosureCredit || approved.NetResidual != jp12ClosureCredit {
		t.Fatalf("T4 claim after approval = %+v", approved)
	}
	paySingleClaim(t, a, j.t4.owner, claimRef, jp12ClosureCredit, jp12Day)
	j.assertRegistryConfirmed()
}

func (j *jp12Journey) assertRegistryClaimOpened() string {
	t, a := j.t, j.a
	list := journeyStepRequest(t, a, "list T4 claims", http.MethodGet,
		jp12TaxpayersPath+j.t4.taxpayerRef+jp12RefundClaimsPath, j.t4.owner, nil)
	claims := journeyDecodeResponse[[]paymentsmodule.RefundClaimSummary](t, "list T4 claims",
		list, http.StatusOK)
	if len(claims) != 1 || claims[0].Amount != jp12ClosureCredit ||
		claims[0].Residual != jp12ClosureCredit || claims[0].State != "verifying" {
		t.Fatalf("T4 claims = %+v, want one verifying 150.00 claim", claims)
	}
	intake, caseRef, registryRef, regRef := jp12ClaimIntake(t, a, claims[0].Reference)
	if intake != jp12DeregistrationKind || caseRef != j.t4Case ||
		registryRef != j.t4Case+jp12RefundVatSuffix || regRef != j.t4.vat.reference {
		t.Fatalf("T4 claim fields = %s/%s/%s/%s", intake, caseRef, registryRef, regRef)
	}
	return claims[0].Reference
}

func jp12AssertDuplicateRegistryTask(t *testing.T, a *app, caseRef, registrationRef string) {
	t.Helper()
	expectedKey := registration.RefundClearanceIdempotencyKey(caseRef, countrypack.TaxTypeVAT)
	key := jp12RegistryTaskKey(t, a, caseRef)
	if key != expectedKey {
		t.Fatalf("registry refund task key = %q, want %q", key, expectedKey)
	}
	consumer := paymentsmodule.ClosureRefundConsumer{
		Store: a.services.PaymentsStore, Pack: a.pack, Clock: a.clock,
		Ledger:   wiring.NewLedgerFacts(a.accountingStore, a.pack),
		Registry: wiring.NewRegistryFacts(a.services.Registration),
	}
	task := paymentsmodule.ClosureRefundTask{
		CaseReference: caseRef, Registration: registrationRef,
		RefundReference: caseRef + jp12RefundVatSuffix, TaxType: countrypack.TaxTypeVAT,
	}
	if err := consumer.Consume(t.Context(), task); err != nil {
		t.Fatalf("redeliver registry task: %v", err)
	}
	var count int
	if err := a.services.PaymentsStore.QueryRow(t.Context(),
		`SELECT count(*) FROM payments.refund_claim WHERE case_reference=$1`, caseRef).
		Scan(&count); err != nil || count != 1 {
		t.Fatalf("claims for %s = %d, want 1 (err=%v)", caseRef, count, err)
	}
	if again := jp12RegistryTaskKey(t, a, caseRef); again != expectedKey {
		t.Fatalf("registry refund task key after redelivery = %q, want %q", again, expectedKey)
	}
}

func jp12RegistryTaskKey(t *testing.T, a *app, caseRef string) string {
	t.Helper()
	var key string
	err := a.store.QueryRow(t.Context(), `SELECT COALESCE(data->>'idempotency_key','')
		FROM domain_events_outbox WHERE event_type='registry.tpn.refund_clearance'
		AND data->>'case_reference'=$1`, caseRef).Scan(&key)
	if err != nil {
		t.Fatalf("read registry refund task key: %v", err)
	}
	return key
}

func paySingleClaim(t *testing.T, a *app, owner, claimRef, amount, day string) {
	t.Helper()
	batch := releaseSingleClaim(t, a, claimRef, amount)
	assertFrozenPayout(t, a, batch.Reference)
	settleSingleClaim(t, a, owner, batch, day)
}

func releaseSingleClaim(t *testing.T, a *app, claimRef, amount string) paymentsmodule.PayoutBatch {
	t.Helper()
	funded := journeyStepRequest(t, a, "fund claim", http.MethodPost,
		paymentsmodule.RefundFundingsPath, cast.TreasuryOfficer.Token,
		map[string]any{jp12ClaimsField: []string{claimRef}})
	funding := journeyDecodeResponse[paymentsmodule.RefundFunding](t, "fund claim",
		funded, http.StatusCreated)
	requireJourneyEqual(t, "funding total", funding.Total, amount)
	prepared := journeyStepRequest(t, a, "prepare batch", http.MethodPost,
		paymentsmodule.PayoutBatchesPath, cast.TreasuryOfficer.Token,
		map[string]any{jp12ClaimsField: []string{claimRef}})
	batch := journeyDecodeResponse[paymentsmodule.PayoutBatch](t, "prepare batch",
		prepared, http.StatusCreated)
	if batch.InstructionCount != 1 || len(batch.Instructions) != 1 || batch.Total != amount ||
		batch.Instructions[0].Amount != amount || batch.Instructions[0].ClaimReference != claimRef {
		t.Fatalf("expected one %s instruction for %s, got %+v", amount, claimRef, batch)
	}
	signed := journeyStepRequest(t, a, "sign batch", http.MethodPost,
		paymentsmodule.PayoutBatchesPath+"/"+batch.Reference+"/signature",
		cast.TreasuryOfficer2.Token, nil)
	released := journeyDecodeResponse[paymentsmodule.PayoutBatch](t, "sign batch",
		signed, http.StatusOK)
	if released.ReleasedBy == "" || released.ReleasedBy == batch.PreparedBy {
		t.Fatalf("payout signer = %s, preparer = %s", released.ReleasedBy, batch.PreparedBy)
	}
	if released.Reference != batch.Reference || released.Total != amount || len(released.Instructions) != 1 ||
		released.Instructions[0].ClaimReference != claimRef || released.Instructions[0].Amount != amount {
		t.Fatalf("released batch differs from prepared batch: %+v", released)
	}
	return batch
}

func settleSingleClaim(t *testing.T, a *app, owner string, batch paymentsmodule.PayoutBatch, day string) {
	t.Helper()
	claimRef, amount := batch.Instructions[0].ClaimReference, batch.Total
	status := pain002Status(a.pack, pain002Spec{
		MessageID: "STATUS-" + claimRef, CreatedOn: day + "T11:00:00Z",
		OriginalMessageID: batch.Reference,
		Lines: []paymentFileLine{{
			Reference: claimRef, AmountMinor: jp20Minor(t, amount),
			ValueOn: day, Status: jp12StatusAccepted,
		}},
	})
	loaded := a.doStatusFile(t, status)
	file := journeyDecodeResponse[paymentsmodule.PayoutStatusFile](t, "load status",
		loaded, http.StatusCreated)
	if !file.Applied || file.BatchReference != batch.Reference {
		t.Fatalf("status file = %+v", file)
	}
	paymentFamilyDrain(t, a)
	if claim := jp12ReadClaim(t, a, owner, claimRef); claim.State != paymentsmodule.RefundClaimStatePaid {
		t.Fatalf("claim after settlement = %+v, want paid", claim)
	}
}

func (j *jp12Journey) assertRegistryConfirmed() {
	t, a := j.t, j.a
	refundRef := j.t4Case + jp12RefundVatSuffix
	var state string
	if err := a.store.QueryRow(t.Context(),
		`SELECT state FROM deregistration_refund_request WHERE reference=$1`, refundRef).
		Scan(&state); err != nil || state != registration.DeregistrationRefundStateConfirmed {
		t.Fatalf("registry refund state = %q, want confirmed (err=%v)", state, err)
	}
	var audits int
	if err := a.store.QueryRow(t.Context(), `SELECT count(*) FROM audit_record
		WHERE target=$1 AND action='refund_settlement_recorded'
		AND actor='payments-refund-settlement' AND office='A' AND channel='service'`,
		refundRef).Scan(&audits); err != nil || audits != 1 {
		t.Fatalf("refund settlement audits = %d, want 1 (err=%v)", audits, err)
	}
	jp12DailyWork(t, a)
	clearance, err := a.services.Registration.GetDeregistrationClearance(t.Context(), j.t4Case)
	if err != nil {
		t.Fatal(err)
	}
	gate := a1tBalanceGate(t, clearance)
	if gate.Outcome != registration.SuspensionCheckPassed ||
		gate.Reason != registration.DeregistrationReasonZeroBalance {
		t.Fatalf("T4 closure gate after payment = %+v, want passed zero_balance", gate)
	}
	balance := epConsolidatedBalance(t, a, j.t4.taxpayerRef)
	if balance.Balance != jp12ZeroAmount || balance.RefundableNetCredit != jp12ZeroAmount {
		t.Fatalf("T4 ledger balance = %+v, want zero", balance)
	}
}

func (j *jp12Journey) assertReadbackOpensOneClaim() {
	t, a := j.t, j.a
	j.bank.creditAccount(t, j.t1.a1sParty, "PAY-JP12-T5", jp12ClosureCredit)
	paymentFamilyDrain(t, a)
	caseRef, clearance := a1tProposeDeregistration(t, a, j.t1.tin, "CESS-JP12-T5")
	gate := a1tBalanceGate(t, clearance)
	if gate.Reason != registration.DeregistrationReasonCreditRefundPending {
		t.Fatalf("T5 balance gate = %+v, want credit_refund_pending", gate)
	}
	if err := a.services.ClosureRefundReadback.Run(t.Context()); err != nil {
		t.Fatalf("run closure refund readback: %v", err)
	}
	first := jp12NewClaim(t, j.listClaims(t, j.t1), j.c1.Reference)
	if first == nil || first.State != "submitted" || first.Amount != jp12ClosureCredit {
		t.Fatalf("T5 claims after readback = %+v", first)
	}
	intake, claimCase, registryRef, regRef := jp12ClaimIntake(t, a, first.Reference)
	if intake != jp12DeregistrationKind || claimCase != caseRef ||
		registryRef != caseRef+jp12RefundVatSuffix || regRef != j.t1.vat.reference {
		t.Fatalf("T5 readback claim fields = %s/%s/%s/%s", intake, claimCase, registryRef, regRef)
	}
	if err := a.services.ClosureRefundReadback.Run(t.Context()); err != nil {
		t.Fatalf("repeat closure refund readback: %v", err)
	}
	again := j.listClaims(t, j.t1)
	if len(again) != 2 || jp12NewClaim(t, again, j.c1.Reference).Reference != first.Reference {
		t.Fatalf("T5 claims after repeated readback = %+v", again)
	}
}

func jp12NewClaim(t *testing.T, claims []paymentsmodule.RefundClaimSummary,
	known string,
) *paymentsmodule.RefundClaimSummary {
	t.Helper()
	for i := range claims {
		if claims[i].Reference != known {
			return &claims[i]
		}
	}
	return nil
}

func (j *jp12Journey) listClaims(t *testing.T, party *jp12Party) []paymentsmodule.RefundClaimSummary {
	t.Helper()
	resp := journeyStepRequest(t, j.a, "list refund claims", http.MethodGet,
		jp12TaxpayersPath+party.taxpayerRef+jp12RefundClaimsPath, party.owner, nil)
	return journeyDecodeResponse[[]paymentsmodule.RefundClaimSummary](t, "list refund claims",
		resp, http.StatusOK)
}

func (j *jp12Journey) assertNotYetDueStopsClosure() {
	t, a := j.t, j.a
	caseRef, clearance := a1tProposeDeregistration(t, a, j.t2.tin, "CESS-JP12-T6")
	gate := a1tBalanceGate(t, clearance)
	if gate.Outcome != registration.SuspensionCheckFailed ||
		gate.Reason != registration.DeregistrationReasonPostedNotYetDue {
		t.Fatalf("T6 balance gate = %+v, want failed posted_not_yet_due", gate)
	}
	tasks := journeyCount(t, a, `SELECT count(*) FROM domain_events_outbox
		WHERE event_type='registry.tpn.refund_clearance' AND data->>'case_reference'=$1`, caseRef)
	if tasks != 0 {
		t.Fatalf("T6 refund tasks = %d, want none", tasks)
	}
	claims := j.listClaims(t, j.t2)
	if len(claims) != 1 || claims[0].Reference != j.c2.Reference {
		t.Fatalf("T6 taxpayer claims = %+v, want only the earlier paid claim", claims)
	}
}

func (j *jp12Journey) assertLedgerAndPayables() {
	t, a := j.t, j.a
	jp12AssertSettledPayable(t, a, j.c1.Reference, jp12ClaimResidualOne, jp12SetOffAmount)
	jp12AssertSettledPayable(t, a, j.c2.Reference, jp12ClaimAmountTwo, "")
	jp12AssertSettledPayable(t, a, j.t4Claim, jp12ClosureCredit, "")
	jp12AssertDisbursement(t, a, j.c1.Reference, jp12ClaimResidualOne, jp12Day)
	jp12AssertDisbursement(t, a, j.c2.Reference, jp12ClaimAmountTwo, jp12Day)
	jp12AssertDisbursement(t, a, j.t4Claim, jp12ClosureCredit, jp12Day)
}

func jp12AssertSettledPayable(t *testing.T, a *app, reference, amount, setOff string) {
	t.Helper()
	if reference == "" {
		return
	}
	ledger := refundLedger(t, a, reference)
	if ledger.Payable == nil || ledger.Payable.State != "settled" ||
		ledger.JournalLock.Held {
		t.Fatalf("payable for %s = %+v, want settled and unlocked", reference, ledger)
	}
	if amount == "" {
		return
	}
	if ledger.Payable.Amount != amount || ledger.Payable.Interest != jp12ZeroAmount {
		t.Fatalf("payable for %s = %+v, want %s and 0.00 interest", reference, ledger.Payable, amount)
	}
	if setOff == "" {
		if len(ledger.SetOffs) != 0 {
			t.Fatalf("set-offs for %s = %+v, want none", reference, ledger.SetOffs)
		}
		return
	}
	if len(ledger.SetOffs) != 1 || ledger.SetOffs[0].Amount != setOff {
		t.Fatalf("set-offs for %s = %+v, want %s", reference, ledger.SetOffs, setOff)
	}
}

func jp12AssertDisbursement(t *testing.T, a *app, claimRef, amount, day string) {
	t.Helper()
	resp := journeyCall(t, a, "read refund cash journal", http.MethodGet,
		"/api/v1/cash-journals/refunds", cast.TreasuryOfficer.Token, "")
	journal := journeyDecodeResponse[jp12CashJournal](t, "read refund cash journal",
		resp, http.StatusOK)
	for _, line := range journal.Lines {
		if line.Amount != amount || line.RecordedAt.UTC().Format(time.DateOnly) != day {
			continue
		}
		detailResp := journeyCall(t, a, "read disbursement journal", http.MethodGet,
			"/api/v1/journals/"+line.Journal, cast.TreasuryOfficer.Token, "")
		detail := journeyDecodeResponse[jp12JournalView](t, "read disbursement journal",
			detailResp, http.StatusOK)
		if jp12AssertJournalEntry(t, detail, claimRef, amount, day) {
			return
		}
	}
	t.Fatalf("no refund cash disbursement for %s of %s on %s in %+v",
		claimRef, amount, day, journal.Lines)
}

func jp12AssertJournalEntry(t *testing.T, detail jp12JournalView, claimRef, amount, day string) bool {
	t.Helper()
	want := "refund_disbursed:" + claimRef
	for _, entry := range detail.Entries {
		if entry.Kind != "refund" || entry.Source != paymentcontract.Source ||
			entry.BusinessReference != want || entry.EffectiveOn != day {
			continue
		}
		debit, credit := false, false
		for _, line := range entry.Lines {
			debit = debit || (line.Side == "debit" && line.LedgerAccount == "2300" && line.Amount == amount)
			credit = credit || (line.Side == "credit" && line.LedgerAccount == "1020" &&
				line.Amount == amount && line.BankAccount == "refunds")
		}
		if debit && credit {
			return true
		}
	}
	return false
}

func jp12AssertSettlementNotice(t *testing.T, a *app, claimRef string) {
	t.Helper()
	var raw []byte
	err := a.services.PaymentsStore.QueryRow(t.Context(), `SELECT data FROM payments.outbox
		WHERE event_type=$1 AND subject=$2`, paymentsmodule.RefundSettledNotifiedType, claimRef).Scan(&raw)
	if err != nil {
		t.Fatalf("read refund settled notice: %v", err)
	}
	var notice paymentsmodule.RefundSettledNotified
	if err := json.Unmarshal(raw, &notice); err != nil {
		t.Fatal(err)
	}
	if notice.ApprovedAmount != jp12ClaimAmountOne || notice.Interest != jp12ZeroAmount ||
		notice.AmountPaid != jp12ClaimResidualOne || len(notice.SetOffs) != 1 ||
		notice.SetOffs[0].Amount != jp12SetOffAmount {
		t.Fatalf("settlement notice = %+v", notice)
	}
}

func (j *jp12Journey) loadStatusFile(content []byte, wantApplied bool) {
	t := j.t
	t.Helper()
	resp := j.a.doStatusFile(t, content)
	file := journeyDecodeResponse[paymentsmodule.PayoutStatusFile](t, "load status file",
		resp, http.StatusCreated)
	if file.Applied != wantApplied {
		t.Fatalf("status file applied = %t, want %t", file.Applied, wantApplied)
	}
}

func (a *app) doStatusFile(t *testing.T, content []byte) httpResult {
	t.Helper()
	resp, err := a.do(t.Context(), http.MethodPost,
		paymentsmodule.PayoutStatusFilesPath, cast.TreasuryOfficer.Token,
		string(content), "")
	if err != nil {
		t.Fatalf("load status file: %v", err)
	}
	return resp
}

func jp12AssertInstructionState(t *testing.T, batch paymentsmodule.PayoutBatch,
	claimRef, want string) {
	t.Helper()
	for _, item := range batch.Instructions {
		if item.ClaimReference == claimRef {
			if item.State != want {
				t.Fatalf("instruction %s state = %q, want %q", claimRef, item.State, want)
			}
			return
		}
	}
	t.Fatalf("batch has no instruction for %s", claimRef)
}

func jp12AssertSentInstruction(t *testing.T, a *app, message, reference string) {
	t.Helper()
	items := jp12Instructions(t, a, "sent")
	for _, item := range items {
		if item.Message == message && item.Reference == reference {
			return
		}
	}
	t.Fatalf("sent instructions missing %s for %s in %+v", message, reference, items)
}

func jp12Instructions(t *testing.T, a *app, state string) []paymentsmodule.Instruction {
	t.Helper()
	resp := journeyCall(t, a, "list payment instructions", http.MethodGet,
		"/api/v1/payment-instructions?state="+state, cast.PaymentsOfficer.Token, "")
	return journeyDecodeResponse[[]paymentsmodule.Instruction](t, "list payment instructions",
		resp, http.StatusOK)
}

func jp12InstructionCount(t *testing.T, a *app) int {
	t.Helper()
	return len(jp12Instructions(t, a, "sent")) + len(jp12Instructions(t, a, "answered"))
}

func (j *jp12Journey) readBatch() paymentsmodule.PayoutBatch {
	t := j.t
	t.Helper()
	resp := journeyCall(t, j.a, "read payout batch", http.MethodGet,
		paymentsmodule.PayoutBatchesPath+"/"+j.batch.Reference,
		cast.TreasuryOfficer.Token, "")
	return journeyDecodeResponse[paymentsmodule.PayoutBatch](t, "read payout batch",
		resp, http.StatusOK)
}

func jp12ChannelFile(t *testing.T, dir, batchRef string) []byte {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(dir, batchRef+".xml"))
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		t.Fatalf("read channel file: %v", err)
	}
	return data
}

func jp12ChannelNames(t *testing.T, dir, batchRef string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("read channel directory: %v", err)
	}
	var names []string
	for _, entry := range entries {
		if entry.Name() == batchRef+".xml" {
			names = append(names, entry.Name())
		}
	}
	return names
}

func jp12TamperPayoutFile(t *testing.T, a *app, reference string, content []byte) {
	t.Helper()
	conn, err := pgx.Connect(t.Context(), a.dbURL)
	if err != nil {
		t.Fatalf("connect owner: %v", err)
	}
	defer func() { _ = conn.Close(t.Context()) }()
	if _, err := conn.Exec(t.Context(),
		`ALTER TABLE payments.payout_batch DISABLE TRIGGER payout_batch_file_guard`); err != nil {
		t.Fatalf("disable payout file guard: %v", err)
	}
	if _, err := conn.Exec(t.Context(),
		`UPDATE payments.payout_batch SET file_bytes=$2 WHERE reference=$1`,
		reference, content); err != nil {
		t.Fatalf("write payout file bytes: %v", err)
	}
	if _, err := conn.Exec(t.Context(),
		`ALTER TABLE payments.payout_batch ENABLE TRIGGER payout_batch_file_guard`); err != nil {
		t.Fatalf("enable payout file guard: %v", err)
	}
}
