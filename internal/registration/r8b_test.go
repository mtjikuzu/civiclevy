package registration

import (
	"encoding/json"
	"net/http"
	"strconv"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/countrypack"
)

func microInformalProfile() map[string]any {
	profile := individualWith("000000011", "Grace", "Hopper")
	profile["primary_sector"] = "6201"
	profile["annual_turnover"] = "50000.00"
	profile["employee_count"] = 0
	profile["import_intent"] = false
	profile["export_intent"] = false
	profile["expected_refund"] = "0.00"
	profile["declared_net_assets"] = "0.00"
	profile["informal_activity"] = true
	return profile
}

func completeIndividualProfile(t *testing.T, s *testServer, profile map[string]any) Application {
	t.Helper()
	draft := createDraft(t, s, tokenOwner, "individual", "full", profile)
	assertStatus(t, submitDraft(t, s, tokenOwner, draft.Reference, 1, ""), http.StatusOK)
	rec := s.request(t, tokenCheckerA, http.MethodPost, approvePath(draft.Reference), reviewApproveBody(t, 1), "")
	assertStatus(t, rec, http.StatusOK)
	approved := decodeApp(t, rec)
	if approved.State != StateCompleted || approved.Party == "" || approved.Taxpayer == nil {
		t.Fatalf("completed application = %+v", approved)
	}
	return approved
}

func segmentationPath(tin string) string {
	return "/api/v1/taxpayers/" + tin + "/segmentation"
}

func segmentationRevisionPath(tin string, revision int) string {
	return segmentationPath(tin) + "/" + strconv.Itoa(revision)
}

func segmentationHasReason(reasons []string, want string) bool {
	for _, reason := range reasons {
		if reason == want {
			return true
		}
	}
	return false
}

func readSegmentationView(t *testing.T, s *testServer, token, tin string) SegmentationView {
	t.Helper()
	rec := s.request(t, token, http.MethodGet, segmentationPath(tin), "", "")
	assertStatus(t, rec, http.StatusOK)
	var view SegmentationView
	if err := json.Unmarshal(rec.Body.Bytes(), &view); err != nil {
		t.Fatalf("decode segmentation view %q: %v", rec.Body.String(), err)
	}
	return view
}

func readSegmentationRecord(t *testing.T, s *testServer, token, tin string, revision int) SegmentationRecord {
	t.Helper()
	rec := s.request(t, token, http.MethodGet, segmentationRevisionPath(tin, revision), "", "")
	assertStatus(t, rec, http.StatusOK)
	var record SegmentationRecord
	if err := json.Unmarshal(rec.Body.Bytes(), &record); err != nil {
		t.Fatalf("decode segmentation record %q: %v", rec.Body.String(), err)
	}
	return record
}

func TestR8bApprovedTurnoverChangeKeepsBothRevisionsExplainable(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	e2mForceReview(s)
	approved := completeIndividualProfile(t, s, microInformalProfile())
	tin := approved.Taxpayer.TIN

	before := readSegmentationView(t, s, tokenAuditorA, tin)
	r8bAssertInitialSegmentation(t, s, before, approved)

	amended := microInformalProfile()
	amended["annual_turnover"] = "10000000.00"
	amendment := createDraft(t, s, tokenOwner, "individual", "profile_amendment", amended)
	assertStatus(t, submitDraft(t, s, tokenOwner, amendment.Reference, 1, ""), http.StatusOK)
	approveRec := s.request(t, tokenCheckerA, http.MethodPost, approvePath(amendment.Reference), reviewApproveBody(t, 1), "")
	assertStatus(t, approveRec, http.StatusOK)

	after := readSegmentationView(t, s, tokenMakerA, tin)
	r8bAssertLargeSegmentation(t, s, after)
	r8bAssertDecisionHistory(t, after, approved.Reference, amendment.Reference)
	r8bAssertRevisionExplanations(t, s, tin)
	r8bAssertStoredDecisions(t, s, approved.Party)
}

