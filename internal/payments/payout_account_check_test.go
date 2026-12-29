package payments

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

const (
	payoutMakerID   = "principal-payments-maker"
	payoutCheckerID = "principal-payments-checker"
)

func payoutOfficer(id string) auth.Principal {
	return auth.Principal{ID: domain.PrincipalID(id), Roles: []auth.Role{auth.Role(RolePaymentsOfficer)}}
}

func payoutVerificationRequest(decision string) PayoutAccountVerificationRequest {
	return PayoutAccountVerificationRequest{
		Method: payoutCheckTestMethod, EvidenceSHA256: payoutCheckTestDigest, Decision: decision,
	}
}

func payoutCheckService(t *testing.T, attempts int) *PayoutAccountService {
	t.Helper()
	st, pack, c := payoutTestRuntime(t)
	pack.Payments.PayoutAccounts.VerificationAttempts = attempts
	return NewPayoutAccountService(PayoutAccountDeps{
		Store: st, Pack: pack, Clock: c, Registry: payoutRegistry(),
		StepUp: payoutTestStepUp{valid: payoutTestCode},
	})
}

func assertPayoutConfirmation(t *testing.T, svc *PayoutAccountService, account string) {
	t.Helper()
	var method, digest, maker, checker, state string
	var attempt int
	var confirmed time.Time
	err := svc.store.QueryRow(t.Context(),
		`SELECT attempt, method, evidence_sha256, maker, checker, state, confirmed_at
		 FROM payments.payout_account_check WHERE account = $1`, account).
		Scan(&attempt, &method, &digest, &maker, &checker, &state, &confirmed)
	if err != nil {
		t.Fatal(err)
	}
	if attempt != 1 || method != payoutCheckTestMethod || digest != payoutCheckTestDigest ||
		maker != payoutMakerID || checker != payoutCheckerID || state != PayoutAccountStateVerified || !confirmed.Equal(svc.clock.Now()) {
		t.Fatalf("unexpected check %d %s %s %s %s %s %s", attempt, method, digest, maker, checker, state, confirmed)
	}
}

func assertPayoutMakerRefusal(t *testing.T, svc *PayoutAccountService, reference string) {
	t.Helper()
	read, err := svc.Get(t.Context(), payoutOwner(), "read-pending", reference)
	if err != nil || read.State != PayoutAccountStateVerifying || read.Revision != 2 {
		t.Fatalf("account after refused confirmation = %+v, %v", read, err)
	}
	var count int
	err = svc.store.QueryRow(t.Context(), `SELECT count(*) FROM core.audit_record
		WHERE actor = $1 AND action = 'refusal' AND reason = 'maker_is_approver'`, payoutMakerID).Scan(&count)
	if err != nil || count != 1 {
		t.Fatalf("maker refusal audit rows = %d, %v", count, err)
	}
}

