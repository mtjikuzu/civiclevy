package e2e

import (
	"net/http"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/accounting"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	paymentsmodule "github.com/mtjikuzu/civiclevy/internal/payments"
	"github.com/mtjikuzu/civiclevy/internal/registration"
)

const (
	jp19Label         = "paymentsjp19"
	jp19HolderT1      = "Example Holdings Ltd"
	jp19HolderPerson  = "Ada Lovelace"
	jp19T1Email       = "office@example.test"
	jp19T1Phone       = "+12345678"
	jp19IdentFirst    = "PAYOUTJP1901"
	jp19IdentSecond   = "PAYOUTJP1902"
	jp19IdentT2First  = "PAYOUTJP1911"
	jp19IdentT2Second = "PAYOUTJP1912"
	jp19IdentT3Good   = "PAYOUTJP1921"
	jp19IdentT3Expiry = "PAYOUTJP1922"
	jp19IdentT3Locked = "PAYOUTJP1923"
	jp19Claim         = "RFC-JP19-1"
	jp19ClaimAmount   = "12500.00"
	jp19Evidence      = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	jp19WrongCode     = "AAAAAA"
	jp19StatusID      = "STATUS-JP19-1"
	jp19NoticeFamily  = "payout_account_changed"
	jp19CoolingPause  = "payout_account_cooling_off"
	jp19StatusSettled = "ACSC"
	jp19StatusPending = "PDNG"
	jp19PeriodMonth   = "2027-01"
	jp19DepositAcct   = "/api/v1/ledger-accounts/5160/ledger?journals=true&period=" + jp19PeriodMonth
	jp19BankAcct      = "/api/v1/ledger-accounts/1020/ledger?journals=true&period=" + jp19PeriodMonth
	jp19PlaceAccount  = "{account}"
	jp19PointerPayout = "/payout_account_reference"
	jp19PointerProof  = "/step_up_proof"
	jp19PointerHolder = "/holder_name"
	jp19PointerOwner  = "/taxpayer_reference"
	jp19PointerCode   = "/code"
	jp19MethodMicro   = "micro_deposit"
	jp19MethodLetter  = "bank_letter"
	jp19StepCreate    = "register payout account"
	jp19StepVerify    = "verify payout account"
	jp19StepRead      = "read payout account"
	jp19StepList      = "list payout accounts"
	jp19StepClaim     = "read refund claim"
	jp19StepBatch     = "payout batch"
	jp19DepositCount  = `SELECT count(*) FROM accounting.verification_deposit WHERE deposit_reference = $1`
	jp19JournalCount  = `SELECT count(*) FROM accounting.ledger_journal`
	jp19SeedClaimSQL  = `INSERT INTO payments.refund_claim
		(reference,taxpayer,account_reference,tax_type,payout_account_reference,amount_minor,currency,
		 fractional_digits,intake,state,refund_reference,requested_by,created_at,pack_version,
		 net_residual_minor,voucher_number)
		VALUES ($1,$2,$3,'vat',$4,1250000,$5,$6,'claim','queued',$1,$7,$8,$9,1250000,$10)`
)

var (
	jp19Day1  = time.Date(2027, 1, 1, 12, 0, 0, 0, time.UTC)
	jp19Day3  = time.Date(2027, 1, 3, 12, 0, 0, 0, time.UTC)
	jp19Day5  = time.Date(2027, 1, 5, 12, 0, 0, 0, time.UTC)
	jp19Day6  = time.Date(2027, 1, 6, 12, 0, 0, 0, time.UTC)
	jp19Day12 = time.Date(2027, 1, 12, 12, 0, 0, 0, time.UTC)
	jp19Day14 = time.Date(2027, 1, 14, 12, 0, 0, 0, time.UTC)

	jp19DepositRemittance = regexp.MustCompile(
		`(?s)<EndToEndId>(VD-[A-Z0-9]+)</EndToEndId>.*?<Ustrd>Verification deposit ([A-Z]+)</Ustrd>`)
)

type jp19Party struct {
	owner      string
	taxpayer   string
	vatAccount string
}

type jp19Journey struct {
	t  *testing.T
	a  *app
	t1 jp19Party
	t2 jp19Party
	t3 jp19Party

	oldT1, newT1 paymentsmodule.PayoutAccount
	oldT2, newT2 paymentsmodule.PayoutAccount
	batch        paymentsmodule.PayoutBatch
	settled      paymentsmodule.PayoutInstruction
	good         *jp19Challenge
	expired      *jp19Challenge
}

