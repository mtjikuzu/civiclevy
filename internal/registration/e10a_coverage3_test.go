package registration

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/party"
)

func TestE10aCoverageApprovalAndAmendmentErrorBranches(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	app := approveBusiness(t, s, "000000911", "Nia", "Nolan", "500000.00", []any{})

	// Direct DB helper error paths over closed store.
	closed := newTestServer(t)
	closed.store.Close()
	if _, _, err := loadApplication(t.Context(), closed.store, "x", false); err == nil {
		t.Fatal("loadApplication closed = nil")
	}

	// Approve flow failure branches via renamed tables and decision triggers.
	for _, tc := range []struct {
		table string
	}{
		{"type_registration"}, {"type_registration_contributor"},
		{"registration_decision"}, {"history_record"},
	} {
		draft := createDraft(t, s, tokenOwner, "individual", "full", validIndividual())
		if rec := submitDraft(t, s, tokenOwner, draft.Reference, 1, ""); rec.Code != http.StatusOK {
			continue
		}
		renameTable(t, s, tc.table, tc.table+"_e10a_moved")
		rec := s.request(t, tokenCheckerA, http.MethodPost, approvePath(draft.Reference), reviewApproveBody(t, 1), "")
		renameTable(t, s, tc.table+"_e10a_moved", tc.table)
		if rec.Code < 400 {
			t.Errorf("approve with %s renamed = %d, want error", tc.table, rec.Code)
		}
	}

	// Revise/Withdraw/Return failure branches on table renames.
	for _, tc := range []struct {
		table string
		op    func() error
	}{
		{"party_application", func() error {
			ref := mustDraft(t, s).Reference
			renameTable(t, s, "party_application", "party_application_e10a_moved")
			_, err := s.svc.Revise(t.Context(), authOwner(), "req-revise-app", ref,
				ReviseRequest{Revision: ptrInt(1), Profile: json.RawMessage(mustJSON(t, validIndividual())), Reason: ptrString("fix")})
			renameTable(t, s, "party_application_e10a_moved", "party_application")
			return err
		}},
		{"party_application_version", func() error {
			ref := mustDraft(t, s).Reference
			renameTable(t, s, "party_application_version", "party_application_version_e10a_moved")
			_, err := s.svc.Revise(t.Context(), authOwner(), "req-revise-ver", ref,
				ReviseRequest{Revision: ptrInt(1), Profile: json.RawMessage(mustJSON(t, validIndividual())), Reason: ptrString("fix")})
			renameTable(t, s, "party_application_version_e10a_moved", "party_application_version")
			return err
		}},
		{"taxpayer", func() error {
			_, err := s.svc.EvaluateTaxChoices(t.Context(), authOwner(), "req-tax-taxpayer", app.Taxpayer.TIN,
				EvaluateSelectionsRequest{})
			return err
		}},
	} {
		var err error
		if tc.table != "party_application" && tc.table != "party_application_version" {
			renameTable(t, s, tc.table, tc.table+"_e10a_moved")
			err = tc.op()
			renameTable(t, s, tc.table+"_e10a_moved", tc.table)
		} else {
			err = tc.op()
		}
		if err == nil {
			t.Errorf("operation with %s renamed = nil, want error", tc.table)
		}
	}

	// Missing application paths loadForWrite/loadForChecker.
	if err := s.store.WithTx(t.Context(), func(ctx context.Context, tx pgx.Tx) error {
		if _, err := s.svc.loadForWrite(ctx, tx, authOwner(), "missing-ref"); err == nil {
			t.Error("loadForWrite missing = nil")
		}
		if _, _, err := s.svc.loadForChecker(ctx, tx, checkerPrincipal(), "missing-ref"); err == nil {
			t.Error("loadForChecker missing = nil")
		}
		if _, err := s.svc.loadForWrite(ctx, tx, authOwner(), app.Party); err == nil {
			t.Error("loadForWrite non-application = nil")
		}
		return nil
	}); err != nil {
		t.Fatalf("tx: %v", err)
	}
}

func authOwner() auth.Principal {
	return auth.Principal{ID: "principal-owner", Roles: []auth.Role{auth.RoleApplicant}}
}

func mustDraft(t *testing.T, s *testServer) party.Draft {
	t.Helper()
	return createDraft(t, s, tokenOwner, "individual", "full", validIndividual())
}
