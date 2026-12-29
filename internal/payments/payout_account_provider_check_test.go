package payments

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/domain"
)

const (
	payoutProviderCheckBody         = `{"method":"provider_check"}`
	payoutProviderVerifiedBody      = `{"method":"provider_check","decision":"verified"}`
	payoutProviderVerificationTail  = "/verification"
	payoutProviderCheckRowQueryText = `SELECT attempt, method, COALESCE(evidence_sha256, ''),
		COALESCE(outcome, ''), state, maker, checker, confirmed_at
		FROM payments.payout_account_check WHERE account = $1`
	payoutProviderMakerA   = "maker-a"
	payoutProviderCheckerB = "checker-b"
	payoutProviderUnknown  = "other"
	payoutProviderSecondID = "PAYOUT000002"
)

type providerCheckExpectation struct {
	attempt   int
	outcome   string
	state     string
	checker   string
	confirmed bool
}

func payoutProviderService(t *testing.T, attempts int, match PayeeMatch,
	failure error,
) *PayoutAccountService {
	t.Helper()
	st, pack, c := payoutTestRuntime(t)
	pack.Payments.PayoutAccounts.VerificationAttempts = attempts
	verifier := NewLocalPayeeVerifier()
	verifier.Seed(PayeeCheck{
		HolderName: payoutTestHolder, TaxpayerNumber: payoutTestTaxpayer,
		AccountIdentifier: payoutTestIdentifier,
	}, match)
	if failure != nil {
		verifier.SetFailure(failure)
	}
	svc := NewPayoutAccountService(PayoutAccountDeps{
		Store: st, Pack: pack, Clock: c, Registry: payoutRegistry(),
		StepUp: payoutTestStepUp{valid: payoutTestCode}, PayeeVerifier: verifier,
	})
	return svc
}

func payoutProviderPath(reference string) string {
	return PayoutAccountsPath + "/" + reference + payoutProviderVerificationTail
}

func payoutProviderSubmitBody(t *testing.T, svc *PayoutAccountService, reference, body string) (int, string) {
	t.Helper()
	rec := payoutHTTP(t, NewPayoutAccountHandler(svc), payoutOfficer(payoutMakerID),
		http.MethodPost, payoutProviderPath(reference), body)
	return rec.Code, rec.Body.String()
}

func assertProviderCheckRow(t *testing.T, svc *PayoutAccountService, account string,
	want providerCheckExpectation,
) {
	t.Helper()
	var attempt int
	var method, evidence, outcome, state, maker, checker string
	var confirmed *time.Time
	err := svc.store.QueryRow(t.Context(), payoutProviderCheckRowQueryText, account).Scan(
		&attempt, &method, &evidence, &outcome, &state, &maker, &checker, &confirmed)
	if err != nil {
		t.Fatal(err)
	}
	if attempt != want.attempt || method != payoutVerificationMethodProvider || evidence != "" ||
		outcome != want.outcome || state != want.state || maker != payoutProviderIdentity ||
		checker != want.checker || (confirmed != nil) != want.confirmed {
		t.Fatalf("provider check = %d %s %q %q %s %s %s %v",
			attempt, method, evidence, outcome, state, maker, checker, confirmed)
	}
}

func assertProviderAccountState(t *testing.T, svc *PayoutAccountService, reference,
	state string, revision int,
) {
	t.Helper()
	read, err := svc.Get(t.Context(), payoutOwner(), "req-provider-read", reference)
	if err != nil || read.State != state || read.Revision != revision {
		t.Fatalf("account state = %+v, %v; want %s revision %d", read, err, state, revision)
	}
}

func assertProviderCheckCount(t *testing.T, svc *PayoutAccountService, account string, want int) {
	t.Helper()
	var count int
	if err := svc.store.QueryRow(t.Context(),
		`SELECT count(*) FROM payments.payout_account_check WHERE account = $1`, account).
		Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != want {
		t.Fatalf("provider check rows = %d, want %d", count, want)
	}
}