// TestJP19RegisterVerifyAndChangePayoutAccount follows payout accounts from
// registration through a bank letter, a replacement that cools off, a dispute
// and a micro-deposit challenge, and ends on the ledger's own deposit journal.
func TestJP19RegisterVerifyAndChangePayoutAccount(t *testing.T) {
	t.Parallel()
	j := &jp19Journey{t: t, a: startPaymentsApp(t, jp19Label, nil)}
	j.registerTaxpayers()
	j.stepRegisterAndRefuse()
	j.stepBankLetter()
	j.stepReplacement()
	j.stepDispute()
	j.stepCoolingOffRefusals()
	j.stepStartChallenges()
	j.stepActivation()
	j.stepDepositSettles()
	j.stepCodeRefusalsAndVerification()
	j.stepLedgerParity()
}

func (j *jp19Journey) registerTaxpayers() {
	t, a := j.t, j.a
	fx := registerTaxpayerWithVAT(t, a, registrationSetup{Kind: "organisation", Applicant: cast.Taxpayer.Token})
	drainPaymentsDelivery(t, a)
	party := a1sNewParty(t, a, fx, cast.Taxpayer.Token)
	income := a1sActivateType(party, a1sIncomeTax, "income_annual")
	drainPaymentsDelivery(t, a)
	if income.accountRef() == "" || income.accountRef() == party.vat.accountRef() {
		t.Fatalf("T1 accounts = vat %s income %s, want two accounts", party.vat.accountRef(), income.accountRef())
	}
	j.t1 = jp19Party{owner: cast.Taxpayer.Token, taxpayer: party.taxpayerRef, vatAccount: party.vat.accountRef()}
	j.t2 = j.individual(testTokenApplicant2)
	j.t3 = j.individual(testTokenApplicant3)
}

func (j *jp19Journey) individual(token string) jp19Party {
	fx := jp13RegisteredWithVAT(j.t, j.a, registrationSetup{
		Kind: jp13KindIndividual, Applicant: token, Profile: jp13IndividualProfile(token),
	}, jp13Suffix(token) == "3")
	drainPaymentsDelivery(j.t, j.a)
	party := a1sNewParty(j.t, j.a, fx, token)
	return jp19Party{owner: token, taxpayer: party.taxpayerRef, vatAccount: party.vat.accountRef()}
}

type jp19Registration struct {
	party      jp19Party
	identifier string
	holder     string
	key        string
}

func (j *jp19Journey) createRequest(in jp19Registration, proof string) paymentsmodule.CreatePayoutAccountRequest {
	return paymentsmodule.CreatePayoutAccountRequest{
		TaxpayerReference: in.party.taxpayer, AccountIdentifier: in.identifier,
		HolderName: in.holder, StepUpProof: proof,
	}
}

func (j *jp19Journey) postCreate(in jp19Registration, proof, token string) httpResult {
	body := journeyBody(j.t, jp19StepCreate, j.createRequest(in, proof))
	resp, err := j.a.do(j.t.Context(), http.MethodPost, paymentsmodule.PayoutAccountsPath, token, body, in.key)
	if err != nil {
		j.t.Fatalf("%s: %v", jp19StepCreate, err)
	}
	return resp
}

func (j *jp19Journey) create(in jp19Registration) paymentsmodule.PayoutAccount {
	resp := j.postCreate(in, registration.DefaultOneTimeCode, in.party.owner)
	return journeyDecodeResponse[paymentsmodule.PayoutAccount](j.t, jp19StepCreate, resp, http.StatusCreated)
}

func (j *jp19Journey) verification(account, token string, body any) httpResult {
	path := paymentsmodule.PayoutAccountsPath + "/" + account + "/verification"
	return journeyStepRequest(j.t, j.a, jp19StepVerify, http.MethodPost, path, token, body)
}

func jp19Letter(decision string) paymentsmodule.PayoutAccountVerificationRequest {
	return paymentsmodule.PayoutAccountVerificationRequest{
		Method: jp19MethodLetter, EvidenceSHA256: jp19Evidence, Decision: decision,
	}
}

func (j *jp19Journey) decode(resp httpResult) paymentsmodule.PayoutAccount {
	return journeyDecodeResponse[paymentsmodule.PayoutAccount](j.t, jp19StepVerify, resp, http.StatusOK)
}

