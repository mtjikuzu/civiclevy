package registration

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/party"
)

const visitProof = "SITEVISIT"

func entryCompany(t *testing.T, s *testServer, shared, debtor bool) string {
	t.Helper()
	if shared {
		approveNewProfile(t, s, "organisation", controlCompany(t, s, "00001234", "Amber Textiles", false))
	}
	p := controlCompany(t, s, "00004321", "Quartz Mining", true)
	if shared {
		p["bank_reference"] = "BANK00001234"
	}
	p["annual_turnover"] = "500000.00"
	ref := e2cDraft(t, s, "full", p, []any{map[string]any{"type": "vat"}}).Reference
	verifiedTurnoverProof(t, s, ref)
	if shared {
		uploadProof(t, s, tokenOwner, ref, 1, e2fBankConfirmToken, samplePDF)
	}
	if debtor {
		flagDirector(t, s, !shared)
	}
	assertStatus(t, submitDraft(t, s, tokenOwner, ref, 1, ""), 200)
	if shared {
		candidate := scalarString(t, s.store, "SELECT candidate_reference FROM review_candidate WHERE application=$1 AND criterion='bank_reference_equal'", ref)
		e12cResolve(t, s, ref, candidate, "Separate companies confirmed")
	}
	return ref
}

func flagDirector(t *testing.T, s *testServer, disqualified bool) {
	t.Helper()
	key := s.svc.protectedKey.BlindIndex("ownership-person", "SHARED01")
	if _, err := s.store.Exec(t.Context(), "INSERT INTO risk_person_fact(person_key,liquidated_debtors,disqualified) VALUES ($1,2,$2)", key, disqualified); err != nil {
		t.Fatal(err)
	}
}

func checkEntryAlerts(t *testing.T, s *testServer, ref string, want int64) {
	t.Helper()
	for _, recipient := range []string{"compliance", "customs"} {
		requireEqual(t, recipient, scalarInt(t, s.store, "SELECT count(*) FROM entry_risk_alert WHERE application=$1 AND application_revision=1 AND recipient=$2", ref, recipient), want)
	}
}

func TestE14cSharedBankAndRepeatDebtorAlertBeforeTINAndWaitForVisit(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	ref := entryCompany(t, s, true, true)
	body := mustJSON(t, map[string]any{"revision": 1, "bank_confirmation_reference": e2fBankConfirmToken})
	for _, step := range []string{"missing", "attached"} {
		t.Log(step)
		if step == "attached" {
			uploadProof(t, s, tokenOwner, ref, 1, visitProof, samplePDF)
		}
		checkEntryAlerts(t, s, ref, 1)
		rec := s.request(t, dualReviewer, http.MethodPost, approvePath(ref), body, "")
		assertStatus(t, rec, 422)
		requireTrue(t, "visit required", strings.Contains(rec.Body.String(), "site_visit_required"))
		requireEqual(t, "no identity", scalarInt(t, s.store, "SELECT count(*) FROM party_application WHERE reference=$1 AND state='submitted' AND coalesce(taxpayer_ref,'')=''", ref), 1)
	}
}

func TestE14cVerifiedVisitAllowsReviewWithoutDuplicateAlerts(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	ref := entryCompany(t, s, false, true)
	uploadProof(t, s, tokenOwner, ref, 1, visitProof, samplePDF)
	for _, step := range []struct {
		name   string
		status int
	}{{"unverified", 422}, {"verified", 200}} {
		t.Log(step.name)
		if step.status == 200 {
			evidenceAction(t, s, ref, visitProof, "verify", "", 200)
		}
		requireEqual(t, "visit alone never approves", scalarString(t, s.store, "SELECT state FROM party_application WHERE reference=$1", ref), StateSubmitted)
		rec := s.request(t, dualReviewer, http.MethodPost, approvePath(ref), approveBody(t, 1), "")
		assertStatus(t, rec, step.status)
		checkEntryAlerts(t, s, ref, 1)
	}
}

func TestE14cHighRequiresSupervisorAndAuditsRoleRefusal(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	ref := entryCompany(t, s, false, false)
	checkEntryAlerts(t, s, ref, 0)
	flagDirector(t, s, true)
	for _, actor := range []string{tokenCheckerA, dualReviewer} {
		rec := s.request(t, actor, http.MethodGet, "/api/v1/registrations/"+ref+"/approval-policy", "", "")
		assertStatus(t, rec, 200)
		var policy ApprovalPolicy
		if err := json.Unmarshal(rec.Body.Bytes(), &policy); err != nil {
			t.Fatal(err)
		}
		requireEqual(t, "refreshed tier", policy.Tier, "HIGH")
		requireEqual(t, "role bar", policy.Barred, actor == tokenCheckerA)
		requireEqual(t, "high requirements", strings.Join(policy.Requirements, ","), "independent checker,supervisor role,verified site visit")
		checkEntryAlerts(t, s, ref, 0)
	}
	for _, step := range []struct {
		actor  string
		status int
	}{{tokenCheckerB, 404}, {tokenCheckerA, 403}} {
		t.Log(step.actor)
		rec := s.request(t, step.actor, http.MethodPost, approvePath(ref), approveBody(t, 1), "")
		assertStatus(t, rec, step.status)
		if step.status == 403 {
			requireTrue(t, "role error", strings.Contains(rec.Body.String(), "supervisor_role_required"))
			requireEqual(t, "role refusal", scalarInt(t, s.store, "SELECT count(*) FROM audit_record WHERE target=$1 AND action='refusal' AND reason='supervisor_role_required' AND office='A'", ref), 1)
			checkEntryAlerts(t, s, ref, 1)
		}
		requireEqual(t, "no TIN", scalarInt(t, s.store, "SELECT count(*) FROM taxpayer"), 0)
	}
}

