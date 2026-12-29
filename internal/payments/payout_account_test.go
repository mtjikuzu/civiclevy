package payments

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/protected"
	"github.com/mtjikuzu/civiclevy/internal/store/storetest"
	"github.com/mtjikuzu/civiclevy/internal/testpack"
)

const (
	payoutTestOwner    = "principal-owner"
	payoutTestTaxpayer = "taxpayer-1"
	payoutTestCode     = "123456"
	payoutTestStepRef  = "stepup-test-reference"
)

type payoutTestRegistry struct {
	owner    domain.PrincipalID
	mandates []AccountMandate
	names    []string
}

func (r *payoutTestRegistry) Registration(context.Context, string) (RegistrationFacts, error) {
	return RegistrationFacts{}, nil
}
func (r *payoutTestRegistry) AccountScope(context.Context, string, domain.PrincipalID) (AccountScope, error) {
	return AccountScope{Owner: r.owner, Mandates: r.mandates}, nil
}
func (r *payoutTestRegistry) SellerVATStatus(context.Context, string) (VATStatus, error) {
	return "", nil
}
func (r *payoutTestRegistry) PayerDisplayName(context.Context, string) (string, error) {
	return "", nil
}
func (r *payoutTestRegistry) OpenClosureRefundRequests(context.Context) ([]ClosureRefundRequest, error) {
	return nil, nil
}
func (r *payoutTestRegistry) AccountHolderNames(context.Context, string) ([]string, error) {
	return r.names, nil
}

type payoutTestStepUp struct{ valid string }

func (s payoutTestStepUp) VerifyStepUp(_ context.Context, _ domain.PrincipalID, proof string) (string, error) {
	if proof == s.valid && proof != "" {
		return payoutTestStepRef, nil
	}
	return "", domain.NewConflict(domain.ReasonStepUpRequired, "/step_up", "invalid")
}