// verifyByLetter records a bank letter as one payments officer and confirms
// it as the other, returning the account as the confirmation left it.
func (j *jp19Journey) verifyByLetter(account string) paymentsmodule.PayoutAccount {
	recorded := j.decode(j.verification(account, cast.PaymentsOfficer.Token, jp19Letter("")))
	if recorded.State != paymentsmodule.PayoutAccountStateVerifying {
		j.t.Fatalf("recorded letter left %+v, want verifying", recorded)
	}
	return j.decode(j.verification(account, cast.PaymentsOfficer2.Token,
		jp19Letter(paymentsmodule.PayoutAccountStateVerified)))
}

func (j *jp19Journey) read(account, token string) paymentsmodule.PayoutAccount {
	path := strings.Replace(paymentsmodule.PayoutAccountPath, jp19PlaceAccount, account, 1)
	return journeyDecodeResponse[paymentsmodule.PayoutAccount](j.t, jp19StepRead,
		journeyCall(j.t, j.a, jp19StepRead, http.MethodGet, path, token, ""), http.StatusOK)
}

func (j *jp19Journey) list(party jp19Party, token string) []paymentsmodule.PayoutAccount {
	path := strings.Replace(paymentsmodule.TaxpayerPayoutAccountsPath, "{taxpayer_reference}", party.taxpayer, 1)
	return journeyDecodeResponse[[]paymentsmodule.PayoutAccount](j.t, jp19StepList,
		journeyCall(j.t, j.a, jp19StepList, http.MethodGet, path, token, ""), http.StatusOK)
}

func (j *jp19Journey) requireState(account paymentsmodule.PayoutAccount, want string) {
	j.t.Helper()
	got := j.read(account.Reference, cast.PaymentsOfficer.Token)
	if got.State != want {
		j.t.Fatalf("payout account %s state = %q, want %q", account.Reference, got.State, want)
	}
}

func (j *jp19Journey) setDay(at time.Time) {
	j.a.clock.Set(at)
}

func (j *jp19Journey) runCooling() {
	job := paymentsmodule.PayoutAccountCooling{Store: j.a.services.PaymentsStore, Pack: j.a.pack, Clock: j.a.clock}
	if err := job.RunDaily(j.t.Context(), "jp19-cooling"); err != nil {
		j.t.Fatalf("run payout account cooling: %v", err)
	}
}

func (j *jp19Journey) paymentsCount(query string, args ...any) int64 {
	return readJSONCount(j.t, j.a.services.PaymentsStore, query, args...)
}

// stepRegisterAndRefuse is step 1: the owner registers with a step-up proof,
// the officer sees only the last four characters and the database holds no
// identifier in clear. It also covers the registration refusals and replay.
func (j *jp19Journey) stepRegisterAndRefuse() {
	t := j.t
	first := jp19Registration{party: j.t1, identifier: jp19IdentFirst, holder: jp19HolderT1, key: "jp19-register-1"}
	j.refuseRegistrations(first)
	j.oldT1 = j.create(first)
	if j.oldT1.State != paymentsmodule.PayoutAccountStateUnverified || j.oldT1.CoolingUntil != "" {
		t.Fatalf("registered account = %+v, want unverified", j.oldT1)
	}
	again := j.postCreate(first, registration.DefaultOneTimeCode, j.t1.owner)
	replayed := journeyDecodeResponse[paymentsmodule.PayoutAccount](t, "replay registration", again, http.StatusCreated)
	if replayed.Reference != j.oldT1.Reference || len(j.list(j.t1, j.t1.owner)) != 1 {
		t.Fatalf("replayed registration = %+v, want the one account %s", replayed, j.oldT1.Reference)
	}
	seen := j.read(j.oldT1.Reference, cast.PaymentsOfficer.Token)
	if seen.AccountIdentifierLastFour != "1901" || seen.AccountIdentifier != "********1901" ||
		strings.Contains(seen.AccountIdentifier, "PAYOUT") {
		t.Fatalf("officer read = %+v, want the last four characters only", seen)
	}
	j.assertSealedIdentifier(j.oldT1.Reference, jp19IdentFirst)
}

func (j *jp19Journey) refuseRegistrations(in jp19Registration) {
	t := j.t
	foreign := in
	foreign.key = ""
	noProof := j.postCreate(foreign, "", in.party.owner)
	journeyConflict(t, "registration without step-up", noProof, jp19PointerProof, string(domain.ReasonStepUpRequired))
	agent := j.postCreate(foreign, registration.DefaultOneTimeCode, cast.Representative.Token)
	journeyRequireProblemIssue(t, "agent registration", agent, http.StatusForbidden,
		jp19PointerOwner, string(domain.ReasonOwnerOnly))
	badIdentifier := foreign
	badIdentifier.identifier = "PAYOUT-12"
	bad := j.postCreate(badIdentifier, registration.DefaultOneTimeCode, in.party.owner)
	journeyAssertIssue(t, "bad identifier", bad, "/account_identifier", "account_identifier_invalid", "")
	thirdParty := foreign
	thirdParty.holder = "Somebody Else"
	online := j.postCreate(thirdParty, registration.DefaultOneTimeCode, in.party.owner)
	journeyConflict(t, "third party registered online", online, jp19PointerHolder,
		string(domain.ReasonThirdPartyNotAllowed))
	if got := len(j.list(in.party, in.party.owner)); got != 0 {
		t.Fatalf("refused registrations left %d accounts, want none", got)
	}
}

