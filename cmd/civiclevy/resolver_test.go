package main

import (
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/wiring"
)

func TestExecutableSyntheticPrincipals(t *testing.T) {
	t.Parallel()
	enabled := resolverFor(t.Context(), func(key string) string {
		if key == wiring.SyntheticPrincipalsEnv {
			return "enabled"
		}
		return ""
	}, slog.Default())
	disabled := resolverFor(t.Context(), nil, slog.Default())
	for _, tc := range []struct {
		token  string
		roles  []auth.Role
		office auth.Office
	}{
		{"applicant-3", []auth.Role{"applicant"}, ""},
		{"applicant-4", []auth.Role{"applicant"}, ""},
		{"maker-a2", []auth.Role{"maker"}, "A"},
		{"checker-supervisor-a", []auth.Role{"checker", "supervisor"}, "A"},
		{"commissioner-a", []auth.Role{"commissioner"}, "A"},
		{"refund-approver-a", []auth.Role{"refund_approver", "treasury_officer", "refund_officer"}, "A"},
		{"refund-approver-b", []auth.Role{"refund_approver"}, "A"},
		{"refund-officer-other-office", []auth.Role{"refund_officer"}, "B"},
		{"cashier-a", []auth.Role{"cashier"}, "A"},
		{"customs-officer-a", []auth.Role{"customs_officer"}, "A"},
		{"accounting-officer-b", []auth.Role{"accounting_officer"}, "B"},
		{"payments-officer-a", []auth.Role{"payments_officer"}, "A"},
		{"payments-officer-b", []auth.Role{"payments_officer"}, "A"},
		{"refund-officer-a", []auth.Role{"refund_officer"}, "A"},
		{"refund-officer-b", []auth.Role{"refund_officer"}, "A"},
		{"treasury-officer-a", []auth.Role{"treasury_officer"}, "A"},
		{"treasury-officer-b", []auth.Role{"treasury_officer"}, "A"},
		{"till-supervisor-a", []auth.Role{"till_supervisor"}, "A"},
		{"till-supervisor-b", []auth.Role{"till_supervisor"}, "A"},
		{"refund-operator-a", []auth.Role{"refund_operator"}, "A"},
		{"refund-operator-b", []auth.Role{"refund_operator"}, "A"},
	} {
		req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/", nil)
		req.Header.Set(auth.SyntheticPrincipalHeader, tc.token)
		p, err := enabled.Resolve(t.Context(), req)
		if err != nil || !slices.Equal(p.Roles, tc.roles) || p.Office != tc.office || string(p.ID) != "principal-"+tc.token {
			t.Errorf("%s resolved to %+v, %v", tc.token, p, err)
		}
		if _, err := disabled.Resolve(t.Context(), req); err == nil {
			t.Errorf("%s accepted without opt-in", tc.token)
		}
	}
}
