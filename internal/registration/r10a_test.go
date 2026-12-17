package registration

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/clock"
)

const lightPath = "/api/v1/registrations/light"

func lightEntry() map[string]any {
	p := validIndividual()
	delete(p, "annual_turnover")
	delete(p, "employee_count")
	delete(p, "expected_refund")
	delete(p, "bank_reference")
	return map[string]any{"kind": "individual", "profile": p, "pass_reason": "occasional_trade"}
}

func TestR10aOccasionalTraderIndependentApprovalIssuesOnlyLivePass(t *testing.T) {
	t.Parallel()
	var calls []CheckRequest
	s := newTestServerWith(t, WithCheckGate(CheckGateFunc(func(_ context.Context, _ pgx.Tx, req CheckRequest) (CheckResult, error) {
		calls = append(calls, req)
		return CheckResult{Clear: true}, nil
	})))
	rec := s.request(t, tokenOwner, http.MethodPost, lightPath, mustJSON(t, lightEntry()), "apply")
	assertStatus(t, rec, http.StatusOK)
	pending := decodeApp(t, rec)
	if pending.State != StateSubmitted || pending.PassReason != "occasional_trade" || pending.Pass != nil {
		t.Fatalf("pending: %+v", pending)
	}
	path := approvePath(pending.Reference)
	assertStatus(t, s.request(t, tokenOwner, http.MethodPost, path, approveBody(t, 1), ""), http.StatusForbidden)
	assertNoIssuance(t, s)
	rec = s.request(t, tokenCheckerA, http.MethodPost, path, actionBody(t, 1, "verified"), "issue")
	assertStatus(t, rec, http.StatusOK)
	app := decodeApp(t, rec)
	if len(calls) != 2 || calls[0].Application != app.Reference || calls[1].Application != app.Reference || calls[1].Actor == calls[0].Actor {
		t.Fatalf("checks: %+v", calls)
	}
	if app.State != StateCompleted || app.Party == "" || app.Taxpayer != nil || app.TaxpayerRef != "" || len(app.TypeRegistrations) != 0 {
		t.Fatalf("bindings: %+v", app)
	}
	pass := app.Pass
	if pass == nil || pass.Party != app.Party || pass.Identifier != "TEMP00000001" || s.pack.TINRule().ValidTIN(pass.Identifier) || pass.State != "live" || pass.Starts != "2026-12-15" || pass.Ends != "2027-01-14" {
		t.Fatalf("pass: %+v", pass)
	}
	if scalarInt(t, s.store, `SELECT count(*) FROM registration_decision WHERE target=$1 AND action='approved' AND actor='principal-checker-a' AND reason='verified'`, app.Reference) != 1 {
		t.Fatal("missing decision")
	}
	if scalarInt(t, s.store, `SELECT count(*) FROM party JOIN trading_pass ON party.reference=trading_pass.party JOIN identity_record i ON i.party=party.reference AND i.state='active' WHERE party.reference=$1`, app.Party) != 1 {
		t.Fatal("missing party/identity/pass")
	}
	if scalarInt(t, s.store, `SELECT (SELECT count(*) FROM taxpayer)+(SELECT count(*) FROM type_registration)+(SELECT next_serial-1 FROM tin_sequence)`) != 0 {
		t.Fatal("created domestic records")
	}
	// Obligations are a later slice. Count actual rows if any such tables exist.
	if _, err := s.store.Exec(t.Context(), `DO $$ DECLARE tab regclass; present boolean; BEGIN
 FOR tab IN SELECT relid FROM pg_stat_user_tables WHERE relname LIKE '%obligation%' LOOP
 EXECUTE format('SELECT EXISTS(SELECT FROM %s)',tab) INTO present;
 IF present THEN RAISE EXCEPTION 'unexpected obligation'; END IF;
 END LOOP; END $$`); err != nil {
		t.Fatal(err)
	}
	assertPassReadBoundary(t, s, app)
}

func assertPassReadBoundary(t *testing.T, s *testServer, app Application) {
	t.Helper()
	for _, tc := range []struct {
		day   string
		state string
	}{{"2027-01-13", "live"}, {"2027-01-14", "expired"}} {
		at, err := time.Parse(time.DateOnly, tc.day)
		if err != nil {
			t.Fatal(err)
		}
		s.svc.clock = clock.NewFixedClock(at)
		read := s.request(t, tokenOwner, http.MethodGet, "/api/v1/registrations/"+app.Reference, "", "")
		assertStatus(t, read, http.StatusOK)
		if got := decodeApp(t, read).Pass; got == nil || got.State != tc.state || got.Identifier != app.Pass.Identifier {
			t.Fatalf("%s: %+v", tc.day, got)
		}
	}
}

func assertNoIssuance(t *testing.T, s *testServer) {
	t.Helper()
	if scalarInt(t, s.store, `SELECT (SELECT count(*) FROM party)+(SELECT count(*) FROM trading_pass)+(SELECT next_serial-1 FROM pass_sequence)`) != 0 {
		t.Fatal("partial issue or consumed serial")
	}
}

func TestR10aLightEntryRefusalsAreAtomic(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, reason string
		mutate       func(map[string]any)
	}{
		{"known_full_party", "known_full_party", func(map[string]any) {}},
		{"absent_trade_intent", "trade_intent_required", func(req map[string]any) { req["profile"].(map[string]any)["export_intent"] = false }},
		{"domestic_selection", "domestic_selection", func(req map[string]any) { req["selections"] = []any{map[string]any{"type": "income_tax"}} }},
		{"ineligible_resident", "ineligible_pass_reason", func(req map[string]any) { req["pass_reason"] = "non_resident" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s := newTestServer(t)
			var before int64
			if tc.name == "known_full_party" {
				ref := completeSubmittedIndividual(t, s)
				assertStatus(t, s.request(t, tokenCheckerA, http.MethodPost, approvePath(ref), approveBody(t, 1), ""), http.StatusOK)
				before = 1
			}
			req := lightEntry()
			tc.mutate(req)
			rec := s.request(t, tokenOther, http.MethodPost, lightPath, mustJSON(t, req), "")
			assertStatus(t, rec, http.StatusUnprocessableEntity)
			if issues := decodeProblem(t, rec).Errors; len(issues) == 0 || issues[0].Reason != tc.reason {
				t.Fatalf("issues: %+v", issues)
			}
			assertLightRefusalAtomic(t, s, before)
		})
	}
}

func assertLightRefusalAtomic(t *testing.T, s *testServer, before int64) {
	t.Helper()
	if scalarInt(t, s.store, `SELECT (SELECT count(*) FROM party_application)+(SELECT count(*) FROM identity_record)+(SELECT count(*) FROM party)+(SELECT count(*) FROM trading_pass)+(SELECT next_serial-1 FROM pass_sequence)`) != 3*before {
		t.Fatal("refusal left partial state")
	}
	if scalarInt(t, s.store, `SELECT count(*) FROM audit_record WHERE actor='principal-other' AND target='light-entry'`) != 1 {
		t.Fatal("missing refusal audit")
	}
	if scalarInt(t, s.store, `SELECT count(*) FROM history_record WHERE actor='principal-other' AND action NOT IN ('protected_read', 'refusal')`) != 0 {
		t.Fatal("rolled back application has history")
	}
}