// assertSealedIdentifier is a guard check: the stored row and its sealed
// column hold no copy of the identifier.
func (j *jp19Journey) assertSealedIdentifier(account, identifier string) {
	leaked := j.paymentsCount(`SELECT count(*) FROM payments.payout_account a
		WHERE a.reference = $1
		  AND (row_to_json(a)::text LIKE '%' || $2 || '%'
		       OR position(convert_to($2, 'UTF8') IN a.account_identifier_cipher) > 0)`, account, identifier)
	sealed := j.paymentsCount(`SELECT count(*) FROM payments.payout_account
		WHERE reference = $1 AND length(account_identifier_cipher) > 0`, account)
	if leaked != 0 || sealed != 1 {
		j.t.Fatalf("stored account %s: clear copies = %d, sealed rows = %d, want 0 and 1", account, leaked, sealed)
	}
}

// stepBankLetter is step 2: two officers verify the first account, with no
// cooling off, and the letter refusals are shown.
func (j *jp19Journey) stepBankLetter() {
	t, account := j.t, j.oldT1.Reference
	wrongMethod := j.verification(account, cast.PaymentsOfficer.Token,
		paymentsmodule.PayoutAccountVerificationRequest{Method: "carrier_pigeon", EvidenceSHA256: jp19Evidence})
	journeyAssertIssue(t, "method the pack does not allow", wrongMethod, "/method", "method_not_allowed", "")
	noDigest := j.verification(account, cast.PaymentsOfficer.Token,
		paymentsmodule.PayoutAccountVerificationRequest{Method: jp19MethodLetter})
	journeyAssertIssue(t, "letter without digest", noDigest, "/evidence_sha256", "evidence_required", "")
	j.decode(j.verification(account, cast.PaymentsOfficer.Token, jp19Letter("")))
	own := j.verification(account, cast.PaymentsOfficer.Token, jp19Letter(paymentsmodule.PayoutAccountStateVerified))
	journeyRequireProblemIssue(t, "confirm own letter", own, http.StatusForbidden,
		"/verification", string(domain.ReasonMakerIsApprover))
	verified := j.decode(j.verification(account, cast.PaymentsOfficer2.Token,
		jp19Letter(paymentsmodule.PayoutAccountStateVerified)))
	if verified.State != paymentsmodule.PayoutAccountStateVerified || verified.CoolingUntil != "" {
		t.Fatalf("first account = %+v, want verified with no cooling off", verified)
	}
	j.oldT1 = verified
	j.oldT2 = j.verifyByLetter(j.create(jp19Registration{party: j.t2, identifier: jp19IdentT2First, holder: jp19HolderPerson}).Reference)
	if j.oldT2.State != paymentsmodule.PayoutAccountStateVerified {
		t.Fatalf("T2 first account = %+v, want verified", j.oldT2)
	}
}

// stepReplacement is step 3: on the 1st both owners register a replacement.
// Each cools off for ten days, keeps the old account verified and alerts the
// earlier email and phone.
func (j *jp19Journey) stepReplacement() {
	j.setDay(jp19Day1)
	j.newT1 = j.replace(j.t1, jp19IdentSecond, jp19HolderT1, j.oldT1)
	j.newT2 = j.replace(j.t2, jp19IdentT2Second, jp19HolderPerson, j.oldT2)
	drainPaymentsDelivery(j.t, j.a)
	j.assertAlerts(jp19T1Email, jp19T1Phone)
}

func (j *jp19Journey) replace(party jp19Party, identifier, holder string, old paymentsmodule.PayoutAccount) paymentsmodule.PayoutAccount {
	created := j.create(jp19Registration{party: party, identifier: identifier, holder: holder})
	replacement := j.verifyByLetter(created.Reference)
	if replacement.State != paymentsmodule.PayoutAccountStateCoolingOff || replacement.CoolingUntil != "2027-01-11" {
		j.t.Fatalf("replacement = %+v, want cooling_off until 2027-01-11", replacement)
	}
	j.requireState(old, paymentsmodule.PayoutAccountStateVerified)
	return replacement
}