func r8bAssertInitialSegmentation(t *testing.T, s *testServer, before SegmentationView, approved Application) {
	t.Helper()
	if before.Party != approved.Party || before.ProfileRevision != 1 ||
		before.Current.ProfileRevision != 1 ||
		before.Current.Outcome != countrypack.SegmentationOutcomeClassified ||
		before.Current.Size != countrypack.SizeMicro || before.Current.ServiceGroup != countrypack.ServiceGroupInformal {
		t.Fatalf("initial segmentation = %+v", before)
	}
	if before.Current.PackVersion != s.pack.Edition || len(before.History) != 1 {
		t.Fatalf("initial segmentation explanation = %+v", before.Current)
	}
	if len(before.Current.Reasons) == 0 || before.Current.ServiceGroupDecision.RuleID != countrypack.ServiceGroupRuleInformal {
		t.Fatalf("initial segmentation reasons = %+v", before.Current)
	}
}

func r8bAssertLargeSegmentation(t *testing.T, s *testServer, after SegmentationView) {
	t.Helper()
	if after.ProfileRevision != 2 || after.Current.ProfileRevision != 2 ||
		after.Current.Size != countrypack.SizeLarge || after.Current.ServiceGroup != countrypack.ServiceGroupLarge {
		t.Fatalf("segmentation after approved turnover change = %+v", after)
	}
	if after.Current.PackVersion != s.pack.Edition ||
		!segmentationHasReason(after.Current.Reasons, countrypack.ReasonTurnoverAtOrAboveLarge) ||
		!segmentationHasReason(after.Current.Reasons, countrypack.ReasonServiceGroupLarge) {
		t.Fatalf("large segmentation explanation = %+v", after.Current)
	}
}

func r8bAssertDecisionHistory(t *testing.T, after SegmentationView, firstApplication, secondApplication string) {
	t.Helper()
	if len(after.History) != 2 {
		t.Fatalf("segmentation history = %+v", after.History)
	}
	first, second := after.History[0], after.History[1]
	if first.ProfileRevision != 1 || first.Size != countrypack.SizeMicro || first.ServiceGroup != countrypack.ServiceGroupInformal {
		t.Fatalf("preserved first decision = %+v", first)
	}
	if second.ProfileRevision != 2 || second.Size != countrypack.SizeLarge || second.ServiceGroup != countrypack.ServiceGroupLarge {
		t.Fatalf("second decision = %+v", second)
	}
	if first.Application != firstApplication || second.Application != secondApplication {
		t.Fatalf("decision applications = %q / %q", first.Application, second.Application)
	}
}

func r8bAssertRevisionExplanations(t *testing.T, s *testServer, tin string) {
	t.Helper()
	revised := readSegmentationRecord(t, s, tokenAuditorA, tin, 1)
	if revised.ProfileRevision != 1 || revised.Size != countrypack.SizeMicro ||
		revised.ServiceGroup != countrypack.ServiceGroupInformal || len(revised.Reasons) == 0 {
		t.Fatalf("explanation for input revision 1 = %+v", revised)
	}
	latest := readSegmentationRecord(t, s, tokenAuditorA, tin, 2)
	if latest.ProfileRevision != 2 || latest.Size != countrypack.SizeLarge ||
		latest.ServiceGroup != countrypack.ServiceGroupLarge {
		t.Fatalf("explanation for input revision 2 = %+v", latest)
	}
}

func r8bAssertStoredDecisions(t *testing.T, s *testServer, party string) {
	t.Helper()
	if got := scalarInt(t, s.store, `SELECT count(*) FROM segmentation_decision WHERE party = $1`, party); got != 2 {
		t.Fatalf("stored segmentation decisions = %d, want 2", got)
	}
	if got := scalarString(t, s.store, `SELECT size FROM segmentation_decision WHERE party = $1 AND profile_revision = 1`, party); got != countrypack.SizeMicro {
		t.Fatalf("preserved stored size at revision 1 = %q", got)
	}
	if got := scalarString(t, s.store, `SELECT service_group FROM segmentation_decision WHERE party = $1 AND profile_revision = 2`, party); got != countrypack.ServiceGroupLarge {
		t.Fatalf("stored service group at revision 2 = %q", got)
	}
}

