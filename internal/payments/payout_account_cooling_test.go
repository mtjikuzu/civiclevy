package payments

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/audit"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

func replacementAccounts(t *testing.T) (*PayoutAccountService, PayoutAccount, PayoutAccount) {
	t.Helper()
	st, pack, _ := payoutTestRuntime(t)
	svc := NewPayoutAccountService(PayoutAccountDeps{
		Store: st, Pack: pack, Clock: coolingClock(1), Registry: payoutRegistry(),
		StepUp: payoutTestStepUp{valid: payoutTestCode},
	})
	h := NewPayoutAccountHandler(svc)
	verify := func(identifier string) PayoutAccount {
		t.Helper()
		req := payoutRequest()
		req.AccountIdentifier = identifier
		account, err := svc.Create(t.Context(), payoutOwner(), "create", req)
		if err != nil {
			t.Fatal(err)
		}
		path := PayoutAccountsPath + "/" + account.Reference + "/verification"
		for _, officer := range []string{payoutMakerID, payoutCheckerID} {
			decision := ""
			if officer == payoutCheckerID {
				decision = PayoutAccountStateVerified
			}
			body, err := json.Marshal(payoutVerificationRequest(decision))
			if err != nil {
				t.Fatal(err)
			}
			rec := payoutHTTP(t, h, payoutOfficer(officer), http.MethodPost, path, string(body))
			if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &account) != nil {
				t.Fatalf("verify = %d %s", rec.Code, rec.Body)
			}
		}
		return account
	}
	old := verify(payoutTestIdentifier)
	next := verify("PAYOUT000002")
	if old.State != PayoutAccountStateVerified || next.State != PayoutAccountStateCoolingOff {
		t.Fatalf("first account = %s, replacement = %s", old.State, next.State)
	}
	return svc, old, next
}

func TestReplacementCoolsBeforePayout(t *testing.T) {
	t.Parallel()
	svc, old, next := replacementAccounts(t)
	if next.CoolingUntil != "2026-12-11" {
		t.Fatalf("cooling deadline = %s", next.CoolingUntil)
	}
	query := PayoutAccountQuery{Store: svc.store}
	assertClearancePayout(t, query, payoutTestTaxpayer, false)
	assertPayoutConfirmation(t, svc, next.Reference)
	assertChangeEventCount(t, svc, next.Reference, 1)
	runCoolingJob(t, svc, 5)
	assertRefundIntake(t, svc, next.Reference, http.StatusConflict, domain.ReasonPayoutAccountCoolingOff)
	assertDestination(t, svc, next.Reference, domain.ReasonPayoutAccountCoolingOff, domain.ReasonPayoutAccountCoolingOff)
	assertDestination(t, svc, old.Reference, "", "")
	refuseCompetingAccount(t, svc)
	runCoolingJob(t, svc, 12)
	runCoolingJob(t, svc, 12)
	assertChangeEventCount(t, svc, next.Reference, 1)
	assertClearancePayout(t, query, payoutTestTaxpayer, true)
	assertClearancePayout(t, query, "another-taxpayer", false)
	assertDestination(t, svc, next.Reference, "", "")
	assertRefundIntake(t, svc, next.Reference, http.StatusCreated, "")
	assertDestination(t, svc, old.Reference, domain.ReasonPayoutAccountUnverified, "")
	assertPayoutState(t, svc, old.Reference, PayoutAccountStateSuperseded, 4)
	assertPayoutState(t, svc, next.Reference, PayoutAccountStateVerified, 4)
}

func assertClearancePayout(t *testing.T, query PayoutAccountQuery, taxpayer string, want bool) {
	t.Helper()
	got, err := query.HasVerifiedPayoutAccount(t.Context(), taxpayer)
	if err != nil || got != want {
		t.Fatalf("verified account for clearance = %t, %v, want %t", got, err, want)
	}
}