func payoutTestRuntime(t *testing.T) (*Store, *countrypack.Pack, clock.Clock) {
	t.Helper()
	st, err := OpenStore(t.Context(), storetest.MigratedURL(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(st.Close)
	if err := st.Init(t.Context()); err != nil {
		t.Fatal(err)
	}
	c := clock.NewFixedClock(time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC))
	pack, err := testpack.Default(c)
	if err != nil {
		t.Fatal(err)
	}
	return st, pack, c
}

func payoutTestService(t *testing.T, registry *payoutTestRegistry, stepUp StepUp) *PayoutAccountService {
	t.Helper()
	st, pack, c := payoutTestRuntime(t)
	return NewPayoutAccountService(PayoutAccountDeps{
		Store: st, Pack: pack, Clock: c, Registry: registry, StepUp: stepUp,
	})
}

func payoutOwner() auth.Principal {
	return auth.Principal{ID: payoutTestOwner, Roles: []auth.Role{auth.RoleApplicant}}
}

func payoutRegistry() *payoutTestRegistry {
	return &payoutTestRegistry{owner: payoutTestOwner, names: []string{payoutTestHolder}}
}

func payoutRequest() CreatePayoutAccountRequest {
	return CreatePayoutAccountRequest{
		TaxpayerReference: payoutTestTaxpayer,
		AccountIdentifier: payoutTestIdentifier,
		HolderName:        payoutTestHolder,
		StepUpProof:       payoutTestCode,
	}
}

func conflictReason(err error) domain.Code {
	var conflict domain.ConflictError
	if !errors.As(err, &conflict) {
		return ""
	}
	return conflict.Conflict().Reason
}

func createPayoutTestAccount(t *testing.T, svc *PayoutAccountService) PayoutAccount {
	t.Helper()
	account, err := svc.Create(t.Context(), payoutOwner(), "req-create", payoutRequest())
	if err != nil {
		t.Fatal(err)
	}
	return account
}

func TestPayoutAccountRegisterStoresProtectedIdentifier(t *testing.T) {
	t.Parallel()
	svc := payoutTestService(t, payoutRegistry(), payoutTestStepUp{valid: payoutTestCode})
	account := createPayoutTestAccount(t, svc)
	if account.Reference == "" || account.State != PayoutAccountStateUnverified ||
		account.AccountIdentifier != "********0001" || account.AccountIdentifierLastFour != "0001" ||
		account.HolderName != payoutTestHolder || account.Revision != 1 {
		t.Fatalf("created account = %+v", account)
	}
	assertStoredPayoutAccount(t, svc, account.Reference)
	assertPayoutHistoryCount(t, svc, 1)
}

func assertStoredPayoutAccount(t *testing.T, svc *PayoutAccountService, reference string) {
	t.Helper()
	var cipher []byte
	var index, lastFour, state, stepUp string
	err := svc.store.QueryRow(t.Context(), `SELECT account_identifier_cipher, account_identifier_index,
		account_identifier_last_four, state, step_up_reference
		FROM payments.payout_account WHERE reference = $1`, reference).
		Scan(&cipher, &index, &lastFour, &state, &stepUp)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(cipher, []byte(payoutTestIdentifier)) || lastFour != "0001" ||
		state != PayoutAccountStateUnverified || stepUp != payoutTestStepRef {
		t.Fatalf("stored row = cipher %x index %q last4 %q state %q stepup %q", cipher, index, lastFour, state, stepUp)
	}
	key := protected.ProfileKey(nil)
	if index != key.BlindIndex(payoutAccountIndexKind, payoutTestIdentifier) {
		t.Fatalf("blind index = %q", index)
	}
	opened, err := key.Open(cipher)
	if err != nil || string(opened) != payoutTestIdentifier {
		t.Fatalf("opened identifier = %q, %v", opened, err)
	}
}

func assertPayoutHistoryCount(t *testing.T, svc *PayoutAccountService, want int) {
	t.Helper()
	var history int
	if err := svc.store.QueryRow(t.Context(),
		`SELECT count(*) FROM core.history_record WHERE target_kind = 'payout_account' AND action = 'payout_account_registered'`).Scan(&history); err != nil {
		t.Fatal(err)
	}
	if history != want {
		t.Fatalf("history records = %d, want %d", history, want)
	}
}

func TestPayoutAccountMaskedReadsAndProtectedReveal(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	svc := payoutTestService(t, payoutRegistry(), payoutTestStepUp{valid: payoutTestCode})
	account := createPayoutTestAccount(t, svc)

	officer := auth.Principal{ID: "principal-payments", Roles: []auth.Role{auth.Role(RolePaymentsOfficer)}}
	assertMaskedRead(t, svc, officer, account.Reference, "officer read")
	listed, err := svc.ListByTaxpayer(ctx, payoutOwner(), "req-list", payoutTestTaxpayer)
	if err != nil || len(listed) != 1 || listed[0].AccountIdentifier != "********0001" {
		t.Fatalf("owner list = %+v, %v", listed, err)
	}

	clear, err := svc.RevealIdentifier(ctx, payoutOwner(), "req-reveal", account.Reference, "test purpose")
	if err != nil || clear != payoutTestIdentifier {
		t.Fatalf("revealed identifier = %q, %v", clear, err)
	}
	assertPayoutAudit(t, svc)

	unrelated := auth.Principal{ID: "principal-other", Roles: []auth.Role{auth.RoleApplicant}}
	if _, err := svc.Get(ctx, unrelated, "req-other", account.Reference); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("unrelated read = %v, want not found", err)
	}
}

func assertMaskedRead(t *testing.T, svc *PayoutAccountService, actor auth.Principal, reference, label string) {
	t.Helper()
	read, err := svc.Get(t.Context(), actor, "req-read", reference)
	if err != nil || read.AccountIdentifier != "********0001" || read.AccountIdentifierLastFour != "0001" {
		t.Fatalf("%s = %+v, %v", label, read, err)
	}
}