func TestR8bUnapprovedEditDoesNotChangeCurrentGroup(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	e2mForceReview(s)
	approved := completeIndividualProfile(t, s, microInformalProfile())
	tin := approved.Taxpayer.TIN

	amended := microInformalProfile()
	amended["annual_turnover"] = "10000000.00"
	amendment := createDraft(t, s, tokenOwner, "individual", "profile_amendment", amended)

	draftRead := readSegmentationView(t, s, tokenAuditorA, tin)
	if draftRead.Current.Size != countrypack.SizeMicro || draftRead.Current.ServiceGroup != countrypack.ServiceGroupInformal ||
		draftRead.Current.ProfileRevision != 1 || len(draftRead.History) != 1 {
		t.Fatalf("draft amendment changed segmentation = %+v", draftRead)
	}

	assertStatus(t, submitDraft(t, s, tokenOwner, amendment.Reference, 1, ""), http.StatusOK)
	submittedRead := readSegmentationView(t, s, tokenCheckerA, tin)
	if submittedRead.Current.Size != countrypack.SizeMicro || submittedRead.Current.ServiceGroup != countrypack.ServiceGroupInformal ||
		len(submittedRead.History) != 1 {
		t.Fatalf("submitted amendment changed segmentation = %+v", submittedRead)
	}

	rejectRec := s.request(t, tokenCheckerA, http.MethodPost, rejectPath(amendment.Reference),
		actionBody(t, 1, "turnover evidence missing"), "")
	assertStatus(t, rejectRec, http.StatusOK)
	rejectedRead := readSegmentationView(t, s, tokenMakerA, tin)
	if rejectedRead.ProfileRevision != 1 || rejectedRead.Current.Size != countrypack.SizeMicro ||
		rejectedRead.Current.ServiceGroup != countrypack.ServiceGroupInformal || len(rejectedRead.History) != 1 {
		t.Fatalf("rejected amendment changed segmentation = %+v", rejectedRead)
	}
	if got := scalarInt(t, s.store, `SELECT count(*) FROM segmentation_decision WHERE party = $1`, approved.Party); got != 1 {
		t.Fatalf("stored segmentation decisions = %d, want 1", got)
	}
}