func TestSuspensionLiftRestoresDirectlySuspendedAccount(t *testing.T) {
	t.Parallel()
	st, pack, _ := payoutTestRuntime(t)
	svc := NewPayoutAccountService(PayoutAccountDeps{
		Store: st, Pack: pack, Clock: coolingClock(1), Registry: payoutRegistry(),
		StepUp: payoutTestStepUp{valid: payoutTestCode},
	})
	account := createPayoutTestAccount(t, svc)
	for _, step := range []struct{ officer, decision string }{
		{payoutMakerID, ""}, {payoutCheckerID, PayoutAccountStateVerified},
	} {
		if _, err := svc.Verify(t.Context(), payoutOfficer(step.officer), "verify",
			account.Reference, payoutVerificationRequest(step.decision)); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := st.Exec(t.Context(), `UPDATE payments.payout_account
		SET state = $2, revision = revision + 1 WHERE reference = $1`,
		account.Reference, PayoutAccountStateSuspended); err != nil {
		t.Fatal(err)
	}
	h := NewPayoutAccountHandler(svc)
	rec := payoutHTTP(t, h, payoutOfficer(payoutCheckerID), http.MethodPost,
		PayoutAccountsPath+"/"+account.Reference+"/suspension-lift", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("lift direct suspension = %d %s", rec.Code, rec.Body)
	}
	var lifted PayoutAccount
	if err := json.Unmarshal(rec.Body.Bytes(), &lifted); err != nil || lifted.State != PayoutAccountStateVerified {
		t.Fatalf("lifted account = %+v, %v", lifted, err)
	}
}

func TestPayoutAccountQueryRequiresStore(t *testing.T) {
	t.Parallel()
	if ok, err := (PayoutAccountQuery{}).HasVerifiedPayoutAccount(t.Context(), payoutTestTaxpayer); err == nil || ok {
		t.Fatalf("unavailable payout store returned %t, %v", ok, err)
	}
}

func assertChangeEventCount(t *testing.T, svc *PayoutAccountService, ref string, want int) {
	t.Helper()
	var count, valid int
	err := svc.store.QueryRow(t.Context(), `SELECT count(*), count(*) FILTER (
		WHERE subject = $1 AND data->>'account_reference' = $1 AND data->>'taxpayer_reference' = $2
		AND data->>'schema_id' = $3 AND data->>'schema_version' = '1'
		AND data - ARRAY['account_reference','taxpayer_reference','schema_id','schema_version','registered_at'] = '{}'::jsonb
	) FROM payments.outbox WHERE event_type = $4`, ref, payoutTestTaxpayer, SchemaPayoutAccountChanged, PayoutAccountChangedType).Scan(&count, &valid)
	if err != nil || count != want || valid != want {
		t.Fatalf("change events = %d, valid = %d, want %d: %v", count, valid, want, err)
	}
}

func coolingClock(day int) clock.Clock {
	return clock.NewFixedClock(time.Date(2026, 12, day, 12, 0, 0, 0, time.UTC))
}

func runCoolingJob(t *testing.T, svc *PayoutAccountService, day int) {
	t.Helper()
	svc.clock = coolingClock(day)
	svc.writer = audit.NewWriter(svc.clock)
	job := PayoutAccountCooling{Store: svc.store, Pack: svc.pack, Clock: svc.clock}
	if err := job.RunDaily(t.Context(), ""); err != nil {
		t.Fatal(err)
	}
}

func assertDestination(t *testing.T, svc *PayoutAccountService, reference string, refusal, pause domain.Code) {
	t.Helper()
	err := svc.store.WithTx(t.Context(), func(ctx context.Context, tx pgx.Tx) error {
		dest, err := LockRefundDestination(ctx, tx, payoutTestTaxpayer, reference)
		if got := dest.PauseReason(); got != pause {
			t.Errorf("clock pause %q, want %q", got, pause)
		}
		return err
	})
	if conflictReason(err) != refusal || (err != nil && refusal == "") {
		t.Fatalf("claim/batch eligibility: %v, want %q", err, refusal)
	}
}

func refuseCompetingAccount(t *testing.T, svc *PayoutAccountService) {
	t.Helper()
	other := createPayoutTestAccount(t, svc)
	if _, err := svc.Verify(t.Context(), payoutOfficer(payoutMakerID), "record", other.Reference, payoutVerificationRequest("")); err != nil {
		t.Fatal(err)
	}
	_, err := svc.Verify(t.Context(), payoutOfficer(payoutCheckerID), "confirm", other.Reference, payoutVerificationRequest(PayoutAccountStateVerified))
	if conflictReason(err) != domain.ReasonPayoutAccountCoolingOff {
		t.Fatalf("competing confirmation = %v", err)
	}
	assertPayoutState(t, svc, other.Reference, PayoutAccountStateVerifying, 2)
	err = svc.store.WithTx(t.Context(), func(ctx context.Context, tx pgx.Tx) error {
		_, err := LockRefundDestination(ctx, tx, "other-taxpayer", other.Reference)
		return err
	})
	if !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("wrong taxpayer = %v", err)
	}
}

func assertPayoutState(t *testing.T, svc *PayoutAccountService, ref, state string, revision int) {
	t.Helper()
	got, err := svc.Get(t.Context(), payoutOwner(), "read", ref)
	if err != nil || got.State != state || got.Revision != revision {
		t.Fatalf("account = %+v, %v, want %s revision %d", got, err, state, revision)
	}
}

