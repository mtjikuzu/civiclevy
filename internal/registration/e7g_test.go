package registration

import (
	"net/http"
	"strings"
	"testing"
)

func branchCompany() (map[string]any, []map[string]any) {
	p := validOrganisation()
	b := []map[string]any{e7aBranch(0), e7aBranch(1), e7aBranch(2)}
	b[1]["establishment_category"] = "outlet"
	p["branches"] = b
	return p, b
}

func TestE7gMainSwitchPreservesEarlierRevision(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	p, b := branchCompany()
	app := approveBranchCompany(t, s, p)
	b[0]["main"], b[1]["main"] = false, true
	b[0], b[1] = b[1], b[0]
	e7aApproveAmendment(t, s, p, app.Party)
	for i, want := range []string{"BR1", "BR2"} {
		got := scalarString(t, s.store, `SELECT string_agg(b->>'reference', ',') FROM party_profile_version,
 jsonb_array_elements(profile->'branches') b WHERE party=$1 AND revision=$2 AND (b->>'main')::boolean`, app.Party, i+1)
		if got != want {
			t.Fatalf("revision %d main = %s, want %s", i+1, got, want)
		}
	}
	requireRows(t, s, "stored revisions", 2, `SELECT count(*) FROM party_profile_version WHERE party=$1`, app.Party)
	requireRows(t, s, "exactly one main branch on each revision", 2, `SELECT count(*) FROM party_profile_version v WHERE party=$1 AND (SELECT count(*) FROM jsonb_array_elements(v.profile->'branches') b WHERE (b->>'main')::boolean) = 1`, app.Party)
	requireRows(t, s, "three branch references on the new revision", 3, `SELECT jsonb_array_length(profile->'branches') FROM party_profile_version WHERE party=$1 AND revision=2`, app.Party)
}

func refuseBranchChange(t *testing.T, s *testServer, p map[string]any, field string) {
	t.Helper()
	const refusals = `SELECT count(*) FROM audit_record WHERE action='refusal' AND outcome='failed' AND reason='validation_failed' AND actor='principal-owner'`
	const versions = `SELECT count(*) FROM party_profile_version`
	const drafts = `SELECT count(*) FROM party_application`
	beforeRefusals, beforeVersions, beforeDrafts := scalarInt(t, s.store, refusals), scalarInt(t, s.store, versions), scalarInt(t, s.store, drafts)
	rec := s.request(t, tokenOwner, http.MethodPost, "/api/v1/parties/drafts", createBody(t, "organisation", PurposeProfileAmendment, p), "")
	assertStatus(t, rec, http.StatusUnprocessableEntity)
	if !strings.Contains(rec.Body.String(), "/profile/branches"+field) {
		t.Fatal(rec.Body.String())
	}
	// The refusal is audited and leaves no amendment draft or profile revision.
	requireRows(t, s, "refusal audit rows", beforeRefusals+1, refusals)
	requireRows(t, s, "stored profile revisions", beforeVersions, versions)
	requireRows(t, s, "stored applications", beforeDrafts, drafts)
}

func TestE7gClosureRequiresLaterDateAndReason(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	p, b := branchCompany()
	approveBranchCompany(t, s, p)
	b[1]["closing_reason"] = "Relocated"
	for _, date := range []string{"2025-02-28", "2025-03-01"} {
		b[1]["closing_date"] = date
		refuseBranchChange(t, s, p, "/1/closing_date")
	}
	b[1]["closing_date"] = "2025-03-02"
	delete(b[1], "closing_reason")
	refuseBranchChange(t, s, p, "/1/closing_reason")
}

func TestE7gMainCannotCloseOrDisappearUntilReplaced(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	p, b := branchCompany()
	app := approveBranchCompany(t, s, p)
	delete(p, "branches")
	refuseBranchChange(t, s, p, "")
	p["branches"] = b
	b[0]["closing_date"], b[0]["closing_reason"] = "2025-03-02", "Relocated"
	refuseBranchChange(t, s, p, "/0/main")
	b[0]["main"], b[1]["main"] = false, true
	e7aApproveAmendment(t, s, p, app.Party)
	delete(b[0], "closing_date")
	delete(b[0], "closing_reason")
	refuseBranchChange(t, s, p, "/0/reopening_reason")
	b[0]["reopening_reason"] = "Returned"
	e7aApproveAmendment(t, s, p, app.Party)
}

func TestE7gRetiredReferenceCannotBeReassigned(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	p, b := branchCompany()
	app := approveBranchCompany(t, s, p)
	b[1]["main"] = true
	p["branches"] = b[1:]
	e7aApproveAmendment(t, s, p, app.Party)
	p["branches"] = append(b[1:], e7aBranch(4))
	e7aApproveAmendment(t, s, p, app.Party)
	b[0]["main"] = false
	p["branches"] = b
	refuseBranchChange(t, s, p, "")
}
