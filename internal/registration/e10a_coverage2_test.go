package registration

import (
	"encoding/json"
	"errors"
	"net/http"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

func TestE10aCoverageHydrateAndReadTableFailures(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	app := approveBusiness(t, s, "000000901", "Ada", "Adams", "500000.00", []any{})
	checker := auth.Principal{ID: "principal-checker-a", Roles: []auth.Role{auth.RoleChecker}, Office: "A", Offices: []auth.Office{"A"}}
	owner := auth.Principal{ID: "principal-owner", Roles: []auth.Role{auth.RoleApplicant}}
	ctx := t.Context()

	fail := func(table string, fn func() error) {
		t.Helper()
		renameTable(t, s, table, table+"_e10a_moved")
		defer renameTable(t, s, table+"_e10a_moved", table)
		if err := fn(); err == nil {
			t.Errorf("with %s renamed: error = nil, want error", table)
		}
	}

	// Get hydrates an application for a scoped checker.
	draft := createDraft(t, s, tokenOwner, "individual", "full", validIndividual())
	submitDraft(t, s, tokenOwner, draft.Reference, 1, "")
	for _, table := range []string{
		"history_record", "registration_decision", "party_application_contributor",
		"application_processing_clock",
	} {
		fail(table, func() error {
			_, err := s.svc.Get(ctx, checker, "req-get-"+table, draft.Reference)
			return err
		})
	}

	// OwnProfile hydrates the owner's profile view.
	for _, table := range []string{
		"audit_record", "accreditation_exemption", "filing_signal", "risk_assessment",
	} {
		fail(table, func() error {
			_, err := s.svc.OwnProfile(ctx, owner, "req-own-"+table)
			return err
		})
	}

	// LookupByTIN resolves a scoped checker's taxpayer lookup.
	for _, table := range []string{
		"audit_record", "accreditation_exemption", "filing_signal",
	} {
		fail(table, func() error {
			_, err := s.svc.LookupByTIN(ctx, checker, "req-tin-"+table, app.Taxpayer.TIN)
			return err
		})
	}

	// RequestTaxTypes and ListTypeRegistrations load existing registrations.
	fail("party_profile_version", func() error {
		_, err := s.svc.RequestTaxTypes(ctx, owner, "req-later", app.Taxpayer.TIN,
			RequestTaxTypesRequest{})
		return err
	})
	fail("party", func() error {
		_, err := s.svc.ListTypeRegistrations(ctx, owner, "req-list", app.Taxpayer.TIN)
		return err
	})
}

func TestE10aCoverageSubmitAndFailureAudit(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	ctx := t.Context()
	owner := auth.Principal{ID: "principal-owner", Roles: []auth.Role{auth.RoleApplicant}}
	draft := createDraft(t, s, tokenOwner, "individual", "full", validIndividual())

	// Exercise submission failure branches with renamed tables.
	for _, table := range []string{"registration_decision", "legal_referral", "history_record", "party_application"} {
		renameTable(t, s, table, table+"_e10a_moved")
		_, err := s.svc.Submit(ctx, owner, "req-submit-"+table, draft.Reference, SubmitRequest{Revision: ptrInt(1)})
		renameTable(t, s, table+"_e10a_moved", table)
		if err == nil {
			t.Fatalf("Submit with %s renamed = nil, want error", table)
		}
	}

	// recordDueWorkFailed returns the wrapper error when the audit write fails.
	renameTable(t, s, "history_record", "history_record_e10a_moved")
	err := s.svc.recordDueWorkFailed(ctx, auth.Principal{ID: "principal-service", Roles: []auth.Role{auth.RoleService}, Office: "A"},
		"req-due-fail", purposeTaxpayerStatus, errors.New("cause"))
	renameTable(t, s, "history_record_e10a_moved", "history_record")
	if err == nil {
		t.Fatal("recordDueWorkFailed with renamed history = nil, want error")
	}

	// RunDailyWork error propagation through a missing daily_run_state table.
	clk := useMutableClock(t, s)
	clk.Set(fixedInstant)
	renameTable(t, s, "daily_run_state", "daily_run_state_e10a_moved")
	_, err = s.svc.RunScheduledDaily(ctx, "req-daily-fail")
	renameTable(t, s, "daily_run_state_e10a_moved", "daily_run_state")
	if err == nil {
		t.Fatal("RunScheduledDaily with renamed daily_run_state = nil, want error")
	}

	// authorizeCompulsoryReviewer missing-office and separation branches.
	target := Application{Reference: "draft-1", Office: "A", Owner: "principal-owner", Maker: "principal-maker-a"}
	if err := s.svc.authorizeCompulsoryReviewer(auth.Principal{
		ID: "principal-x", Roles: []auth.Role{auth.RoleChecker}, Office: "Z", Offices: []auth.Office{"Z"},
	}, target, nil); !errors.Is(err, domain.ErrForbidden) {
		t.Fatalf("compulsory reviewer bad office = %v, want forbidden", err)
	}
	if err := s.svc.authorizeCompulsoryReviewer(auth.Principal{
		ID: "principal-owner", Roles: []auth.Role{auth.RoleChecker}, Office: "A", Offices: []auth.Office{"A"},
	}, target, nil); !errors.Is(err, domain.ErrForbidden) {
		t.Fatalf("compulsory reviewer self = %v, want forbidden", err)
	}
}

func checkerPrincipal() auth.Principal {
	return auth.Principal{ID: "principal-checker-a", Roles: []auth.Role{auth.RoleChecker}, Office: "A", Offices: []auth.Office{"A"}}
}

func TestE10aCoverageWithdrawAndReviseAuditFailures(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	ctx := t.Context()
	owner := auth.Principal{ID: "principal-owner", Roles: []auth.Role{auth.RoleApplicant}}
	checker := checkerPrincipal()

	draft := createDraft(t, s, tokenOwner, "individual", "full", validIndividual())
	withTriggerFailure(t, s, "e10a_decision_withdraw", "registration_decision", DecisionWithdrawn, func() {
		_, err := s.svc.Withdraw(ctx, owner, "req-withdraw-dec", draft.Reference, ReasonRequest{Revision: ptrInt(1), Reason: ptrString("stop")})
		if err == nil {
			t.Error("Withdraw with failing decision = nil, want error")
		}
	})
	withTriggerFailure(t, s, "e10a_history_withdraw", "history_record", ActionWithdrawn, func() {
		_, err := s.svc.Withdraw(ctx, owner, "req-withdraw-hist", draft.Reference, ReasonRequest{Revision: ptrInt(1), Reason: ptrString("stop")})
		if err == nil {
			t.Error("Withdraw with failing history = nil, want error")
		}
	})

	draft2 := createDraft(t, s, tokenOwner, "individual", "full", validIndividual())
	withTriggerFailure(t, s, "e10a_decision_revise", "registration_decision", DecisionRevised, func() {
		_, err := s.svc.Revise(ctx, owner, "req-revise-dec", draft2.Reference, ReviseRequest{Revision: ptrInt(1), Profile: json.RawMessage(mustJSON(t, validIndividual())), Reason: ptrString("fix")})
		if err == nil {
			t.Error("Revise with failing decision = nil, want error")
		}
	})
	withTriggerFailure(t, s, "e10a_contributor_revise", "party_application_contributor", "x", func() {
		_ = s.svc
	})

	// Return/reject checker paths through constant tables.
	draft3 := createDraft(t, s, tokenOwner, "individual", "full", validIndividual())
	submitDraft(t, s, tokenOwner, draft3.Reference, 1, "")
	renameTable(t, s, "registration_decision", "registration_decision_e10a_moved")
	_, err := s.svc.Return(ctx, checker, "req-return-dec", draft3.Reference, ReasonRequest{Revision: ptrInt(1), Reason: ptrString("fix")})
	renameTable(t, s, "registration_decision_e10a_moved", "registration_decision")
	if err == nil {
		t.Fatal("Return with renamed decisions = nil, want error")
	}
	renameTable(t, s, "history_record", "history_record_e10a_moved")
	_, err = s.svc.Return(ctx, checker, "req-return-hist", draft3.Reference, ReasonRequest{Revision: ptrInt(1), Reason: ptrString("fix")})
	renameTable(t, s, "history_record_e10a_moved", "history_record")
	if err == nil {
		t.Fatal("Return with renamed history = nil, want error")
	}

	// Missing application load errors.
	if _, err := s.svc.Get(ctx, checker, "req-get-plain", "missing-app"); err == nil {
		t.Fatal("Get missing = nil")
	}
	rec := s.request(t, tokenCheckerA, http.MethodPost, "/api/v1/registrations/"+draft3.Reference+"/approve", "", "")
	if rec.Code < 400 {
		t.Fatalf("approve without body = %d", rec.Code)
	}
}
