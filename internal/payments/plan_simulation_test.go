package payments

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

const (
	planSimTestAccount   = "ACC-1"
	planSimTestTaxpayer  = "TP-1"
	planSimTestOwner     = "principal-owner"
	planSimTestAgent     = "principal-agent"
	planSimTestPath      = "/api/v1/taxpayer-accounts/" + planSimTestAccount + "/plan-simulations"
	planSimTestValidBody = `{"track":"standard","instalments":12,"method":"annuity","down_payment":"0.00"}`
)

type planLedgerFake struct {
	LedgerFacts
	facts          PlanFacts
	err            error
	calls          int
	account        string
	cutoff         time.Time
	instalments    map[string][]PlanInstalmentFact
	instalmentsErr error
	instalmentRefs []string
}

func (f *planLedgerFake) PlanFacts(_ context.Context, account string, cutoff time.Time) (PlanFacts, error) {
	f.calls++
	f.account, f.cutoff = account, cutoff
	return f.facts, f.err
}

func (f *planLedgerFake) PlanInstalments(_ context.Context,
	planReference string,
) ([]PlanInstalmentFact, error) {
	f.instalmentRefs = append(f.instalmentRefs, planReference)
	if f.instalmentsErr != nil {
		return nil, f.instalmentsErr
	}
	return f.instalments[planReference], nil
}

type planFilingFake struct {
	FilingFacts
	items []OutstandingReturn
	err   error
	query FilingQuery
}

func (f *planFilingFake) OutstandingReturns(_ context.Context, query FilingQuery) ([]OutstandingReturn, error) {
	f.query = query
	return f.items, f.err
}

type planRegistryFake struct {
	RegistryFacts
	scope        AccountScope
	err          error
	taxpayer     string
	actor        domain.PrincipalID
	lookupCalled bool
}

func (f *planRegistryFake) AccountScope(_ context.Context, taxpayer string,
	actor domain.PrincipalID,
) (AccountScope, error) {
	f.lookupCalled = true
	f.taxpayer, f.actor = taxpayer, actor
	return f.scope, f.err
}

type planFixture struct {
	pack     *countrypack.Pack
	c        clock.Clock
	ledger   *planLedgerFake
	filing   *planFilingFake
	registry *planRegistryFake
	svc      *PlanSimulationService
}

func newPlanFixture(t *testing.T) *planFixture {
	t.Helper()
	pack, c := planTestPack(t)
	facts := planTestFacts()
	facts.Liabilities = []PlanLiability{
		planTestLiability("LIA-1", "2026-12-01", map[string]string{"TAXLB": "1200.00"}),
	}
	ledger := &planLedgerFake{facts: facts}
	filing := &planFilingFake{}
	registry := &planRegistryFake{scope: AccountScope{Owner: planSimTestOwner}}
	svc := NewPlanSimulationService(PlanSimulationDeps{
		Pack: pack, Clock: c, Ledger: ledger, Filing: filing, Registry: registry,
	})
	return &planFixture{pack: pack, c: c, ledger: ledger, filing: filing, registry: registry, svc: svc}
}

func planOwner() auth.Principal {
	return auth.Principal{ID: planSimTestOwner, Roles: []auth.Role{auth.RoleApplicant}}
}

func planAgent() auth.Principal {
	return auth.Principal{ID: planSimTestAgent, Roles: []auth.Role{auth.RoleApplicant}}
}

func planOfficer() auth.Principal {
	return auth.Principal{ID: "payments-officer-1", Roles: []auth.Role{RolePaymentsOfficer}}
}

func planRequest() PlanSimulationRequest {
	return PlanSimulationRequest{Track: "standard", Instalments: 12, Method: PlanMethodAnnuity, DownPayment: "0.00"}
}

func planSimHTTP(t *testing.T, svc *PlanSimulationService, actor *auth.Principal,
	method, path, body string,
) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequestWithContext(t.Context(), method, path, strings.NewReader(body))
	if actor != nil {
		req = req.WithContext(auth.WithPrincipal(req.Context(), *actor))
	}
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	NewPlanSimulationHandler(svc).ServeHTTP(rec, req)
	return rec
}