func TestR8bSavingSegmentationPersistsCompletion(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	approved := completeIndividualProfile(t, s, microInformalProfile())
	tin := approved.Taxpayer.TIN

	if got := scalarInt(t, s.store, `SELECT count(*) FROM segmentation_decision WHERE party = $1`, approved.Party); got != 1 {
		t.Fatalf("stored segmentation decisions = %d, want 1", got)
	}
	if got := scalarString(t, s.store, `SELECT outcome FROM segmentation_decision WHERE party = $1`, approved.Party); got != countrypack.SegmentationOutcomeClassified {
		t.Fatalf("stored outcome = %q", got)
	}
	if got := scalarString(t, s.store, `SELECT pack_version FROM segmentation_decision WHERE party = $1`, approved.Party); got != s.pack.Edition {
		t.Fatalf("stored pack version = %q, want %q", got, s.pack.Edition)
	}
	if got := scalarString(t, s.store, `SELECT application FROM segmentation_decision WHERE party = $1`, approved.Party); got != approved.Reference {
		t.Fatalf("stored completion application = %q, want %q", got, approved.Reference)
	}
	if got := scalarInt(t, s.store, `SELECT profile_revision FROM segmentation_decision WHERE party = $1`, approved.Party); got != 1 {
		t.Fatalf("stored profile revision = %d, want 1", got)
	}
	if got := scalarString(t, s.store, `SELECT size_rule_id FROM segmentation_decision WHERE party = $1`, approved.Party); got != countrypack.SizeRuleThreshold {
		t.Fatalf("stored size rule = %q", got)
	}
	if got := scalarString(t, s.store, `SELECT service_group_rule_id FROM segmentation_decision WHERE party = $1`, approved.Party); got != countrypack.ServiceGroupRuleInformal {
		t.Fatalf("stored service group rule = %q", got)
	}
	if got := scalarInt(t, s.store, `SELECT count(*) FROM history_record WHERE target = $1 AND action = $2 AND target_revision = 1`, approved.Party, ActionSegmentationRecorded); got != 1 {
		t.Fatalf("segmentation history rows = %d, want 1", got)
	}

	if _, err := s.store.Exec(t.Context(), `UPDATE segmentation_decision SET size = 'large' WHERE party = $1`, approved.Party); err == nil {
		t.Fatal("update of append-only segmentation decision succeeded")
	}
	if _, err := s.store.Exec(t.Context(), `DELETE FROM segmentation_decision WHERE party = $1`, approved.Party); err == nil {
		t.Fatal("delete of append-only segmentation decision succeeded")
	}

	view := readSegmentationView(t, s, tokenAuditorA, tin)
	if view.Current.PackVersion != s.pack.Edition || view.Current.Size != countrypack.SizeMicro ||
		view.Current.ServiceGroup != countrypack.ServiceGroupInformal {
		t.Fatalf("independent segmentation read = %+v", view.Current)
	}
}

func TestR8bSegmentationFailureRollsBackCompletion(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	if _, err := s.store.Exec(t.Context(), `CREATE FUNCTION fail_segmentation_insert() RETURNS trigger LANGUAGE plpgsql AS $$
		BEGIN RAISE EXCEPTION 'forced segmentation failure'; END; $$`); err != nil {
		t.Fatalf("create failure function: %v", err)
	}
	if _, err := s.store.Exec(t.Context(), `CREATE TRIGGER fail_segmentation_insert BEFORE INSERT ON segmentation_decision
		FOR EACH ROW EXECUTE FUNCTION fail_segmentation_insert()`); err != nil {
		t.Fatalf("create failure trigger: %v", err)
	}
	draft := createDraft(t, s, tokenOwner, "individual", "full", microInformalProfile())
	assertStatus(t, submitDraft(t, s, tokenOwner, draft.Reference, 1, ""), http.StatusOK)
	rec := s.request(t, tokenCheckerA, http.MethodPost, approvePath(draft.Reference), reviewApproveBody(t, 1), "")
	assertStatus(t, rec, http.StatusInternalServerError)
	if got := scalarString(t, s.store, `SELECT state FROM party_application WHERE reference = $1`, draft.Reference); got != StateSubmitted {
		t.Fatalf("application state after failed completion = %q, want submitted", got)
	}
	if got := scalarInt(t, s.store, `SELECT count(*) FROM party`); got != 0 {
		t.Fatalf("party rows after failed completion = %d, want 0", got)
	}
	if got := scalarInt(t, s.store, `SELECT count(*) FROM taxpayer`); got != 0 {
		t.Fatalf("taxpayer rows after failed completion = %d, want 0", got)
	}
	if got := scalarInt(t, s.store, `SELECT count(*) FROM segmentation_decision`); got != 0 {
		t.Fatalf("segmentation rows after failed completion = %d, want 0", got)
	}
}

