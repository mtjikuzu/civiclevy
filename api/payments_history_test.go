package api

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/testpack"
)

const paymentsContractTag = "Payments"

const paymentsTagsField = "tags"

func TestStateChangingPaymentsRoutesWriteHistory(t *testing.T) {
	t.Parallel()
	_, ops := validateDocument(t)
	routes := stateChangingPaymentsRoutes(ops)
	writes := observePaymentsRouteHistory(t, routes)
	if missing := paymentsRoutesWithoutHistory(routes, writes); len(missing) > 0 {
		t.Fatalf("state-changing Payments routes wrote no history record: %s", strings.Join(missing, ", "))
	}
}

func TestPaymentsRouteHistoryGuardNamesMissingRoute(t *testing.T) {
	t.Parallel()
	ops := map[string]specOperation{
		"POST /api/v1/payments/refunds": {
			Method: http.MethodPost, Path: "/api/v1/payments/refunds",
			OpID: "post_api_v1_payments_refunds",
			Op:   map[string]any{paymentsTagsField: []any{paymentsContractTag}},
		},
		"GET /api/v1/payments/refunds": {
			Method: http.MethodGet, Path: "/api/v1/payments/refunds",
			OpID: "get_api_v1_payments_refunds",
			Op:   map[string]any{paymentsTagsField: []any{paymentsContractTag}},
		},
		"POST /api/v1/accounts": {
			Method: http.MethodPost, Path: "/api/v1/accounts",
			OpID: "post_api_v1_accounts",
			Op:   map[string]any{paymentsTagsField: []any{"Accounting"}},
		},
	}
	routes := stateChangingPaymentsRoutes(ops)
	if len(routes) != 1 || routes[0].OpID != "post_api_v1_payments_refunds" {
		t.Fatalf("state-changing Payments routes = %+v", routes)
	}
	want := []string{"POST /api/v1/payments/refunds (post_api_v1_payments_refunds)"}
	if got := paymentsRoutesWithoutHistory(routes, map[string]bool{}); !slices.Equal(got, want) {
		t.Fatalf("missing history routes = %v, want %v", got, want)
	}
	if got := paymentsRoutesWithoutHistory(routes, map[string]bool{paymentsOperationKey(routes[0]): true}); len(got) != 0 {
		t.Fatalf("routes with history reported as missing: %v", got)
	}
}

// observePaymentsRouteHistory runs the scenario registered for each
// state-changing Payments route. A route without a scenario has unproven
// history and stays false. Add the scenario beside each new Payments route.
func observePaymentsRouteHistory(t *testing.T, routes []specOperation) map[string]bool {
	t.Helper()
	scenarios := map[string]func(*testing.T) bool{
		"POST /api/v1/cash-office/payments": cashOfficePaymentHistoryScenario,
		"POST /api/v1/payout-accounts":      observePayoutAccountRegistrationHistory,
	}
	writes := make(map[string]bool, len(routes))
	for _, route := range routes {
		key := paymentsOperationKey(route)
		if scenario, ok := scenarios[key]; ok {
			writes[key] = scenario(t)
		}
	}
	return writes
}

func cashOfficePaymentHistoryScenario(t *testing.T) bool {
	t.Helper()
	now := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	pack, err := testpack.Default(clock.NewFixedClock(now))
	if err != nil {
		t.Fatal(err)
	}
	pack.Payments.CashOffice.Enabled = true
	const token = "cashier-history"
	tokens := map[string]auth.Principal{
		token: {
			ID: "cashier-history", Roles: []auth.Role{auth.Role("cashier")},
			Office: "A", Offices: []auth.Office{"A"},
		},
	}
	env := newTestEnvWithPack(t, tokens, pack)
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost,
		"/api/v1/cash-office/payments", strings.NewReader(`{"mode":"cheque","amount":"125.50"}`))
	req.Header.Set("X-Synthetic-Principal", token)
	rec := httptest.NewRecorder()
	env.server.ServeHTTP(rec, req)
	if rec.Code != http.StatusCreated {
		t.Fatalf("cash office payment = %d %s", rec.Code, rec.Body)
	}
	var rows int
	if err := env.db.QueryRow(t.Context(), `SELECT count(*) FROM history_record
		WHERE target_kind = 'cash_office_payment'`).Scan(&rows); err != nil {
		t.Fatal(err)
	}
	return rows == 1
}

