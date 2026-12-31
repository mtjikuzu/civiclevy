package payments

import (
	"bytes"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/paymentcontract"
	"github.com/mtjikuzu/civiclevy/internal/testpack"
)

const (
	payoutMicroDepositStartBody   = `{"method":"micro_deposit"}`
	payoutMicroDepositWrongCode   = "MMMMMM"
	payoutMicroDepositTestExpiry  = "2026-12-22"
	payoutMicroDepositSettleClaim = payoutBatchTestClaimOne
)

func payoutMicroDepositPath(reference string) string {
	return PayoutAccountsPath + "/" + reference + "/verification"
}

func payoutMicroDepositService(st *Store, pack *countrypack.Pack, c clock.Clock) *PayoutAccountService {
	return NewPayoutAccountService(PayoutAccountDeps{
		Store: st, Pack: pack, Clock: c, Registry: payoutRegistry(),
		StepUp: payoutTestStepUp{valid: payoutTestCode},
	})
}

func startPayoutMicroDeposit(t *testing.T, svc *PayoutAccountService,
	reference string,
) string {
	t.Helper()
	rec := payoutHTTP(t, NewPayoutAccountHandler(svc), payoutOwner(), http.MethodPost,
		payoutMicroDepositPath(reference), payoutMicroDepositStartBody)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"state":"verifying"`) {
		t.Fatalf("start micro deposit = %d %s", rec.Code, rec.Body)
	}
	depositRef, code, _ := storedPayoutMicroDepositCode(t, svc, reference)
	return depositRef + "\x00" + code
}

func storedPayoutMicroDepositCode(t *testing.T, svc *PayoutAccountService,
	account string,
) (string, string, string) {
	t.Helper()
	var reference, remittance, expires string
	err := svc.store.QueryRow(t.Context(), `SELECT d.reference, d.remittance_text,
		to_char(c.expires_on, 'YYYY-MM-DD')
		FROM payments.payout_verification_deposit d
		JOIN payments.payout_account_check c ON c.reference = d.reference
		WHERE c.account = $1 AND c.state = 'pending'
		ORDER BY d.created_at DESC LIMIT 1`, account).
		Scan(&reference, &remittance, &expires)
	if err != nil {
		t.Fatalf("pending micro deposit for %s: %v", account, err)
	}
	if !strings.HasPrefix(remittance, payoutMicroDepositRemittancePrefix) {
		t.Fatalf("remittance = %q", remittance)
	}
	return reference, strings.TrimPrefix(remittance, payoutMicroDepositRemittancePrefix), expires
}

func submitPayoutMicroDepositCode(t *testing.T, svc *PayoutAccountService,
	actor auth.Principal, reference, code string,
) (int, string) {
	t.Helper()
	rec := payoutHTTP(t, NewPayoutAccountHandler(svc), actor, http.MethodPost,
		payoutMicroDepositPath(reference),
		`{"method":"micro_deposit","code":"`+code+`"}`)
	return rec.Code, rec.Body.String()
}

func TestPayoutAccountMicroDepositStoresOnlyKeyedCodeHash(t *testing.T) {
	t.Parallel()
	st, pack, c := payoutTestRuntime(t)
	svc := payoutMicroDepositService(st, pack, c)
	account := createPayoutTestAccount(t, svc)
	packed := startPayoutMicroDeposit(t, svc, account.Reference)
	depositRef, code, _ := strings.Cut(packed, "\x00")
	var row string
	if err := st.QueryRow(t.Context(), `SELECT row_to_json(c)::text
		FROM payments.payout_account_check c WHERE reference = $1`, depositRef).Scan(&row); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(row, code) {
		t.Fatalf("check row stored the code in clear: %s", row)
	}
	var hash string
	if err := st.QueryRow(t.Context(), `SELECT code_hash
		FROM payments.payout_account_check WHERE reference = $1`, depositRef).Scan(&hash); err != nil {
		t.Fatal(err)
	}
	plain := sha256.Sum256([]byte(code))
	if len(hash) != sha256.Size*2 || hash == hex.EncodeToString(plain[:]) {
		t.Fatalf("stored code hash = %q, want keyed 64-hex digest", hash)
	}
	var deposits int
	if err := st.QueryRow(t.Context(), `SELECT count(*)
		FROM payments.payout_verification_deposit WHERE reference = $1
		  AND remittance_text LIKE '%' || $2 || '%'`, depositRef, code).
		Scan(&deposits); err != nil || deposits != 1 {
		t.Fatalf("pending deposit instruction rows = %d, %v", deposits, err)
	}
}

func newMicroDepositReleaseEnv(t *testing.T) (payoutReleaseTestEnv, *PayoutAccountService) {
	t.Helper()
	st := openHistoryStore(t)
	c := clock.NewFixedClock(time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC))
	pack, err := testpack.Default(c)
	if err != nil {
		t.Fatal(err)
	}
	base := newPayoutBatchTestEnvUsing(t, st, pack, c, false)
	accounts := payoutMicroDepositService(st, pack, c)
	key := ed25519.NewKeyFromSeed(bytes.Repeat([]byte{0x22}, ed25519.SeedSize))
	signer := &releaseTestSigner{keyID: payoutReleaseTestKeyID, key: key}
	channel := &releaseTestChannel{}
	base.svc = NewPayoutBatchService(PayoutBatchDeps{
		Store: st, Pack: pack, Clock: c, Signer: signer, Channel: channel,
	})
	return payoutReleaseTestEnv{payoutBatchTestEnv: base, signer: signer, channel: channel}, accounts
}

func TestPayoutAccountMicroDepositVerifiesAfterSettlement(t *testing.T) {
	t.Parallel()
	env, accounts := newMicroDepositReleaseEnv(t)
	packed := startPayoutMicroDeposit(t, accounts, env.account.Reference)
	depositRef, code, _ := strings.Cut(packed, "\x00")
	assertStoredMicroDepositCheck(t, env.payoutBatchTestEnv, depositRef, code)
	batch := prepareMicroDepositBatch(t, env.payoutBatchTestEnv)
	assertBatchContainsMicroDeposit(t, env.payoutBatchTestEnv, batch, depositRef, code)
	releaseMicroDepositBatch(t, env, batch.Reference)
	settleMicroDepositBatch(t, env, batch.Reference, depositRef)
	assertVerificationDepositInstruction(t, env.payoutBatchTestEnv, depositRef)
	assertMicroDepositCodeVerifies(t, accounts, env.account.Reference, code)
}

func assertStoredMicroDepositCheck(t *testing.T, env payoutBatchTestEnv,
	depositRef, code string,
) {
	t.Helper()
	var method, state, hash, expires string
	var amount int64
	err := env.store.QueryRow(t.Context(), `SELECT method, state, code_hash,
		amount_minor, to_char(expires_on, 'YYYY-MM-DD')
		FROM payments.payout_account_check WHERE reference = $1`, depositRef).
		Scan(&method, &state, &hash, &amount, &expires)
	if err != nil || method != payoutVerificationMethodMicroDeposit ||
		state != payoutCheckStatePending || len(hash) != sha256.Size*2 ||
		amount <= 0 || amount > 100 || expires != payoutMicroDepositTestExpiry ||
		strings.Contains(hash, code) {
		t.Fatalf("micro check = %s %s %q %d %s, err %v",
			method, state, hash, amount, expires, err)
	}
}

func prepareMicroDepositBatch(t *testing.T, env payoutBatchTestEnv) PayoutBatch {
	t.Helper()
	second := secondVerifiedPayoutAccount(t, env)
	seedPayoutBatchQueuedClaim(t, env, payoutBatchClaimSeed{
		Reference: payoutMicroDepositSettleClaim, Taxpayer: second.TaxpayerReference,
		Payout: second.Reference, AmountMinor: 2000000, ResidualMinor: 1250000,
	})
	batch, err := env.svc.Prepare(t.Context(), fundingOfficer(payoutBatchTestActor),
		"req-micro-prepare", PayoutBatchRequest{Claims: []string{payoutMicroDepositSettleClaim}})
	if err != nil {
		t.Fatal(err)
	}
	if len(batch.Instructions) != 2 || batch.InstructionCount != 2 {
		t.Fatalf("batch with verification deposit = %+v", batch)
	}
	return batch
}

func assertBatchContainsMicroDeposit(t *testing.T, env payoutBatchTestEnv,
	batch PayoutBatch, depositRef, code string,
) {
	t.Helper()
	var deposit *PayoutInstruction
	for i := range batch.Instructions {
		if batch.Instructions[i].VerificationDepositReference == depositRef {
			deposit = &batch.Instructions[i]
		}
	}
	if deposit == nil || deposit.EndToEndID != depositRef ||
		deposit.PayoutAccountReference != env.account.Reference ||
		deposit.State != PayoutInstructionStateQueued {
		t.Fatalf("batch instructions = %+v", batch.Instructions)
	}
	file, err := env.svc.File(t.Context(), fundingOfficer(payoutBatchTestActor), batch.Reference)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(file.Bytes), "<Ustrd>Verification deposit "+code+"</Ustrd>") {
		t.Fatalf("payout file missing code remittance:\n%s", file.Bytes)
	}
}

func releaseMicroDepositBatch(t *testing.T, env payoutReleaseTestEnv, reference string) {
	t.Helper()
	if _, err := env.svc.Release(t.Context(), fundingOfficer(payoutReleaseTestActor),
		"req-micro-release", reference); err != nil {
		t.Fatal(err)
	}
}

func settleMicroDepositBatch(t *testing.T, env payoutReleaseTestEnv,
	batchRef, depositRef string,
) {
	t.Helper()
	status := payoutStatusTestXML("STATUS-MICRO", batchRef, "2026-12-15T12:05:00Z", "ACCP",
		payoutStatusTestLine{endToEnd: payoutMicroDepositSettleClaim, status: "ACSC"},
		payoutStatusTestLine{endToEnd: depositRef, status: "ACSC"})
	loaded, err := statusServiceForTest(env).Load(t.Context(),
		fundingOfficer(payoutBatchTestActor), "req-micro-status", status)
	if err != nil || !loaded.Applied {
		t.Fatalf("settled micro deposit status = %+v, %v", loaded, err)
	}
}

func assertVerificationDepositInstruction(t *testing.T, env payoutBatchTestEnv,
	depositRef string,
) {
	t.Helper()
	var state string
	err := env.store.QueryRow(t.Context(), `SELECT state FROM payments.instruction
		WHERE message = $1 AND reference = $2`,
		paymentcontract.VerificationDepositAction, depositRef).Scan(&state)
	if err != nil || state != InstructionStateSent {
		t.Fatalf("verification deposit instruction state = %q, err %v", state, err)
	}
	var raw []byte
	err = env.store.QueryRow(t.Context(), `SELECT data FROM payments.outbox
		WHERE event_type = $1 AND subject = $2`,
		paymentcontractType(paymentcontract.VerificationDepositAction), depositRef).Scan(&raw)
	if err != nil {
		t.Fatal(err)
	}
	var payload struct {
		DepositReference string `json:"deposit_reference"`
		Amount           string `json:"amount"`
		BankAccount      string `json:"bank_account"`
	}
	if err := json.Unmarshal(raw, &payload); err != nil {
		t.Fatal(err)
	}
	if payload.DepositReference != depositRef || payload.BankAccount != "refunds" || payload.Amount == "" {
		t.Fatalf("verification_deposit_paid payload = %+v", payload)
	}
}

func assertMicroDepositCodeVerifies(t *testing.T, svc *PayoutAccountService,
	account, code string,
) {
	t.Helper()
	status, body := submitPayoutMicroDepositCode(t, svc, payoutOwner(), account, code)
	if status != http.StatusOK || !strings.Contains(body, `"state":"verified"`) {
		t.Fatalf("right code = %d %s", status, body)
	}
	read, err := svc.Get(t.Context(), payoutOwner(), "req-micro-read", account)
	if err != nil || read.State != PayoutAccountStateVerified {
		t.Fatalf("verified account = %+v, %v", read, err)
	}
}

func wrongPayoutMicroDepositCode(code string) string {
	wrong := payoutMicroDepositWrongCode
	if strings.EqualFold(code, wrong) {
		wrong = "NNNNNN"
	}
	return wrong
}

func TestPayoutAccountMicroDepositExhaustsAttemptsAndRejects(t *testing.T) {
	t.Parallel()
	st, pack, c := payoutTestRuntime(t)
	pack.Payments.PayoutAccounts.VerificationAttempts = 3
	svc := payoutMicroDepositService(st, pack, c)
	account := createPayoutTestAccount(t, svc)
	packed := startPayoutMicroDeposit(t, svc, account.Reference)
	depositRef, code, _ := strings.Cut(packed, "\x00")
	wrong := wrongPayoutMicroDepositCode(code)
	for attempt := 1; attempt <= 3; attempt++ {
		status, body := submitPayoutMicroDepositCode(t, svc, payoutOwner(), account.Reference, wrong)
		if status != http.StatusUnprocessableEntity ||
			!strings.Contains(body, `"reason":"code_invalid"`) ||
			!strings.Contains(body, `"pointer":"/code"`) {
			t.Fatalf("wrong code %d = %d %s", attempt, status, body)
		}
		assertMicroDepositAttempts(t, st, depositRef, attempt)
	}
	status, body := submitPayoutMicroDepositCode(t, svc, payoutOwner(), account.Reference, wrong)
	if status != http.StatusConflict || !strings.Contains(body, string(domain.ReasonVerificationAttemptsExhausted)) {
		t.Fatalf("fourth code = %d %s", status, body)
	}
	read, err := svc.Get(t.Context(), payoutOwner(), "req-micro-rejected", account.Reference)
	if err != nil || read.State != PayoutAccountStateRejected {
		t.Fatalf("account after exhausted attempts = %+v, %v", read, err)
	}
	assertMicroDepositCheckState(t, st, depositRef, payoutCheckStateRejected, 3)
}

func assertMicroDepositAttempts(t *testing.T, st *Store, depositRef string, want int) {
	t.Helper()
	var attempts int
	if err := st.QueryRow(t.Context(), `SELECT code_attempts
		FROM payments.payout_account_check WHERE reference = $1`, depositRef).
		Scan(&attempts); err != nil || attempts != want {
		t.Fatalf("code attempts = %d, %v; want %d", attempts, err, want)
	}
}

func assertMicroDepositCheckState(t *testing.T, st *Store, depositRef, state string,
	attempts int,
) {
	t.Helper()
	var gotState string
	var gotAttempts int
	if err := st.QueryRow(t.Context(), `SELECT state, code_attempts
		FROM payments.payout_account_check WHERE reference = $1`, depositRef).
		Scan(&gotState, &gotAttempts); err != nil ||
		gotState != state || gotAttempts != attempts {
		t.Fatalf("check state = %q attempts %d, %v; want %q %d",
			gotState, gotAttempts, err, state, attempts)
	}
}

func TestPayoutAccountMicroDepositExpiresAndRestarts(t *testing.T) {
	t.Parallel()
	st, pack, c := payoutTestRuntime(t)
	svc := payoutMicroDepositService(st, pack, c)
	account := createPayoutTestAccount(t, svc)
	packed := startPayoutMicroDeposit(t, svc, account.Reference)
	oldRef, code, _ := strings.Cut(packed, "\x00")
	later := clock.NewFixedClock(time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC))
	expiredSvc := payoutMicroDepositService(st, pack, later)
	status, body := submitPayoutMicroDepositCode(t, expiredSvc, payoutOwner(),
		account.Reference, code)
	if status != http.StatusConflict || !strings.Contains(body, string(domain.ReasonVerificationExpired)) {
		t.Fatalf("expired code = %d %s", status, body)
	}
	assertMicroDepositExpiredAccount(t, expiredSvc, account.Reference)
	restarted := startPayoutMicroDeposit(t, expiredSvc, account.Reference)
	newRef, _, _ := strings.Cut(restarted, "\x00")
	assertMicroDepositRestart(t, st, oldRef, newRef)
}

func assertMicroDepositExpiredAccount(t *testing.T, svc *PayoutAccountService, account string) {
	t.Helper()
	read, err := svc.Get(t.Context(), payoutOwner(), "req-micro-expired-read", account)
	if err != nil || read.State != PayoutAccountStateRejected {
		t.Fatalf("account after expiry = %+v, %v", read, err)
	}
}

func assertMicroDepositRestart(t *testing.T, st *Store, oldRef, newRef string) {
	t.Helper()
	if oldRef == newRef || !strings.HasPrefix(newRef, payoutVerificationDepositPrefix) {
		t.Fatalf("restarted references = %q %q", oldRef, newRef)
	}
	assertMicroDepositCheckState(t, st, oldRef, payoutCheckStateRejected, 0)
	assertMicroDepositCheckState(t, st, newRef, payoutCheckStatePending, 0)
}

func TestPayoutAccountMicroDepositRestartsAfterExpiryWithoutCode(t *testing.T) {
	t.Parallel()
	st, pack, c := payoutTestRuntime(t)
	svc := payoutMicroDepositService(st, pack, c)
	account := createPayoutTestAccount(t, svc)
	oldRef, _, _ := strings.Cut(startPayoutMicroDeposit(t, svc, account.Reference), "\x00")
	assertPayoutMicroDepositStartRefused(t, svc, account.Reference, payoutOwner(),
		http.StatusConflict, "invalid_state")
	other := auth.Principal{ID: "principal-other", Roles: []auth.Role{auth.RoleApplicant}}
	assertPayoutMicroDepositStartRefused(t, svc, account.Reference, other,
		http.StatusForbidden, "owner_only")
	later := clock.NewFixedClock(time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC))
	expired := payoutMicroDepositService(st, pack, later)
	newRef, _, _ := strings.Cut(startPayoutMicroDeposit(t, expired, account.Reference), "\x00")
	assertMicroDepositRestart(t, st, oldRef, newRef)
}

func assertPayoutMicroDepositStartRefused(t *testing.T, svc *PayoutAccountService,
	account string, actor auth.Principal, status int, reason string,
) {
	t.Helper()
	assertPayoutHTTPProblem(t, NewPayoutAccountHandler(svc), actor, payoutHTTPProblemCase{
		method: http.MethodPost, path: payoutMicroDepositPath(account),
		body: payoutMicroDepositStartBody, status: status, reason: reason,
	})
}