func assertPayoutAudit(t *testing.T, svc *PayoutAccountService) {
	t.Helper()
	var reads int
	if err := svc.store.QueryRow(t.Context(),
		`SELECT count(*) FROM core.audit_record WHERE action = 'protected_read' AND reason = $1`,
		payoutAccountReadID).Scan(&reads); err != nil {
		t.Fatal(err)
	}
	if reads != 1 {
		t.Fatalf("protected reads = %d, want 1", reads)
	}
}

func TestPayoutAccountCreateRefusals(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	stepUp := payoutTestStepUp{valid: payoutTestCode}
	mandates := []AccountMandate{{Reference: "m-1", State: "accepted", ValidFrom: "2026-01-01", ValidUntil: "2027-01-01"}}
	cases := []struct {
		name      string
		actor     auth.Principal
		registry  *payoutTestRegistry
		stepUp    StepUp
		mutate    func(*CreatePayoutAccountRequest)
		wantCode  domain.Code
		validator string
		pointer   string
		reason    string
	}{
		{name: "no proof", actor: payoutOwner(), registry: payoutRegistry(), stepUp: stepUp,
			mutate: func(r *CreatePayoutAccountRequest) { r.StepUpProof = "" }, wantCode: domain.ReasonStepUpRequired},
		{name: "unissued proof", actor: payoutOwner(), registry: payoutRegistry(), stepUp: stepUp,
			mutate: func(r *CreatePayoutAccountRequest) { r.StepUpProof = "not-a-code" }, wantCode: domain.ReasonStepUpRequired},
		{name: "agent mandate", actor: auth.Principal{ID: "principal-agent", Roles: []auth.Role{auth.RoleApplicant}},
			registry: &payoutTestRegistry{owner: payoutTestOwner, mandates: mandates, names: []string{payoutTestHolder}},
			stepUp:   stepUp, wantCode: domain.ReasonOwnerOnly},
		{name: "third party", actor: payoutOwner(), registry: payoutRegistry(), stepUp: stepUp,
			mutate: func(r *CreatePayoutAccountRequest) { r.HolderName = "Other Person" }, wantCode: domain.ReasonThirdPartyNotAllowed},
		{name: "invalid identifier", actor: payoutOwner(), registry: payoutRegistry(), stepUp: stepUp,
			mutate:    func(r *CreatePayoutAccountRequest) { r.AccountIdentifier = "bad!" },
			validator: "validation", pointer: "/account_identifier", reason: "account_identifier_invalid"},
		{name: "missing holder", actor: payoutOwner(), registry: payoutRegistry(), stepUp: stepUp,
			mutate:    func(r *CreatePayoutAccountRequest) { r.HolderName = " " },
			validator: "validation", pointer: "/holder_name", reason: "holder_name_required"},
		{name: "unknown taxpayer", actor: payoutOwner(), registry: &payoutTestRegistry{}, stepUp: stepUp, wantCode: domain.CodeNotFound},
	}
	st, pack, c := payoutTestRuntime(t)
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			svc := NewPayoutAccountService(PayoutAccountDeps{
				Store: st, Pack: pack, Clock: c, Registry: tc.registry, StepUp: tc.stepUp,
			})
			req := payoutRequest()
			if tc.mutate != nil {
				tc.mutate(&req)
			}
			_, err := svc.Create(ctx, tc.actor, "req-refusal", req)
			assertPayoutRefusal(t, err, tc.validator, tc.pointer, tc.reason, tc.wantCode)
		})
	}
}