func TestPayoutAccountProviderExactMatchVerifies(t *testing.T) {
	t.Parallel()
	svc := payoutProviderService(t, 3, PayeeMatchExact, nil)
	account := createPayoutTestAccount(t, svc)
	code, body := payoutProviderSubmitBody(t, svc, account.Reference, payoutProviderCheckBody)
	if code != http.StatusOK || !strings.Contains(body, `"state":"verified"`) {
		t.Fatalf("provider exact check = %d %s", code, body)
	}
	assertProviderCheckRow(t, svc, account.Reference, providerCheckExpectation{
		attempt: 1, outcome: string(PayeeMatchExact), state: PayoutAccountStateVerified,
		checker: payoutMakerID, confirmed: true,
	})
	assertProviderAccountState(t, svc, account.Reference, PayoutAccountStateVerified, 2)
}

func TestPayoutAccountProviderReplacementCools(t *testing.T) {
	t.Parallel()
	svc := payoutProviderService(t, 3, PayeeMatchExact, nil)
	first := createPayoutTestAccount(t, svc)
	if code, body := payoutProviderSubmitBody(t, svc, first.Reference, payoutProviderCheckBody); code != http.StatusOK {
		t.Fatalf("first provider check = %d %s", code, body)
	}
	req := payoutRequest()
	req.AccountIdentifier = payoutProviderSecondID
	second, err := svc.Create(t.Context(), payoutOwner(), "req-second-create", req)
	if err != nil {
		t.Fatal(err)
	}
	verifier, ok := svc.payeeVerifier.(*LocalPayeeVerifier)
	if !ok {
		t.Fatal("provider verifier is not local")
	}
	verifier.Seed(PayeeCheck{
		HolderName: payoutTestHolder, TaxpayerNumber: payoutTestTaxpayer,
		AccountIdentifier: payoutProviderSecondID,
	}, PayeeMatchExact)
	code, body := payoutProviderSubmitBody(t, svc, second.Reference, payoutProviderCheckBody)
	if code != http.StatusOK || !strings.Contains(body, `"state":"cooling_off"`) {
		t.Fatalf("replacement provider check = %d %s", code, body)
	}
	assertProviderCheckRow(t, svc, second.Reference, providerCheckExpectation{
		attempt: 1, outcome: string(PayeeMatchExact), state: PayoutAccountStateVerified,
		checker: payoutMakerID, confirmed: true,
	})
	read, err := svc.Get(t.Context(), payoutOwner(), "req-replacement-read", second.Reference)
	if err != nil || read.CoolingUntil == "" {
		t.Fatalf("replacement account = %+v, %v", read, err)
	}
	assertProviderAccountState(t, svc, first.Reference, PayoutAccountStateVerified, 2)
}

func TestPayoutAccountProviderNeedsThirdPartyApproval(t *testing.T) {
	t.Parallel()
	svc := payoutTestService(t, payoutRegistry(), payoutTestStepUp{valid: payoutTestCode})
	account, err := svc.Create(t.Context(), thirdPartyOfficer(thirdPartyRecorderID), "req-third-party", thirdPartyRequest())
	if err != nil {
		t.Fatal(err)
	}
	_, err = svc.Verify(t.Context(), payoutOfficer(payoutMakerID), "req-provider-third-party",
		account.Reference, PayoutAccountVerificationRequest{Method: payoutVerificationMethodProvider})
	if reason := conflictReason(err); reason != domain.ReasonThirdPartyNotAllowed {
		t.Fatalf("unapproved third-party provider check = %v (%q)", err, reason)
	}
}

