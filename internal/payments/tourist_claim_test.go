package payments

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/idempotency"
	"github.com/mtjikuzu/civiclevy/internal/store"
	"github.com/mtjikuzu/civiclevy/internal/store/storetest"
	"github.com/mtjikuzu/civiclevy/internal/testpack"
)

const (
	claimIssuer   = "claim-issuer"
	claimDocument = "TRAVEL-1234"
	claimSeller   = "VAT-SHOP"
	claimBody     = `{"traveller_document":"TRAVEL-1234","planned_departure":"2026-12-20","payout_mode":"card",
	"invoices":[{"seller_registration":"VAT-SHOP","invoice_number":"B","invoice_day":"2026-12-10","spend":"100","vat":"8.21"},
	{"seller_registration":"VAT-SHOP","invoice_number":"A","invoice_day":"2026-12-11","spend":"200.10","vat":"0"}]}`
)

type claimRegistry struct{ RegistryFacts }

func (claimRegistry) SellerVATStatus(_ context.Context, seller string) (VATStatus, error) {
	switch seller {
	case claimSeller:
		return VATStatusActive, nil
	case "OFFLINE":
		return "", domain.ErrUnavailable
	default:
		return VATStatusInactive, nil
	}
}

func claimOperator(id domain.PrincipalID) auth.Principal {
	return auth.Principal{ID: id, Roles: []auth.Role{RoleRefundOperator}}
}

func TestTouristClaimRefusals(t *testing.T) {
	t.Parallel()
	st, pack, c := payoutTestRuntime(t)
	h := NewTouristClaimHandler(st, pack, c, claimRegistry{})
	for _, tc := range []struct{ old, replacement, pointer, reason string }{
		{claimSeller, "VAT-MISSING", "/invoices/0/seller_registration", "seller_not_registered"},
		{"100", "99.99", "/invoices/0/spend", "spend_below_minimum"},
		{claimDocument, " ", "/traveller_document", "passport_required"},
		{"card", "unknown", "/payout_mode", "payout_mode_unknown"},
		{"200.10", "1", "/invoices/1/spend", "spend_below_minimum"},
	} {
		body := strings.Replace(claimBody, tc.old, tc.replacement, 1)
		rec := payoutHTTP(t, h, claimOperator(claimIssuer), http.MethodPost, TouristClaimsPath, body)
		var problem api.Problem
		if err := json.Unmarshal(rec.Body.Bytes(), &problem); err != nil || rec.Code != 422 || len(problem.Errors) != 1 ||
			problem.Errors[0].Pointer != tc.pointer || problem.Errors[0].Reason != tc.reason {
			t.Errorf("%s = %d %s", tc.pointer, rec.Code, rec.Body)
		}
	}
	assertPayoutHTTPProblem(t, h, claimOperator(claimIssuer), payoutHTTPProblemCase{method: http.MethodPost, path: TouristClaimsPath, body: strings.ReplaceAll(claimBody, claimSeller, "OFFLINE"), status: 503})
	assertPayoutHTTPProblem(t, h, claimOperator(claimIssuer), payoutHTTPProblemCase{method: http.MethodPost, path: TouristClaimsPath, body: "{", status: 400})
	assertPayoutHTTPProblem(t, h, payoutOwner(), payoutHTTPProblemCase{method: http.MethodPost, path: TouristClaimsPath, body: claimBody, status: 403, reason: "role_missing"})
	assertPayoutHTTPProblem(t, h, payoutOwner(), payoutHTTPProblemCase{method: http.MethodGet, path: TouristClaimsPath + "/missing", status: 403})
	assertPayoutHTTPProblem(t, h, claimOperator(claimIssuer), payoutHTTPProblemCase{method: http.MethodGet, path: TouristClaimsPath + "/missing", status: 404})
}

