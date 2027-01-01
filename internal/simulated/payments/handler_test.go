package payments_test

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/paymentcontract"
	"github.com/mtjikuzu/civiclevy/internal/simulated/payments"
	"github.com/mtjikuzu/civiclevy/internal/store"
	"github.com/mtjikuzu/civiclevy/internal/store/storetest"
	"github.com/mtjikuzu/civiclevy/internal/wiring"
)

const clearedBody = `{"message":"payment_cleared","payment_reference":"PAY-7","amount":"12.3","currency":"example","channel":"cash","bank_account":"BANK-1","value_date":"2026-12-11"}`

func openStore(t *testing.T) *store.Store {
	t.Helper()
	st, err := wiring.OpenPaymentsStore(t.Context(), storetest.MigratedURL(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(st.Close)
	if err := st.ApplyRuntimeGrants(t.Context()); err != nil {
		t.Fatal(err)
	}
	return st
}

func send(t *testing.T, h http.Handler, method string, role auth.Role, body string) *httptest.ResponseRecorder {
	t.Helper()
	ctx := auth.WithPrincipal(t.Context(), auth.Principal{ID: "sender", Roles: []auth.Role{role}})
	req := httptest.NewRequestWithContext(ctx, method, payments.Path, strings.NewReader(body))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func TestPaymentsIntakeRejectsBeforeEnqueue(t *testing.T) {
	t.Parallel()
	st := openStore(t)
	for _, tc := range []struct {
		name, mode, method string
		role               auth.Role
		body               string
		status             int
		reason, pointer    string
	}{
		{"disabled", "", http.MethodPost, auth.RoleService, "bad", 403, "simulated_sender_disabled", "/"},
		{"wrong method", payments.ModeSimulated, http.MethodGet, auth.RoleService, "", 405, "", ""},
		{"wrong role", payments.ModeSimulated, http.MethodPost, auth.RoleMaker, clearedBody, 403, "role_missing", "/roles"},
		{"untrusted source", payments.ModeSimulated, http.MethodPost, auth.RoleService, `{"source":"other"}`, 400, "", ""},
		{"unknown", payments.ModeSimulated, http.MethodPost, auth.RoleService, `{"message":"other"}`, 422, "message_unknown", "/message"},
		{"precision", payments.ModeSimulated, http.MethodPost, auth.RoleService, strings.Replace(clearedBody, "12.3", "12.301", 1), 422, "amount_scale_invalid", "/amount"},
		{"settlement precision", payments.ModeSimulated, http.MethodPost, auth.RoleService, strings.Replace(clearedBody, "}", `,"settled_amount":"1.001"}`, 1), 422, "amount_scale_invalid", "/settled_amount"},
	} {
		rec := send(t, payments.NewHandler(st, clock.NewFixedClock(time.Unix(1, 0)), 2, tc.mode, wiring.EnqueueSimulatedPayment), tc.method, tc.role, tc.body)
		var problem api.Problem
		if rec.Code != tc.status || rec.Header().Get("Content-Type") != api.ProblemMediaType || json.Unmarshal(rec.Body.Bytes(), &problem) != nil || problem.Status != tc.status {
			t.Fatalf("%s response = %d %s", tc.name, rec.Code, rec.Body)
		}
		if tc.reason != "" && (len(problem.Errors) != 1 || problem.Errors[0].Reason != tc.reason || problem.Errors[0].Pointer != tc.pointer) {
			t.Fatalf("%s issues = %+v", tc.name, problem.Errors)
		}
	}
	var count int
	if err := st.QueryRow(t.Context(), `SELECT count(*) FROM payments.outbox`).Scan(&count); err != nil || count != 0 {
		t.Errorf("refusals wrote %d events, err=%v", count, err)
	}
}

func TestPaymentWithoutTargetUsesReferenceAndPackScale(t *testing.T) {
	t.Parallel()
	st := openStore(t)
	c := clock.NewFixedClock(time.Date(2026, 12, 12, 12, 0, 0, 0, time.UTC))
	h := payments.NewHandler(st, c, 3, payments.ModeSimulated, wiring.EnqueueSimulatedPayment)
	rec := send(t, h, http.MethodPost, auth.RoleService, clearedBody)
	if rec.Code != http.StatusCreated {
		t.Fatalf("response = %d %s", rec.Code, rec.Body)
	}
	var event payments.Event
	if err := st.QueryRow(t.Context(), `SELECT envelope FROM payments.outbox`).Scan(&event); err != nil {
		t.Fatal(err)
	}
	var data payments.PaymentCleared
	if err := json.Unmarshal(event.Data, &data); err != nil {
		t.Fatal(err)
	}
	if event.Subject != "PAY-7" || event.Source != payments.Source || event.Type != payments.PaymentClearedType || !event.Time.Equal(c.Now()) || event.Sequence != 1 {
		t.Fatalf("unexpected envelope for %s", event.ID)
	}
	if data.Target != nil || data.Amount != "12.300" || data.ValueDate != "2026-12-11" || data.SchemaID != payments.SchemaPaymentCleared || data.SchemaVersion != 1 {
		t.Fatalf("unexpected evidence for %s", event.ID)
	}
	var isolated bool
	if err := st.QueryRow(t.Context(), `SELECT current_user='civiclevy_payments_runtime'
 AND NOT has_schema_privilege('accounting','USAGE') AND NOT has_schema_privilege('registry','USAGE')
 AND NOT has_table_privilege('payments.outbox','UPDATE')`).Scan(&isolated); err != nil || !isolated {
		t.Fatalf("isolated Payments role = %v, err=%v", isolated, err)
	}
}

func TestPaymentTargetsAndRequiredFields(t *testing.T) {
	t.Parallel()
	var in payments.Message
	if err := json.Unmarshal([]byte(clearedBody), &in); err != nil {
		t.Fatal(err)
	}
	for _, target := range []payments.Target{{PlanReference: "PLAN-1"}, {Purpose: "tax"}, {LiabilityReference: "LIA-1"},
		{RegistrationReference: "REG-1", TaxType: "vat"},
		{RegistrationReference: "REG-1", TaxType: "vat", PeriodStart: "2026-03-01", PeriodEnd: "2026-04-01"},
		{RegistrationReference: "REG-1", TaxType: "vat", Purpose: "advance", PeriodStart: "2026-01-01", PeriodEnd: "2027-01-01"}} {
		in.Target = &target
		p, issues := payments.BuildPaymentCleared(in, 2)
		if len(issues) > 0 || p.Target == nil || *p.Target != target {
			t.Errorf("target %+v: %v", target, issues)
		}
		if target.RegistrationReference != "" {
			raw, err := json.Marshal(in)
			if err != nil {
				t.Fatal(err)
			}
			out, buildIssues, err := payments.BuildMessage(raw, 2)
			if err != nil || len(buildIssues) > 0 || out.Subject != target.RegistrationReference {
				t.Errorf("target %+v ordering = %+v, %v, %v", target, out, buildIssues, err)
			}
		}
	}
	for _, target := range []payments.Target{{}, {RegistrationReference: "REG-1"}, {TaxType: "vat"}, {Purpose: " "},
		{RegistrationReference: "REG-1", TaxType: "vat", Purpose: "advance"},
		{RegistrationReference: "REG-1", TaxType: "vat", PeriodStart: "2026-03-01"},
		{RegistrationReference: "REG-1", TaxType: "vat", PeriodStart: "2026-04-01", PeriodEnd: "2026-03-01"},
		{PeriodStart: "2026-03-01", PeriodEnd: "2026-04-01"},
		{RegistrationReference: "REG-1", TaxType: "vat", PeriodStart: "2026-02-31", PeriodEnd: "2026-04-01"}} {
		in.Target = &target
		if _, issues := payments.BuildPaymentCleared(in, 2); len(issues) != 1 || issues[0].Pointer != "/target" {
			t.Errorf("target %+v: %v", target, issues)
		}
	}
	if _, issues := payments.BuildPaymentCleared(payments.Message{Message: payments.ActionPaymentCleared}, 2); len(issues) != 6 {
		t.Errorf("missing fields = %v", issues)
	}
}

func TestBuildInstructionEnforcesFieldsAndOwnsMarkers(t *testing.T) {
	t.Parallel()
	const base = `{"message":"refund_approved","refund_reference":"REF-2"`
	for _, raw := range []string{
		`[]`, `{"message":7}`, base + `,"schema_id":"RefundApproved"}`,
		base + `,"schema_version":1}`, base + `,"amount":null}`,
		base + `,"amount":"25","bank_account":"BANK-1"}`,
	} {
		if _, _, err := payments.BuildMessage([]byte(raw), 2); !errors.Is(err, api.ErrBadJSON) {
			t.Errorf("accepted invalid request %s: %v", raw, err)
		}
	}
	if _, issues, err := payments.BuildMessage([]byte(base+`,"amount":"12.301"}`), 2); err != nil || len(issues) != 1 || issues[0].Pointer != "/amount" {
		t.Fatalf("excess precision: %v, %v", issues, err)
	}
	got, issues, err := payments.BuildMessage([]byte(base+`,"amount":"25.5"}`), 3)
	if err != nil || len(issues) > 0 || got.Subject != "REF-2" {
		t.Fatalf("approval: %+v, %v, %v", got, issues, err)
	}
	in := got.Payload.(*paymentcontract.RefundAmount)
	if in.Amount != "25.500" || in.SchemaID != "RefundApproved" || in.SchemaVersion != 1 {
		t.Errorf("approval payload: %+v", in)
	}
}
