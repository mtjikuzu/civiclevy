package sender_test

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/simulated/audit"
	"github.com/mtjikuzu/civiclevy/internal/store/storetest"
)

func TestSenderGuardsReplaysAndCommitsOneEvent(t *testing.T) {
	t.Parallel()
	st, err := audit.OpenStore(t.Context(), storetest.MigratedURL(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(st.Close)
	c := clock.NewFixedClock(time.Unix(1, 0))
	const body = `{"message":"dispute_hold_placed","hold_reference":"H1","liability_reference":"L1","amount":"20","effective_at":"2026-01-01T00:00:00Z"}`
	for _, tc := range []struct {
		method, mode string
		role         auth.Role
		input        string
		status       int
		want         string
	}{
		{http.MethodGet, audit.ModeSimulated, auth.RoleService, body, 405, ""},
		{http.MethodPost, audit.ModeSimulated, auth.RoleService, "{", 400, ""},
		{http.MethodPost, audit.ModeSimulated, auth.RoleService, `{"source":"fake"}`, 400, ""},
		{http.MethodPost, audit.ModeSimulated, auth.RoleService, `{}`, 422, "message_unknown"},
		{http.MethodPost, audit.ModeSimulated, auth.RoleService, body, 201, "event_id"},
		{http.MethodPost, audit.ModeSimulated, auth.RoleService, body, 201, "event_id"},
		{http.MethodPost, "", auth.RoleService, body, 403, "simulated_sender_disabled"},
		{http.MethodPost, audit.ModeSimulated, auth.RoleMaker, body, 403, "role_missing"},
	} {
		h := audit.NewHandler(st, c, "example", 2, tc.mode)
		ctx := auth.WithPrincipal(t.Context(), auth.Principal{ID: "sender", Roles: []auth.Role{tc.role}})
		req := httptest.NewRequestWithContext(ctx, tc.method, audit.Path, strings.NewReader(tc.input))
		if tc.input == body {
			req.Header.Set("Idempotency-Key", "audit-replay")
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != tc.status || !strings.Contains(rec.Body.String(), tc.want) {
			t.Fatalf("wanted %d %q, got %d %s", tc.status, tc.want, rec.Code, rec.Body)
		}
	}
	var ok bool
	err = st.QueryRow(t.Context(), `SELECT count(*)=1 AND bool_and(data->>'amount'='20.00' AND subject='L1')
 AND current_user='civiclevy_audit_runtime' AND NOT has_schema_privilege('accounting','USAGE')
 AND NOT has_table_privilege('audit.outbox','UPDATE') FROM audit.outbox`).Scan(&ok)
	if err != nil || !ok {
		t.Fatalf("isolated Audit outbox = %v, %v", ok, err)
	}
}
