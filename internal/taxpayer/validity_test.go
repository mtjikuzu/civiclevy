package taxpayer

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/credential"
)

func TestValidityWindowUsesBothRollingLimits(t *testing.T) {
	t.Parallel()
	var w lookupWindow
	limits := countrypack.PublicLookup{PerClientPerMinute: 2, OverallPerMinute: 3}
	for _, tc := range []struct {
		client       string
		second, want int
	}{
		{"a", 0, 0}, {"b", 5, 0}, {"a", 10, 0}, {"a", 15, 45}, {"c", 20, 40}, {"c", 60, 0}, {"a", 61, 4}, {"a", 65, 0}, {"a", 66, 4}, {"a", 130, 0},
	} {
		if got := w.admit(tc.client, fixedInstant.Add(time.Duration(tc.second)*time.Second), limits); got != time.Duration(tc.want)*time.Second {
			t.Fatalf("at %d seconds retry %v, want %ds", tc.second, got, tc.want)
		}
	}
}

func TestValidityProjectAccountAndParentStates(t *testing.T) {
	t.Parallel()
	const start = "2026-01-01"
	const end = "2026-06-18"
	for _, tc := range []struct{ parent, state, day, want string }{
		{StatusActive, StatusActive, start, StatusActive},
		{suspended, StatusActive, start, suspended},
		{StatusActive, suspended, start, suspended},
		{StatusActive, StatusActive, end, deregistered},
		{StatusActive, "closed", end, deregistered},
		{StatusActive, "approved", start, inactive},
		{StatusActive, StatusActive, "2025-12-31", inactive},
	} {
		row := lookupRow{parent: tc.parent, state: tc.state, vatStart: start, vatEnd: end, name: "Shop"}
		got := row.project(true, tc.day)
		if got.Status != tc.want || got.Valid != (tc.want == StatusActive) {
			t.Fatalf("%+v gave %+v", tc, got)
		}
		if tc.want == deregistered && got.Cessation != end {
			t.Fatal(got)
		}
	}
}

func TestValidityAnonymousAuditAndWithholding(t *testing.T) {
	t.Parallel()
	svc, st, rule := newTestService(t)
	tin, _, err := rule.Issue(42)
	if err != nil {
		t.Fatal(err)
	}
	signer, err := credential.NewSigner(svc.pack)
	if err != nil {
		t.Fatal(err)
	}
	handler := NewValidityHandler(svc, signer)
	check := func(method, number string, want int) {
		t.Helper()
		r := httptest.NewRequestWithContext(api.WithRequestID(t.Context(), "lookup-test"), method, ValidityPath+"?number="+number, nil)
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, r)
		if rec.Code != want || rec.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("got %d %s, want %d", rec.Code, rec.Body, want)
		}
	}
	check(http.MethodPost, tin, http.StatusMethodNotAllowed)
	check(http.MethodGet, rule.Display(tin), http.StatusOK)
	check(http.MethodGet, "VAT-ABC234", http.StatusOK)
	check(http.MethodGet, "invalid", http.StatusUnprocessableEntity)
	grant, ok := svc.pack.ValidityGrant()
	if !ok || !svc.permitted(grant.ValidFrom) || svc.permitted(grant.ValidUntil) {
		t.Fatal("invalid disclosure boundaries")
	}
	svc.pack.PublicLookup.Enabled = false
	check(http.MethodGet, tin, http.StatusServiceUnavailable)
	svc.pack.PublicLookup.PerClientPerMinute = 1
	check(http.MethodGet, tin, http.StatusTooManyRequests)
	if got := scalarInt(t, st, `SELECT count(DISTINCT reason) FROM audit_record WHERE actor='anonymous' AND target='public_validity' AND request_id='lookup-test' AND reason IN ('limited','invalid','withheld','inactive')`); got != 4 {
		t.Fatalf("anonymous outcomes = %d", got)
	}
}
