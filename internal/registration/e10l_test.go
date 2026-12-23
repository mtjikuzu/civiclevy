package registration

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"
)

const (
	programmeBase       = "/api/v1/programme-applications/"
	fundRequest         = `{"revision":1,"programme":"savings_fund","checklist":["eligible","registered"]}`
	passReview          = `{"revision":1,"decision":"pass"}`
	independentApproval = `{"revision":2}`
)

func programmeServer(t *testing.T) *testServer {
	t.Helper()
	s := newTestServer(t)
	useMutableClock(t, s).Set(time.Date(2026, 5, 1, 9, 0, 0, 0, time.UTC))
	approveIndividual(t, s)
	return s
}

func programmeDraft(t *testing.T, s *testServer, refs ...string) string {
	t.Helper()
	d := createDraft(t, s, tokenOwner, "individual", "programme", map[string]any{})
	for _, ref := range refs {
		uploadProof(t, s, tokenOwner, d.Reference, 1, ref, samplePDF+ref)
	}
	return programmeBase + d.Reference
}

func TestE10lMissingAttachmentNamedAndNoReviewTask(t *testing.T) {
	t.Parallel()
	s := programmeServer(t)
	path := programmeDraft(t, s, "TRUSTDEED")
	rec := s.request(t, tokenOwner, http.MethodPost, path+"/submit", fundRequest, "")
	assertStatus(t, rec, 422)
	if !strings.Contains(rec.Body.String(), "FUNDLICENSE") || scalarInt(t, s.store, "SELECT count(*) FROM programme_application") != 0 {
		t.Fatal(rec.Body)
	}
	// No application row means no review task. The refusal is recorded and the
	// draft kept its evidence and its state.
	requireRows(t, s, "review queue", 0, `SELECT count(*) FROM programme_application WHERE state IN ('submitted','reviewed')`)
	requireRows(t, s, "refusal history", 1, `SELECT count(*) FROM history_record WHERE action='refusal' AND actor='principal-owner' AND reason='validation_failed'`)
	requireRows(t, s, "programme history", 0, `SELECT count(*) FROM history_record WHERE action LIKE 'programme_%'`)
	requireRows(t, s, "draft state", 1, `SELECT count(*) FROM party_application WHERE reference=$1 AND state='draft'`, strings.TrimPrefix(path, programmeBase))
	requireRows(t, s, "stored accreditations", 0, `SELECT count(*) FROM accreditation_exemption WHERE subtype='programme'`)
}

func TestE10lReviewerCannotApproveAndIndependentApprovalLastsTenYears(t *testing.T) {
	t.Parallel()
	s := programmeServer(t)
	path := programmeDraft(t, s, "TRUSTDEED", "FUNDLICENSE")
	assertStatus(t, s.request(t, tokenOwner, http.MethodPost, path+"/submit", fundRequest, ""), 200)
	assertStatus(t, s.request(t, tokenMakerCheckerA, http.MethodPost, path+"/review", passReview, ""), 200)
	assertStatus(t, s.request(t, tokenMakerCheckerA, http.MethodPost, path+"/approve", independentApproval, ""), 403)
	rec := s.request(t, tokenCheckerA, http.MethodPost, path+"/approve", independentApproval, "")
	assertStatus(t, rec, 200)
	for _, date := range []string{"2026-05-01", "2036-04-30"} {
		if !strings.Contains(rec.Body.String(), date) {
			t.Fatal(rec.Body)
		}
	}
	// Stored: the application is approved by a person other than submitter and
	// reviewer, and the programme accreditation it created runs 1 May 2026 to
	// 30 April 2036 inclusive (stored as the exclusive end 1 May 2036). The reviewer's own approval attempt changed nothing.
	requireRows(t, s, "approved application", 1, `SELECT count(*) FROM programme_application WHERE reference=$1 AND state='approved' AND submitter='principal-owner' AND reviewer='principal-maker-checker-a' AND approver='principal-checker-a' AND accreditation IS NOT NULL`, strings.TrimPrefix(path, programmeBase))
	requireRows(t, s, "stored programme validity", 1, `SELECT count(*) FROM programme_application p JOIN accreditation_exemption a ON a.reference=p.accreditation WHERE a.subtype='programme:savings_fund' AND a.valid_start='2026-05-01' AND a.valid_end='2036-05-01' AND a.state='active'`)
	requireRows(t, s, "refused self approval", 1, `SELECT count(*) FROM history_record WHERE action='refusal' AND actor='principal-maker-checker-a' AND reason='forbidden'`)
}