func TestTouristClaimIssueAndProtectedRead(t *testing.T) {
	t.Parallel()
	url := storetest.MigratedURL(t)
	st, err := OpenStore(t.Context(), url)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(st.Close)
	if err := st.ApplyRuntimeGrants(t.Context()); err != nil {
		t.Fatal(err)
	}
	c := clock.NewFixedClock(time.Date(2026, 12, 15, 10, 0, 0, 0, time.UTC))
	pack, err := testpack.Default(c)
	if err != nil {
		t.Fatal(err)
	}
	h := NewTouristClaimHandler(st, pack, c, claimRegistry{})
	claim := issueClaimOnce(t, h)
	assertClaimStorage(t, st, claim)
	assertClaimRead(t, h, claim)
	assertInvoiceAlreadyClaimedByAnotherOperator(t, h, st)
	assertInvoiceImmutable(t, url)
}

func issueClaimOnce(t *testing.T, h http.Handler) TouristClaim {
	t.Helper()
	post := func() *httptest.ResponseRecorder {
		req := httptest.NewRequestWithContext(auth.WithPrincipal(t.Context(), claimOperator("issuer")), http.MethodPost, TouristClaimsPath, strings.NewReader(claimBody))
		req.Header.Set(idempotency.HeaderKey, "claim-key")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}
	rec := post()
	var claim TouristClaim
	if err := json.Unmarshal(rec.Body.Bytes(), &claim); err != nil || rec.Code != 201 || claim.State != "issued" ||
		claim.VerificationCode == "" || claim.Reference == "" || rec.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("issue = %d %s", rec.Code, rec.Body)
	}
	replay := post()
	if replay.Code != 201 || !strings.Contains(replay.Body.String(), claim.Reference) || strings.Contains(replay.Body.String(), "verification_code") {
		t.Fatalf("replay = %d %s", replay.Code, replay.Body)
	}
	return claim
}

func assertClaimStorage(t *testing.T, st *Store, claim TouristClaim) {
	t.Helper()
	var index, hash, event, body string
	var cipher []byte
	err := st.QueryRow(t.Context(), `SELECT traveller_document_cipher, traveller_document_index, verification_code_hash,
		(SELECT envelope::text FROM payments.outbox WHERE subject = c.reference),
		(SELECT convert_from(body,'UTF8') FROM core.idempotency_record WHERE key = 'claim-key')
		FROM payments.tourist_claim c WHERE reference = $1`, claim.Reference).Scan(&cipher, &index, &hash, &event, &body)
	if err != nil {
		t.Fatal(err)
	}
	key := store.ProfileKey(st)
	if index != key.BlindIndex(touristDocumentIndex, claimDocument) || hash != key.BlindIndex(touristCodeIndex, claim.VerificationCode) ||
		strings.Contains(string(cipher)+event+body, claimDocument) || strings.Contains(event+body, claim.VerificationCode) {
		t.Fatal("claim secrets not protected")
	}
	var envelope Event
	var data TouristClaimIssued
	if json.Unmarshal([]byte(event), &envelope) != nil || json.Unmarshal(envelope.Data, &data) != nil ||
		envelope.Type != TouristClaimIssuedType || data.ClaimReference != claim.Reference || data.SchemaVersion != 1 || data.InvoiceCount != 2 {
		t.Fatalf("event = %s", event)
	}
}

func assertClaimRead(t *testing.T, h http.Handler, claim TouristClaim) {
	t.Helper()
	officer := auth.Principal{ID: "reviewer", Roles: []auth.Role{RoleRefundOfficer}}
	rec := payoutHTTP(t, h, officer, http.MethodGet, TouristClaimsPath+"/"+claim.Reference, "")
	var view TouristClaim
	if err := json.Unmarshal(rec.Body.Bytes(), &view); err != nil || rec.Code != 200 || rec.Header().Get("Cache-Control") != "no-store" ||
		view.TravellerDocument != claimDocument || strings.Contains(rec.Body.String(), "verification_code") || !slices.Equal(view.Invoices, claim.Invoices) ||
		len(view.Invoices) != 2 || view.Invoices[0].Spend != "100.00" || view.Invoices[1].VAT != "0.00" {
		t.Fatalf("read = %d %s", rec.Code, rec.Body)
	}
}