func TestR8bScopedStaffReadsProtectedExplanation(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	approved := completeIndividualProfile(t, s, microInformalProfile())
	tin := approved.Taxpayer.TIN

	for _, token := range []string{tokenOwner, tokenOther, tokenMakerUnassigned} {
		rec := s.request(t, token, http.MethodGet, segmentationPath(tin), "", "")
		assertStatus(t, rec, http.StatusForbidden)
	}
	wrongOffice := s.request(t, tokenCheckerB, http.MethodGet, segmentationPath(tin), "", "")
	assertStatus(t, wrongOffice, http.StatusNotFound)

	invalidTin := s.request(t, tokenAuditorA, http.MethodGet, segmentationPath("123"), "", "")
	assertStatus(t, invalidTin, http.StatusUnprocessableEntity)
	if problem := decodeProblem(t, invalidTin); len(problem.Errors) == 0 {
		t.Fatalf("invalid TIN problem = %+v", problem)
	} else if issue, ok := findIssue(problem.Errors, "/tin"); !ok || issue.Reason != "invalid_format" {
		t.Fatalf("invalid TIN issue = %+v/%v", issue, ok)
	}
	missing := s.request(t, tokenAuditorA, http.MethodGet, segmentationPath("999999990"), "", "")
	assertStatus(t, missing, http.StatusNotFound)

	for _, token := range []string{tokenMakerA, tokenCheckerA, tokenAuditorA} {
		view := readSegmentationView(t, s, token, tin)
		if view.Current.Size != countrypack.SizeMicro || view.Current.ServiceGroup != countrypack.ServiceGroupInformal {
			t.Fatalf("staff segmentation read for %s = %+v", token, view)
		}
	}
	if got := scalarInt(t, s.store, `SELECT count(*) FROM audit_record WHERE target = $1 AND action = 'protected_read' AND reason = 'segmentation_read'`, approved.Party); got != 3 {
		t.Fatalf("segmentation protected reads = %d, want 3", got)
	}
	if got := scalarInt(t, s.store, `SELECT count(*) FROM audit_record WHERE action = 'refusal' AND reason = 'forbidden' AND actor = 'principal-owner'`); got != 1 {
		t.Fatalf("owner refusal audit rows = %d, want 1", got)
	}

	record := readSegmentationRecord(t, s, tokenAuditorA, tin, 1)
	if record.ProfileRevision != 1 || record.Size != countrypack.SizeMicro {
		t.Fatalf("revision explanation = %+v", record)
	}
	if got := scalarInt(t, s.store, `SELECT count(*) FROM audit_record WHERE target = $1 AND action = 'protected_read' AND reason = 'segmentation_explanation_read'`, approved.Party); got != 1 {
		t.Fatalf("explanation protected reads = %d, want 1", got)
	}
	missingRevision := s.request(t, tokenAuditorA, http.MethodGet, segmentationRevisionPath(tin, 9), "", "")
	assertStatus(t, missingRevision, http.StatusNotFound)
	invalidRevision := s.request(t, tokenAuditorA, http.MethodGet, segmentationPath(tin)+"/abc", "", "")
	assertStatus(t, invalidRevision, http.StatusUnprocessableEntity)
	zeroRevision := s.request(t, tokenAuditorA, http.MethodGet, segmentationRevisionPath(tin, 0), "", "")
	assertStatus(t, zeroRevision, http.StatusUnprocessableEntity)
	post := s.request(t, tokenAuditorA, http.MethodPost, segmentationPath(tin), "", "")
	assertStatus(t, post, http.StatusMethodNotAllowed)

	lookup := s.request(t, tokenCheckerA, http.MethodGet, "/api/v1/taxpayers/"+tin, "", "")
	assertStatus(t, lookup, http.StatusOK)
	view := decodeView(t, lookup)
	if view.Segmentation == nil || view.Segmentation.Size != countrypack.SizeMicro ||
		view.Segmentation.ServiceGroup != countrypack.ServiceGroupInformal {
		t.Fatalf("lookup segmentation = %+v", view.Segmentation)
	}
}

