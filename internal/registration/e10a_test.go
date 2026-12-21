package registration

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"
)

func e10aMissionProfile() map[string]any {
	profile := validOrganisation()
	profile["subtype"] = "mission"
	profile["legal_form"] = "mission"
	delete(profile, "ownership")
	profile["accreditation_number"] = "FA-2026-0042"
	profile["accreditation_valid_from"] = "2026-05-01"
	profile["accreditation_valid_until"] = "2026-08-01"
	profile["exemption_scope"] = "income_tax"
	return profile
}

func e10aApproveMission(t *testing.T, s *testServer) Application {
	t.Helper()
	draft := createDraft(t, s, tokenOwner, "organisation", "full", e10aMissionProfile())
	assertStatus(t, submitDraft(t, s, tokenOwner, draft.Reference, 1, ""), http.StatusOK)
	rec := s.request(t, tokenCheckerA, http.MethodPost, approvePath(draft.Reference),
		reviewApproveBody(t, 1), "")
	assertStatus(t, rec, http.StatusOK)
	app := decodeApp(t, rec)
	if app.State != StateCompleted || app.Party == "" {
		t.Fatalf("approved mission = %+v", app)
	}
	return app
}

func e10aRunDueWorkHTTP(t *testing.T, s *testServer, requestID string) DueWorkResult {
	t.Helper()
	rec := s.request(t, tokenService, http.MethodPost, "/api/v1/due-work",
		mustJSON(t, map[string]any{"date": fixedInstant.Format("2006-01-02")}), requestID)
	assertStatus(t, rec, http.StatusOK)
	var result DueWorkResult
	if err := json.Unmarshal(rec.Body.Bytes(), &result); err != nil {
		t.Fatalf("decode due work: %v", err)
	}
	return result
}

func TestE10aCase1ApprovedMissionStoresDatesAndSuppressesIncomeFilingSignal(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	clk := useMutableClock(t, s)
	clk.Set(time.Date(2026, 5, 1, 9, 0, 0, 0, time.UTC))
	app := e10aApproveMission(t, s)

	rec := s.request(t, tokenOwner, http.MethodGet, "/api/v1/profile", "", "")
	assertStatus(t, rec, http.StatusOK)
	view := decodeView(t, rec)
	if view.Accreditation == nil {
		t.Fatalf("profile view missing accreditation: %s", rec.Body.String())
	}
	if view.Accreditation.ValidStart != "2026-05-01" || view.Accreditation.ValidEnd != "2026-08-01" {
		t.Fatalf("accreditation dates = %+v, want 2026-05-01..2026-08-01", view.Accreditation)
	}
	if view.Accreditation.State != accreditationStateActive || view.Accreditation.ExemptionScope != "income_tax" {
		t.Fatalf("accreditation = %+v, want active income_tax exemption", view.Accreditation)
	}
	if len(view.FilingSignals) != 1 || view.FilingSignals[0].TaxType != "income_tax" ||
		view.FilingSignals[0].State != FilingSignalSuppressed {
		t.Fatalf("filing signals = %+v, want suppressed income_tax", view.FilingSignals)
	}
	if got := scalarString(t, s.store,
		`SELECT to_char(valid_start, 'YYYY-MM-DD') || '..' || to_char(valid_end, 'YYYY-MM-DD') || ':' || state
		 FROM accreditation_exemption WHERE party = $1`, app.Party); got != "2026-05-01..2026-08-01:active" {
		t.Fatalf("stored accreditation = %q, want fresh active window", got)
	}
}

func TestE10aCase2DailyExpirySuspendsExemptionAndRaisesOneOfficerTask(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	clk := useMutableClock(t, s)
	clk.Set(time.Date(2026, 5, 1, 9, 0, 0, 0, time.UTC))
	app := e10aApproveMission(t, s)
	clk.Set(time.Date(2026, 8, 1, 9, 0, 0, 0, time.UTC))

	first := e10aRunDueWorkHTTP(t, s, "")
	second := e10aRunDueWorkHTTP(t, s, "")
	if first.AccreditationExemptionsSuspended != 1 || first.AccreditationReviewTasksCreated != 1 {
		t.Fatalf("first daily run = %+v, want one suspension and one review task", first)
	}
	if second.AccreditationExemptionsSuspended != 0 || second.AccreditationReviewTasksCreated != 0 {
		t.Fatalf("second daily run = %+v, want no duplicates", second)
	}
	rec := s.request(t, tokenOwner, http.MethodGet, "/api/v1/profile", "", "")
	assertStatus(t, rec, http.StatusOK)
	view := decodeView(t, rec)
	if view.Accreditation == nil || view.Accreditation.State != accreditationStateSuspend ||
		view.Accreditation.SuspendedAt == nil ||
		!view.Accreditation.SuspendedAt.Equal(time.Date(2026, 8, 1, 9, 0, 0, 0, time.UTC)) {
		t.Fatalf("accreditation after expiry = %+v, want suspended at expiry instant", view.Accreditation)
	}
	if len(view.FilingSignals) != 1 || view.FilingSignals[0].State != FilingSignalActive {
		t.Fatalf("filing signals after expiry = %+v, want restored active income_tax", view.FilingSignals)
	}
	if got := scalarInt(t, s.store,
		`SELECT count(*) FROM task_notice WHERE case_ref = $1 AND destination = $2 AND action = $3`,
		"acc-expiry-"+scalarString(t, s.store,
			`SELECT reference FROM accreditation_exemption WHERE party = $1`, app.Party),
		AccreditationDestinationCaseOfficer, AccreditationTaskActionExpiryReview); got != 1 {
		t.Fatalf("officer review tasks = %d, want 1", got)
	}
	if got := scalarInt(t, s.store,
		`SELECT count(*) FROM history_record WHERE target = $1 AND action = $2`,
		app.Party, ActionAccreditationSuspension); got != 1 {
		t.Fatalf("suspension history rows = %d, want 1", got)
	}
}

func TestE10aValidationRejectsIncompleteOrInvalidAccreditation(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	for name, mutate := range map[string]func(map[string]any){
		"missing number": func(p map[string]any) { p["accreditation_number"] = "" },
		"invalid start":  func(p map[string]any) { p["accreditation_valid_from"] = "2026-13-01" },
		"end before start": func(p map[string]any) {
			p["accreditation_valid_until"] = "2026-04-01"
		},
		"unknown scope": func(p map[string]any) { p["exemption_scope"] = "treaty_rights" },
		"no policy": func(p map[string]any) {
			p["subtype"] = "private_company"
			p["legal_form"] = "private_company"
		},
	} {
		profile := e10aMissionProfile()
		mutate(profile)
		rec := s.request(t, tokenOwner, http.MethodPost, "/api/v1/parties/drafts",
			createBody(t, "organisation", "full", profile), "")
		if rec.Code != http.StatusUnprocessableEntity {
			t.Fatalf("%s: status = %d, want 422; body=%s", name, rec.Code, rec.Body.String())
		}
		if !strings.Contains(rec.Body.String(), "/profile/") {
			t.Fatalf("%s: problem body missing profile pointer: %s", name, rec.Body.String())
		}
	}
}