func TestDisputeKeepsPreviousAccountUntilFreshCoolingPeriodEnds(t *testing.T) {
	t.Parallel()
	svc, old, next := replacementAccounts(t)
	runCoolingJob(t, svc, 3)
	h := NewPayoutAccountHandler(svc)
	path := PayoutAccountsPath + "/" + next.Reference
	dispute, lift := path+"/dispute", path+"/suspension-lift"
	officer := payoutOfficer(payoutCheckerID)
	other := auth.Principal{ID: "other", Roles: []auth.Role{auth.RoleApplicant}}
	refuse := func(actor auth.Principal, path string, code int, reason string) {
		t.Helper()
		assertPayoutHTTPProblem(t, h, actor, payoutHTTPProblemCase{method: http.MethodPost, path: path, status: code, reason: reason})
	}
	refuse(payoutOwner(), PayoutAccountsPath+"/"+old.Reference+"/dispute", http.StatusConflict, "invalid_state")
	refuse(other, dispute, http.StatusForbidden, "owner_only")
	refuse(officer, dispute, http.StatusForbidden, "role_missing")
	refuse(officer, lift, http.StatusConflict, "invalid_state")
	if rec := payoutHTTP(t, h, payoutOwner(), http.MethodPost, dispute, ""); rec.Code != http.StatusOK {
		t.Fatalf("dispute = %d %s", rec.Code, rec.Body)
	}
	assertPayoutState(t, svc, next.Reference, PayoutAccountStateSuspended, 4)
	assertPayoutState(t, svc, old.Reference, PayoutAccountStateVerified, 3)
	refuse(payoutOwner(), dispute, http.StatusConflict, "account_suspended")
	refuse(payoutOwner(), lift, http.StatusForbidden, "role_missing")
	runCoolingJob(t, svc, 12)
	assertDestination(t, svc, next.Reference, domain.ReasonAccountSuspended, "")
	assertRefundIntake(t, svc, next.Reference, http.StatusConflict, domain.ReasonAccountSuspended)
	assertDestination(t, svc, old.Reference, "", "")
	if rec := payoutHTTP(t, h, officer, http.MethodPost, lift, ""); rec.Code != http.StatusOK {
		t.Fatalf("lift = %d %s", rec.Code, rec.Body)
	}
	assertChangeEventCount(t, svc, next.Reference, 2)
	runCoolingJob(t, svc, 21)
	assertPayoutState(t, svc, next.Reference, PayoutAccountStateCoolingOff, 5)
	runCoolingJob(t, svc, 22)
	assertPayoutState(t, svc, next.Reference, PayoutAccountStateVerified, 6)
}

func assertRefundIntake(t *testing.T, svc *PayoutAccountService, ref string, status int, reason domain.Code) {
	t.Helper()
	h := NewRefundClaimHandler(svc.store, svc.pack, svc.clock, svc.registry, refundLedger(svc.pack.Currency))
	body := refundTestBody(ref)
	if reason != "" {
		assertPayoutHTTPProblem(t, h, payoutOwner(), payoutHTTPProblemCase{
			method: http.MethodPost, path: refundTestPath, body: body, status: status, reason: string(reason),
		})
		return
	}
	rec := payoutHTTP(t, h, payoutOwner(), http.MethodPost, refundTestPath, body)
	var claim RefundClaim
	if rec.Code != status || json.Unmarshal(rec.Body.Bytes(), &claim) != nil || claim.PayoutAccountReference != ref {
		t.Fatalf("refund claim = %d %s", rec.Code, rec.Body)
	}
}

func TestKeyedRegistrationReplaysWithoutSecondAccount(t *testing.T) {
	t.Parallel()
	st, pack, _ := payoutTestRuntime(t)
	svc := NewPayoutAccountService(PayoutAccountDeps{
		Store: st, Pack: pack, Clock: coolingClock(1), Registry: payoutRegistry(),
		StepUp: payoutTestStepUp{valid: payoutTestCode},
	})
	h := NewPayoutAccountHandler(svc)
	body, err := json.Marshal(payoutRequest())
	if err != nil {
		t.Fatal(err)
	}
	post := func() *httptest.ResponseRecorder {
		req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, PayoutAccountsPath, strings.NewReader(string(body)))
		req = req.WithContext(auth.WithPrincipal(req.Context(), payoutOwner()))
		req.Header.Set("Idempotency-Key", "register-once")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}
	first, second := post(), post()
	if first.Code != http.StatusCreated || second.Code != http.StatusCreated ||
		first.Body.String() != second.Body.String() {
		t.Fatalf("keyed registrations = %d %s and %d %s", first.Code, first.Body, second.Code, second.Body)
	}
	accounts, err := svc.ListByTaxpayer(t.Context(), payoutOwner(), "list", payoutTestTaxpayer)
	if err != nil || len(accounts) != 1 {
		t.Fatalf("accounts after a replayed registration = %+v, %v; want one", accounts, err)
	}
}
