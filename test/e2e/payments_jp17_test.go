package e2e

import (
	"net/http"
	"strings"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/accounting"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/paymentcontract"
	paymentsmodule "github.com/mtjikuzu/civiclevy/internal/payments"
	"github.com/mtjikuzu/civiclevy/internal/payments/risk"
	"github.com/mtjikuzu/civiclevy/internal/registration"
)

const (
	jp17Label            = "paymentsjp17"
	jp17Day              = "2026-12-15"
	jp17EarlyDay         = "2026-01-10"
	jp17T6RegisterDay    = "2026-04-01"
	jp17T6ReturnDay      = "2026-05-05"
	jp17T2RegisterDay    = "2026-10-15"
	jp17T3AccountDay     = "2026-12-08"
	jp17T3FirstClaimDay  = "2026-12-09"
	jp17T3SecondClaimDay = "2026-12-10"

	jp17Amount100           = "100.00"
	jp17Amount200           = "200.00"
	jp17Amount300           = "300.00"
	jp17Amount4000          = "4000.00"
	jp17Amount9000          = "9000.00"
	jp17Amount1000          = "1000.00"
	jp17Amount20000         = "20000.00"
	jp17Amount10000         = "10000.00"
	jp17Amount11000         = "11000.00"
	jp17NegativeTenThousand = "-10000.00"
	jp17OutcomeApprove      = "approve"
	jp17DecisionApprove     = "approve"
	jp17ReasonApprover      = "maker_is_approver"
	jp17ReasonEvidence      = "evidence_required"
	jp17ReasonRationale     = "rationale_required"
	jp17PointerEvidence     = "/evidence_sha256"
	jp17PointerRationale    = "/rationale"
	jp17FieldRecommendation = "recommendation"
	jp17FieldEvidence       = "evidence_sha256"
	jp17FieldRationale      = "rationale"
	jp17FieldDecision       = "decision"
	jp17FieldAmount         = "amount"
	jp17FieldAccount        = "account_reference"
	jp17FieldTaxpayers      = "taxpayers"
	jp17FieldReason         = "reason"
	jp17FieldRaised         = "raised"
	jp17FieldConsumed       = "consumed"
	jp17FieldUnverified     = "unverified"
	jp17FieldSuspended      = "suspended"
	jp17FieldPending        = "pending"
	jp17FieldApproved       = "approved"
	jp17FieldConfirmed      = "confirmed"
	jp17FieldVerifying      = "verifying"
	jp17FieldReserved       = "reserved"
	jp17FieldAwaiting       = "awaiting_funding"
	jp17FieldApprovedClaim  = "approved"
	jp17FieldPendingClaim   = "pending_approval"
	jp17FieldWithdrawn      = "withdrawn"
	jp17FieldLaneRed        = "red"
	jp17FieldLaneAmber      = "amber"
	jp17FieldLaneGreen      = "green"
	jp17PauseReasonAudit    = "audit_referral"
	jp17BankAccount         = "collections"
	jp17Channel             = "bank_transfer"
	jp17TaxTypeVAT          = "vat"
	jp17TaxTypeIncome       = "income_tax"
	jp17InvoiceFieldsKey    = "fields"
	jp17EvidenceAck         = "input_output_ratio_high"
	jp17Zero                = "0.00"

	jp17IdentifierT1 = "JP17T1PAY001"
	jp17IdentifierT2 = "JP17T2PAY001"
	jp17IdentifierT3 = "JP17T3PAY001"
	jp17IdentifierT5 = "JP17SHARE001"
	jp17IdentifierT6 = "JP17T6PAY001"
	jp17IdentifierT7 = "JP17T7PAY001"

	jp17FieldRevision           = "revision"
	jp17KindIndividual          = "individual"
	jp17ClaimParam              = "claim"
	jp17RegistrationsPath       = "/api/v1/registrations/"
	jp17KindAbroad              = "abroad"
	jp17PrincipalPrefix         = "principal-"
	jp17AccountParam            = "account"
	jp17StepCreateEID           = "create EID draft"
	jp17StepCompleteEID         = "complete EID draft"
	jp17StepSubmitEID           = "submit EID registration"
	jp17StepAttachEvidence      = "attach registration evidence"
	jp17StepVerifyEvidence      = "verify registration evidence"
	jp17StepSubmitRegistration  = "submit registration"
	jp17StepApproveRegistration = "approve registration"
	jp17StepResolveDuplicate    = "resolve duplicate candidate"
	jp17StepCreatePayout        = "create payout account"
	jp17StepRecordLetter        = "record payout letter"
	jp17StepConfirmOwnLetter    = "confirm own payout letter"
	jp17StepConfirmLetter       = "confirm payout letter"
	jp17StepSaveT6Draft         = "save T6 return draft"
	jp17StepSubmitT6            = "submit T6 return"
	jp17StepOutcome             = "record verification outcome"
	jp17StepApproveClaim        = "approve refund claim"
	jp17StepMakerApprove        = "maker approves own outcome"
	jp17StepOverrideNoReason    = "override without rationale"
	jp17StepProposeOverride     = "propose lane override"
	jp17StepRecordLink          = "record payout account link"
	jp17StepAttachProof         = "attach turnover proof"
	jp17StepVerifyProof         = "verify turnover proof"
)

type jp17Taxpayer struct {
	fx              approvedTaxpayer
	taxpayerRef     string
	vatRegistration string
	vatAccount      string
	payoutAccount   string
}

type jp17Fixture struct {
	a         *app
	t1        jp17Taxpayer
	t2        jp17Taxpayer
	t3        jp17Taxpayer
	t4        jp17Taxpayer
	t5        jp17Taxpayer
	t6        jp17Taxpayer
	t7        jp17Taxpayer
	t1Earlier string
	t1Claim   string
	t2Claim   string
	t3Claim1  string
	t3Claim2  string
	t3Claim   string
	t5Claim   string
	t6Claim   string
	t7Claim   string
	t4Account string
}

// TestJP17RouteRefundClaimsByRiskLane proves that refund risk scores explain
// every configured rule and route claims by lane: green inside the band is paid
// automatically, amber waits for desk verification and approval, red refers the
// claim for audit and pauses its clock, a shared account forces red until two
// officers link it, a first claim cannot be green, and a lane override needs a
// second officer.
func TestJP17RouteRefundClaimsByRiskLane(t *testing.T) {
	t.Parallel()
	f := jp17Setup(t)
	jp17OpenGreen(t, f)
	jp17OpenAmber(t, f)
	jp17OpenRed(t, f)
	jp17OpenShared(t, f)
	jp17OpenRatio(t, f)
	drainPaymentsDelivery(t, f.a)
	jp17AssertGreen(t, f)
	jp17AssertAmber(t, f)
	jp17AssertRed(t, f)
	jp17AssertShared(t, f)
	jp17RatioRetry(t, f)
	jp17ReplayAndLedgerCheck(t, f)
}