func (j *jp19Journey) assertAlerts(email, phone string) {
	t := j.t
	for channel, recipient := range map[string]string{"email": email, "sms": phone} {
		count := readJSONCount(t, j.a.store, `SELECT count(*) FROM owner_notice
			WHERE family = $1 AND channel = $2 AND recipient = $3`, jp19NoticeFamily, channel, recipient)
		if count != 1 {
			t.Fatalf("payout_account_changed %s alerts to %s = %d, want 1", channel, recipient, count)
		}
	}
}

// stepDispute is step 6: T2 disputes the change on the 3rd.
func (j *jp19Journey) stepDispute() {
	j.setDay(jp19Day3)
	path := strings.Replace(paymentsmodule.PayoutAccountDisputePath, jp19PlaceAccount, j.newT2.Reference, 1)
	disputed := journeyDecodeResponse[paymentsmodule.PayoutAccount](j.t, "dispute change",
		journeyCall(j.t, j.a, "dispute change", http.MethodPost, path, j.t2.owner, ""), http.StatusOK)
	if disputed.State != paymentsmodule.PayoutAccountStateSuspended {
		j.t.Fatalf("disputed replacement = %+v, want suspended", disputed)
	}
	j.requireState(j.oldT2, paymentsmodule.PayoutAccountStateVerified)
	again := journeyCall(j.t, j.a, "dispute again", http.MethodPost, path, j.t2.owner, "")
	journeyConflict(j.t, "dispute again", again, jp19PointerPayout, string(domain.ReasonAccountSuspended))
}

func (j *jp19Journey) claimPath(suffix string) string {
	return strings.Replace(paymentsmodule.RefundClaimsPath, jp19PlaceAccount, j.t1.vatAccount, 1) + suffix
}

// stepCoolingOffRefusals is step 4: on the 5th a new claim to the cooling
// account is refused, and so is a batch holding a queued claim to it, which
// also pauses that claim's clock.
func (j *jp19Journey) stepCoolingOffRefusals() {
	t := j.t
	j.setDay(jp19Day5)
	body := journeyBody(t, "claim to cooling account", map[string]any{
		"amount": jp19ClaimAmount, "payout_account_reference": j.newT1.Reference,
	})
	resp, err := j.a.do(t.Context(), http.MethodPost, j.claimPath(""), j.t1.owner, body, "jp19-claim-1")
	if err != nil {
		t.Fatalf("claim to cooling account: %v", err)
	}
	journeyConflict(t, "claim to cooling account", resp, jp19PointerPayout,
		string(domain.ReasonPayoutAccountCoolingOff))
	j.seedQueuedClaim()
	for range 2 {
		refused := j.prepareBatch(cast.TreasuryOfficer.Token)
		journeyConflict(t, "batch to cooling account", refused, jp19PointerPayout,
			string(domain.ReasonPayoutAccountCoolingOff))
	}
	if got := j.batchCount(); got != 0 {
		t.Fatalf("refused batches stored %d batches, want none", got)
	}
	pauses := j.claim().Pauses
	if len(pauses) != 1 || pauses[0].Reason != jp19CoolingPause || pauses[0].ClosedAt != nil {
		t.Fatalf("claim pauses = %+v, want one open %s pause", pauses, jp19CoolingPause)
	}
}

// seedQueuedClaim places a queued claim on the cooling account. No route can
// bind a claim to an account that is not yet verified, so the row is written
// with the owner connection, the way a claim queued before the account
// started cooling would look.
func (j *jp19Journey) seedQueuedClaim() {
	t, a := j.t, j.a
	conn, err := pgx.Connect(t.Context(), a.dbURL)
	if err != nil {
		t.Fatalf("connect owner: %v", err)
	}
	defer func() { _ = conn.Close(t.Context()) }()
	if _, err := conn.Exec(t.Context(), jp19SeedClaimSQL, jp19Claim, j.t1.taxpayer, j.t1.vatAccount,
		j.newT1.Reference, a.pack.Currency, a.pack.FractionalDigits, "principal-"+j.t1.owner,
		a.clock.Now().UTC(), a.pack.Edition, "VOUCHER-"+jp19Claim); err != nil {
		t.Fatalf("seed queued claim: %v", err)
	}
}

