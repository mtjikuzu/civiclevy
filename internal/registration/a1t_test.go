package registration

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/domain"
)

type a1tRecordingBalance struct {
	mu      sync.Mutex
	queries []BalanceQuery
}

func (p *a1tRecordingBalance) Balance(_ context.Context, q BalanceQuery) (TaxTypeBalance, error) {
	p.mu.Lock()
	p.queries = append(p.queries, q)
	p.mu.Unlock()
	return TaxTypeBalance{
		Registration: q.Registration, TaxType: q.TaxType, Currency: q.Currency,
		Cutoff: q.Cutoff, SourceRevision: "0",
		Debit: "0.00", Credit: "0.00", ReservedCredit: "0.00",
		AvailableCredit: "0.00", Amount: "0.00", Kind: BalanceKindNone,
	}, nil
}

func a1tNewSuccessionServer(t *testing.T, opts ...Option) (*testServer, Application, Application, TypeRegistration) {
	t.Helper()
	s := newTestServerWith(t, opts...)
	profile := validOrganisation()
	profile["annual_turnover"] = "1000000.00"
	old := e7bApproveOrganisation(t, s, profile)
	verifiedTurnoverProof(t, s, old.Reference)
	reg := activateTypes(t, s, old.Taxpayer.TIN, "2026-12-15", "vat")["vat"]
	original := s.svc.simulations[company]
	buyer := e7dApproveCompany(t, s, "00009001", "Amber Ventures Ltd", nil)
	s.svc.simulations[company] = original
	return s, old, buyer, reg
}

func a1tRecordSuccession(t *testing.T, s *testServer, old, buyer Application, reg TypeRegistration) *httptest.ResponseRecorder {
	t.Helper()
	body := mustJSON(t, map[string]any{
		"kind": "acquisition", "successor_tin": buyer.Taxpayer.TIN,
		"type_reference": reg.Reference, "transaction_date": "2026-05-01",
		"value": "7500.00", "supporting_reference": "SALE-A1T",
	})
	return s.request(t, tokenMakerCheckerA, http.MethodPost,
		"/api/v1/taxpayers/"+old.Taxpayer.TIN+"/successions", body, "")
}

func TestA1tSuccessionReadsBalanceAtItsCutoff(t *testing.T) {
	t.Parallel()
	recorder := &a1tRecordingBalance{}
	s, old, buyer, reg := a1tNewSuccessionServer(t, WithBalancePort(recorder))
	assertStatus(t, a1tRecordSuccession(t, s, old, buyer, reg), http.StatusOK)
	recorder.mu.Lock()
	queries := append([]BalanceQuery(nil), recorder.queries...)
	recorder.mu.Unlock()
	if len(queries) != 1 {
		t.Fatalf("succession read %d balances, want 1: %+v", len(queries), queries)
	}
	q := queries[0]
	if q.Registration != reg.Reference || q.TaxType != "vat" || q.Currency != s.pack.Currency ||
		q.FractionalDigits != s.pack.FractionalDigits || !q.Cutoff.Equal(fixedInstant) {
		t.Fatalf("succession balance query = %+v, want %s/vat at %v", q, reg.Reference, fixedInstant)
	}
}

func TestA1tSuccessionIgnoresPendingTaxType(t *testing.T) {
	t.Parallel()
	s, old, buyer, reg := a1tNewSuccessionServer(t)
	seedZeroBalances(t, s, reg.Reference)
	createLaterTypeBatch(t, s, tokenOwner, old.Taxpayer.TIN,
		map[string]any{"type": "income_tax", "requested_start": "2026-12-15"})
	if got := scalarString(t, s.store,
		`SELECT state FROM type_registration WHERE taxpayer = $1 AND type = 'income_tax'`, old.Taxpayer.Reference); got != TypeRegistrationStatePending {
		t.Fatalf("income_tax state = %q, want pending", got)
	}
	assertStatus(t, a1tRecordSuccession(t, s, old, buyer, reg), http.StatusOK)
	if n := scalarInt(t, s.store,
		`SELECT count(*) FROM business_succession WHERE predecessor = $1`, old.Taxpayer.Reference); n != 1 {
		t.Fatalf("succession rows = %d, want 1", n)
	}
}

func TestA1tSuccessionRefusesUnknownPredecessorBalance(t *testing.T) {
	t.Parallel()
	s, old, buyer, reg := a1tNewSuccessionServer(t)
	rec := a1tRecordSuccession(t, s, old, buyer, reg)
	assertStatus(t, rec, http.StatusConflict)
	issue, ok := findIssue(decodeProblem(t, rec).Errors, "/succession")
	if !ok || issue.Reason != string(domain.ReasonSuccessionStateRefused) {
		t.Fatalf("succession refusal = %+v", decodeProblem(t, rec).Errors)
	}
	if n := scalarInt(t, s.store,
		`SELECT count(*) FROM business_succession WHERE predecessor = $1`, old.Taxpayer.Reference); n != 0 {
		t.Fatalf("succession rows = %d, want none", n)
	}
}