func jp17Pack(pack *countrypack.Pack) {
	pack.Payments.Risk.Thresholds = countrypack.PaymentsRiskThresholds{Amber: 40, Red: 70}
	pack.Payments.Risk.AutomaticBand = "1000.00"
	rules := pack.Payments.Risk.Rules
	rules[risk.RuleFirstClaim] = countrypack.PaymentsRiskRule{Weight: 20, MinimumLane: risk.LaneAmber}
	rules[risk.RuleNewRegistration] = countrypack.PaymentsRiskRule{Weight: 25}
	rules[risk.RuleStructuring] = countrypack.PaymentsRiskRule{Weight: 40, MinimumLane: risk.LaneAmber}
	rules[risk.RulePayoutAccountChanged] = countrypack.PaymentsRiskRule{Weight: 30}
}

func jp17SetDay(t *testing.T, a *app, day string) {
	t.Helper()
	newFilingClock(t, a).atLocal(day, "12:00:00")
}

func jp17OrgProfile(index int, abroad bool) map[string]any {
	profile := validOrganisationProfile()
	profile["trading_name"] = "JP17C" + itoa(index)
	if abroad {
		profile["incorporation_country"] = "AWAY"
	}
	jp17SetProfileContact(profile, index, "jp17-org-")
	return profile
}

func jp17EIDClaims(index int) map[string]any {
	claims := eidClaims("9000000"+padNumber(index, 2), "Person"+string(rune('A'+index)), "Example", "1985-05-05")
	claims["principal"] = "principal-applicant-1"
	claims["subject"] = "jp17-subject-" + itoa(index)
	return claims
}

func jp17EIDProfile(index int) map[string]any {
	addresses := []string{"1 Main St", "3 North Road", "2 Corrected St"}
	phones := []string{"+12345678", "+12345679", "+19876543"}
	return eidIndividualProfile(jp17EIDClaims(index), map[string]any{
		"contact": map[string]any{
			"email": "jp17-person-" + itoa(index) + "@example.test",
			"phone": phones[index%len(phones)],
		},
		"bank_reference": "BANKU" + padNumber(index, 7),
		"addresses": []any{map[string]any{
			"use": "physical", "first_line": addresses[index%len(addresses)], "locality": "Town",
			"region": "NORTH", "postal_code": "12345", "country": "HOME",
		}},
	})
}

func jp17SetProfileContact(profile map[string]any, index int, prefix string) {
	addresses := []string{"1 Main St", "3 North Road", "1 Company Road"}
	phones := []string{"+12345678", "+12345679", "+19876543"}
	profile["addresses"] = []any{map[string]any{
		"use": "physical", "first_line": addresses[index%len(addresses)], "locality": "Town",
		"region": "NORTH", "postal_code": "12345", "country": "HOME",
	}}
	profile["contact"] = map[string]any{
		"email": prefix + itoa(index) + "@example.test",
		"phone": phones[index%len(phones)],
	}
}

func itoa(value int) string {
	if value == 0 {
		return "0"
	}
	var digits [20]byte
	pos := len(digits)
	for value > 0 {
		pos--
		digits[pos] = byte('0' + value%10)
		value /= 10
	}
	return string(digits[pos:])
}

func padNumber(value, width int) string {
	text := itoa(value)
	for len(text) < width {
		text = "0" + text
	}
	return text
}

func jp17Register(t *testing.T, a *app, kind string, index int, income bool) jp17Taxpayer {
	t.Helper()
	var fx approvedTaxpayer
	if kind == jp17KindIndividual {
		fx = jp17RegisterEIDTaxpayer(t, a, index)
		fx.VAT = activateVAT(t, a, fx, cast.Taxpayer.Token, testTokenCheckerA)
		drainPaymentsDelivery(t, a)
	} else {
		setup := registrationSetup{Kind: "organisation", Applicant: cast.Taxpayer.Token,
			Profile: jp17OrgProfile(index, kind == jp17KindAbroad)}
		fx = jp17RegisterAndApprove(t, a, setup, kind == jp17KindAbroad)
		if kind != jp17KindAbroad {
			fx.VAT = activateVAT(t, a, fx, setup.Applicant, setup.Checker)
		}
		drainPaymentsDelivery(t, a)
	}
	if income {
		activateSuspensionJourneyType(t, a, fx, jp17TaxTypeIncome, false)
		drainPaymentsDelivery(t, a)
	}
	taxpayerRef := fx.Application.TaxpayerRef
	if taxpayerRef == "" {
		t.Fatalf("registration %s has no taxpayer reference", fx.Reference)
	}
	return jp17Taxpayer{
		fx: fx, taxpayerRef: taxpayerRef, vatRegistration: fx.VAT.Reference,
	}
}

func jp17Describe(t *testing.T, a *app, taxpayers ...*jp17Taxpayer) {
	t.Helper()
	for _, tp := range taxpayers {
		if tp.vatRegistration != "" {
			tp.vatAccount = jp17AccountRef(t, a, tp.vatRegistration)
		}
	}
}

func jp17RegisterEIDTaxpayer(t *testing.T, a *app, index int) approvedTaxpayer {
	t.Helper()
	handle := "jp17-eid-" + itoa(index)
	created := journeyCall(t, a, jp17StepCreateEID, http.MethodPost, "/api/v1/parties/drafts",
		cast.Taxpayer.Token, journeyBody(t, jp17StepCreateEID, map[string]any{
			"kind": jp17KindIndividual, "purpose": "full", "eid_assertion": handle,
			"profile": map[string]any{},
		}))
	draft := journeyDecodeResponse[draftResponse](t, jp17StepCreateEID, created, http.StatusCreated)
	revised := journeyCall(t, a, jp17StepCompleteEID, http.MethodPut,
		"/api/v1/parties/drafts/"+draft.Reference, cast.Taxpayer.Token,
		journeyBody(t, jp17StepCompleteEID, map[string]any{
			jp17FieldRevision: draft.Revision, "profile": jp17EIDProfile(index),
		}))
	draft = journeyDecodeResponse[draftResponse](t, jp17StepCompleteEID, revised, http.StatusOK)
	jp17AttachProof(t, a, draft.Reference, draft.Revision, "TURNOVERPROOF")
	submitted := journeyCall(t, a, jp17StepSubmitEID, http.MethodPost,
		jp17RegistrationsPath+draft.Reference+"/submit", cast.Taxpayer.Token,
		journeyBody(t, jp17StepSubmitEID, map[string]any{jp17FieldRevision: draft.Revision}))
	pending := journeyDecodeResponse[journeyApplication](t, jp17StepSubmitEID,
		submitted, http.StatusOK)
	jp17ResolveBlockingCandidates(t, a, draft.Reference, pending)
	approved := journeyCall(t, a, "approve EID registration", http.MethodPost,
		jp17RegistrationsPath+draft.Reference+"/approve", testTokenCheckerA,
		mustApprove(draft.Revision))
	completed := journeyDecodeResponse[applicationResponse](t, "approve EID registration",
		approved, http.StatusOK)
	if completed.Reference != draft.Reference || completed.State != "completed" ||
		completed.Party == "" || completed.Taxpayer == nil || completed.Taxpayer.TIN == "" ||
		completed.Taxpayer.Status != "active" {
		t.Fatalf("approved EID registration = %+v", completed)
	}
	return approvedTaxpayer{
		Application: completed, Reference: draft.Reference,
		Party: completed.Party, TIN: completed.Taxpayer.TIN,
	}
}

