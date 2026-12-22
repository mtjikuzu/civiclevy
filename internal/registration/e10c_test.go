package registration

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/countrypack"
)

type successionFixture struct {
	*testServer
	old, buyer                    Application
	path, body, ref, registration string
}

func newSuccessionFixture(t *testing.T, kind string) *successionFixture {
	t.Helper()
	return successionFixtureWithProfile(t, kind, validOrganisation())
}

func successionFixtureWithProfile(t *testing.T, kind string, profile map[string]any) *successionFixture {
	t.Helper()
	s := newTestServer(t)
	profile["annual_turnover"] = "1000000.00"
	old := e7bApproveOrganisation(t, s, profile)
	verifiedProof(t, s, old.Reference, turnoverProof)
	reg := activateTypes(t, s, old.Taxpayer.TIN, "2026-12-15", "vat")["vat"]
	original := s.svc.simulations[company]
	buyer := e7dApproveCompany(t, s, "00009001", "Amber Ventures Ltd", nil)
	s.svc.simulations[company] = original
	body := mustJSON(t, map[string]any{"kind": kind, "successor_tin": buyer.Taxpayer.TIN, "type_reference": reg.Reference, "transaction_date": "2026-05-01", "value": "7500.00", "supporting_reference": "SALE-01"})
	return &successionFixture{testServer: s, old: old, buyer: buyer, path: "/api/v1/taxpayers/" + old.Taxpayer.TIN + "/successions", body: body, registration: reg.Reference}
}

