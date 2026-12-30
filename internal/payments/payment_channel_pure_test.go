package payments

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
)

func channelViewTestPack() *countrypack.Pack {
	return &countrypack.Pack{Payments: countrypack.PaymentsPolicy{
		Channels: []countrypack.PaymentChannel{
			{
				Code: "mobile_money_legacy", Kind: countrypack.PaymentChannelMobileMoney,
				Provider: "example_mobile", BankAccount: "collections", CallbackClears: true,
				SettlementDays: 2, EffectiveDay: "2026-01-01", SunsetDay: "2026-01-31",
			},
			{
				Code: "mobile_money", Kind: countrypack.PaymentChannelMobileMoney,
				Provider: "example_mobile", BankAccount: "collections", CallbackClears: true,
				EffectiveDay: "2026-01-01", Replaces: "mobile_money_legacy",
			},
			{
				Code: "future_card", Kind: countrypack.PaymentChannelCard,
				Provider: "example_card", BankAccount: "collections", EffectiveDay: "2026-03-01",
			},
		},
	}}
}

func TestPaymentChannelViewsWithDatesAndState(t *testing.T) {
	t.Parallel()
	views := paymentChannelViews(channelViewTestPack(), "2026-02-02")
	if len(views) != 3 {
		t.Fatalf("views = %+v", views)
	}
	legacy, replacement, future := views[0], views[1], views[2]
	if legacy.Code != "mobile_money_legacy" || legacy.Kind != countrypack.PaymentChannelMobileMoney ||
		legacy.Provider != "example_mobile" || legacy.BankAccount != "collections" ||
		!legacy.CallbackClears || legacy.SettlementDays != 2 || legacy.EffectiveDay != "2026-01-01" ||
		legacy.SunsetDay != "2026-01-31" || legacy.State != countrypack.PaymentChannelStateEnded {
		t.Fatalf("legacy channel = %+v", legacy)
	}
	if replacement.Code != "mobile_money" || replacement.Replaces != "mobile_money_legacy" ||
		replacement.SunsetDay != "" || replacement.State != countrypack.PaymentChannelStateInEffect {
		t.Fatalf("replacement channel = %+v", replacement)
	}
	if future.Code != "future_card" || future.State != countrypack.PaymentChannelStateNotYetInEffect {
		t.Fatalf("future channel = %+v", future)
	}
	if got := paymentChannelViews(nil, "2026-02-02"); got != nil {
		t.Fatalf("nil pack views = %+v", got)
	}
	if got := paymentChannelViews(&countrypack.Pack{}, "2026-02-02"); len(got) != 0 {
		t.Fatalf("empty pack views = %+v", got)
	}
}

func channelRequestContext() *http.Request {
	actor := auth.Principal{ID: "staff", Roles: []auth.Role{RolePaymentsOfficer}}
	ctx := auth.WithPrincipal(api.WithRequestID(context.Background(), "channel-test"), actor)
	return httptest.NewRequestWithContext(ctx, http.MethodGet, PaymentChannelsPath, nil)
}

func TestPaymentChannelHandlerReadsChannels(t *testing.T) {
	t.Parallel()
	day := time.Date(2026, 2, 2, 12, 0, 0, 0, time.UTC)
	pack := channelViewTestPack()
	handler := NewPaymentChannelHandler(pack, clock.NewFixedClock(day))
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, channelRequestContext())
	if rec.Code != http.StatusOK || rec.Header().Get("Content-Type") != "application/json" ||
		rec.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("payment channels = %d %s", rec.Code, rec.Body)
	}
	var views []PaymentChannelView
	if err := json.Unmarshal(rec.Body.Bytes(), &views); err != nil ||
		len(views) != 3 || views[0].State != countrypack.PaymentChannelStateEnded ||
		views[1].State != countrypack.PaymentChannelStateInEffect {
		t.Fatalf("payment channels body = %s, %v", rec.Body, err)
	}
}

func TestPaymentChannelHandlerRefusals(t *testing.T) {
	t.Parallel()
	pack := channelViewTestPack()
	handler := NewPaymentChannelHandler(pack, nil)
	t.Run("method", func(t *testing.T) {
		t.Parallel()
		req := channelRequestContext()
		req.Method = http.MethodPost
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusMethodNotAllowed || rec.Header().Get("Allow") != http.MethodGet {
			t.Fatalf("POST channels = %d Allow=%q", rec.Code, rec.Header().Get("Allow"))
		}
	})
	t.Run("missing principal", func(t *testing.T) {
		t.Parallel()
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodGet, PaymentChannelsPath, nil))
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("anonymous channels = %d %s", rec.Code, rec.Body)
		}
	})
	t.Run("wrong role", func(t *testing.T) {
		t.Parallel()
		ctx := auth.WithPrincipal(t.Context(), auth.Principal{ID: "owner", Roles: []auth.Role{auth.RoleApplicant}})
		req := httptest.NewRequestWithContext(ctx, http.MethodGet, PaymentChannelsPath, nil)
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusForbidden {
			t.Fatalf("applicant channels = %d %s", rec.Code, rec.Body)
		}
	})
	t.Run("unavailable pack", func(t *testing.T) {
		t.Parallel()
		rec := httptest.NewRecorder()
		NewPaymentChannelHandler(nil, nil).ServeHTTP(rec, channelRequestContext())
		if rec.Code != http.StatusServiceUnavailable {
			t.Fatalf("nil pack channels = %d %s", rec.Code, rec.Body)
		}
	})
	t.Run("fallback not found", func(t *testing.T) {
		t.Parallel()
		req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/missing", nil)
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusNotFound {
			t.Fatalf("missing route = %d %s", rec.Code, rec.Body)
		}
	})
}