func TestPayoutAccountHandlerHTTP(t *testing.T) {
	t.Parallel()
	svc := payoutTestService(t, payoutRegistry(), payoutTestStepUp{valid: payoutTestCode})
	h := NewPayoutAccountHandler(svc)
	body := `{"taxpayer_reference":"taxpayer-1","account_identifier":"PAYOUT000001","holder_name":"Ada Lovelace","step_up_proof":"123456"}`
	createdRec := payoutHTTP(t, h, payoutOwner(), http.MethodPost, PayoutAccountsPath, body)
	if createdRec.Code != http.StatusCreated {
		t.Fatalf("create status = %d; body=%s", createdRec.Code, createdRec.Body.String())
	}
	var created PayoutAccount
	if err := json.Unmarshal(createdRec.Body.Bytes(), &created); err != nil {
		t.Fatal(err)
	}
	officer := auth.Principal{ID: "principal-payments", Roles: []auth.Role{auth.Role(RolePaymentsOfficer)}}
	readRec := payoutHTTP(t, h, officer, http.MethodGet, "/api/v1/payout-accounts/"+created.Reference, "")
	if readRec.Code != http.StatusOK || strings.Contains(readRec.Body.String(), payoutTestIdentifier) ||
		!strings.Contains(readRec.Body.String(), "0001") {
		t.Fatalf("read = %d %s", readRec.Code, readRec.Body.String())
	}
	listRec := payoutHTTP(t, h, payoutOwner(), http.MethodGet, "/api/v1/taxpayers/taxpayer-1/payout-accounts", "")
	if listRec.Code != http.StatusOK || !strings.Contains(listRec.Body.String(), created.Reference) {
		t.Fatalf("list = %d %s", listRec.Code, listRec.Body.String())
	}
	assertPayoutHTTPProblem(t, h, payoutOwner(), http.MethodPost, PayoutAccountsPath,
		`{"taxpayer_reference":"taxpayer-1","account_identifier":"PAYOUT000001","holder_name":"Ada Lovelace"}`,
		http.StatusConflict, "step_up_required")
	agent := auth.Principal{ID: "principal-agent", Roles: []auth.Role{auth.RoleApplicant}}
	assertPayoutHTTPProblem(t, h, agent, http.MethodPost, PayoutAccountsPath, body,
		http.StatusForbidden, "owner_only")
	assertPayoutHTTPProblem(t, h, payoutOwner(), http.MethodPost, PayoutAccountsPath,
		`{"taxpayer_reference":"taxpayer-1","account_identifier":"bad!","holder_name":"Ada Lovelace","step_up_proof":"123456"}`,
		http.StatusUnprocessableEntity, "account_identifier_invalid")
}

func payoutHTTP(t *testing.T, h http.Handler, actor auth.Principal, method, path, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequestWithContext(t.Context(), method, path, strings.NewReader(body))
	req = req.WithContext(auth.WithPrincipal(req.Context(), actor))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func assertPayoutHTTPProblem(t *testing.T, h http.Handler, actor auth.Principal,
	method, path, body string, wantStatus int, wantReason string) {
	t.Helper()
	rec := payoutHTTP(t, h, actor, method, path, body)
	if rec.Code != wantStatus || !strings.Contains(rec.Body.String(), wantReason) {
		t.Fatalf("problem = %d %s; want %d %s", rec.Code, rec.Body.String(), wantStatus, wantReason)
	}
}

func assertPayoutRefusal(t *testing.T, err error, validator, pointer, reason string, wantCode domain.Code) {
	t.Helper()
	if validator == "validation" {
		var validation *payoutValidationError
		if !errors.As(err, &validation) || len(validation.Issues) != 1 ||
			validation.Issues[0].Pointer != pointer || validation.Issues[0].Reason != reason {
			t.Fatalf("validation = %#v, %v; want %s %s", validation, err, pointer, reason)
		}
		return
	}
	if wantCode == domain.CodeNotFound {
		if !errors.Is(err, domain.ErrNotFound) {
			t.Fatalf("err = %v, want not found", err)
		}
		return
	}
	if got := conflictReason(err); got != wantCode {
		t.Fatalf("reason = %q, err = %v; want %q", got, err, wantCode)
	}
}
