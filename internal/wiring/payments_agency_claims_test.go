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

const agencyClaimToken = "refund-officer-a"

func TestAgencyClaimRoutesFollowPackSwitch(t *testing.T) {
	t.Parallel()
	c := clock.NewFixedClock(time.Date(2026, 7, 1, 12, 0, 0, 0, time.UTC))
	pack, err := testpack.Default(c)
	if err != nil {
		t.Fatal(err)
	}
	if routes := agencyClaimRoutes(pack, nil); routes != nil {
		t.Fatalf("disabled agency claim routes = %d, want none", len(routes))
	}
	if routes := agencyClaimRoutes(nil, nil); routes != nil {
		t.Fatalf("nil pack agency claim routes = %d, want none", len(routes))
	}
	resolver := auth.NewSyntheticResolver(map[string]auth.Principal{
		agencyClaimToken: {
			ID: "officer-1", Roles: []auth.Role{auth.Role(paymentsmodule.RoleRefundOfficer)},
			Office: "A", Offices: []auth.Office{"A"},
		},
	})
	logger := slog.New(slog.DiscardHandler)
	disabled := server.New(c, nil, logger, resolver, Routes(pack, &Services{Clock: c})...)
	if slices.ContainsFunc(disabled.Inventory(), agencyClaimRoute) {
		t.Fatal("disabled pack exposed an agency claim route")
	}
	rec := postAgencyClaimRoute(t, disabled)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("disabled agency claim request = %d %s, want 404", rec.Code, rec.Body)
	}
	pack.Payments.Refunds.AgencyOffsets.Enabled = true
	if routes := agencyClaimRoutes(pack, nil); len(routes) != 3 {
		t.Fatalf("enabled agency claim routes = %d, want 3", len(routes))
	}
	enabled := server.New(c, nil, logger, resolver, Routes(pack, &Services{Clock: c})...)
	if !slices.ContainsFunc(enabled.Inventory(), agencyClaimRoute) {
		t.Fatal("enabled pack did not expose the agency claim routes")
	}
	rec = postAgencyClaimRoute(t, enabled)
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("enabled agency claim without store = %d %s, want 503", rec.Code, rec.Body)
	}
}

func agencyClaimRoute(route httproute.Route) bool {
	return strings.HasPrefix(route.Path, "/api/v1/agency-claims")
}

func postAgencyClaimRoute(t *testing.T, h http.Handler) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost,
		paymentsmodule.AgencyClaimsPath, strings.NewReader(`{}`))
	req.Header.Set("X-Synthetic-Principal", agencyClaimToken)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}