func programmeQueueFor(t *testing.T, s *testServer, token string) []programmeApplication {
	t.Helper()
	rec := s.request(t, token, http.MethodGet, strings.TrimSuffix(programmeBase, "/"), "", "")
	assertStatus(t, rec, 200)
	var rows []programmeApplication
	if err := json.Unmarshal(rec.Body.Bytes(), &rows); err != nil {
		t.Fatal(err)
	}
	return rows
}

func TestE10lReferUnlocksEvidenceAndRequiresNewReview(t *testing.T) {
	t.Parallel()
	s := programmeServer(t)
	path := programmeDraft(t, s, "TRUSTDEED", "FUNDLICENSE")
	id := strings.TrimPrefix(path, programmeBase)
	post := func(token, action, body string, status int) {
		t.Helper()
		assertStatus(t, s.request(t, token, http.MethodPost, path+"/"+action, body, ""), status)
	}
	assertStatus(t, submitDraft(t, s, tokenOwner, id, 1, ""), 409)
	post(tokenMakerA, "submit", fundRequest, 403)
	post(tokenOwner, "submit", "{}", 422)
	post(tokenOwner, "submit", strings.Replace(fundRequest, `,"registered"`, "", 1), 422)
	post(tokenOwner, "submit", strings.Replace(fundRequest, "savings_fund", "unknown", 1), 422)
	post(tokenOwner, "submit", fundRequest, 200)
	if len(programmeQueueFor(t, s, tokenCheckerA)) != 1 || len(programmeQueueFor(t, s, tokenCheckerB)) != 0 {
		t.Fatal("wrong queue scope")
	}
	post(tokenCheckerA, "approve", `{"revision":1}`, 409)
	post(tokenCheckerB, "review", passReview, 404)
	post(tokenCheckerA, "review", `{"revision":1,"decision":"refer","reason":" "}`, 422)
	post(tokenCheckerA, "review", `{"revision":1,"decision":"invalid"}`, 422)
	post(tokenCheckerA, "review", `{"revision":1,"decision":"refer","reason":"Replace deed"}`, 200)
	if got := programmeQueueFor(t, s, tokenOwner); len(got) != 1 || got[0].Reason != "Replace deed" {
		t.Fatal(got)
	}
	const revise = `{"revision":1,"profile":{}}`
	assertStatus(t, s.request(t, tokenOwner, http.MethodPut, draftBase+id, revise, ""), 200)
	uploadProof(t, s, tokenOwner, id, 2, "TRUSTDEED", samplePDF+"new")
	uploadProof(t, s, tokenOwner, id, 2, "FUNDLICENSE", samplePDF)
	post(tokenOwner, "submit", strings.Replace(fundRequest, "1", "2", 1), 200)
	post(tokenMakerCheckerA, "review", passReview, 409)
	post(tokenMakerCheckerA, "review", `{"revision":3,"decision":"pass"}`, 200)
	post(tokenOwner, "submit", fundRequest, 409)
	assertStatus(t, s.request(t, tokenOwner, http.MethodPost, draftBase+id+"/evidence", evidenceBody(t, 2, "ADDITIONAL", samplePDF), ""), 409)
	assertStatus(t, s.request(t, tokenOwner, http.MethodPut, draftBase+id, `{"revision":2,"profile":{}}`, ""), 409)
	post(tokenCheckerA, "approve", `{"revision":4}`, 200)
	if len(programmeQueueFor(t, s, tokenCheckerA)) != 0 {
		t.Fatal("approved task still pending")
	}
	// The referral kept its reason in history, each stage ran by its own actor,
	// and the application ended approved at its final revision.
	requireRows(t, s, "approved application", 1, `SELECT count(*) FROM programme_application WHERE reference=$1 AND state='approved' AND reviewer='principal-maker-checker-a' AND approver='principal-checker-a'`, id)
	requireRows(t, s, "one application row", 1, `SELECT count(*) FROM programme_application`)
	requireRows(t, s, "referral history", 1, `SELECT count(*) FROM history_record WHERE target=$1 AND reason='Replace deed' AND actor='principal-checker-a'`, id)
	requireRows(t, s, "programme history", 1, `SELECT count(*) FROM history_record WHERE target=$1 AND action='programme_approved'`, id)
}