func TestE14cIndependentSupervisorCheckerCompletesHighAtomically(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	ref := entryCompany(t, s, true, true)
	uploadProof(t, s, tokenOwner, ref, 1, visitProof, samplePDF)
	evidenceAction(t, s, ref, visitProof, "verify", "", 200)
	for _, step := range []struct {
		letter   string
		status   int
		approved int64
	}{{"", 409, 0}, {e2fBankConfirmToken, 200, 1}} {
		t.Log(step.status)
		body := mustJSON(t, map[string]any{"revision": 1, "bank_confirmation_reference": step.letter})
		rec := s.request(t, dualReviewer, http.MethodPost, approvePath(ref), body, "")
		assertStatus(t, rec, step.status)
		requireEqual(t, "completion with TIN", scalarInt(t, s.store, "SELECT count(*) FROM party_application a JOIN taxpayer t ON t.reference=a.taxpayer_ref WHERE a.reference=$1 AND a.state='completed'", ref), step.approved)
		requireEqual(t, "approval history", scalarInt(t, s.store, "SELECT count(*) FROM history_record WHERE target=$1 AND action=$2", ref, ActionApproved), step.approved)
		requireEqual(t, "final score", scalarInt(t, s.store, "SELECT count(*) FROM application_risk_score WHERE application=$1 AND stage='approval' AND tier='HIGH'", ref), step.approved)
		checkEntryAlerts(t, s, ref, 1)
	}
}

func TestE14cMediumMakerSeesIndependentCheckerAndPersonalBar(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	p := controlCompany(t, s, "00004321", "Quartz Mining", true)
	ref := createDraft(t, s, tokenMakerCheckerA, "organisation", "full", p).Reference
	flagDirector(t, s, false)
	assertStatus(t, submitDraft(t, s, tokenMakerCheckerA, ref, 1, ""), 200)
	for _, step := range []struct {
		actor  string
		status int
		barred bool
	}{{tokenMakerCheckerA, 200, true}, {tokenCheckerA, 200, false}, {tokenCheckerB, 404, false}, {tokenOwner, 403, false}} {
		t.Log(step.actor)
		rec := s.request(t, step.actor, http.MethodGet, "/api/v1/registrations/"+ref+"/approval-policy", "", "")
		assertStatus(t, rec, step.status)
		if step.status == 200 {
			var policy ApprovalPolicy
			dec := json.NewDecoder(rec.Body)
			dec.DisallowUnknownFields()
			if err := dec.Decode(&policy); err != nil {
				t.Fatal(err)
			}
			requireEqual(t, "barred", policy.Barred, step.barred)
			requireEqual(t, "tier", policy.Tier, "MEDIUM")
			requireEqual(t, "requirements", strings.Join(policy.Requirements, ","), "independent checker")
		}
		checkEntryAlerts(t, s, ref, 0)
	}
	requireEqual(t, "protected reads", scalarInt(t, s.store, "SELECT count(*) FROM audit_record WHERE target=$1 AND action='protected_read' AND reason='approval_policy'", ref), 2)
}

func TestE14cVisitMustBeCurrentCleanAndVerified(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		reference, state string
		clean, want      bool
	}{
		{visitProof, party.ReviewVerified, true, true},
		{turnoverProof, party.ReviewVerified, true, false},
		{visitProof, party.ReviewVerified, false, false},
		{visitProof, party.ReviewRejected, true, false},
		{visitProof, party.ReviewAttached, true, false},
	} {
		got := verifiedVisit(party.Attachment{Reference: tc.reference, ReviewState: tc.state, Verified: tc.clean})
		requireEqual(t, tc.reference+" "+tc.state, got, tc.want)
	}
}

// Model an application submitted before entry scoring existed without
// mutating any immutable assessment in the disposable database.
func TestE14cMissingScoreRecomputedAndBothAlertsCommitTogether(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	ref := entryCompany(t, s, false, false)
	execR7bSQL(t, s, "ALTER TABLE application_risk_score RENAME TO prior_scores")
	execR7bSQL(t, s, "CREATE TABLE application_risk_score (LIKE prior_scores INCLUDING ALL)")
	flagDirector(t, s, true)
	steps := []struct {
		name, change string
		read, status int
		alerts       int64
	}{
		{"screening unavailable", "ALTER TABLE risk_person_fact RENAME TO unavailable_facts", 500, 500, 0},
		{"customs unavailable", "ALTER TABLE unavailable_facts RENAME TO risk_person_fact; ALTER TABLE entry_risk_alert ADD CONSTRAINT offline CHECK (recipient <> 'customs')", 200, 500, 0},
		{"retry without site evidence", "ALTER TABLE entry_risk_alert DROP CONSTRAINT offline", 200, 422, 1},
	}
	for _, step := range steps {
		t.Log(step.name)
		execR7bSQL(t, s, step.change)
		policy := s.request(t, dualReviewer, http.MethodGet, "/api/v1/registrations/"+ref+"/approval-policy", "", "")
		assertStatus(t, policy, step.read)
		rec := s.request(t, dualReviewer, http.MethodPost, approvePath(ref), approveBody(t, 1), "")
		assertStatus(t, rec, step.status)
		checkEntryAlerts(t, s, ref, step.alerts)
		requireEqual(t, "no premature approval", scalarInt(t, s.store, "SELECT count(*) FROM application_risk_score"), 0)
		requireEqual(t, "no TIN", scalarInt(t, s.store, "SELECT count(*) FROM taxpayer"), 0)
	}
}
