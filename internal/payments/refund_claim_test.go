package payments

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/idempotency"
)

const (
	refundTestPath    = "/api/v1/taxpayer-accounts/ledger-account/refund-claims"
	refundTestAccount = "ledger-account"
	refundTestAgent   = "refund-agent"
)

type stubFilingFacts struct {
	outstanding    []OutstandingReturn
	outstandingErr error
	returnFacts    FilingReturnFacts
	returnErr      error
	returnQuery    FilingReturnQuery
}

func (f *stubFilingFacts) OutstandingReturns(context.Context, FilingQuery) ([]OutstandingReturn, error) {
	return f.outstanding, f.outstandingErr
}

func (f *stubFilingFacts) ReturnFacts(_ context.Context, query FilingReturnQuery) (FilingReturnFacts, error) {
	f.returnQuery = query
	if f.returnErr != nil {
		return FilingReturnFacts{}, f.returnErr
	}
	return f.returnFacts, nil
}

type refundTestLedger struct {
	LedgerFacts
	balance               RefundableBalance
	credit                ReservableCredit
	refundLedger          RefundLedger
	balanceErr, creditErr error
	refundLedgerErr       error
	refundLedgerCalls     []string
	omitCutoff            bool
}

func (l *refundTestLedger) RefundableBalance(_ context.Context, _ string, at time.Time) (RefundableBalance, error) {
	b := l.balance
	if !l.omitCutoff {
		b.Cutoff = at
	}
	return b, l.balanceErr
}

func (l *refundTestLedger) ReservableCredit(context.Context, string) (ReservableCredit, error) {
	return l.credit, l.creditErr
}

func (l *refundTestLedger) RefundLedger(_ context.Context, reference string) (RefundLedger, error) {
	l.refundLedgerCalls = append(l.refundLedgerCalls, reference)
	if l.refundLedgerErr != nil {
		return RefundLedger{}, l.refundLedgerErr
	}
	if l.refundLedger.RefundReference != "" && l.refundLedger.RefundReference != reference {
		return RefundLedger{}, domain.ErrNotFound
	}
	out := l.refundLedger
	if out.RefundReference == "" {
		out.RefundReference = reference
	}
	return out, nil
}

func refundLedger(currency string) *refundTestLedger {
	return &refundTestLedger{
		balance: RefundableBalance{Taxpayer: payoutTestTaxpayer, Currency: currency, CollectableDebt: "40.00", RefundableNetCredit: "110.00",
			Accounts: []RefundableAccount{{AccountReference: refundTestAccount, TaxType: "vat"}, {AccountReference: "other", TaxType: "vat"}}},
		credit: ReservableCredit{AccountReference: refundTestAccount, Currency: currency, Reservable: "150.00", Free: "150.00", Held: "0.00"},
	}
}

func refundTestMandate() AccountMandate {
	return AccountMandate{RepresentativePrincipal: refundTestAgent, Client: payoutTestTaxpayer, State: "accepted",
		Actions: []string{"request_refund"}, TaxTypes: []string{"vat"}, ValidFrom: "2026-12-15", ValidUntil: "2026-12-16"}
}

func TestRefundScopeChecksClientAgentActionTypeAndDates(t *testing.T) {
	t.Parallel()
	claim := RefundClaim{TaxpayerReference: payoutTestTaxpayer, TaxType: "vat"}
	for _, tc := range []struct {
		name   string
		change func(*AccountMandate)
		want   error
	}{
		{"all types", func(m *AccountMandate) { m.TaxTypes = nil }, nil},
		{"wrong agent", func(m *AccountMandate) { m.RepresentativePrincipal = "another" }, domain.ErrNotFound},
		{"wrong client", func(m *AccountMandate) { m.Client = "another" }, domain.ErrNotFound},
		{"wrong type", func(m *AccountMandate) { m.TaxTypes = []string{"paye"} }, domain.ErrForbidden},
		{"not accepted", func(m *AccountMandate) { m.State = "offered" }, domain.ErrForbidden},
		{"early", func(m *AccountMandate) { m.ValidFrom = "2026-12-16" }, domain.ErrForbidden},
		{"expired", func(m *AccountMandate) { m.ValidUntil = "2026-12-15" }, domain.ErrForbidden},
		{"ended", func(m *AccountMandate) { m.EndedAt = new(time.Time) }, domain.ErrForbidden},
		{"wrong action", func(m *AccountMandate) { m.Actions = []string{"read_account"} }, domain.ErrForbidden},
	} {
		m := refundTestMandate()
		tc.change(&m)
		err := claim.checkScope(AccountScope{Mandates: []AccountMandate{m}}, refundTestAgent, "2026-12-15")
		if !errors.Is(err, tc.want) {
			t.Errorf("%s: %v, want %v", tc.name, err, tc.want)
		}
	}
}