func jp17AttachProof(t *testing.T, a *app, reference string, revision int, evidence string) {
	t.Helper()
	path := "/api/v1/parties/drafts/" + reference + "/evidence"
	upload := journeyCall(t, a, jp17StepAttachEvidence, http.MethodPost, path,
		cast.Taxpayer.Token, journeyBody(t, jp17StepAttachEvidence, map[string]any{
			jp17FieldRevision: revision, "reference": evidence,
			"media_type": "application/pdf", "content": []byte("%PDF-1.7\nscan\n%%EOF"),
		}))
	journeyStatus(t, jp17StepAttachEvidence, upload, http.StatusCreated)
	verify := journeyCall(t, a, jp17StepVerifyEvidence, http.MethodPost, path+"/"+evidence,
		testTokenCheckerA, journeyBody(t, jp17StepVerifyEvidence, map[string]any{
			jp17FieldRevision: revision, "version": 1, "action": "verify",
		}))
	journeyStatus(t, jp17StepVerifyEvidence, verify, http.StatusOK)
}

func jp17RegisterAndApprove(t *testing.T, a *app, setup registrationSetup,
	bankConfirmation bool,
) approvedTaxpayer {
	t.Helper()
	setup = setupDefaults(setup)
	today := a.clock.Now().UTC().Format("2006-01-02")
	body, err := draftBody(setup.Kind, "full", setup.Profile)
	if err != nil {
		t.Fatalf("encode registration draft: %v", err)
	}
	created := journeyCall(t, a, "create registration draft", http.MethodPost,
		"/api/v1/parties/drafts", setup.Applicant, body)
	draft := journeyDecodeResponse[draftResponse](t, "create registration draft", created, http.StatusCreated)
	if bankConfirmation {
		jp17AttachProof(t, a, draft.Reference, draft.Revision, "BANKCONFIRM01")
	} else {
		jp17AttachProof(t, a, draft.Reference, draft.Revision, "TURNOVERPROOF")
	}
	submitted := journeyCall(t, a, jp17StepSubmitRegistration, http.MethodPost,
		jp17RegistrationsPath+draft.Reference+"/submit", setup.Applicant,
		journeyBody(t, jp17StepSubmitRegistration, map[string]any{jp17FieldRevision: draft.Revision}))
	app := journeyDecodeResponse[journeyApplication](t, jp17StepSubmitRegistration,
		submitted, http.StatusOK)
	jp17ResolveBlockingCandidates(t, a, draft.Reference, app)
	approveBody := map[string]any{jp17FieldRevision: draft.Revision}
	if bankConfirmation {
		approveBody["bank_confirmation_reference"] = "BANKCONFIRM01"
	}
	approved := journeyCall(t, a, jp17StepApproveRegistration, http.MethodPost,
		jp17RegistrationsPath+draft.Reference+"/approve", setup.Checker,
		journeyBody(t, jp17StepApproveRegistration, approveBody))
	completed := journeyDecodeResponse[applicationResponse](t, jp17StepApproveRegistration,
		approved, http.StatusOK)
	if completed.Reference != draft.Reference || completed.State != "completed" ||
		completed.Party == "" || completed.Taxpayer == nil || completed.Taxpayer.TIN == "" ||
		completed.Taxpayer.Status != "active" || completed.Taxpayer.RegisteredOn != today {
		t.Fatalf("approved registration = %+v, want active taxpayer registered on %s", completed, today)
	}
	return approvedTaxpayer{
		Application: completed, Reference: draft.Reference,
		Party: completed.Party, TIN: completed.Taxpayer.TIN,
	}
}

func jp17ResolveBlockingCandidates(t *testing.T, a *app, reference string, app journeyApplication) {
	t.Helper()
	if app.State != "held" {
		if app.State != "submitted" {
			t.Fatalf("submitted application = %+v, want submitted", app)
		}
		return
	}
	view := journeyDecodeResponse[journeyApplication](t, "read held application",
		journeyCall(t, a, "read held application", http.MethodGet,
			jp17RegistrationsPath+reference, testTokenCheckerA2, ""), http.StatusOK)
	for _, candidate := range view.Candidates {
		if candidate.MatchBand != "blocking" || candidate.Resolution != "open" {
			continue
		}
		path := jp17RegistrationsPath + reference + "/candidates/" +
			candidate.CandidateReference + "/resolve"
		resp := journeyCall(t, a, jp17StepResolveDuplicate, http.MethodPost, path,
			testTokenCheckerA2, journeyBody(t, jp17StepResolveDuplicate, map[string]any{
				jp17FieldRevision: view.Revision, "resolution": "distinct",
				jp17FieldReason: "Separate synthetic taxpayer for risk lane routing.",
			}))
		view = journeyDecodeResponse[journeyApplication](t, jp17StepResolveDuplicate,
			resp, http.StatusOK)
	}
	if view.State != "submitted" {
		t.Fatalf("resolved application = %+v, want submitted", view)
	}
}

func jp17AccountRef(t *testing.T, a *app, registration string) string {
	t.Helper()
	path := jp17Replace(accounting.RegistrationAccountsPath, "registration_reference", registration)
	accounts := journeyDecodeResponse[[]struct {
		Reference string `json:"account_reference"`
	}](t, "taxpayer accounts", journeyCall(t, a, "taxpayer accounts", http.MethodGet, path,
		cast.Taxpayer.Token, ""), http.StatusOK)
	if len(accounts) != 1 || accounts[0].Reference == "" {
		t.Fatalf("registration %s accounts = %+v, want one", registration, accounts)
	}
	return accounts[0].Reference
}

func jp17CreatePayout(t *testing.T, a *app, tp jp17Taxpayer, identifier string) paymentsmodule.PayoutAccount {
	t.Helper()
	holder := readJSONString(t, a.store,
		`SELECT p.display_name FROM party p JOIN taxpayer t ON t.party=p.reference WHERE t.reference=$1`,
		tp.taxpayerRef)
	body := journeyBody(t, jp17StepCreatePayout, paymentsmodule.CreatePayoutAccountRequest{
		TaxpayerReference: tp.taxpayerRef, AccountIdentifier: identifier,
		HolderName: holder, StepUpProof: registration.DefaultOneTimeCode,
	})
	resp := journeyCall(t, a, jp17StepCreatePayout, http.MethodPost,
		paymentsmodule.PayoutAccountsPath, cast.Taxpayer.Token, body)
	return journeyDecodeResponse[paymentsmodule.PayoutAccount](t, jp17StepCreatePayout,
		resp, http.StatusCreated)
}

