package registration

import (
	"encoding/json"
	"net/http"
	"reflect"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/party"
	"github.com/mtjikuzu/civiclevy/internal/protected"
)

const historyDay = "2024-06-30"

func historyAt(t *testing.T, s *testServer, tin string, cutoff time.Time) TaxpayerHistory {
	t.Helper()
	path := "/api/v1/taxpayers/" + tin + "/history?date=" + historyDay + "&recorded_at=" + cutoff.Format(time.RFC3339Nano)
	rec := s.request(t, tokenAuditorA, http.MethodGet, path, "", "")
	assertStatus(t, rec, http.StatusOK)
	var got TaxpayerHistory
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	return got
}

func TestE14oCompanyNameAddressAndYearEndInForce(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	clk := useMutableClock(t, s)
	clk.Set(e2kApprovalInstant(0))
	app := e2kApproveInitial(t, s, "organisation", e2gCompanyProfile("6201", "02-28", "1 Main St"), "2020-01-01")
	for i, change := range []struct{ name, address, yearEnd, day string }{
		{"Juniper", "2 Main St", "12-31", "2022-06-01"},
		{"Cedar", "3 Main St", "03-31", "2025-01-01"},
	} {
		clk.Set(e2kApprovalInstant(i + 1))
		p := e2gCompanyProfile("6201", change.yearEnd, change.address)
		p["registered_name"] = change.name
		e8efAllowCompany(s, "00001234", change.name)
		ref := e2gCompanyAmendment(t, s, p)
		e2kApproveAmendment(t, s, ref, change.day)
	}
	got := historyAt(t, s, app.Taxpayer.TIN, clk.Now())
	if got.Revision != 2 || stringValue(got.Profile.RegisteredName) != "Juniper" || stringValue(got.Profile.FinancialYearEnd) != "12-31" {
		t.Fatal("expected company revision 2 including its name and year end")
	}
	e2kAssertAddress(t, got.Profile, "2 Main St")
}

func TestE14oBackdatedCorrectionPreservesBankOwnershipAndTypeVersions(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	clk := useMutableClock(t, s)
	profile := e2gCompanyProfile("6201", "02-28", "1 Main St")
	profile["annual_turnover"] = "500000.00"
	app := e2kApproveInitial(t, s, "organisation", profile, "2020-01-01")
	tin := app.Taxpayer.TIN
	clk.Set(e2kApprovalInstant(2))
	req := s.request(t, tokenMakerA, http.MethodPost, laterTaxTypesPath(tin), mustJSON(t, map[string]any{
		"selections": []any{map[string]any{"type": "vat"}}, "compulsory": e6aCompulsory(e6aEvidence, "2024-06-01")}), "")
	assertStatus(t, req, http.StatusOK)
	reg := decodeTypeBatch(t, req).Registrations[0]
	approved := s.request(t, tokenCheckerA, http.MethodPost, typeActionPath(tin, reg.Reference, "approve"), approveBody(t, 1), "")
	assertStatus(t, approved, http.StatusOK)
	vat := decodeTypeRegistration(t, approved)
	clk.Set(e2kApprovalInstant(10))
	profile["financial_year_end"] = "12-31"
	ref := e2gCompanyAmendment(t, s, profile)
	e2kApproveAmendment(t, s, ref, historyDay)
	if early := historyAt(t, s, tin, e2kApprovalInstant(1)); len(early.Registrations) != 0 {
		t.Fatal("activation leaked before approval")
	}
	before := historyAt(t, s, tin, clk.Now().Add(-time.Microsecond))
	after := historyAt(t, s, tin, clk.Now())
	if stringValue(before.Profile.FinancialYearEnd) != "02-28" || stringValue(after.Profile.FinancialYearEnd) != "12-31" {
		t.Fatal("correction not bounded by recording cutoff")
	}
	if before.BankRevision != 1 || after.BankRevision != 1 || stringValue(before.Profile.BankReference) != protected.LastFour("BANK00000003") || stringValue(before.Profile.BankReference) != stringValue(after.Profile.BankReference) {
		t.Fatal("bank version changed")
	}
	if before.Ownership == nil || before.Ownership.Version != 1 || len(before.Ownership.Parties) != 2 || !reflect.DeepEqual(before.Ownership, after.Ownership) {
		t.Fatal("ownership version changed")
	}
	if len(before.Registrations) != 1 || before.Registrations[0].Reference != vat.Reference || before.Registrations[0].Revision != vat.Revision || !reflect.DeepEqual(before.Registrations, after.Registrations) {
		t.Fatal("type version changed")
	}
}

