package sender_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/paymentcontract"
	"github.com/mtjikuzu/civiclevy/internal/simulated/sender"
	"github.com/mtjikuzu/civiclevy/internal/store/storetest"
	"github.com/mtjikuzu/civiclevy/internal/wiring"
)

func TestSenderFamilyLockRefusesUnknownFamilyAndMissingRow(t *testing.T) {
	t.Parallel()
	st, err := wiring.OpenPaymentsStore(t.Context(), storetest.MigratedURL(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(st.Close)
	if err := st.ApplyRuntimeGrants(t.Context()); err != nil {
		t.Fatal(err)
	}
	build := func([]byte, int) (sender.Outgoing, []api.FieldError, error) {
		return sender.Outgoing{
			EventType: paymentcontract.TypePrefix + "refund_approved", Subject: "REF-1",
			Payload: map[string]string{"refund_reference": "REF-1"},
		}, nil, nil
	}
	for _, tc := range []struct {
		name   string
		family func(sender.Outgoing) (string, bool)
	}{
		{"no family", func(sender.Outgoing) (string, bool) { return "", false }},
		{"missing family row", func(sender.Outgoing) (string, bool) { return "missing", true }},
		{"wrong family", func(sender.Outgoing) (string, bool) { return "clearing", true }},
	} {
		cfg := sender.Config{
			Path: "/api/v1/sender-family-lock-test", Name: "Test",
			Source: paymentcontract.Source, Prefix: "payments",
			Build: build, FamilyOf: tc.family, Enqueue: wiring.EnqueueSimulatedPayment,
		}
		handler := cfg.Handler(st, clock.NewFixedClock(time.Unix(1, 0)), 2, "simulated")
		ctx := auth.WithPrincipal(context.Background(), auth.Principal{
			ID: "sender", Roles: []auth.Role{auth.RoleService},
		})
		req := httptest.NewRequestWithContext(ctx, http.MethodPost, cfg.Path, strings.NewReader(`{}`))
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusInternalServerError {
			t.Fatalf("%s response = %d %s", tc.name, rec.Code, rec.Body)
		}
	}
	var count int
	if err := st.QueryRow(t.Context(), `SELECT count(*) FROM payments.outbox`).Scan(&count); err != nil || count != 0 {
		t.Fatalf("failed family locks appended %d events, err=%v", count, err)
	}
}