func TestPayoutAccountVerificationNeedsTwoOfficersAndMatchingEvidence(t *testing.T) {
	t.Parallel()
	svc := payoutTestService(t, payoutRegistry(), payoutTestStepUp{valid: payoutTestCode})
	account := createPayoutTestAccount(t, svc)
	h := NewPayoutAccountHandler(svc)
	maker := payoutOfficer(payoutMakerID)
	checker := payoutOfficer(payoutCheckerID)
	path := "/api/v1/payout-accounts/" + account.Reference + "/verification"
	recordBody := `{"method":"bank_letter","evidence_sha256":"` + payoutCheckTestDigest + `"}`
	confirmBody := `{"method":"bank_letter","evidence_sha256":"` + payoutCheckTestDigest + `","decision":"verified"}`

	recordRec := payoutHTTP(t, h, maker, http.MethodPost, path, recordBody)
	if recordRec.Code != http.StatusOK || !strings.Contains(recordRec.Body.String(), `"state":"verifying"`) {
		t.Fatalf("record = %d %s", recordRec.Code, recordRec.Body.String())
	}
	assertPayoutHTTPProblem(t, h, maker, payoutHTTPProblemCase{
		method: http.MethodPost, path: path, body: confirmBody,
		status: http.StatusForbidden, reason: "maker_is_approver",
	})
	assertPayoutMakerRefusal(t, svc, account.Reference)
	assertPayoutHTTPProblem(t, h, checker, payoutHTTPProblemCase{
		method: http.MethodPost, path: path,
		body:   strings.Replace(confirmBody, payoutCheckTestDigest, strings.Repeat("a", 64), 1),
		status: http.StatusConflict, reason: "evidence_conflict",
	})
	confirmRec := payoutHTTP(t, h, checker, http.MethodPost, path, confirmBody)
	if confirmRec.Code != http.StatusOK || !strings.Contains(confirmRec.Body.String(), `"state":"verified"`) {
		t.Fatalf("confirm = %d %s", confirmRec.Code, confirmRec.Body.String())
	}
	assertPayoutConfirmation(t, svc, account.Reference)
	assertPayoutHTTPProblem(t, h, maker, payoutHTTPProblemCase{
		method: http.MethodPost, path: path, body: recordBody,
		status: http.StatusConflict, reason: "invalid_state",
	})
	read, err := svc.Get(t.Context(), payoutOwner(), "read-verified", account.Reference)
	if err != nil || read.State != PayoutAccountStateVerified || read.Revision != 3 {
		t.Fatalf("verified account read = %+v, %v", read, err)
	}
	assertPayoutHTTPProblem(t, h, maker, payoutHTTPProblemCase{
		method: http.MethodPost, path: path,
		body:   `{"method":"provider_check","evidence_sha256":"` + payoutCheckTestDigest + `"}`,
		status: http.StatusUnprocessableEntity, reason: "method_not_allowed",
	})
	assertPayoutHTTPProblem(t, h, maker, payoutHTTPProblemCase{
		method: http.MethodPost, path: path, body: `{"method":"bank_letter"}`,
		status: http.StatusUnprocessableEntity, reason: "evidence_required",
	})
	assertPayoutHTTPProblem(t, h, payoutOwner(), payoutHTTPProblemCase{
		method: http.MethodPost, path: path, body: recordBody,
		status: http.StatusForbidden, reason: "role_missing",
	})
}

func TestPayoutAccountVerificationRejectedAccountCanRetry(t *testing.T) {
	t.Parallel()
	svc := payoutCheckService(t, 2)
	account := createPayoutTestAccount(t, svc)
	maker := payoutOfficer(payoutMakerID)
	checker := payoutOfficer(payoutCheckerID)
	rejectPayoutCheck(t, svc, maker, checker, account.Reference)
	recorded, err := svc.Verify(t.Context(), maker, "req-record-2", account.Reference, payoutVerificationRequest(""))
	if err != nil || recorded.State != PayoutAccountStateVerifying {
		t.Fatalf("second record = %+v, %v", recorded, err)
	}
	confirmed, err := svc.Verify(t.Context(), checker, "req-confirm-2", account.Reference,
		payoutVerificationRequest(PayoutAccountStateVerified))
	if err != nil || confirmed.State != PayoutAccountStateVerified {
		t.Fatalf("second confirm = %+v, %v", confirmed, err)
	}
	var attempts int
	if err := svc.store.QueryRow(t.Context(),
		`SELECT count(*) FROM payments.payout_account_check WHERE account = $1`,
		account.Reference).Scan(&attempts); err != nil {
		t.Fatal(err)
	}
	if attempts != 2 {
		t.Fatalf("attempts = %d, want 2", attempts)
	}
}