func (j *jp19Journey) prepareBatch(token string) httpResult {
	body := journeyBody(j.t, jp19StepBatch, map[string]any{"claims": []string{jp19Claim}})
	return journeyCall(j.t, j.a, jp19StepBatch, http.MethodPost, paymentsmodule.PayoutBatchesPath, token, body)
}

func (j *jp19Journey) batchCount() int64 {
	return j.paymentsCount(`SELECT count(*) FROM payments.payout_batch`)
}

func (j *jp19Journey) claim() paymentsmodule.RefundClaim {
	path := strings.Replace(paymentsmodule.RefundClaimPath, "{claim}", jp19Claim, 1)
	return journeyDecodeResponse[paymentsmodule.RefundClaim](j.t, jp19StepClaim,
		journeyCall(j.t, j.a, jp19StepClaim, http.MethodGet, path, cast.RefundOfficer.Token, ""), http.StatusOK)
}

type jp19Challenge struct {
	account paymentsmodule.PayoutAccount
	deposit string
	code    string
}

// stepStartChallenges is the first half of step 7: on the 6th T3 registers
// two accounts and the owner starts a micro-deposit challenge on each.
func (j *jp19Journey) stepStartChallenges() {
	j.setDay(jp19Day6)
	j.good = j.startChallenge(jp19IdentT3Good, "jp19-register-good")
	j.expired = j.startChallenge(jp19IdentT3Expiry, "jp19-register-expiry")
	wrong := j.verification(j.good.account.Reference, j.t3.owner,
		paymentsmodule.PayoutAccountVerificationRequest{Method: jp19MethodMicro, Code: jp19WrongCode})
	journeyAssertIssue(j.t, "wrong code", wrong, jp19PointerCode, string(domain.ReasonCodeInvalid), "")
	j.requireState(j.good.account, paymentsmodule.PayoutAccountStateVerifying)
}

func (j *jp19Journey) startChallenge(identifier, key string) *jp19Challenge {
	created := j.create(jp19Registration{party: j.t3, identifier: identifier, holder: jp19HolderPerson, key: key})
	started := j.decode(j.verification(created.Reference, j.t3.owner,
		paymentsmodule.PayoutAccountVerificationRequest{Method: jp19MethodMicro}))
	if started.State != paymentsmodule.PayoutAccountStateVerifying {
		j.t.Fatalf("started challenge = %+v, want verifying", started)
	}
	return &jp19Challenge{account: started}
}

// stepActivation is step 5: the cooling job run on the 12th activates the
// replacement once, supersedes the old account, frees the claim's clock and
// lets the batch through with the pending deposits in it.
func (j *jp19Journey) stepActivation() {
	t := j.t
	j.setDay(jp19Day12)
	j.runCooling()
	activated := j.read(j.newT1.Reference, cast.PaymentsOfficer.Token)
	j.requireState(j.oldT1, paymentsmodule.PayoutAccountStateSuperseded)
	if activated.State != paymentsmodule.PayoutAccountStateVerified || activated.CoolingUntil != "" {
		t.Fatalf("activated replacement = %+v, want verified", activated)
	}
	j.runCooling()
	j.assertMovedOnce(activated)
	j.requireState(j.newT2, paymentsmodule.PayoutAccountStateSuspended)
	j.requireState(j.oldT2, paymentsmodule.PayoutAccountStateVerified)
	if pauses := j.claim().Pauses; len(pauses) != 1 || pauses[0].ClosedAt == nil {
		t.Fatalf("claim pauses after activation = %+v, want the one pause closed", pauses)
	}
	j.releaseBatch()
}

// assertMovedOnce shows that running the cooling job again changed nothing.
func (j *jp19Journey) assertMovedOnce(activated paymentsmodule.PayoutAccount) {
	if again := j.read(j.newT1.Reference, cast.PaymentsOfficer.Token); again.Revision != activated.Revision {
		j.t.Fatalf("second cooling run moved the account to revision %d, want %d", again.Revision, activated.Revision)
	}
	if got := j.paymentsCount(`SELECT count(*) FROM core.history_record WHERE target = $1 AND action = $2`,
		j.newT1.Reference, "payout_account_activated"); got != 1 {
		j.t.Fatalf("activation history rows = %d, want 1", got)
	}
}

