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
	"github.com/mtjikuzu/civiclevy/internal/httproute"
	paymentsmodule "github.com/mtjikuzu/civiclevy/internal/payments"
	"github.com/mtjikuzu/civiclevy/internal/server"
	"github.com/mtjikuzu/civiclevy/internal/testpack"
)

func TestCounterPaymentRoutesFollowPackSwitch(t *testing.T) {
	t.Parallel()
	c := clock.NewFixedClock(time.Date(2026, 7, 1, 12, 0, 0, 0, time.UTC))
	pack, err := testpack.Default(c)
	if err != nil {
		t.Fatal(err)
	}
	if routes := counterPaymentRoutes(pack, nil); routes != nil {
		t.Fatalf("disabled counter payment routes = %d, want none", len(routes))
	}
	if routes := counterPaymentRoutes(nil, nil); routes != nil {
		t.Fatalf("nil pack counter payment routes = %d, want none", len(routes))
	}
	resolver := auth.NewSyntheticResolver(map[string]auth.Principal{
		cashOfficeToken: {
			ID: "cashier-1", Roles: []auth.Role{auth.Role(paymentsmodule.RoleCashier)},
			Office: "A", Offices: []auth.Office{"A"},
		},
	})
	logger := slog.New(slog.DiscardHandler)
	disabled := server.New(c, nil, logger, resolver, Routes(pack, &Services{Clock: c})...)
	if slices.ContainsFunc(disabled.Inventory(), counterPaymentRoute) {
		t.Fatal("disabled pack exposed a counter payment route")
	}
	rec := postCounterPaymentRoute(t, disabled)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("disabled counter payment request = %d %s, want 404", rec.Code, rec.Body)
	}
	enableCashOffice(pack)
	if routes := counterPaymentRoutes(pack, &Services{Clock: c}); len(routes) != 1 {
		t.Fatalf("enabled counter payment routes = %d, want 1", len(routes))
	}
	enabled := server.New(c, nil, logger, resolver, Routes(pack, &Services{Clock: c})...)
	if !slices.ContainsFunc(enabled.Inventory(), counterPaymentRoute) {
		t.Fatal("enabled pack did not expose the counter payment route")
	}
	rec = postCounterPaymentRoute(t, enabled)
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("enabled counter payment without store = %d %s, want 503", rec.Code, rec.Body)
	}
}

func counterPaymentRoute(route httproute.Route) bool {
	return strings.HasPrefix(route.Path, paymentsmodule.CounterPaymentsPath)
}

func postCounterPaymentRoute(t *testing.T, h http.Handler) *httptest.ResponseRecorder {
	t.Helper()
	body := `{"session":"tillsession-1","mode":"cash","amount":"100.00","reference":"ref"}`
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost,
		paymentsmodule.CounterPaymentsPath, strings.NewReader(body))
	req.Header.Set("X-Synthetic-Principal", cashOfficeToken)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}