func TestPayoutAccountProviderCloseMatchWaitsForOfficer(t *testing.T) {
	t.Parallel()
	svc := payoutProviderService(t, 3, PayeeMatchClose, nil)
	account := createPayoutTestAccount(t, svc)
	code, body := payoutProviderSubmitBody(t, svc, account.Reference, payoutProviderCheckBody)
	if code != http.StatusOK || !strings.Contains(body, `"state":"verifying"`) {
		t.Fatalf("provider close check = %d %s", code, body)
	}
	assertProviderCheckRow(t, svc, account.Reference, providerCheckExpectation{
		attempt: 1, outcome: string(PayeeMatchClose), state: payoutCheckStatePending,
	})
	assertProviderAccountState(t, svc, account.Reference, PayoutAccountStateVerifying, 2)
	code, body = payoutProviderSubmitBody(t, svc, account.Reference, payoutProviderVerifiedBody)
	if code != http.StatusOK || !strings.Contains(body, `"state":"verified"`) {
		t.Fatalf("provider officer decision = %d %s", code, body)
	}
	assertProviderCheckRow(t, svc, account.Reference, providerCheckExpectation{
		attempt: 1, outcome: string(PayeeMatchClose), state: PayoutAccountStateVerified,
		checker: payoutMakerID, confirmed: true,
	})
	assertProviderAccountState(t, svc, account.Reference, PayoutAccountStateVerified, 3)
}

func TestPayoutAccountProviderNoMatchRejects(t *testing.T) {
	t.Parallel()
	svc := payoutProviderService(t, 3, PayeeMatchNone, nil)
	account := createPayoutTestAccount(t, svc)
	code, body := payoutProviderSubmitBody(t, svc, account.Reference, payoutProviderCheckBody)
	if code != http.StatusOK || !strings.Contains(body, `"state":"rejected"`) {
		t.Fatalf("provider no match = %d %s", code, body)
	}
	assertProviderCheckRow(t, svc, account.Reference, providerCheckExpectation{
		attempt: 1, outcome: string(PayeeMatchNone), state: PayoutAccountStateRejected,
		checker: payoutMakerID, confirmed: true,
	})
	assertProviderAccountState(t, svc, account.Reference, PayoutAccountStateRejected, 2)
}

func TestPayoutAccountProviderUnavailableCountsNoAttempt(t *testing.T) {
	t.Parallel()
	svc := payoutProviderService(t, 3, PayeeMatchExact, ErrPayeeVerifierUnavailable)
	account := createPayoutTestAccount(t, svc)
	code, body := payoutProviderSubmitBody(t, svc, account.Reference, payoutProviderCheckBody)
	if code != http.StatusServiceUnavailable {
		t.Fatalf("unavailable provider = %d %s, want 503", code, body)
	}
	assertProviderCheckCount(t, svc, account.Reference, 0)
	assertProviderAccountState(t, svc, account.Reference, PayoutAccountStateUnverified, 1)
	svc.payeeVerifier = nil
	code, body = payoutProviderSubmitBody(t, svc, account.Reference, payoutProviderCheckBody)
	if code != http.StatusServiceUnavailable {
		t.Fatalf("missing provider = %d %s, want 503", code, body)
	}
	assertProviderCheckCount(t, svc, account.Reference, 0)
}

func TestPayoutAccountProviderAttemptsExhausted(t *testing.T) {
	t.Parallel()
	svc := payoutProviderService(t, 1, PayeeMatchNone, nil)
	account := createPayoutTestAccount(t, svc)
	code, body := payoutProviderSubmitBody(t, svc, account.Reference, payoutProviderCheckBody)
	if code != http.StatusOK || !strings.Contains(body, `"state":"rejected"`) {
		t.Fatalf("first provider check = %d %s", code, body)
	}
	code, body = payoutProviderSubmitBody(t, svc, account.Reference, payoutProviderCheckBody)
	if code != http.StatusConflict || !strings.Contains(body, "verification_attempts_exhausted") {
		t.Fatalf("exhausted provider check = %d %s", code, body)
	}
	assertProviderCheckCount(t, svc, account.Reference, 1)
	assertProviderAccountState(t, svc, account.Reference, PayoutAccountStateRejected, 2)
}