func (j *jp19Journey) releaseBatch() {
	t := j.t
	j.batch = journeyDecodeResponse[paymentsmodule.PayoutBatch](t, jp19StepBatch,
		j.prepareBatch(cast.TreasuryOfficer.Token), http.StatusCreated)
	if len(j.batch.Instructions) != 3 || j.batch.State != paymentsmodule.PayoutBatchStatePrepared {
		t.Fatalf("prepared batch = %+v, want the claim and both deposits", j.batch)
	}
	signature := strings.Replace(paymentsmodule.PayoutBatchSignaturePath, "{batch}", j.batch.Reference, 1)
	self := journeyCall(t, j.a, "release own batch", http.MethodPost, signature, cast.TreasuryOfficer.Token, "")
	journeyRequireProblemIssue(t, "release own batch", self, http.StatusForbidden, "/released_by", "preparer_is_releaser")
	released := journeyDecodeResponse[paymentsmodule.PayoutBatch](t, "release batch",
		journeyCall(t, j.a, "release batch", http.MethodPost, signature, cast.TreasuryOfficer2.Token, ""), http.StatusOK)
	if released.State != paymentsmodule.PayoutBatchStateReleased {
		t.Fatalf("released batch = %+v", released)
	}
	j.batch = released
}

func (j *jp19Journey) depositFor(account string) paymentsmodule.PayoutInstruction {
	for _, instruction := range j.batch.Instructions {
		if instruction.PayoutAccountReference == account && instruction.VerificationDepositReference != "" {
			return instruction
		}
	}
	j.t.Fatalf("batch %s has no deposit for %s: %+v", j.batch.Reference, account, j.batch.Instructions)
	return paymentsmodule.PayoutInstruction{}
}

func (j *jp19Journey) readCodes() {
	path := strings.Replace(paymentsmodule.PayoutBatchFilePath, "{batch}", j.batch.Reference, 1)
	file := journeyCall(j.t, j.a, "read payout file", http.MethodGet, path, cast.TreasuryOfficer.Token, "")
	journeyStatus(j.t, "read payout file", file, http.StatusOK)
	codes := make(map[string]string)
	for _, match := range jp19DepositRemittance.FindAllStringSubmatch(string(file.Body), -1) {
		codes[match[1]] = match[2]
	}
	for _, challenge := range []*jp19Challenge{j.good, j.expired} {
		instruction := j.depositFor(challenge.account.Reference)
		challenge.deposit = instruction.VerificationDepositReference
		challenge.code = codes[challenge.deposit]
		if len(challenge.code) != 6 || challenge.code == jp19WrongCode {
			j.t.Fatalf("payout file code for %s = %q", challenge.deposit, challenge.code)
		}
	}
}

// assertSealedCode is a guard check: the stored check holds no copy of the
// code, only a keyed hash.
func (j *jp19Journey) assertSealedCode(challenge *jp19Challenge) {
	rows := j.paymentsCount(`SELECT count(*) FROM payments.payout_account_check WHERE reference = $1`, challenge.deposit)
	leaked := j.paymentsCount(`SELECT count(*) FROM payments.payout_account_check c
		WHERE c.reference = $1 AND row_to_json(c)::text LIKE '%' || $2 || '%'`, challenge.deposit, challenge.code)
	if rows != 1 || leaked != 0 {
		j.t.Fatalf("stored check %s: rows = %d, clear copies = %d, want 1 and 0", challenge.deposit, rows, leaked)
	}
}

func (j *jp19Journey) statusFile() []byte {
	lines := make([]paymentFileLine, 0, len(j.batch.Instructions))
	for _, instruction := range j.batch.Instructions {
		status := jp19StatusPending
		if instruction.VerificationDepositReference == j.good.deposit {
			status = jp19StatusSettled
		}
		minor, err := j.a.pack.MoneyMinor(instruction.Amount)
		if err != nil {
			j.t.Fatalf("instruction amount %q: %v", instruction.Amount, err)
		}
		lines = append(lines, paymentFileLine{
			Reference: instruction.EndToEndID, AmountMinor: minor, Status: status, ValueOn: "2027-01-12",
		})
	}
	return pain002Status(j.a.pack, pain002Spec{
		MessageID: jp19StatusID, CreatedOn: "2027-01-12T12:05:00Z",
		OriginalMessageID: j.batch.Reference, Lines: lines,
	})
}

func (j *jp19Journey) loadStatus() httpResult {
	return journeyCall(j.t, j.a, "load status file", http.MethodPost, paymentsmodule.PayoutStatusFilesPath,
		cast.TreasuryOfficer.Token, string(j.statusFile()))
}