func jp17VerifyPayout(t *testing.T, a *app, tp jp17Taxpayer, identifier string) string {
	t.Helper()
	account := jp17CreatePayout(t, a, tp, identifier)
	path := jp17Replace(paymentsmodule.PayoutAccountVerificationPath, jp17AccountParam, account.Reference)
	letter := paymentsmodule.PayoutAccountVerificationRequest{
		Method: "bank_letter", EvidenceSHA256: strings.Repeat("a", 64),
	}
	journeyStatus(t, jp17StepRecordLetter, journeyCall(t, a, jp17StepRecordLetter,
		http.MethodPost, path, cast.PaymentsOfficer.Token,
		journeyBody(t, jp17StepRecordLetter, letter)), http.StatusOK)
	letter.Decision = paymentsmodule.PayoutAccountStateVerified
	self := journeyCall(t, a, jp17StepConfirmOwnLetter, http.MethodPost, path,
		cast.PaymentsOfficer.Token, journeyBody(t, jp17StepConfirmOwnLetter, letter))
	jp17RequireMakerApprover(t, jp17StepConfirmOwnLetter, self)
	confirmed := journeyCall(t, a, jp17StepConfirmLetter, http.MethodPost, path,
		cast.PaymentsOfficer2.Token, journeyBody(t, jp17StepConfirmLetter, letter))
	verified := journeyDecodeResponse[paymentsmodule.PayoutAccount](t, jp17StepConfirmLetter,
		confirmed, http.StatusOK)
	if verified.State != paymentsmodule.PayoutAccountStateVerified {
		t.Fatalf("verified payout account = %+v, want verified", verified)
	}
	return verified.Reference
}

func jp17SendFund(t *testing.T, a *app, tp jp17Taxpayer, amount, key string) {
	t.Helper()
	sendPaymentsMessage(t, a, key, paymentMessage("payment_cleared", map[string]any{
		"payment_reference": "PAY-" + strings.ToUpper(key), jp17FieldAmount: amount,
		"currency": a.pack.Currency, "value_date": a.clock.Now().UTC().Format("2006-01-02"),
		"channel": jp17Channel, "bank_account": jp17BankAccount,
		"target": map[string]any{"registration_reference": tp.vatRegistration, "tax_type": jp17TaxTypeVAT},
	}))
}

func jp17OpenClaim(t *testing.T, a *app, tp jp17Taxpayer,
	amount, payout, key string,
) paymentsmodule.RefundClaim {
	t.Helper()
	path := jp17Replace(paymentsmodule.RefundClaimsPath, jp17AccountParam, tp.vatAccount)
	resp, err := a.do(t.Context(), http.MethodPost, path, cast.Taxpayer.Token,
		journeyBody(t, "open refund claim", map[string]any{
			jp17FieldAmount: amount, "payout_account_reference": payout,
		}), key)
	if err != nil {
		t.Fatalf("open refund claim: %v", err)
	}
	return journeyDecodeResponse[paymentsmodule.RefundClaim](t, "open refund claim",
		resp, http.StatusCreated)
}

func jp17ReadClaim(t *testing.T, a *app, reference string) paymentsmodule.RefundClaim {
	t.Helper()
	path := jp17Replace(paymentsmodule.RefundClaimPath, jp17ClaimParam, reference)
	return journeyDecodeResponse[paymentsmodule.RefundClaim](t, "read refund claim",
		journeyCall(t, a, "read refund claim", http.MethodGet, path, cast.RefundOfficer.Token, ""),
		http.StatusOK)
}

func jp17RiskScorePath(reference string) string {
	return jp17Replace(paymentsmodule.RefundRiskScorePath, jp17ClaimParam, reference)
}

func jp17ReadScore(t *testing.T, a *app, reference string) paymentsmodule.RefundRiskScore {
	t.Helper()
	resp := journeyCall(t, a, "read refund risk score", http.MethodGet,
		jp17RiskScorePath(reference), cast.RefundOfficer.Token, "")
	return journeyDecodeResponse[paymentsmodule.RefundRiskScore](t, "read refund risk score",
		resp, http.StatusOK)
}

func jp17AssertScore(t *testing.T, a *app, score paymentsmodule.RefundRiskScore,
	wantScore int, wantLane string, fired map[string]bool,
) {
	t.Helper()
	if score.Score != wantScore || score.Lane != wantLane || score.PackVersion != a.pack.Edition ||
		score.AssessedOn != jp17Day || len(score.Rules) != len(fired) {
		t.Fatalf("risk score = %+v, want %d %s on %s", score, wantScore, wantLane, jp17Day)
	}
	seen := map[string]bool{}
	for _, rule := range score.Rules {
		want, ok := fired[rule.Kind]
		if !ok || rule.Fired != want || rule.Fact == "" || rule.Weight <= 0 {
			t.Fatalf("risk rule = %+v, want fired=%t present", rule, want)
		}
		seen[rule.Kind] = true
	}
	if len(seen) != len(fired) {
		t.Fatalf("risk rules = %+v, missing configured rule", score.Rules)
	}
}

func jp17Rule(t *testing.T, score paymentsmodule.RefundRiskScore, kind string) risk.RuleResult {
	t.Helper()
	for _, rule := range score.Rules {
		if rule.Kind == kind {
			return rule
		}
	}
	t.Fatalf("risk score missing %s: %+v", kind, score.Rules)
	return risk.RuleResult{}
}

func jp17AllRulesFired(value bool) map[string]bool {
	return map[string]bool{
		risk.RuleFirstClaim: value, risk.RuleNewRegistration: value,
		risk.RuleRatioOutlier: value, risk.RuleStructuring: value,
		risk.RulePayoutAccountChanged: value, risk.RuleSharedPayoutAccount: value,
	}
}