func (f *successionFixture) record(t *testing.T) {
	t.Helper()
	rec := f.request(t, tokenMakerCheckerA, http.MethodPost, f.path, f.body, "sale-1")
	assertStatus(t, rec, http.StatusOK)
	var got struct {
		Reference string
		Kind      string
		Name      string `json:"predecessor_name"`
		TIN       string `json:"predecessor_tin"`
		Buyer     string `json:"successor_tin"`
		Date      string `json:"transaction_date"`
		Type      string `json:"type_reference"`
		Value     string
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil || got.Reference == "" || got.Name != "Example Holdings Ltd" || got.TIN != f.old.Taxpayer.TIN || got.Buyer != f.buyer.Taxpayer.TIN || got.Date != "2026-05-01" || got.Type != f.registration || got.Value != "7500.00" {
		t.Fatalf("record = %+v, %v", got, err)
	}
	f.ref = got.Reference
}

func (f *successionFixture) approve(t *testing.T, actor string, want int) {
	t.Helper()
	rec := f.request(t, actor, http.MethodPost, f.path+"/"+f.ref+"/approve", `{"revision":1}`, "")
	assertStatus(t, rec, want)
}

func TestE10cPurchaseMayFirstAlertsComplianceOnceForUnpaidDebt(t *testing.T) {
	t.Parallel()
	f := newSuccessionFixture(t, "acquisition")
	balances := NewLocalBalanceAdapter()
	balances.SeedBalance(TaxTypeBalance{TaxType: "vat", Kind: BalanceKindDebit, Unpaid: true, Amount: "50.00"})
	f.svc.balances = balances
	f.record(t)
	f.record(t)
	if n := scalarInt(t, f.store, `SELECT count(*) FROM domain_events_outbox WHERE data->>'destination'='compliance' AND data->>'case_reference'=$1 AND data->>'taxpayer_reference'=$2`, f.ref, f.old.Taxpayer.Reference); n != 1 {
		t.Fatalf("alerts = %d", n)
	}
}

func TestE10cIndependentMergerKeepsSuccessorTINAndPermanentLink(t *testing.T) {
	t.Parallel()
	f := newSuccessionFixture(t, "merger")
	f.record(t)
	f.approve(t, tokenMakerCheckerA, http.StatusForbidden)
	f.approve(t, tokenCheckerA, http.StatusOK)
	f.approve(t, tokenCheckerA, http.StatusConflict)
	rec := f.request(t, tokenOwner, http.MethodGet, taxpayerStatusPath(f.old.Taxpayer.TIN), "", "")
	assertStatus(t, rec, http.StatusOK)
	if view := decodeTaxpayerStatusView(t, rec); view.Status != TaxpayerStatusMerged || !view.ReadOnly {
		t.Fatalf("merged view: %+v", view)
	}
	if got := scalarString(t, f.store, `SELECT b.tin FROM taxpayer a JOIN business_succession s ON s.reference=a.taken_over_by JOIN taxpayer b ON b.reference=s.successor WHERE a.reference=$1 AND a.status='merged' AND b.status='active'`, f.old.Taxpayer.Reference); got != f.buyer.Taxpayer.TIN {
		t.Fatalf("successor = %q", got)
	}
	if _, err := f.store.Exec(t.Context(), `UPDATE business_succession SET successor=successor WHERE reference=$1`, f.ref); err == nil {
		t.Fatal("mutable merger")
	}
	if _, err := f.store.Exec(t.Context(), `UPDATE taxpayer SET taken_over_by=NULL,status='active' WHERE reference=$1`, f.old.Taxpayer.Reference); err == nil {
		t.Fatal("mutable predecessor")
	}
}

func (f *successionFixture) amendment(t *testing.T, actor, field string, value any, want int) string {
	t.Helper()
	profile := validOrganisation()
	profile["annual_turnover"] = "1000000.00"
	profile[field] = value
	body := mustJSON(t, map[string]any{"kind": "organisation", "purpose": PurposeProfileAmendment, "subject_party": f.old.Party, "profile": profile})
	rec := f.request(t, actor, http.MethodPost, "/api/v1/parties/drafts", body, "")
	assertStatus(t, rec, want)
	return rec.Body.String()
}

func TestE10cOfficerCannotChangeTakenOverIdentity(t *testing.T) {
	t.Parallel()
	f := newSuccessionFixture(t, "acquisition")
	f.record(t)
	f.approve(t, tokenCheckerA, http.StatusOK)
	for field, value := range map[string]string{"registered_name": "New Company Ltd", "company_number": "00001235", "legal_form": "partnership"} {
		body := f.amendment(t, tokenMakerA, field, value, http.StatusUnprocessableEntity)
		if !strings.Contains(body, f.ref) {
			t.Fatalf("missing lock reference for %s: %s", field, body)
		}
	}
	if n := scalarInt(t, f.store, `SELECT count(*) FROM history_record WHERE target=$1 AND action='identity_locked' AND reason=$2`, f.old.Party, f.ref); n != 1 {
		t.Fatalf("lock history = %d", n)
	}
}

func TestE10cOwnerEmailStillCommitsAtTierOne(t *testing.T) {
	t.Parallel()
	f := newSuccessionFixture(t, "acquisition")
	f.record(t)
	f.approve(t, tokenCheckerA, http.StatusOK)
	body := f.amendment(t, tokenOwner, "contact", map[string]any{"email": "new@example.test", "phone": "+12345678"}, http.StatusCreated)
	var draft struct{ Reference string }
	if err := json.Unmarshal([]byte(body), &draft); err != nil {
		t.Fatal(err)
	}
	rec := f.request(t, tokenOwner, http.MethodPost, submitPath(draft.Reference), mustJSON(t, map[string]any{"revision": 1, "one_time_code": DefaultOneTimeCode}), "")
	assertStatus(t, rec, http.StatusOK)
	app := decodeApp(t, rec)
	if app.State != StateCompleted || app.TierRouting == nil || app.TierRouting.Tier != countrypack.ChangeTierLow {
		t.Fatalf("unexpected state %s route %+v", app.State, app.TierRouting)
	}
	if got := effectiveEmail(t, f.testServer, f.old.Party, 2); got != "new@example.test" {
		t.Fatal(got)
	}
}

func TestE10cChecksPredecessorAndRevalidatesBuyerAtDecision(t *testing.T) {
	t.Parallel()
	f := newSuccessionFixture(t, "merger")
	for _, tc := range []struct {
		actor, body string
		want        int
	}{
		{tokenOwner, f.body, http.StatusForbidden},
		{tokenMakerA, `{}`, http.StatusUnprocessableEntity},
		{tokenMakerA, `{`, http.StatusBadRequest},
		{tokenMakerA, strings.Replace(f.body, f.buyer.Taxpayer.TIN, f.old.Taxpayer.TIN, 1), http.StatusUnprocessableEntity},
		{tokenMakerA, strings.Replace(f.body, f.registration, "unknown", 1), http.StatusConflict},
	} {
		assertStatus(t, f.request(t, tc.actor, http.MethodPost, f.path, tc.body, ""), tc.want)
	}
	f.record(t)
	assertStatus(t, f.request(t, tokenMakerA, http.MethodPost, f.path, f.body, ""), http.StatusConflict)
	path := f.path + "/" + f.ref + "/approve"
	assertStatus(t, f.request(t, tokenCheckerA, http.MethodPost, path, `{}`, ""), http.StatusUnprocessableEntity)
	assertStatus(t, f.request(t, tokenCheckerA, http.MethodPost, path, `{`, ""), http.StatusBadRequest)
	assertStatus(t, f.request(t, tokenCheckerA, http.MethodPost, f.path+"/missing/approve", `{"revision":1}`, ""), http.StatusNotFound)
	if _, err := f.store.Exec(t.Context(), `UPDATE taxpayer SET status='suspended' WHERE reference=$1`, f.buyer.Taxpayer.Reference); err != nil {
		t.Fatal(err)
	}
	f.approve(t, tokenCheckerA, http.StatusConflict)
	if scalarInt(t, f.store, `SELECT count(*) FROM taxpayer WHERE reference=$1 AND status='active' AND taken_over_by IS NULL`, f.old.Taxpayer.Reference) != 1 {
		t.Fatal("failed approval changed predecessor")
	}
}

func TestE10cRechecksDraftOpenedBeforeTakeoverAndAllowsAddress(t *testing.T) {
	t.Parallel()
	f := newSuccessionFixture(t, "acquisition")
	body := f.amendment(t, tokenOwner, "registered_name", "New Company Ltd", http.StatusCreated)
	var draft struct{ Reference string }
	if err := json.Unmarshal([]byte(body), &draft); err != nil {
		t.Fatal(err)
	}
	f.record(t)
	f.approve(t, tokenCheckerA, http.StatusOK)
	rec := submitDraft(t, f.testServer, tokenOwner, draft.Reference, 1, "")
	assertStatus(t, rec, http.StatusUnprocessableEntity)
	if !strings.Contains(rec.Body.String(), f.ref) {
		t.Fatal(rec.Body.String())
	}
	f.amendment(t, tokenOwner, "addresses", withAddress(validOrganisation(), "5 New Road")["addresses"], http.StatusCreated)
}
