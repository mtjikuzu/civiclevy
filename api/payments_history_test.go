package api

import (
	"net/http"
	"slices"
	"strings"
	"testing"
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
	scenarios := map[string]func(*testing.T) bool{}
	writes := make(map[string]bool, len(routes))
	for _, route := range routes {
		key := paymentsOperationKey(route)
		if scenario, ok := scenarios[key]; ok {
			writes[key] = scenario(t)
		}
	}
	return writes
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