func jp17Setup(t *testing.T) *jp17Fixture {
	t.Helper()
	dir := t.TempDir()
	for _, index := range []int{2, 3, 5, 6, 7} {
		writeEIDAssertion(t, dir, "jp17-eid-"+itoa(index), jp17EIDClaims(index))
	}
	a := startSimulatedPaymentsWithEnv(t, jp17Label, jp17Pack, map[string]string{"CIVICLEVY_EID_DIR": dir})
	f := &jp17Fixture{a: a}
	jp17SetDay(t, a, jp17EarlyDay)
	f.t1 = jp17Register(t, a, "organisation", 1, true)
	f.t3 = jp17Register(t, a, jp17KindIndividual, 3, false)
	f.t4 = jp17Register(t, a, jp17KindAbroad, 4, false)
	f.t5 = jp17Register(t, a, jp17KindIndividual, 5, false)
	f.t7 = jp17Register(t, a, jp17KindIndividual, 7, false)
	jp17Describe(t, a, &f.t1, &f.t3, &f.t5, &f.t7)
	f.t1.payoutAccount = jp17VerifyPayout(t, a, f.t1, jp17IdentifierT1)
	f.t5.payoutAccount = jp17VerifyPayout(t, a, f.t5, jp17IdentifierT5)
	f.t7.payoutAccount = jp17VerifyPayout(t, a, f.t7, jp17IdentifierT7)

	jp17SetDay(t, a, jp17T2RegisterDay)
	f.t2 = jp17Register(t, a, jp17KindIndividual, 2, false)
	jp17Describe(t, a, &f.t2)
	f.t2.payoutAccount = jp17VerifyPayout(t, a, f.t2, jp17IdentifierT2)

	jp17SetDay(t, a, jp17T6RegisterDay)
	f.t6 = jp17Register(t, a, jp17KindIndividual, 6, false)
	jp17Describe(t, a, &f.t6)
	f.t6.payoutAccount = jp17VerifyPayout(t, a, f.t6, jp17IdentifierT6)
	jp17SetDay(t, a, jp17T6ReturnDay)
	jp17FileT6Return(t, a, f.t6)

	jp17SetDay(t, a, jp17T3AccountDay)
	f.t3.payoutAccount = jp17VerifyPayout(t, a, f.t3, jp17IdentifierT3)
	jp17SetDay(t, a, jp17T3FirstClaimDay)
	jp17SendFund(t, a, f.t3, jp17Amount20000, "jp17-t3-fund")
	jp17SendFund(t, a, f.t1, jp17Amount1000, "jp17-t1-fund")
	drainPaymentsDelivery(t, a)
	f.t3Claim1 = jp17DisposeEarlierClaim(t, a, f.t3, jp17Amount4000, "jp17-t3-claim-1")
	f.t1Earlier = jp17DisposeEarlierClaim(t, a, f.t1, jp17Amount100, "jp17-t1-earlier")
	drainPaymentsDelivery(t, a)

	jp17SetDay(t, a, jp17T3SecondClaimDay)
	f.t3Claim2 = jp17DisposeEarlierClaim(t, a, f.t3, jp17Amount4000, "jp17-t3-claim-2")
	drainPaymentsDelivery(t, a)

	jp17SetDay(t, a, jp17Day)
	jp17SendFund(t, a, f.t2, jp17Amount1000, "jp17-t2-fund")
	jp17SendFund(t, a, f.t5, jp17Amount1000, "jp17-t5-fund")
	jp17SendFund(t, a, f.t7, jp17Amount1000, "jp17-t7-fund")
	drainPaymentsDelivery(t, a)
	return f
}

func jp17DisposeEarlierClaim(t *testing.T, a *app, tp jp17Taxpayer,
	amount, key string,
) string {
	t.Helper()
	claim := jp17OpenClaim(t, a, tp, amount, tp.payoutAccount, key)
	path := jp17Replace(paymentsmodule.RefundClaimWithdrawalPath, jp17ClaimParam, claim.Reference)
	withdrawn := journeyDecodeResponse[paymentsmodule.RefundClaim](t, "close earlier claim",
		journeyCall(t, a, "close earlier claim", http.MethodPost, path,
			cast.Taxpayer.Token, ""), http.StatusOK)
	if withdrawn.State != jp17FieldWithdrawn {
		t.Fatalf("closed earlier claim = %+v, want withdrawn", withdrawn)
	}
	return claim.Reference
}

func jp17FileT6Return(t *testing.T, a *app, tp jp17Taxpayer) {
	t.Helper()
	newFilingClock(t, a).runDailyWork()
	obligation := filingOpenObligation(t, a, cast.Taxpayer.Token, tp.vatRegistration)
	opened := filingOpenReturn(t, a, cast.Taxpayer.Token, obligation.Reference)
	fields := map[string]any{
		"box_01_std_sales": jp17Amount10000, "box_02_output_vat": jp17Amount1000,
		"box_03_input_vat": jp17Amount11000, "box_04_import_vat": jp17Zero,
		"box_05_net_tax_due": jp17NegativeTenThousand,
	}
	saved := a.filingSubmitCall(t, jp17StepSaveT6Draft, http.MethodPut,
		"/api/v1/returns/"+opened.Reference+"/draft", cast.Taxpayer.Token,
		journeyBody(t, jp17StepSaveT6Draft, map[string]any{
			jp17FieldRevision: opened.Revision, jp17InvoiceFieldsKey: fields,
		}), "")
	journeyStatus(t, jp17StepSaveT6Draft, saved, http.StatusOK)
	submitted := a.filingSubmitCall(t, jp17StepSubmitT6, http.MethodPost,
		"/api/v1/returns/"+opened.Reference+"/submission", cast.Taxpayer.Token,
		journeyBody(t, jp17StepSubmitT6, map[string]any{"acknowledged_warnings": []string{jp17EvidenceAck}}),
		"jp17-t6-return")
	journeyStatus(t, jp17StepSubmitT6, submitted, http.StatusCreated)
	drainPaymentsDelivery(t, a)
}

func jp17OutcomeCall(t *testing.T, a *app, reference string, body map[string]any) httpResult {
	t.Helper()
	path := jp17Replace(paymentsmodule.RefundClaimVerificationOutcomePath, jp17ClaimParam, reference)
	return journeyCall(t, a, jp17StepOutcome, http.MethodPost, path,
		cast.RefundOfficer.Token, journeyBody(t, jp17StepOutcome, body))
}

func jp17Outcome(t *testing.T, a *app, reference string) paymentsmodule.RefundClaim {
	t.Helper()
	resp := jp17OutcomeCall(t, a, reference, map[string]any{
		jp17FieldRecommendation: jp17OutcomeApprove,
		jp17FieldEvidence:       strings.Repeat("b", 64),
		jp17FieldRationale:      "Documents match.",
	})
	return journeyDecodeResponse[paymentsmodule.RefundClaim](t, jp17StepOutcome,
		resp, http.StatusOK)
}

func jp17Decision(t *testing.T, a *app, reference string) paymentsmodule.RefundClaim {
	t.Helper()
	path := jp17Replace(paymentsmodule.RefundClaimDecisionPath, jp17ClaimParam, reference)
	return journeyDecodeResponse[paymentsmodule.RefundClaim](t, jp17StepApproveClaim,
		journeyCall(t, a, jp17StepApproveClaim, http.MethodPost, path,
			cast.RefundApprover.Token, journeyBody(t, jp17StepApproveClaim, map[string]any{
				jp17FieldDecision: jp17DecisionApprove, jp17FieldRationale: "Amount checked.",
			})), http.StatusOK)
}

func jp17OpenGreen(t *testing.T, f *jp17Fixture) {
	t.Helper()
	f.t1Claim = jp17OpenClaim(t, f.a, f.t1, jp17Amount200, f.t1.payoutAccount, "jp17-t1-claim").Reference
}