func rejectPayoutCheck(t *testing.T, svc *PayoutAccountService,
	maker, checker auth.Principal, reference string,
) {
	t.Helper()
	if _, err := svc.Verify(t.Context(), maker, "req-record", reference, payoutVerificationRequest("")); err != nil {
		t.Fatal(err)
	}
	confirmed, err := svc.Verify(t.Context(), checker, "req-confirm", reference, payoutVerificationRequest(PayoutAccountStateRejected))
	if err != nil {
		t.Fatal(err)
	}
	if confirmed.State != PayoutAccountStateRejected {
		t.Fatalf("rejected account = %+v", confirmed)
	}
}

func TestPayoutAccountVerificationAttemptsExhausted(t *testing.T) {
	t.Parallel()
	svc := payoutCheckService(t, 1)
	account := createPayoutTestAccount(t, svc)
	maker := payoutOfficer(payoutMakerID)
	checker := payoutOfficer(payoutCheckerID)
	rejectPayoutCheck(t, svc, maker, checker, account.Reference)
	assertPayoutHTTPProblem(t, NewPayoutAccountHandler(svc), maker, payoutHTTPProblemCase{
		method: http.MethodPost, path: "/api/v1/payout-accounts/" + account.Reference + "/verification",
		body:   `{"method":"bank_letter","evidence_sha256":"` + payoutCheckTestDigest + `"}`,
		status: http.StatusConflict, reason: "verification_attempts_exhausted",
	})
	read, err := svc.Get(t.Context(), maker, "req-read", account.Reference)
	if err != nil || read.State != PayoutAccountStateRejected || read.Revision != 3 {
		t.Fatalf("account after exhausted record = %+v, %v", read, err)
	}
}

func TestPayoutAccountCheckDatabaseConstraints(t *testing.T) {
	t.Parallel()
	svc := payoutTestService(t, payoutRegistry(), payoutTestStepUp{valid: payoutTestCode})
	first := createPayoutTestAccount(t, svc)
	assertPayoutVerificationLookupErrors(t, svc, first.Reference)
	second := createPayoutTestAccount(t, svc)
	now := svc.clock.Now()
	insert := func(reference, account, state, maker, checker string, attempt int, confirmed *time.Time) error {
		_, err := svc.store.Exec(t.Context(), `INSERT INTO payments.payout_account_check
			(reference, account, attempt, method, evidence_sha256, state, maker, checker,
			 revision, recorded_at, confirmed_at)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, 1, $9, $10)`,
			reference, account, attempt, payoutCheckTestMethod, payoutCheckTestDigest,
			state, maker, checker, now, confirmed)
		return err
	}
	if err := insert("check-valid", first.Reference, "pending", "maker-a", "", 1, nil); err != nil {
		t.Fatalf("valid pending check = %v", err)
	}
	assertPayoutCheckConstraintRefusal(t, insert("check-self", first.Reference,
		PayoutAccountStateVerified, "maker-a", "maker-a", 2, &now))
	assertPayoutCheckConstraintRefusal(t, insert("check-unconfirmed", first.Reference,
		PayoutAccountStateVerified, "maker-a", "", 3, nil))
	assertPayoutCheckConstraintRefusal(t, insert("check-pending-checker", second.Reference,
		"pending", "maker-a", "checker-b", 1, nil))
}

func assertPayoutCheckConstraintRefusal(t *testing.T, err error) {
	t.Helper()
	if err == nil {
		t.Fatal("invalid payout account check row accepted")
	}
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) || pgErr.Code != "23514" {
		t.Fatalf("check row error = %v, want check violation", err)
	}
}

func assertPayoutVerificationLookupErrors(t *testing.T, svc *PayoutAccountService, reference string) {
	t.Helper()
	maker := payoutOfficer(payoutMakerID)
	_, err := svc.Verify(t.Context(), maker, "missing", "missing", payoutVerificationRequest(""))
	if !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("missing account = %v", err)
	}
	cancelled, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := svc.Verify(cancelled, maker, "cancelled", reference, payoutVerificationRequest("")); err == nil {
		t.Fatal("cancelled verification succeeded")
	}
}
