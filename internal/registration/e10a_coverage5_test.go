package registration

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/party"
)

func TestE10aCoverageApprovalAccreditationAndRiskFailures(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)

	// Approval of an accredited mission fails when the accreditation insert fails.
	draft := createDraft(t, s, tokenOwner, "organisation", "full", e10aMissionProfile())
	assertStatus(t, submitDraft(t, s, tokenOwner, draft.Reference, 1, ""), http.StatusOK)
	renameTable(t, s, "accreditation_exemption", "accreditation_exemption_e10a_moved")
	rec := s.request(t, tokenCheckerA, http.MethodPost, approvePath(draft.Reference), reviewApproveBody(t, 1), "")
	renameTable(t, s, "accreditation_exemption_e10a_moved", "accreditation_exemption")
	if rec.Code < 400 {
		t.Fatalf("approve with accreditation insert failure = %d, want error", rec.Code)
	}

	// Approval fails when the final risk assessment cannot be persisted.
	draft2 := createDraft(t, s, tokenOwner, "individual", "full", validIndividual())
	assertStatus(t, submitDraft(t, s, tokenOwner, draft2.Reference, 1, ""), http.StatusOK)
	renameTable(t, s, "risk_assessment", "risk_assessment_e10a_moved")
	rec = s.request(t, tokenCheckerA, http.MethodPost, approvePath(draft2.Reference), reviewApproveBody(t, 1), "")
	renameTable(t, s, "risk_assessment_e10a_moved", "risk_assessment")
	if rec.Code < 400 {
		t.Fatalf("approve with risk assessment failure = %d, want error", rec.Code)
	}
}

func TestE10aCoverageCompulsoryReviewerSeparationAndProfileViewFailures(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	app := approveBusiness(t, s, "000000921", "Nia", "Nolan", "500000.00", []any{})
	reviewer := auth.Principal{ID: "principal-checker-a", Roles: []auth.Role{auth.RoleChecker}, Office: "A", Offices: []auth.Office{"A"}}

	// A contributing checker cannot review the compulsory application.
	if err := s.svc.authorizeCompulsoryReviewer(reviewer, app, []domain.PrincipalID{"principal-checker-a"}); err == nil {
		t.Fatal("contributor compulsory reviewer accepted")
	}

	partyInfo := partyRecord{Reference: app.Party, Revision: app.PriorPartyRevision + 1, Office: "A"}
	taxpayer := TaxpayerSummary{Reference: app.Taxpayer.Reference, Party: app.Party}
	var profile party.Profile

	// profileViewFromTx surfaces risk delivery and terminal archive load failures.
	for _, table := range []string{"review_delivery", "taxpayer"} {
		renameTable(t, s, table, table+"_e10a_moved")
		err := s.store.WithTx(t.Context(), func(ctx context.Context, tx pgx.Tx) error {
			_, err := s.svc.profileViewFromTx(ctx, tx, partyInfo, taxpayer, profile, false)
			return err
		})
		renameTable(t, s, table+"_e10a_moved", table)
		if err == nil {
			t.Errorf("profileViewFromTx with %s renamed = nil error", table)
		}
	}
}

func TestE10aCoverageEvaluateChecksGuards(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	if _, err := s.svc.evaluateChecks(t.Context(), nil,
		Application{Reference: "app-1", Office: "A", Revision: 1, State: StateDraft}, "actor", "req"); err == nil {
		t.Fatal("evaluateChecks without tx = nil error")
	}

	// A nil gate falls back to NoChecks and an empty PackVersion falls back to
	// the pack edition.
	s.svc.gate = nil
	app := Application{Reference: "app-1", Office: "A", Revision: 1, State: StateDraft, Kind: "individual", Profile: validIndividualProfile(t)}
	err := s.store.WithTx(t.Context(), func(ctx context.Context, tx pgx.Tx) error {
		_, err := s.svc.evaluateChecks(ctx, tx, app, "actor", "req")
		return err
	})
	if err == nil {
		t.Fatal("evaluateChecks draft application = nil error")
	}
}

func validIndividualProfile(t *testing.T) party.Profile {
	t.Helper()
	var p party.Profile
	if err := json.Unmarshal([]byte(mustJSON(t, validIndividual())), &p); err != nil {
		return party.Profile{}
	}
	return p
}