func jp17OpenAmber(t *testing.T, f *jp17Fixture) {
	t.Helper()
	f.t2Claim = jp17OpenClaim(t, f.a, f.t2, jp17Amount300, f.t2.payoutAccount, "jp17-t2-claim").Reference
	f.t7Claim = jp17OpenClaim(t, f.a, f.t7, jp17Amount200, f.t7.payoutAccount, "jp17-t7-claim").Reference
}

func jp17OpenRed(t *testing.T, f *jp17Fixture) {
	t.Helper()
	f.t3Claim = jp17OpenClaim(t, f.a, f.t3, jp17Amount4000, f.t3.payoutAccount, "jp17-t3-claim").Reference
}

func jp17OpenShared(t *testing.T, f *jp17Fixture) {
	t.Helper()
	shared := jp17CreatePayout(t, f.a, f.t4, jp17IdentifierT5)
	f.t4Account = shared.Reference
	if shared.State != jp17FieldSuspended {
		t.Fatalf("shared payout account = %+v, want suspended", shared)
	}
	f.t5Claim = jp17OpenClaim(t, f.a, f.t5, jp17Amount200, f.t5.payoutAccount, "jp17-t5-claim").Reference
}

func jp17OpenRatio(t *testing.T, f *jp17Fixture) {
	t.Helper()
	f.t6Claim = jp17OpenClaim(t, f.a, f.t6, jp17Amount9000, f.t6.payoutAccount, "jp17-t6-claim").Reference
	f.a.filingFacts.SetFailure(true)
}

func jp17AssertGreen(t *testing.T, f *jp17Fixture) {
	t.Helper()
	read := jp17ReadClaim(t, f.a, f.t1Claim)
	if read.State != jp17FieldAwaiting || !read.ApprovedBySystem || read.Amount != jp17Amount200 {
		t.Fatalf("green claim = %+v, want system approved awaiting funding", read)
	}
	score := jp17ReadScore(t, f.a, f.t1Claim)
	jp17AssertScore(t, f.a, score, 0, jp17FieldLaneGreen, jp17AllRulesFired(false))
}

func jp17AssertAmber(t *testing.T, f *jp17Fixture) {
	t.Helper()
	a := f.a
	if read := jp17ReadClaim(t, a, f.t2Claim); read.State != jp17FieldVerifying {
		t.Fatalf("amber claim = %+v, want verifying", read)
	}
	score := jp17ReadScore(t, a, f.t2Claim)
	jp17AssertScore(t, a, score, 45, jp17FieldLaneAmber, map[string]bool{
		risk.RuleFirstClaim: true, risk.RuleNewRegistration: true,
		risk.RuleRatioOutlier: false, risk.RuleStructuring: false,
		risk.RulePayoutAccountChanged: false, risk.RuleSharedPayoutAccount: false,
	})
	first := jp17Rule(t, score, risk.RuleFirstClaim)
	registrationRule := jp17Rule(t, score, risk.RuleNewRegistration)
	if first.Weight != 20 || first.MinimumLane != jp17FieldLaneAmber || first.Fact != "first_claim=true" ||
		registrationRule.Weight != 25 || registrationRule.Fact != "registered_on="+jp17T2RegisterDay+",assessed_on="+jp17Day {
		t.Fatalf("amber rules = %+v / %+v", first, registrationRule)
	}
	noEvidence := jp17OutcomeCall(t, a, f.t2Claim, map[string]any{
		jp17FieldRecommendation: jp17OutcomeApprove,
	})
	journeyAssertIssue(t, "outcome without evidence", noEvidence,
		jp17PointerEvidence, jp17ReasonEvidence, "")
	jp17AmberOutcomeAndApproval(t, a, f.t2Claim)
	jp17FirstClaimStillAmber(t, f)
}

func jp17AmberOutcomeAndApproval(t *testing.T, a *app, reference string) {
	t.Helper()
	recorded := jp17Outcome(t, a, reference)
	if recorded.State != jp17FieldPendingClaim || recorded.NextRole != paymentsmodule.RoleRefundApprover ||
		recorded.Remaining != 1 {
		t.Fatalf("outcome claim = %+v, want pending_approval for refund approver", recorded)
	}
	decisionPath := jp17Replace(paymentsmodule.RefundClaimDecisionPath, jp17ClaimParam, reference)
	self := journeyCall(t, a, jp17StepMakerApprove, http.MethodPost, decisionPath,
		cast.RefundOfficer.Token, journeyBody(t, jp17StepMakerApprove, map[string]any{
			jp17FieldDecision: jp17DecisionApprove, jp17FieldRationale: "Self approval.",
		}))
	jp17RequireMakerApprover(t, jp17StepMakerApprove, self)
	approved := jp17Decision(t, a, reference)
	if approved.State != jp17FieldApprovedClaim {
		t.Fatalf("approved amber claim = %+v, want approved", approved)
	}
}

func jp17FirstClaimStillAmber(t *testing.T, f *jp17Fixture) {
	t.Helper()
	a := f.a
	if read := jp17ReadClaim(t, a, f.t7Claim); read.State != jp17FieldVerifying {
		t.Fatalf("T7 claim = %+v, want verifying", read)
	}
	score := jp17ReadScore(t, a, f.t7Claim)
	jp17AssertScore(t, a, score, 20, jp17FieldLaneAmber, map[string]bool{
		risk.RuleFirstClaim: true, risk.RuleNewRegistration: false,
		risk.RuleRatioOutlier: false, risk.RuleStructuring: false,
		risk.RulePayoutAccountChanged: false, risk.RuleSharedPayoutAccount: false,
	})
	first := jp17Rule(t, score, risk.RuleFirstClaim)
	if first.MinimumLane != jp17FieldLaneAmber || first.Fact != "first_claim=true" {
		t.Fatalf("T7 first claim rule = %+v, want amber minimum", first)
	}
	ownerRead := journeyCall(t, a, "owner reads risk score", http.MethodGet,
		jp17RiskScorePath(f.t7Claim), cast.Taxpayer.Token, "")
	journeyProblemResponse(t, "owner reads risk score", ownerRead, http.StatusNotFound)
}

func jp17AssertRed(t *testing.T, f *jp17Fixture) {
	t.Helper()
	a := f.a
	read := jp17ReadClaim(t, a, f.t3Claim)
	if read.State != jp17FieldVerifying ||
		len(read.Pauses) != 1 || read.Pauses[0].Reason != jp17PauseReasonAudit ||
		read.Pauses[0].ClosedAt != nil || read.ApprovedBySystem {
		t.Fatalf("red claim = %+v, want paused verifying", read)
	}
	score := jp17ReadScore(t, a, f.t3Claim)
	jp17AssertScore(t, a, score, 70, jp17FieldLaneRed, map[string]bool{
		risk.RuleFirstClaim: false, risk.RuleNewRegistration: false,
		risk.RuleRatioOutlier: false, risk.RuleStructuring: true,
		risk.RulePayoutAccountChanged: true, risk.RuleSharedPayoutAccount: false,
	})
	structuring := jp17Rule(t, score, risk.RuleStructuring)
	account := jp17Rule(t, score, risk.RulePayoutAccountChanged)
	if structuring.Weight != 40 || structuring.MinimumLane != jp17FieldLaneAmber ||
		structuring.Fact != "claims_in_window=3,total_minor=1200000" ||
		account.Weight != 30 || account.Fact != "payout_account_changed_on="+jp17T3AccountDay {
		t.Fatalf("red rules = %+v / %+v", structuring, account)
	}
	if got := readJSONCount(t, a.services.PaymentsStore, `SELECT count(*) FROM payments.outbox
		WHERE event_type=$1 AND subject=$2 AND data->>'lane'='red' AND data->>'score'='70'`,
		paymentsmodule.RefundAuditReferredType, f.t3Claim); got != 1 {
		t.Fatalf("refund_audit_referred events = %d, want 1", got)
	}
	jp17OverrideLane(t, f, read)
}