type planProblemBody struct {
	Status int    `json:"status"`
	Detail string `json:"detail"`
	Errors []struct {
		Pointer string `json:"pointer"`
		Reason  string `json:"reason"`
		Detail  string `json:"detail"`
	} `json:"errors"`
}

func planDecodeProblem(t *testing.T, rec *httptest.ResponseRecorder) planProblemBody {
	t.Helper()
	var body planProblemBody
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode problem %q: %v", rec.Body.String(), err)
	}
	return body
}

func assertPlanConflictProblem(t *testing.T, rec *httptest.ResponseRecorder, reason, named string) {
	t.Helper()
	body := planDecodeProblem(t, rec)
	if rec.Code != http.StatusConflict || body.Status != http.StatusConflict ||
		len(body.Errors) != 1 || body.Errors[0].Reason != reason ||
		!strings.HasPrefix(body.Errors[0].Pointer, "/") || body.Errors[0].Detail == "" {
		t.Fatalf("conflict = %d %s; want 409 %s", rec.Code, rec.Body.String(), reason)
	}
	if named != "" && !strings.Contains(body.Errors[0].Detail, named) {
		t.Fatalf("conflict detail %q does not name %q", body.Errors[0].Detail, named)
	}
}

func assertPlanValidationProblem(t *testing.T, rec *httptest.ResponseRecorder, pointer, reason string) {
	t.Helper()
	body := planDecodeProblem(t, rec)
	found := false
	for _, issue := range body.Errors {
		if issue.Pointer == pointer && issue.Reason == reason && issue.Detail != "" {
			found = true
		}
	}
	if rec.Code != http.StatusUnprocessableEntity || body.Status != http.StatusUnprocessableEntity || !found {
		t.Fatalf("validation = %d %s; want 422 %s at %s", rec.Code, rec.Body.String(), reason, pointer)
	}
}

func TestPlanSimulationBelowFloorConflict(t *testing.T) {
	t.Parallel()
	f := newPlanFixture(t)
	f.ledger.facts.Liabilities[0].OpenByComponent["TAXLB"] = "800.00"
	owner := planOwner()
	rec := planSimHTTP(t, f.svc, &owner, http.MethodPost, planSimTestPath, planSimTestValidBody)
	assertPlanConflictProblem(t, rec, string(domain.ReasonArrearsBelowPlanFloor), "")
	if f.ledger.calls != 1 || f.ledger.account != planSimTestAccount || !f.ledger.cutoff.Equal(f.c.Now()) {
		t.Fatalf("ledger call = %d account %q cutoff %s", f.ledger.calls, f.ledger.account, f.ledger.cutoff)
	}
}

func TestPlanSimulationOutstandingReturnNamesObligation(t *testing.T) {
	t.Parallel()
	f := newPlanFixture(t)
	f.filing.items = []OutstandingReturn{{
		Obligation: "ob-vat-2026-11", PeriodStart: "2026-11-01", PeriodEnd: "2026-11-30", DueDate: "2026-12-20",
	}}
	owner := planOwner()
	rec := planSimHTTP(t, f.svc, &owner, http.MethodPost, planSimTestPath, planSimTestValidBody)
	assertPlanConflictProblem(t, rec, string(domain.ReasonReturnsOutstanding), "ob-vat-2026-11")
	if f.filing.query.Taxpayer != planSimTestTaxpayer || f.filing.query.TaxType != "vat" ||
		f.filing.query.Through != planTestDay {
		t.Fatalf("filing query = %+v", f.filing.query)
	}
}

func TestPlanSimulationRepeatedScheduleMatches(t *testing.T) {
	t.Parallel()
	f := newPlanFixture(t)
	owner := planOwner()
	first := planSimHTTP(t, f.svc, &owner, http.MethodPost, planSimTestPath, planSimTestValidBody)
	second := planSimHTTP(t, f.svc, &owner, http.MethodPost, planSimTestPath, planSimTestValidBody)
	if first.Code != http.StatusOK || second.Code != http.StatusOK {
		t.Fatalf("simulations = %d %s and %d %s", first.Code, first.Body, second.Code, second.Body)
	}
	var gotOne, gotTwo PlanSimulation
	if err := json.Unmarshal(first.Body.Bytes(), &gotOne); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(second.Body.Bytes(), &gotTwo); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(gotOne.Schedule, gotTwo.Schedule) || len(gotOne.Schedule) != 12 {
		t.Fatalf("schedules differ: %+v vs %+v", gotOne.Schedule, gotTwo.Schedule)
	}
	if !gotOne.Eligible || gotOne.Arrears != "1200.00" || gotOne.DownPayment != "0.00" ||
		gotOne.NotYetDue != "0.00" || len(gotOne.CoveredLiabilities) != 1 ||
		gotOne.CoveredLiabilities[0].LiabilityReference != "LIA-1" {
		t.Fatalf("simulation = %+v", gotOne)
	}
}