func refundTestBody(ref string) string {
	return fmt.Sprintf(`{"amount":"10.00","payout_account_reference":%q}`, ref)
}

func TestRefundClaimRequiresVerifiedDestinationAndCurrentMandate(t *testing.T) {
	t.Parallel()
	registry := payoutRegistry()
	svc := payoutTestService(t, registry, payoutTestStepUp{valid: payoutTestCode})
	account := createPayoutTestAccount(t, svc)
	ledger := refundLedger(svc.pack.Currency)
	h := NewRefundClaimHandler(svc.store, svc.pack, svc.clock, registry, ledger)
	body := refundTestBody(account.Reference)
	post := func(actor auth.Principal, input string, status int, reason string) {
		t.Helper()
		assertPayoutHTTPProblem(t, h, actor, payoutHTTPProblemCase{method: http.MethodPost, path: refundTestPath, body: input, status: status, reason: reason})
	}
	for _, input := range []string{body, refundTestBody("missing"), `{"amount":"10.00"}`} {
		post(payoutOwner(), input, 409, "payout_account_unverified")
	}
	post(payoutOfficer(payoutMakerID), body, 403, "role_missing")
	registry.scopeErr = domain.ErrUnavailable
	post(payoutOwner(), body, 503, "")
	registry.scopeErr = nil
	post(auth.Principal{}, body, 401, "")
	post(payoutOwner(), "{", 400, "")
	verifyRefundDestination(t, svc, account.Reference)
	agent := auth.Principal{ID: refundTestAgent, Roles: []auth.Role{auth.RoleApplicant}}
	post(agent, body, 404, "")
	registry.mandates = []AccountMandate{refundTestMandate()}
	registry.mandates[0].Actions = nil
	post(agent, body, 403, "mandate_action_missing")
	registry.mandates[0] = refundTestMandate()
	ledger.balance.Accounts[0].TaxType = "paye"
	post(payoutOwner(), body, 422, "tax_type_not_refundable")
	ledger.balance.Accounts[0].TaxType = "vat"
	ledger.balanceErr = errors.New("unavailable balance")
	post(payoutOwner(), body, 503, "")
	ledger.balanceErr = nil
	ledger.creditErr = errors.New("unavailable lots")
	post(payoutOwner(), body, 503, "")
	ledger.creditErr = nil
	assertRefundReplay(t, h, agent, registry, body, ledger)
	post(payoutOwner(), body, 409, "claim_already_open")
	ledger.credit.AccountReference = "other"
	other := strings.Replace(refundTestPath, refundTestAccount, ledger.credit.AccountReference, 1)
	officer := auth.Principal{ID: "reviewer", Roles: []auth.Role{RoleRefundOfficer}}
	assertPayoutHTTPProblem(t, h, officer, payoutHTTPProblemCase{method: http.MethodPost, path: other, body: body, status: 409, reason: "claim_already_open"})
	assertRefundAudit(t, svc.store)
}