func jp17OverrideLane(t *testing.T, f *jp17Fixture, claim paymentsmodule.RefundClaim) {
	t.Helper()
	a := f.a
	path := jp17Replace(paymentsmodule.RefundClaimLaneOverridePath, jp17ClaimParam, claim.Reference)
	missing := journeyCall(t, a, jp17StepOverrideNoReason, http.MethodPost, path,
		cast.RefundOfficer.Token, journeyBody(t, jp17StepOverrideNoReason, map[string]any{
			"lane": jp17FieldLaneAmber, jp17FieldRationale: " ",
		}))
	journeyAssertIssue(t, jp17StepOverrideNoReason, missing,
		jp17PointerRationale, jp17ReasonRationale, "")
	body := journeyBody(t, jp17StepProposeOverride, map[string]any{
		"lane": jp17FieldLaneAmber, jp17FieldRationale: "Bank letter verified.",
	})
	pending := journeyDecodeResponse[paymentsmodule.RefundLaneOverride](t, jp17StepProposeOverride,
		journeyCall(t, a, jp17StepProposeOverride, http.MethodPost, path, cast.RefundOfficer.Token, body),
		http.StatusOK)
	if pending.State != jp17FieldPending || pending.FromLane != jp17FieldLaneRed ||
		pending.ToLane != jp17FieldLaneAmber || pending.Score != 70 ||
		string(pending.RequestedBy) != jp17PrincipalPrefix+cast.RefundOfficer.Token || pending.ConfirmedBy != "" {
		t.Fatalf("pending lane override = %+v", pending)
	}
	before := jp17ReadClaim(t, a, claim.Reference)
	if before.State != jp17FieldVerifying || before.Revision != claim.Revision {
		t.Fatalf("claim changed by proposal = %+v", before)
	}
	self := journeyCall(t, a, "agree to own override", http.MethodPost, path,
		cast.RefundOfficer.Token, body)
	jp17RequireMakerApprover(t, "agree to own override", self)
	confirmed := journeyDecodeResponse[paymentsmodule.RefundLaneOverride](t, "confirm lane override",
		journeyCall(t, a, "confirm lane override", http.MethodPost, path, cast.RefundOfficer2.Token, body),
		http.StatusOK)
	if confirmed.State != jp17FieldConfirmed || confirmed.ToLane != jp17FieldLaneAmber ||
		confirmed.Score != 70 || string(confirmed.ConfirmedBy) != jp17PrincipalPrefix+cast.RefundOfficer2.Token ||
		confirmed.ConfirmedAt == nil {
		t.Fatalf("confirmed lane override = %+v", confirmed)
	}
	after := jp17ReadClaim(t, a, claim.Reference)
	if after.State != jp17FieldVerifying || after.Revision != claim.Revision {
		t.Fatalf("claim changed by confirmed override = %+v", after)
	}
	for _, action := range []string{"refund_claim_lane_override_requested", "refund_claim_lane_override_confirmed"} {
		if got := readJSONCount(t, a.store, `SELECT count(*) FROM history_record
			WHERE target_kind='refund_claim' AND target=$1 AND action=$2
			  AND metadata->>'risk_score'='70'`, claim.Reference, action); got != 1 {
			t.Fatalf("%s audit records holding score = %d, want 1", action, got)
		}
	}
}

func jp17AssertShared(t *testing.T, f *jp17Fixture) {
	t.Helper()
	a := f.a
	if read := jp17ReadClaim(t, a, f.t5Claim); read.State != jp17FieldVerifying {
		t.Fatalf("shared-account claim = %+v, want verifying", read)
	}
	score := jp17ReadScore(t, a, f.t5Claim)
	jp17AssertScore(t, a, score, 80, jp17FieldLaneRed, map[string]bool{
		risk.RuleFirstClaim: true, risk.RuleNewRegistration: false,
		risk.RuleRatioOutlier: false, risk.RuleStructuring: false,
		risk.RulePayoutAccountChanged: false, risk.RuleSharedPayoutAccount: true,
	})
	if rule := jp17Rule(t, score, risk.RuleSharedPayoutAccount); rule.Weight != 60 ||
		rule.MinimumLane != jp17FieldLaneRed || rule.Fact != "shared_payout_account=true" {
		t.Fatalf("shared payout rule = %+v", rule)
	}
	jp17LinkSharedAccount(t, f)
}

func jp17LinkSharedAccount(t *testing.T, f *jp17Fixture) {
	t.Helper()
	a := f.a
	linkBody := journeyBody(t, jp17StepRecordLink, map[string]any{
		jp17FieldAccount:   f.t5.payoutAccount,
		jp17FieldTaxpayers: []string{f.t4.taxpayerRef, f.t5.taxpayerRef},
	})
	recorded := journeyDecodeResponse[paymentsmodule.PayoutAccountLink](t, jp17StepRecordLink,
		journeyCall(t, a, jp17StepRecordLink, http.MethodPost,
			paymentsmodule.PayoutAccountLinksPath, cast.PaymentsOfficer.Token, linkBody),
		http.StatusCreated)
	if recorded.State != jp17FieldPending || len(recorded.Taxpayers) != 2 ||
		string(recorded.RecordedBy) != jp17PrincipalPrefix+cast.PaymentsOfficer.Token {
		t.Fatalf("recorded payout link = %+v", recorded)
	}
	approvalPath := paymentsmodule.PayoutAccountLinksPath + "/" + recorded.Reference + "/approval"
	self := journeyCall(t, a, "approve own payout link", http.MethodPost, approvalPath,
		cast.PaymentsOfficer.Token, "")
	jp17RequireMakerApprover(t, "approve own payout link", self)
	approved := journeyDecodeResponse[paymentsmodule.PayoutAccountLink](t, "approve payout link",
		journeyCall(t, a, "approve payout link", http.MethodPost, approvalPath,
			cast.PaymentsOfficer2.Token, ""), http.StatusOK)
	if approved.State != jp17FieldApproved ||
		string(approved.ApprovedBy) != jp17PrincipalPrefix+cast.PaymentsOfficer2.Token || approved.ApprovedAt == nil {
		t.Fatalf("approved payout link = %+v", approved)
	}
	newAccount := jp17CreatePayout(t, a, f.t5, jp17IdentifierT5)
	if newAccount.State != jp17FieldUnverified {
		t.Fatalf("linked new payout registration = %+v, want unverified", newAccount)
	}
}