func TestPlanSimulationEligibilityConflicts(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name   string
		mutate func(*planFixture)
		reason domain.Code
	}{
		{"above ceiling", func(f *planFixture) {
			f.ledger.facts.Liabilities[0].OpenByComponent["TAXLB"] = "60000.00"
		}, domain.ReasonArrearsAbovePlanCeiling},
		{"active plan", func(f *planFixture) {
			f.ledger.facts.ActivePlan = "PLAN-1"
			f.ledger.facts.Liabilities = nil
		}, domain.ReasonPlanAlreadyActive},
		{"prior default", func(f *planFixture) {
			f.ledger.facts.PriorDefaults = 1
		}, domain.ReasonPriorDefault},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newPlanFixture(t)
			tc.mutate(f)
			owner := planOwner()
			rec := planSimHTTP(t, f.svc, &owner, http.MethodPost, planSimTestPath, planSimTestValidBody)
			assertPlanConflictProblem(t, rec, string(tc.reason), "")
		})
	}
}

func TestPlanSimulationNotYetDueListedApartAndNotCovered(t *testing.T) {
	t.Parallel()
	f := newPlanFixture(t)
	f.ledger.facts.NotYetDue = "75.00"
	f.ledger.facts.Liabilities = append(f.ledger.facts.Liabilities,
		planTestLiability("LIA-2", "2026-12-20", map[string]string{"TAXLB": "300.00"}))
	owner := planOwner()
	rec := planSimHTTP(t, f.svc, &owner, http.MethodPost, planSimTestPath, planSimTestValidBody)
	if rec.Code != http.StatusOK {
		t.Fatalf("simulation = %d %s", rec.Code, rec.Body)
	}
	var got PlanSimulation
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if got.Arrears != "1200.00" || got.NotYetDue != "75.00" ||
		len(got.CoveredLiabilities) != 1 || got.CoveredLiabilities[0].LiabilityReference != "LIA-1" {
		t.Fatalf("simulation = %+v", got)
	}
}

func TestPlanSimulationUsesPackCurrencyWhenFactsOmitIt(t *testing.T) {
	t.Parallel()
	f := newPlanFixture(t)
	f.ledger.facts.Currency = ""
	f.ledger.facts.NotYetDue = ""
	owner := planOwner()
	rec := planSimHTTP(t, f.svc, &owner, http.MethodPost, planSimTestPath, planSimTestValidBody)
	if rec.Code != http.StatusOK {
		t.Fatalf("simulation = %d %s", rec.Code, rec.Body)
	}
	var got PlanSimulation
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if got.Currency != f.pack.Currency || got.NotYetDue != "0.00" {
		t.Fatalf("simulation currency = %q not yet due %q", got.Currency, got.NotYetDue)
	}
}

