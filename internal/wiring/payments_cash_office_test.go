package wiring

import (
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/httproute"
	paymentsmodule "github.com/mtjikuzu/civiclevy/internal/payments"
	"github.com/mtjikuzu/civiclevy/internal/server"
	"github.com/mtjikuzu/civiclevy/internal/testpack"
)

const cashOfficeToken = "cashier-a"

func TestCashOfficeRoutesFollowPackSwitch(t *testing.T) {
	t.Parallel()
	c := clock.NewFixedClock(time.Date(2026, 7, 1, 12, 0, 0, 0, time.UTC))
	pack, err := testpack.Default(c)
	if err != nil {
		t.Fatal(err)
	}
	if routes := cashOfficeRoutes(pack, nil); routes != nil {
		t.Fatalf("disabled cash office routes = %d, want none", len(routes))
	}
	if routes := cashOfficeRoutes(nil, nil); routes != nil {
		t.Fatalf("nil pack cash office routes = %d, want none", len(routes))
	}
	resolver := auth.NewSyntheticResolver(map[string]auth.Principal{
		cashOfficeToken: {
			ID: "cashier-1", Roles: []auth.Role{auth.Role(paymentsmodule.RoleCashier)},
			Office: "A", Offices: []auth.Office{"A"},
		},
	})
	logger := slog.New(slog.DiscardHandler)
	disabled := server.New(c, nil, logger, resolver, Routes(pack, &Services{Clock: c})...)
	if slices.ContainsFunc(disabled.Inventory(), cashOfficeRoute) {
		t.Fatal("disabled pack exposed a cash office route")
	}
	rec := postCashOfficeRoute(t, disabled)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("disabled cash office request = %d %s, want 404", rec.Code, rec.Body)
	}
	enableCashOffice(pack)
	if routes := cashOfficeRoutes(pack, nil); len(routes) != 1 {
		t.Fatalf("enabled cash office routes without services = %d, want 1", len(routes))
	}
	enabled := server.New(c, nil, logger, resolver, Routes(pack, &Services{Clock: c})...)
	if !slices.ContainsFunc(enabled.Inventory(), cashOfficeRoute) {
		t.Fatal("enabled pack did not expose the cash office route")
	}
	rec = postCashOfficeRoute(t, enabled)
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("enabled cash office without store = %d %s, want 503", rec.Code, rec.Body)
	}
}

func enableCashOffice(pack *countrypack.Pack) {
	pack.Payments.CashOffice.Enabled = true
}

func cashOfficeRoute(route httproute.Route) bool {
	return strings.HasPrefix(route.Path, "/api/v1/cash-office")
}

func postCashOfficeRoute(t *testing.T, h http.Handler) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost,
		paymentsmodule.CashOfficePaymentsPath, strings.NewReader(`{"mode":"cheque","amount":"125.50"}`))
	req.Header.Set("X-Synthetic-Principal", cashOfficeToken)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}