func jp17RatioRetry(t *testing.T, f *jp17Fixture) {
	t.Helper()
	a := f.a
	jp17AssertReturnCredit(t, a, f.t6)
	read := jp17ReadClaim(t, a, f.t6Claim)
	if read.State != jp17FieldReserved {
		t.Fatalf("claim while filing facts fail = %+v, want reserved", read)
	}
	noScore := journeyCall(t, a, "risk score while filing facts fail", http.MethodGet,
		jp17RiskScorePath(f.t6Claim), cast.RefundOfficer.Token, "")
	journeyProblemResponse(t, "risk score while filing facts fail", noScore, http.StatusNotFound)
	a.filingFacts.SetFailure(false)
	if err := a.services.RefundRiskScoring.RunDaily(t.Context(), "jp17-risk-retry"); err != nil {
		t.Fatalf("retry refund risk scoring: %v", err)
	}
	score := jp17ReadScore(t, a, f.t6Claim)
	jp17AssertScore(t, a, score, 60, jp17FieldLaneAmber, map[string]bool{
		risk.RuleFirstClaim: true, risk.RuleNewRegistration: false,
		risk.RuleRatioOutlier: true, risk.RuleStructuring: false,
		risk.RulePayoutAccountChanged: false, risk.RuleSharedPayoutAccount: false,
	})
	ratio := jp17Rule(t, score, risk.RuleRatioOutlier)
	if ratio.Weight != 40 || ratio.MinimumLane != jp17FieldLaneAmber ||
		!strings.Contains(ratio.Fact, "refund_minor=900000") ||
		!strings.Contains(ratio.Fact, "turnover_minor=1000000") ||
		!strings.Contains(ratio.Fact, "share_limit=0.50") {
		t.Fatalf("ratio outlier rule = %+v, want refund and turnover figures", ratio)
	}
	if retried := jp17ReadClaim(t, a, f.t6Claim); retried.State != jp17FieldVerifying {
		t.Fatalf("claim after scoring retry = %+v, want verifying", retried)
	}
}

func jp17AssertReturnCredit(t *testing.T, a *app, tp jp17Taxpayer) {
	t.Helper()
	path := jp17Replace(accounting.AccountCreditsPath, jp17AccountParam, tp.vatAccount)
	credits := journeyDecodeResponse[[]accounting.CreditSummary](t, "account credits",
		journeyCall(t, a, "account credits", http.MethodGet, path, cast.LedgerMaker.Token, ""),
		http.StatusOK)
	for _, credit := range credits {
		if credit.Origin == "assessment" && credit.Unspent == jp17Amount10000 &&
			strings.Contains(credit.OriginReference, "/v1/post/1") {
			return
		}
	}
	t.Fatalf("account credits = %+v, want the assessment credit from the T6 return", credits)
}

func jp17ReplayAndLedgerCheck(t *testing.T, f *jp17Fixture) {
	t.Helper()
	a := f.a
	claim := jp17ReadClaim(t, a, f.t1Claim)
	if claim.State != jp17FieldAwaiting || !claim.ApprovedBySystem ||
		claim.NetResidual != jp17Amount200 || claim.VoucherNumber == "" {
		t.Fatalf("T1 green refund = %+v, want awaiting_funding for 200.00", claim)
	}
	ledger := refundLedger(t, a, f.t1Claim)
	if ledger.Reservation == nil || ledger.Reservation.State != jp17FieldConsumed ||
		ledger.Reservation.Amount != jp17Amount200 ||
		ledger.Payable == nil || ledger.Payable.State != jp17FieldRaised ||
		ledger.Payable.Amount != jp17Amount200 ||
		ledger.VoucherNumber != claim.VoucherNumber {
		t.Fatalf("T1 refund ledger = %+v, want consumed reservation and raised payable matching claim %s",
			ledger, claim.VoucherNumber)
	}
	if got := readJSONCount(t, a.services.PaymentsStore, `SELECT count(*) FROM payments.refund_claim_decision
		WHERE claim_reference=$1`, f.t1Claim); got != 0 {
		t.Fatalf("T1 officer votes = %d, want 0", got)
	}
	if got := readJSONCount(t, a.services.PaymentsStore, `SELECT count(*) FROM payments.approval
		WHERE target_kind='refund' AND target_reference=$1`, f.t1Claim); got != 0 {
		t.Fatalf("T1 approval reviews = %d, want 0", got)
	}
	scoreBefore := readJSONCount(t, a.services.PaymentsStore,
		`SELECT count(*) FROM payments.risk_score WHERE claim_reference=$1`, f.t1Claim)
	approvedBefore := readJSONCount(t, a.services.PaymentsStore,
		`SELECT count(*) FROM payments.outbox WHERE event_type=$1 AND subject=$2`,
		paymentcontract.TypePrefix+"refund_approved", f.t1Claim)
	eventID := readJSONString(t, a.accountingStore, `SELECT event_id FROM accounting.outbox
		WHERE event_type=$1 AND subject=$2`, "io.civiclevy.accounting.refund_reserved", f.t1Claim)
	if eventID == "" || scoreBefore != 1 || approvedBefore != 1 {
		t.Fatalf("T1 before replay event=%q score=%d approved=%d", eventID, scoreBefore, approvedBefore)
	}
	redeliverOutboxEvent(t, a, a.accountingStore, "accounting.event_delivery", eventID)
	drainPaymentsDelivery(t, a)
	scoreAfter := readJSONCount(t, a.services.PaymentsStore,
		`SELECT count(*) FROM payments.risk_score WHERE claim_reference=$1`, f.t1Claim)
	approvedAfter := readJSONCount(t, a.services.PaymentsStore,
		`SELECT count(*) FROM payments.outbox WHERE event_type=$1 AND subject=$2`,
		paymentcontract.TypePrefix+"refund_approved", f.t1Claim)
	if scoreAfter != 1 || approvedAfter != 1 {
		t.Fatalf("T1 after refund_reserved replay score=%d approved=%d, want 1 each",
			scoreAfter, approvedAfter)
	}
}

func jp17RequireMakerApprover(t *testing.T, step string, resp httpResult) {
	t.Helper()
	problem := journeyProblemResponse(t, step, resp, http.StatusForbidden)
	for _, issue := range problem.Errors {
		if issue.Reason == jp17ReasonApprover {
			return
		}
	}
	t.Fatalf("%s: errors = %+v, want reason %s", step, problem.Errors, jp17ReasonApprover)
}

func jp17Replace(template, name, value string) string {
	return strings.Replace(template, "{"+name+"}", value, 1)
}