func TestPayoutAccountProviderDecisionNeedsPendingCloseMatch(t *testing.T) {
	t.Parallel()
	svc := payoutProviderService(t, 3, PayeeMatchExact, nil)
	account := createPayoutTestAccount(t, svc)
	maker := payoutOfficer(payoutMakerID)
	checker := payoutOfficer(payoutCheckerID)
	if _, err := svc.Verify(t.Context(), maker, "record-letter", account.Reference,
		payoutVerificationRequest("")); err != nil {
		t.Fatal(err)
	}
	_, err := svc.Verify(t.Context(), checker, "decide-provider", account.Reference,
		PayoutAccountVerificationRequest{Method: payoutVerificationMethodProvider,
			Decision: PayoutAccountStateVerified})
	if reason := conflictReason(err); reason != domain.ReasonInvalidState {
		t.Fatalf("provider decision on letter check = %v (%q)", err, reason)
	}
}

type rawProviderCheck struct {
	reference string
	account   string
	attempt   int
	method    string
	evidence  *string
	outcome   *string
	state     string
	maker     string
	checker   string
	confirmed *time.Time
}

func insertRawPayoutCheck(ctx context.Context, svc *PayoutAccountService, row rawProviderCheck) error {
	_, err := svc.store.Exec(ctx, `INSERT INTO payments.payout_account_check
		(reference, account, attempt, method, evidence_sha256, outcome, state,
		 maker, checker, revision, recorded_at, confirmed_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, 1, $10, $11)`,
		row.reference, row.account, row.attempt, row.method, row.evidence, row.outcome,
		row.state, row.maker, row.checker, time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC),
		row.confirmed)
	return err
}

func TestPayoutAccountProviderCheckSchemaConstraints(t *testing.T) {
	t.Parallel()
	svc := payoutTestService(t, payoutRegistry(), payoutTestStepUp{valid: payoutTestCode})
	account := createPayoutTestAccount(t, svc)
	now := svc.clock.Now()
	digest := payoutCheckTestDigest
	closeOutcome := string(PayeeMatchClose)
	exactOutcome := string(PayeeMatchExact)
	if err := insertRawPayoutCheck(t.Context(), svc, rawProviderCheck{
		reference: "provider-valid", account: account.Reference, attempt: 1,
		method: payoutVerificationMethodProvider, outcome: &closeOutcome,
		state: payoutCheckStatePending, maker: payoutProviderIdentity,
	}); err != nil {
		t.Fatalf("valid provider pending check = %v", err)
	}
	if err := insertRawPayoutCheck(t.Context(), svc, rawProviderCheck{
		reference: "letter-valid", account: account.Reference, attempt: 2,
		method: payoutCheckTestMethod, evidence: &digest, state: PayoutAccountStateVerified,
		maker: payoutProviderMakerA, checker: payoutProviderCheckerB, confirmed: &now,
	}); err != nil {
		t.Fatalf("valid bank letter check = %v", err)
	}
	invalid := func(reference, method string, evidence, outcome *string, maker string) rawProviderCheck {
		return rawProviderCheck{
			reference: reference, account: account.Reference, attempt: 3,
			method: method, evidence: evidence, outcome: outcome,
			state: PayoutAccountStateVerified, maker: maker, checker: payoutProviderCheckerB,
			confirmed: &now,
		}
	}
	cases := []rawProviderCheck{
		invalid("provider-no-outcome", payoutVerificationMethodProvider, nil, nil, payoutProviderIdentity),
		invalid("provider-bad-outcome", payoutVerificationMethodProvider, nil, stringPtr(payoutProviderUnknown), payoutProviderIdentity),
		invalid("provider-evidence", payoutVerificationMethodProvider, &digest, &closeOutcome, payoutProviderIdentity),
		invalid("letter-no-evidence", payoutCheckTestMethod, nil, nil, payoutProviderMakerA),
		invalid("letter-outcome", payoutCheckTestMethod, &digest, &exactOutcome, payoutProviderMakerA),
		invalid("method-unknown", payoutProviderUnknown, &digest, nil, payoutProviderMakerA),
	}
	for _, row := range cases {
		assertPayoutCheckConstraintRefusal(t, insertRawPayoutCheck(t.Context(), svc, row))
	}
}

func stringPtr(value string) *string { return &value }
