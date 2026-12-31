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

func TestDepositSlipRoutesFollowPackSwitch(t *testing.T) {
	t.Parallel()
	c := clock.NewFixedClock(time.Date(2026, 7, 1, 12, 0, 0, 0, time.UTC))
	pack, err := testpack.Default(c)
	if err != nil {
		t.Fatal(err)
	}
	if routes := depositSlipRoutes(pack, nil); routes != nil {
		t.Fatalf("disabled deposit slip routes = %d, want none", len(routes))
	}
	if routes := depositSlipRoutes(nil, nil); routes != nil {
		t.Fatalf("nil pack deposit slip routes = %d, want none", len(routes))
	}
	resolver := auth.NewSyntheticResolver(map[string]auth.Principal{
		cashOfficeToken: {
			ID: "supervisor-1", Roles: []auth.Role{auth.Role(paymentsmodule.RoleTillSupervisor)},
			Office: "A", Offices: []auth.Office{"A"},
		},
	})
	logger := slog.New(slog.DiscardHandler)
	disabled := server.New(c, nil, logger, resolver, Routes(pack, &Services{Clock: c})...)
	if slices.ContainsFunc(disabled.Inventory(), depositSlipRoute) {
		t.Fatal("disabled pack exposed a deposit slip route")
	}
	rec := postDepositSlipRoute(t, disabled)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("disabled deposit slip request = %d %s, want 404", rec.Code, rec.Body)
	}
	enableCashOffice(pack)
	if routes := depositSlipRoutes(pack, &Services{Clock: c}); len(routes) != 4 {
		t.Fatalf("enabled deposit slip routes = %d, want 4", len(routes))
	}
	enabled := server.New(c, nil, logger, resolver, Routes(pack, &Services{Clock: c})...)
	if !slices.ContainsFunc(enabled.Inventory(), depositSlipRoute) {
		t.Fatal("enabled pack did not expose a deposit slip route")
	}
	rec = postDepositSlipRoute(t, enabled)
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("enabled deposit slip without store = %d %s, want 503", rec.Code, rec.Body)
	}
}

func depositSlipRoute(route httproute.Route) bool {
	return strings.HasPrefix(route.Path, "/api/v1/deposit-slips") ||
		strings.HasPrefix(route.Path, "/api/v1/cash-offices")
}

func postDepositSlipRoute(t *testing.T, h http.Handler) *httptest.ResponseRecorder {
	t.Helper()
	body := `{"day":"2026-07-01","mode":"cash"}`
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost,
		paymentsmodule.DepositSlipsPath, strings.NewReader(body))
	req.Header.Set("X-Synthetic-Principal", cashOfficeToken)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}