func TestR8bNonEconomicAmendmentKeepsDecisionUntilEconomicChange(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	e2mForceReview(s)
	approved := completeIndividualProfile(t, s, microInformalProfile())
	tin := approved.Taxpayer.TIN

	addressChanged := withAddress(microInformalProfile(), "9 New Lane")
	addressAmendment := createDraft(t, s, tokenOwner, "individual", "profile_amendment", addressChanged)
	assertStatus(t, submitDraft(t, s, tokenOwner, addressAmendment.Reference, 1, ""), http.StatusOK)
	assertStatus(t, s.request(t, tokenCheckerA, http.MethodPost, approvePath(addressAmendment.Reference), reviewApproveBody(t, 1), ""), http.StatusOK)

	afterAddress := readSegmentationView(t, s, tokenAuditorA, tin)
	if afterAddress.ProfileRevision != 2 || afterAddress.Current.ProfileRevision != 1 ||
		afterAddress.Current.Size != countrypack.SizeMicro ||
		afterAddress.Current.ServiceGroup != countrypack.ServiceGroupInformal || len(afterAddress.History) != 1 {
		t.Fatalf("address amendment changed segmentation = %+v", afterAddress)
	}
	if got := scalarInt(t, s.store, `SELECT count(*) FROM segmentation_decision WHERE party = $1`, approved.Party); got != 1 {
		t.Fatalf("stored segmentation decisions after address change = %d, want 1", got)
	}

	economicallyChanged := withAddress(microInformalProfile(), "9 New Lane")
	economicallyChanged["annual_turnover"] = "100000.00"
	economyAmendment := createDraft(t, s, tokenOwner, "individual", "profile_amendment", economicallyChanged)
	assertStatus(t, submitDraft(t, s, tokenOwner, economyAmendment.Reference, 1, ""), http.StatusOK)
	assertStatus(t, s.request(t, tokenCheckerA, http.MethodPost, approvePath(economyAmendment.Reference), reviewApproveBody(t, 1), ""), http.StatusOK)

	afterEconomy := readSegmentationView(t, s, tokenAuditorA, tin)
	if afterEconomy.ProfileRevision != 3 || afterEconomy.Current.ProfileRevision != 3 ||
		afterEconomy.Current.Size != countrypack.SizeSmall ||
		afterEconomy.Current.ServiceGroup != countrypack.ServiceGroupSME || len(afterEconomy.History) != 2 {
		t.Fatalf("economic amendment segmentation = %+v", afterEconomy)
	}
	if first := afterEconomy.History[0]; first.ProfileRevision != 1 || first.ServiceGroup != countrypack.ServiceGroupInformal {
		t.Fatalf("preserved first decision = %+v", first)
	}
	if second := afterEconomy.History[1]; second.ProfileRevision != 3 || second.ServiceGroup != countrypack.ServiceGroupSME {
		t.Fatalf("economic decision = %+v", second)
	}
}

func TestR8bPersistsBothOutputDimensions(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	profile := microInformalProfile()
	profile["declared_net_assets"] = "5000000.00"
	approved := completeIndividualProfile(t, s, profile)
	view := readSegmentationView(t, s, "hnwi-auditor", approved.Taxpayer.TIN)
	if view.Current.Size != countrypack.SizeMicro || view.Current.ServiceGroup != countrypack.ServiceGroupHNWI {
		t.Fatalf("high-asset segmentation = %+v", view.Current)
	}
	if view.Current.SizeDecision.RuleID == "" || view.Current.ServiceGroupDecision.RuleID != countrypack.ServiceGroupRuleHNWI {
		t.Fatalf("high-asset explanation = %+v", view.Current)
	}
	if got := scalarString(t, s.store, `SELECT size FROM segmentation_decision WHERE party = $1`, approved.Party); got != countrypack.SizeMicro {
		t.Fatalf("stored size = %q", got)
	}
	if got := scalarString(t, s.store, `SELECT service_group FROM segmentation_decision WHERE party = $1`, approved.Party); got != countrypack.ServiceGroupHNWI {
		t.Fatalf("stored service group = %q", got)
	}
}