func assertRefundReplay(t *testing.T, h http.Handler, agent auth.Principal, registry *payoutTestRegistry, body string, ledger *refundTestLedger) {
	t.Helper()
	post := func() *httptest.ResponseRecorder {
		req := httptest.NewRequestWithContext(auth.WithPrincipal(t.Context(), agent), http.MethodPost, refundTestPath, strings.NewReader(body))
		req.Header.Set(idempotency.HeaderKey, "refund-key")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}
	rec := post()
	var c RefundClaim
	if err := json.Unmarshal(rec.Body.Bytes(), &c); err != nil || rec.Code != 201 || c.Reference == "" || c.State != refundSubmitted || c.Amount != "10.00" {
		t.Fatalf("open = %d %s", rec.Code, rec.Body)
	}
	path := rec.Header().Get("Location")
	if path != "/api/v1/refund-claims/"+c.Reference {
		t.Fatalf("location = %s", path)
	}
	if replay := post(); replay.Code != 201 || replay.Body.String() != rec.Body.String() {
		t.Fatalf("replay = %d %s", replay.Code, replay.Body)
	}
	registry.mandates[0].Actions = nil
	if denied := post(); denied.Code != 403 || !strings.Contains(denied.Body.String(), "mandate_action_missing") {
		t.Fatalf("expired scope = %d %s", denied.Code, denied.Body)
	}
	assertPayoutHTTPProblem(t, h, agent, payoutHTTPProblemCase{method: http.MethodGet, path: path, status: 403, reason: "mandate_action_missing"})
	officer := auth.Principal{ID: "reviewer", Roles: []auth.Role{RoleRefundOfficer}}
	assertRefundReadFailures(t, h, path, officer, ledger)
	ledger.credit.Free, ledger.credit.Reservable = "125.00", "125.00"
	read := payoutHTTP(t, h, officer, http.MethodGet, path, "")
	if read.Code != 200 || read.Header().Get("Cache-Control") != "no-store" || !strings.Contains(read.Body.String(), "125.00") {
		t.Fatalf("read = %d %s", read.Code, read.Body)
	}
	assertPayoutHTTPProblem(t, h, officer, payoutHTTPProblemCase{method: http.MethodGet, path: path + "-missing", status: 404})
	assertPayoutHTTPProblem(t, h, officer, payoutHTTPProblemCase{method: http.MethodGet, path: refundTestPath, status: 405})
}

func assertRefundReadFailures(t *testing.T, h http.Handler, path string, officer auth.Principal, ledger *refundTestLedger) {
	t.Helper()
	check := func() {
		t.Helper()
		assertPayoutHTTPProblem(t, h, officer, payoutHTTPProblemCase{method: http.MethodGet, path: path, status: 503})
	}
	ledger.balanceErr = domain.ErrUnavailable
	check()
	ledger.balanceErr = nil
	ledger.creditErr = domain.ErrUnavailable
	check()
	ledger.creditErr = nil
	ledger.credit.Held = ""
	check()
	ledger.credit.Held = "0.00"
}

func assertRefundAudit(t *testing.T, st *Store) {
	t.Helper()
	var opened, read, denied int
	err := st.QueryRow(t.Context(), `SELECT
		(SELECT count(*) FROM core.history_record WHERE target_kind='refund_claim' AND action='refund_claim_opened'),
		count(*) FILTER (WHERE reason='refund_claim_read'),
		count(*) FILTER (WHERE action='refusal' AND reason='mandate_action_missing')
		FROM core.audit_record WHERE target_kind='refund_claim'`).Scan(&opened, &read, &denied)
	if err != nil || opened != 1 || read != 1 || denied != 3 {
		t.Fatalf("opened=%d read=%d denied=%d err=%v", opened, read, denied, err)
	}
}

func TestRefundRouteUnavailableWithoutWiring(t *testing.T) {
	t.Parallel()
	h := NewRefundClaimHandler(nil, nil, nil, nil, nil)
	assertPayoutHTTPProblem(t, h, payoutOwner(), payoutHTTPProblemCase{method: http.MethodPost, path: refundTestPath, status: 503})
}

func verifyRefundDestination(t *testing.T, svc *PayoutAccountService, ref string) {
	t.Helper()
	for _, step := range []struct{ id, decision string }{{payoutMakerID, ""}, {payoutCheckerID, "verified"}} {
		if _, err := svc.Verify(t.Context(), payoutOfficer(step.id), "verify", ref, payoutVerificationRequest(step.decision)); err != nil {
			t.Fatal(err)
		}
	}
}