func TestPlanSimulationValidationProblems(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name    string
		mutate  func(*planFixture)
		body    string
		pointer string
		reason  string
	}{
		{"term too long", nil, `{"track":"standard","instalments":13,"method":"annuity","down_payment":"0.00"}`,
			planSimInstalmentsPointer, planSimReasonTermTooLong},
		{"method not allowed", nil, `{"track":"standard","instalments":12,"method":"balloon","down_payment":"0.00"}`,
			planSimMethodPointer, planSimReasonMethodNotAllowed},
		{"track not allowed", nil, `{"track":"express","instalments":12,"method":"annuity","down_payment":"0.00"}`,
			planSimTrackPointer, planSimReasonTrackNotAllowed},
		{"down payment too small", func(f *planFixture) {
			share, err := domain.ParseDecimal("0.25", 9)
			if err != nil {
				t.Fatal(err)
			}
			f.pack.Payments.Plans.DownPaymentShare = share
		}, `{"track":"standard","instalments":12,"method":"annuity","down_payment":"100.00"}`,
			planSimDownPaymentPointer, planSimReasonDownPaymentSmall},
		{"down payment malformed", nil, `{"track":"standard","instalments":12,"method":"annuity","down_payment":"abc"}`,
			planSimDownPaymentPointer, planSimReasonInvalidMoney},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newPlanFixture(t)
			if tc.mutate != nil {
				tc.mutate(f)
			}
			owner := planOwner()
			rec := planSimHTTP(t, f.svc, &owner, http.MethodPost, planSimTestPath, tc.body)
			assertPlanValidationProblem(t, rec, tc.pointer, tc.reason)
		})
	}
}

func TestPlanSimulationStandardThirtyMonthsRefusedAndHardshipAllowed(t *testing.T) {
	t.Parallel()
	f := newPlanFixture(t)
	owner := planOwner()
	standard := planSimHTTP(t, f.svc, &owner, http.MethodPost, planSimTestPath,
		`{"track":"standard","instalments":30,"method":"annuity","down_payment":"0.00"}`)
	assertPlanValidationProblem(t, standard, planSimInstalmentsPointer, planSimReasonTermTooLong)
	hardship := planSimHTTP(t, f.svc, &owner, http.MethodPost, planSimTestPath,
		`{"track":"hardship","instalments":30,"method":"annuity","down_payment":"0.00"}`)
	if hardship.Code != http.StatusOK {
		t.Fatalf("hardship simulation = %d %s", hardship.Code, hardship.Body)
	}
	var got PlanSimulation
	if err := json.Unmarshal(hardship.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if got.Track != countrypack.PlanTrackHardship || got.Instalments != 30 || len(got.Schedule) != 30 {
		t.Fatalf("hardship simulation = %+v", got)
	}
}

func TestPlanSimulationAuthorizesOwnerMandateAndStaff(t *testing.T) {
	t.Parallel()
	t.Run("mandated agent", func(t *testing.T) {
		t.Parallel()
		f := newPlanFixture(t)
		f.registry.scope = AccountScope{Owner: "someone-else", Mandates: []AccountMandate{{
			State: "accepted", ValidFrom: "2026-01-01", ValidUntil: "2027-01-01", TaxTypes: []string{"vat"},
		}}}
		agent := planAgent()
		rec := planSimHTTP(t, f.svc, &agent, http.MethodPost, planSimTestPath, planSimTestValidBody)
		if rec.Code != http.StatusOK {
			t.Fatalf("mandated agent = %d %s", rec.Code, rec.Body)
		}
		if !f.registry.lookupCalled || f.registry.taxpayer != planSimTestTaxpayer ||
			f.registry.actor != planSimTestAgent {
			t.Fatalf("scope lookup = %+v", f.registry)
		}
	})
	t.Run("payments officer skips registry lookup", func(t *testing.T) {
		t.Parallel()
		f := newPlanFixture(t)
		f.registry.err = errors.New("registry unavailable")
		officer := planOfficer()
		rec := planSimHTTP(t, f.svc, &officer, http.MethodPost, planSimTestPath, planSimTestValidBody)
		if rec.Code != http.StatusOK || f.registry.lookupCalled {
			t.Fatalf("officer = %d %s, lookup %t", rec.Code, rec.Body, f.registry.lookupCalled)
		}
	})
}

func TestPlanSimulationRefusesUnauthorizedAccounts(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name   string
		scope  AccountScope
		actor  auth.Principal
		status int
	}{
		{"other applicant", AccountScope{Owner: "someone-else"}, planOwner(), http.StatusNotFound},
		{"missing owner", AccountScope{}, planOwner(), http.StatusNotFound},
		{"blank actor", AccountScope{Owner: planSimTestOwner}, auth.Principal{}, http.StatusForbidden},
		{"mandate other tax type", AccountScope{Owner: "someone-else", Mandates: []AccountMandate{{
			State: "accepted", ValidFrom: "2026-01-01", TaxTypes: []string{"paye"},
		}}}, planAgent(), http.StatusNotFound},
		{"mandate not accepted", AccountScope{Owner: "someone-else", Mandates: []AccountMandate{{
			State: "withdrawn", ValidFrom: "2026-01-01",
		}}}, planAgent(), http.StatusNotFound},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newPlanFixture(t)
			f.registry.scope = tc.scope
			actor := tc.actor
			rec := planSimHTTP(t, f.svc, &actor, http.MethodPost, planSimTestPath, planSimTestValidBody)
			if rec.Code != tc.status {
				t.Fatalf("answer = %d %s; want %d", rec.Code, rec.Body, tc.status)
			}
		})
	}
}