func TestE10lConflictCheckedAgainAndLifecycleRestoresOnlyWhenCompatible(t *testing.T) {
	t.Parallel()
	s := programmeServer(t)
	fund := programmeDraft(t, s, "TRUSTDEED", "FUNDLICENSE")
	other := programmeDraft(t, s, "INCENTIVE")
	const incentive = `{"revision":1,"programme":"incentive","checklist":["eligible"]}`
	for path, body := range map[string]string{fund: fundRequest, other: incentive} {
		assertStatus(t, s.request(t, tokenOwner, http.MethodPost, path+"/submit", body, ""), 200)
		assertStatus(t, s.request(t, tokenMakerCheckerA, http.MethodPost, path+"/review", passReview, ""), 200)
	}
	rec := s.request(t, tokenCheckerA, http.MethodPost, fund+"/approve", independentApproval, "fund-ok")
	assertStatus(t, rec, 200)
	var a programmeApplication
	if err := json.Unmarshal(rec.Body.Bytes(), &a); err != nil {
		t.Fatal(err)
	}
	assertStatus(t, s.request(t, tokenCheckerA, http.MethodPost, fund+"/approve", independentApproval, "fund-ok"), 200)
	assertStatus(t, s.request(t, tokenCheckerA, http.MethodPost, other+"/approve", independentApproval, ""), 409)
	next := programmeDraft(t, s, "INCENTIVE")
	assertStatus(t, s.request(t, tokenOwner, http.MethodPost, next+"/submit", incentive, ""), 409)
	acc := "/api/v1/accreditations/" + a.Accreditation
	for day, state := range map[string]string{"2036-04-30": "active", "2036-05-01": "expired"} {
		rec = s.request(t, tokenAuditorA, http.MethodGet, acc+"/status?date="+day, "", "")
		assertStatus(t, rec, 200)
		if !strings.Contains(rec.Body.String(), state) {
			t.Fatal(rec.Body)
		}
	}
	for i, state := range []string{"suspended", "active", "suspended"} {
		url := proposeExemption(t, s, acc, state, i+1, 200)
		assertStatus(t, s.request(t, tokenCheckerA, http.MethodPost, url, mustJSON(t, map[string]int{"revision": i + 1}), ""), 200)
	}
	assertStatus(t, s.request(t, tokenCheckerA, http.MethodPost, other+"/approve", independentApproval, ""), 200)
	restore := proposeExemption(t, s, acc, "active", 4, 200)
	assertStatus(t, s.request(t, tokenCheckerA, http.MethodPost, restore, `{"revision":4}`, ""), 409)
	// Two programme accreditations exist, the savings fund stays suspended
	// because the incentive scheme is active, and the conflicting draft stored
	// no application.
	requireRows(t, s, "approved applications", 2, `SELECT count(*) FROM programme_application WHERE state='approved'`)
	requireRows(t, s, "stored applications", 2, `SELECT count(*) FROM programme_application`)
	requireRows(t, s, "suspended fund", 1, `SELECT count(*) FROM accreditation_exemption WHERE reference=$1 AND state='suspended'`, a.Accreditation)
	requireRows(t, s, "conflict refusals", 3, `SELECT count(*) FROM history_record WHERE action='refusal' AND reason='conflict'`)
}

func TestE10lNeedsTaxpayerAndUntamperedEvidence(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	path := programmeDraft(t, s, "TRUSTDEED", "FUNDLICENSE")
	assertStatus(t, s.request(t, tokenOwner, http.MethodPost, path+"/submit", fundRequest, ""), 404)
	approveIndividual(t, s)
	if _, err := s.store.Exec(t.Context(), "UPDATE application_evidence SET digest=repeat('0',64) WHERE reference='TRUSTDEED'"); err != nil {
		t.Fatal(err)
	}
	assertStatus(t, s.request(t, tokenOwner, http.MethodPost, path+"/submit", fundRequest, ""), 422)
	assertStatus(t, s.request(t, tokenMakerA, http.MethodGet, strings.TrimSuffix(programmeBase, "/"), "", ""), 403)
	// Neither refused submission stored an application.
	requireRows(t, s, "stored applications", 0, `SELECT count(*) FROM programme_application`)
	requireRows(t, s, "refusal history", 2, `SELECT count(*) FROM history_record WHERE action='refusal' AND actor='principal-owner'`)
}