// stepDepositSettles is the second half of step 7 up to the ledger: the codes
// travel in the payout file, the status file settles one deposit, and a
// repeated file and a repeated event post nothing more.
func (j *jp19Journey) stepDepositSettles() {
	t := j.t
	j.readCodes()
	j.assertSealedCode(j.good)
	j.settled = j.depositFor(j.good.account.Reference)
	loaded := journeyDecodeResponse[paymentsmodule.PayoutStatusFile](t, "load status file", j.loadStatus(), http.StatusCreated)
	if !loaded.Applied || loaded.BatchReference != j.batch.Reference {
		t.Fatalf("status file = %+v, want applied to %s", loaded, j.batch.Reference)
	}
	drainPaymentsDelivery(t, j.a)
	j.assertOneDeposit()
	journeyConflict(t, "repeat status file", j.loadStatus(), "/file", "status_file_already_loaded")
	eventID := "instruction:verification_deposit_paid:" + j.good.deposit
	redeliverOutboxEvent(t, j.a, j.a.services.PaymentsStore, "payments.event_delivery", eventID)
	drainPaymentsDelivery(t, j.a)
	j.assertOneDeposit()
}

func (j *jp19Journey) assertOneDeposit() {
	got := readJSONCount(j.t, j.a.accountingStore, jp19DepositCount, j.good.deposit)
	journals := readJSONCount(j.t, j.a.accountingStore, jp19JournalCount)
	if got != 1 || journals != 1 {
		j.t.Fatalf("ledger holds %d deposits and %d journals for %s, want 1 and 1", got, journals, j.good.deposit)
	}
}

// stepCodeRefusalsAndVerification finishes step 7 with the right code, and
// shows a late code and a used-up account on the other two accounts.
func (j *jp19Journey) stepCodeRefusalsAndVerification() {
	t := j.t
	right := paymentsmodule.PayoutAccountVerificationRequest{Method: jp19MethodMicro, Code: j.good.code}
	verified := j.decode(j.verification(j.good.account.Reference, j.t3.owner, right))
	if verified.State != paymentsmodule.PayoutAccountStateVerified || verified.CoolingUntil != "" {
		t.Fatalf("account after the right code = %+v, want verified", verified)
	}
	j.setDay(jp19Day14)
	late := paymentsmodule.PayoutAccountVerificationRequest{Method: jp19MethodMicro, Code: j.expired.code}
	journeyConflict(t, "late code", j.verification(j.expired.account.Reference, j.t3.owner, late),
		jp19PointerCode, string(domain.ReasonVerificationExpired))
	j.requireState(j.expired.account, paymentsmodule.PayoutAccountStateRejected)
	j.exhaustAttempts()
}

func (j *jp19Journey) exhaustAttempts() {
	t := j.t
	locked := j.startChallenge(jp19IdentT3Locked, "jp19-register-locked")
	wrong := paymentsmodule.PayoutAccountVerificationRequest{Method: jp19MethodMicro, Code: jp19WrongCode}
	for range 3 {
		journeyAssertIssue(t, "wrong code", j.verification(locked.account.Reference, j.t3.owner, wrong),
			jp19PointerCode, string(domain.ReasonCodeInvalid), "")
	}
	journeyConflict(t, "fourth wrong code", j.verification(locked.account.Reference, j.t3.owner, wrong),
		"/attempts", string(domain.ReasonVerificationAttemptsExhausted))
	j.requireState(locked.account, paymentsmodule.PayoutAccountStateRejected)
}

// stepLedgerParity is the ledger check: the deposit journal debits the pack
// expense account and credits the paying bank account for the amount Payments
// sent, and nothing else moved.
func (j *jp19Journey) stepLedgerParity() {
	t := j.t
	worker, err := accounting.NewJobWorker(t.Context(), j.a.accountingStore, j.a.clock)
	if err != nil {
		t.Fatalf("ledger worker: %v", err)
	}
	if err := worker.ExtendPeriodTotals(t.Context(), j.a.pack); err != nil {
		t.Fatalf("extend period totals: %v", err)
	}
	for _, side := range []struct{ name, path, debits, credits string }{
		{"expense 5160", jp19DepositAcct, j.settled.Amount, "0.00"},
		{"paying bank 1020", jp19BankAcct, "0.00", j.settled.Amount},
	} {
		got := journeyDecodeResponse[inquiryResponse](t, side.name, journeyCall(t, j.a, side.name,
			http.MethodGet, side.path, cast.LedgerMaker.Token, ""), http.StatusOK)
		month := got.Months[len(got.Months)-1]
		if month.Debits != side.debits || month.Credits != side.credits || len(got.Journals) != 1 {
			t.Fatalf("%s ledger month = %+v with %d journals, want debits %s credits %s and one journal",
				side.name, month, len(got.Journals), side.debits, side.credits)
		}
	}
}