func TestPlanSimulationPropagatesDependencyErrors(t *testing.T) {
	t.Parallel()
	owner := planOwner()
	t.Run("registry error", func(t *testing.T) {
		t.Parallel()
		f := newPlanFixture(t)
		f.registry.scope = AccountScope{}
		scopeErr := errors.New("scope down")
		f.registry.err = scopeErr
		_, err := f.svc.Simulate(t.Context(), owner, planSimTestAccount, planRequest())
		if !errors.Is(err, scopeErr) {
			t.Fatalf("scope error = %v", err)
		}
	})
	t.Run("ledger not found", func(t *testing.T) {
		t.Parallel()
		f := newPlanFixture(t)
		f.ledger.err = domain.ErrNotFound
		rec := planSimHTTP(t, f.svc, &owner, http.MethodPost, planSimTestPath, planSimTestValidBody)
		if rec.Code != http.StatusNotFound {
			t.Fatalf("missing account = %d %s", rec.Code, rec.Body)
		}
	})
	t.Run("filing error", func(t *testing.T) {
		t.Parallel()
		f := newPlanFixture(t)
		f.filing.err = errors.New("filing down")
		if _, err := f.svc.Simulate(t.Context(), owner, planSimTestAccount, planRequest()); err == nil {
			t.Fatal("filing error swallowed")
		}
	})
	t.Run("missing interest rate", func(t *testing.T) {
		t.Parallel()
		f := newPlanFixture(t)
		f.pack.Payments.Plans.InterestRates = nil
		if _, err := f.svc.Simulate(t.Context(), owner, planSimTestAccount, planRequest()); !errors.Is(err, countrypack.ErrMissingPolicy) {
			t.Fatalf("missing rate = %v", err)
		}
	})
	t.Run("service unavailable", func(t *testing.T) {
		t.Parallel()
		f := newPlanFixture(t)
		empty := NewPlanSimulationService(PlanSimulationDeps{})
		if _, err := empty.Simulate(t.Context(), owner, planSimTestAccount, planRequest()); !errors.Is(err, domain.ErrUnavailable) {
			t.Fatalf("empty service = %v", err)
		}
		f.registry.scope = AccountScope{Owner: planSimTestOwner}
		if _, err := f.svc.Simulate(t.Context(), owner, " ", planRequest()); !errors.Is(err, domain.ErrNotFound) {
			t.Fatalf("blank account = %v", err)
		}
	})
}

func TestPlanSimulationHandlerRefusesBadRequests(t *testing.T) {
	t.Parallel()
	f := newPlanFixture(t)
	owner := planOwner()
	if rec := planSimHTTP(t, f.svc, &owner, http.MethodGet, planSimTestPath, ""); rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("GET = %d %s", rec.Code, rec.Body)
	}
	if rec := planSimHTTP(t, f.svc, nil, http.MethodPost, planSimTestPath, planSimTestValidBody); rec.Code != http.StatusUnauthorized {
		t.Fatalf("anonymous = %d %s", rec.Code, rec.Body)
	}
	if rec := planSimHTTP(t, f.svc, &owner, http.MethodPost, planSimTestPath, `{"`); rec.Code != http.StatusBadRequest {
		t.Fatalf("malformed JSON = %d %s", rec.Code, rec.Body)
	}
	rec := planSimHTTP(t, f.svc, &owner, http.MethodPost,
		"/api/v1/taxpayer-accounts/ACC-1/plan-simulations/extra", planSimTestValidBody)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("unknown path = %d %s", rec.Code, rec.Body)
	}
}