func observePayoutAccountRegistrationHistory(t *testing.T) bool {
	t.Helper()
	env := newTestEnv(t, map[string]auth.Principal{
		"owner": {ID: domain.PrincipalID("principal-owner"), Roles: []auth.Role{auth.RoleApplicant}},
	})
	at := env.clock.Now().UTC()
	for _, stmt := range []struct {
		query string
		args  []any
	}{
		{`INSERT INTO party_application
		  (reference, kind, purpose, state, owner, source, maker, office, pack_version, revision, created_at, updated_at, lineage)
		  VALUES ('app-payout', 'individual', 'full', 'draft', 'principal-owner', 'self_service',
		          'principal-owner', 'A', $1, 1, $2, $2, 'app-payout')`, []any{env.pack.Edition, at}},
		{`INSERT INTO party
		  (reference, application, kind, owner, office, pack_version, revision,
		   display_name, created_at, updated_at)
		  VALUES ('party-payout', 'app-payout', 'individual', 'principal-owner', 'A', $1, 1,
		          'Ada Lovelace', $2, $2)`, []any{env.pack.Edition, at}},
		{`INSERT INTO party_profile_version (party, revision, profile, recorded_at)
		  VALUES ('party-payout', 1, '{"contact":{"email":"owner@example.test"}}'::jsonb, $1)`, []any{at}},
		{`INSERT INTO taxpayer (reference, party, tin, registered_on, status, created_at)
		  VALUES ('taxpayer-payout', 'party-payout', '000000991', '2026-12-15', 'active', $1)`, []any{at}},
	} {
		if _, err := env.db.Exec(t.Context(), stmt.query, stmt.args...); err != nil {
			t.Fatalf("seed payout history: %v", err)
		}
	}
	body := `{"taxpayer_reference":"taxpayer-payout","account_identifier":"PAYOUT000001","holder_name":"Ada Lovelace","step_up_proof":"123456"}`
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/api/v1/payout-accounts", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set(auth.SyntheticPrincipalHeader, "owner")
	rec := httptest.NewRecorder()
	env.server.ServeHTTP(rec, req)
	if rec.Code != http.StatusCreated {
		t.Fatalf("payout account registration status = %d; body=%s", rec.Code, rec.Body.String())
	}
	var count int
	if err := env.db.QueryRow(t.Context(),
		`SELECT count(*) FROM history_record WHERE target_kind = 'payout_account' AND action = 'payout_account_registered'`).Scan(&count); err != nil {
		t.Fatal(err)
	}
	return count == 1
}

func stateChangingPaymentsRoutes(ops map[string]specOperation) []specOperation {
	keys := make([]string, 0, len(ops))
	for key, op := range ops {
		if isPaymentsOperation(op) && stateChangingPaymentMethod(op.Method) {
			keys = append(keys, key)
		}
	}
	slices.Sort(keys)
	routes := make([]specOperation, 0, len(keys))
	for _, key := range keys {
		routes = append(routes, ops[key])
	}
	return routes
}

func isPaymentsOperation(op specOperation) bool {
	raw, ok := op.Op[paymentsTagsField]
	if !ok {
		return false
	}
	tags, ok := raw.([]any)
	if !ok {
		return false
	}
	for _, tag := range tags {
		if name, ok := tag.(string); ok && name == paymentsContractTag {
			return true
		}
	}
	return false
}

func stateChangingPaymentMethod(method string) bool {
	switch method {
	case http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete:
		return true
	default:
		return false
	}
}

func paymentsOperationKey(op specOperation) string {
	return op.Method + " " + normalizePath(op.Path)
}

func paymentsRoutesWithoutHistory(routes []specOperation, writes map[string]bool) []string {
	var missing []string
	for _, route := range routes {
		if !writes[paymentsOperationKey(route)] {
			missing = append(missing, route.Method+" "+route.Path+" ("+route.OpID+")")
		}
	}
	return missing
}