func assertInvoiceAlreadyClaimedByAnotherOperator(t *testing.T, h http.Handler, st *Store) {
	t.Helper()
	body := strings.Replace(claimBody, `"B"`, `"001"`, 1)
	assertPayoutHTTPProblem(t, h, claimOperator("other"), payoutHTTPProblemCase{method: http.MethodPost, path: TouristClaimsPath,
		body: body, status: 409, reason: "invoice_already_claimed"})
	var claims, lines, events, reads int
	err := st.QueryRow(t.Context(), `SELECT (SELECT count(*) FROM payments.tourist_claim),
		(SELECT count(*) FROM payments.tourist_invoice),(SELECT count(*) FROM payments.outbox),
		(SELECT count(*) FROM core.audit_record WHERE actor='reviewer' AND action='protected_read' AND reason='traveller_document_read')`).Scan(&claims, &lines, &events, &reads)
	if err != nil || claims != 1 || lines != 2 || events != 1 || reads != 1 {
		t.Fatalf("claims=%d lines=%d events=%d reads=%d err=%v", claims, lines, events, reads, err)
	}
}

func assertInvoiceImmutable(t *testing.T, url string) {
	t.Helper()
	conn, err := pgx.Connect(t.Context(), url)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close(t.Context()) }()
	for _, sql := range []string{
		`UPDATE payments.tourist_invoice SET spend_minor=20000`,
		`DELETE FROM payments.tourist_invoice`,
		`INSERT INTO payments.tourist_invoice SELECT claim,3,seller_registration,'extra',invoice_day,10000,0 FROM payments.tourist_invoice LIMIT 1`,
	} {
		_, err := conn.Exec(t.Context(), sql)
		if pg, ok := errors.AsType[*pgconn.PgError](err); !ok || pg.Code != "P0001" {
			t.Errorf("invoice mutation = %v", err)
		}
	}
}

func TestTouristClaimValidation(t *testing.T) {
	t.Parallel()
	pack, err := testpack.Default(clock.NewFixedClock(time.Date(2026, 12, 15, 0, 0, 0, 0, time.UTC)))
	if err != nil {
		t.Fatal(err)
	}
	pack.Payments.TouristRefunds.MinimumSpend = "75.50"
	for _, tc := range []struct{ old, replacement, pointer string }{
		{"2026-12-20", "2026-02-29", "/planned_departure"},
		{"2026-12-10", "0000-01-01", "/invoices/0/invoice_day"},
		{claimSeller, " ", "/invoices/0/seller_registration"},
		{`"B"`, `""`, "/invoices/0/invoice_number"},
		{"100", "75.49", "/invoices/0/spend"},
		{"100", "75.50", ""},
		{"100", "-1", "/invoices/0/spend"},
		{"8.21", "1.234", "/invoices/0/vat"},
	} {
		var req TouristClaimRequest
		if err := json.Unmarshal([]byte(strings.Replace(claimBody, tc.old, tc.replacement, 1)), &req); err != nil {
			t.Fatal(err)
		}
		_, issues, err := validateTouristClaim(pack, req)
		var got string
		if len(issues) > 0 {
			got = issues[0].Pointer
		}
		if err != nil || len(issues) > 1 || got != tc.pointer {
			t.Errorf("%s: issues=%v err=%v", tc.replacement, issues, err)
		}
	}
	_, issues, err := validateTouristClaim(pack, TouristClaimRequest{})
	if err != nil || len(issues) != 4 {
		t.Fatalf("empty claim = %v %v", issues, err)
	}
	pack.Payments.TouristRefunds.MinimumSpend = "bad"
	if _, _, err := validateTouristClaim(pack, TouristClaimRequest{}); err == nil {
		t.Fatal("invalid pack threshold accepted")
	}
}

func TestTouristClaimHandlerGuards(t *testing.T) {
	t.Parallel()
	h := NewTouristClaimHandler(nil, nil, nil, nil)
	for _, tc := range []payoutHTTPProblemCase{
		{method: http.MethodPost, path: TouristClaimsPath, status: 503},
		{method: http.MethodGet, path: TouristClaimsPath, status: 405},
		{method: http.MethodPost, path: TouristClaimsPath + "/abc", status: 405},
	} {
		assertPayoutHTTPProblem(t, h, claimOperator("operator"), tc)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodPost, TouristClaimsPath, nil))
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("anonymous request = %d", rec.Code)
	}
}