func TestE14oCurrentScopeAndAudit(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	app := e7bApproveOrganisation(t, s, validOrganisation())
	path := "/api/v1/taxpayers/" + app.Taxpayer.TIN + "/history"
	for _, tc := range []struct {
		id, token, path string
		status          int
	}{
		{"allowed", tokenCheckerA, path, http.StatusOK},
		{"office", tokenCheckerB, path, http.StatusNotFound},
		{"role", tokenOwner, path, http.StatusForbidden},
		{"unknown-date", tokenAuditorA, path + "?date=2000-01-01", http.StatusNotFound},
		{"bad-date", tokenAuditorA, path + "?date=wrong", http.StatusUnprocessableEntity},
		{"bad-cutoff", tokenAuditorA, path + "?recorded_at=wrong", http.StatusUnprocessableEntity},
		{"bad-tin", tokenAuditorA, "/api/v1/taxpayers/invalid/history", http.StatusUnprocessableEntity},
	} {
		t.Run(tc.id, func(t *testing.T) {
			t.Parallel()
			id := "history-" + tc.id
			rec := r13aRequest(t, s, tc.token, http.MethodGet, tc.path, "", id)
			if rec.Header().Get("Cache-Control") != "no-store" {
				t.Fatal("history response permits caching")
			}
			assertStatus(t, rec, tc.status)
			event := r13aEvent(t, s, id)
			want := "refusal"
			if tc.status == http.StatusOK {
				want = "protected_read"
			}
			if event.action != want || event.purpose != "read_history" {
				t.Fatalf("audit action %s purpose %s", event.action, event.purpose)
			}
			r13aAssertNoText(t, rec.Body.String()+r13aRowText(t, s, event.id), "Example Holdings Ltd", "BANK00000003", "Example Manager", "office@example.test")
		})
	}
}

func TestE14oIndependentOwnershipCutoffAndDatedInterests(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	clk := useMutableClock(t, s)
	app := e7bApproveOrganisation(t, s, validOrganisation())
	tin := app.Taxpayer.TIN
	clk.Set(e2kApprovalInstant(5))
	e7dDeclare(t, s, tin, []any{
		map[string]any{"role": "shareholder", "full_name": "June Winter", "ownership_percent": "40", "effective_start": "2026-12-15"},
		map[string]any{"role": "shareholder", "full_name": "May Spring", "ownership_percent": "10", "effective_end": "2026-12-15"},
	})
	for i, cutoff := range []string{fixedInstant.Format(time.RFC3339), clk.Now().Format(time.RFC3339)} {
		h, err := s.svc.TaxpayerHistoryAsOf(t.Context(), testPrincipal(t, tokenAuditorA), "ownership-history", tin, "2026-12-15", cutoff)
		if err != nil {
			t.Fatal(err)
		}
		if h.Ownership == nil || h.Ownership.Version != i+1 || len(h.Ownership.Parties) != i+2 {
			t.Fatalf("wrong ownership version or members for %s", cutoff)
		}
		if i == 1 && h.Ownership.Parties[0].FullName != "June W." {
			t.Fatal("wrong effective shareholder")
		}
	}
}

func TestE14oDatedProfileMembers(t *testing.T) {
	t.Parallel()
	h := TaxpayerHistory{Date: historyDay}
	h.Profile.Branches = []party.Branch{{OpeningDate: historyDay, Reference: "open"}, {ClosingDate: historyDay}, {OpeningDate: "2025-01-01"}}
	h.Profile.TaxResidencies = []party.TaxResidency{{EffectiveStart: historyDay, Country: "AWAY"}, {EffectiveEnd: historyDay}}
	h.Profile.Relationships = []party.Relationship{{EffectiveStart: "2020-01-01", EffectiveEnd: historyDay}, {Kind: "parent", EffectiveStart: historyDay}}
	h.projectForStaff()
	p := h.Profile
	if len(p.Branches) != 1 || p.Branches[0].Reference != "open" || len(p.TaxResidencies) != 1 || p.TaxResidencies[0].Country != "AWAY" || len(p.Relationships) != 1 || p.Relationships[0].Kind != "parent" {
		t.Fatal("expected only members in force at inclusive start, exclusive end")
	}
}

func TestE14oSameDayClosureOnlyAfterRecording(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	clk := useMutableClock(t, s)
	app := approveBusiness(t, s, "000000096", "Xena", "Xray", "500000.00", []any{})
	tin := app.Taxpayer.TIN
	today := fixedInstant.Format(time.DateOnly)
	reg := activateTypes(t, s, tin, today, "income_tax")["income_tax"]
	clk.Set(e2kApprovalInstant(5))
	proposeAndApproveStatus(t, s, tin, reg.Reference, TypeStatusProposalClose, "same day cessation", map[string]any{"supporting_reference": "CEASE-SAME-DAY", "event_date": today})
	actor := testPrincipal(t, tokenCheckerA)
	early, err := s.svc.TaxpayerHistoryAsOf(t.Context(), actor, "before-close", tin, today, fixedInstant.Format(time.RFC3339))
	if err != nil || len(early.Registrations) != 1 || early.Registrations[0].State != TypeRegistrationStateActive || early.Registrations[0].FIN != reg.FIN || early.Ownership != nil {
		t.Fatalf("earlier membership lost: %v", err)
	}
	late, err := s.svc.TaxpayerHistoryAsOf(t.Context(), actor, "after-close", tin, today, "")
	if err != nil || len(late.Registrations) != 0 {
		t.Fatalf("closure day must be excluded: %v", err)
	}
}

func TestE14oAuditFailureWithholdsSnapshot(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	app := e7bApproveOrganisation(t, s, validOrganisation())
	installR7bTriggerFailure(t, s, "fail_history_read", "audit_record", "protected_read")
	rec := r13aRequest(t, s, tokenCheckerA, http.MethodGet, "/api/v1/taxpayers/"+app.Taxpayer.TIN+"/history", "", "history-failed")
	assertStatus(t, rec, http.StatusInternalServerError)
	r13aAssertNoText(t, rec.Body.String(), app.Party, app.Taxpayer.TIN, "Example", "BANK")
	r13aAssertAuditCount(t, s, "history-failed", 0)
}
