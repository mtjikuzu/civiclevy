package registration

import (
	"net/http"
	"testing"
)

func dispositionCase(t *testing.T, s *testServer, exact bool) (string, string) {
	t.Helper()
	p := withAddress(individualWith("000000001", "Ada", "Lovelace"), "1 Main St")
	e2dApproveProfile(t, s, tokenOther, p)
	if !exact {
		s.addCivilRecord("000000012", "Ada Lovelace")
		p = individualWith("000000012", "Ada", "Lovelace")
	}
	draft := createDraft(t, s, tokenOwner, "individual", "full", p)
	assertStatus(t, submitDraft(t, s, tokenOwner, draft.Reference, 1, ""), http.StatusOK)
	path := "/api/v1/registrations/" + draft.Reference
	rec := s.request(t, tokenCheckerA, http.MethodGet, path, "", "")
	assertStatus(t, rec, http.StatusOK)
	app := decodeApp(t, rec)
	if app.State != StateHeld || len(app.Candidates) != 1 {
		t.Fatalf("expected one hold, got %s %+v", app.State, app.Candidates)
	}
	return draft.Reference, app.Candidates[0].CandidateReference
}

func TestE13eSignedDistinctClearanceOpensSupervisorReview(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	ref, candidate := dispositionCase(t, s, false)
	const reason = "Different documents verified"
	app := e12cResolve(t, s, ref, candidate, reason)
	if app.State != StateSubmitted {
		t.Fatalf("state %q", app.State)
	}
	path := "/api/v1/registrations/" + ref
	rec := s.request(t, tokenSupervisor, http.MethodGet, path, "", "")
	assertStatus(t, rec, http.StatusOK)
	cs := decodeApp(t, rec).Candidates
	if len(cs) != 1 || cs[0].ResolutionReason != reason || !s.svc.duplicate.VerifyDisposition(cs[0]) {
		t.Fatalf("missing clearance %+v", cs)
	}
	c := cs[0]
	c.Revision++
	if s.svc.duplicate.VerifyDisposition(c) {
		t.Fatal("changed revision verified")
	}
	c = cs[0]
	c.Reviewer = "different-controller"
	if s.svc.duplicate.VerifyDisposition(c) {
		t.Fatal("changed controller verified")
	}
	c = cs[0]
	c.ResolutionReason = "Changed reason"
	if s.svc.duplicate.VerifyDisposition(c) {
		t.Fatal("changed reason verified")
	}
	if _, err := s.store.Exec(t.Context(), "UPDATE review_candidate SET resolution_reason=$1 WHERE application=$2", c.ResolutionReason, ref); err != nil {
		t.Fatal(err)
	}
	assertStatus(t, s.request(t, tokenCheckerFields, http.MethodPost, approvePath(ref), approveBody(t, 1), ""), http.StatusConflict)
	rec = s.request(t, tokenSupervisor, http.MethodGet, path, "", "")
	assertStatus(t, rec, http.StatusOK)
	if len(decodeApp(t, rec).Candidates) != 0 {
		t.Fatal("supervisor received invalid clearance")
	}
}

func confirmDuplicate(t *testing.T, s *testServer) (string, string) {
	t.Helper()
	ref, candidate := dispositionCase(t, s, true)
	path := "/api/v1/registrations/" + ref + "/candidates/" + candidate + "/resolve"
	rec := s.request(t, tokenCheckerA, http.MethodPost, path, mustJSON(t, map[string]any{"revision": 1, "resolution": "confirmed", "reason": "Same document verified"}), "")
	assertStatus(t, rec, http.StatusOK)
	if !s.svc.duplicate.VerifyDisposition(decodeApp(t, rec).Candidates[0]) {
		t.Fatal("unsigned confirmation")
	}
	assertStatus(t, s.request(t, tokenCheckerA, http.MethodPost, approvePath(ref), approveBody(t, 1), ""), http.StatusForbidden)
	return ref, candidate
}

func TestE13eConfirmedDuplicateRequiresIndependentDecision(t *testing.T) {
	t.Parallel()
	for _, link := range []bool{false, true} {
		t.Run(map[bool]string{false: "reject", true: "link"}[link], func(t *testing.T) {
			t.Parallel()
			s := newTestServer(t)
			ref, candidate := confirmDuplicate(t, s)
			const reason = "Verified prior registration"
			req := map[string]any{"revision": 1, "reason": reason}
			if link {
				req["link_candidate"] = "different-candidate"
				assertStatus(t, s.request(t, tokenCheckerFields, http.MethodPost, rejectPath(ref), mustJSON(t, req), ""), http.StatusConflict)
				req["link_candidate"] = candidate
			}
			body := mustJSON(t, req)
			assertStatus(t, s.request(t, tokenCheckerA, http.MethodPost, rejectPath(ref), body, ""), http.StatusForbidden)
			decision := s.request(t, tokenCheckerFields, http.MethodPost, rejectPath(ref), body, "")
			assertStatus(t, decision, http.StatusOK)
			if decodeApp(t, decision).State != StateRejected || scalarInt(t, s.store, "SELECT count(*) FROM taxpayer") != 1 {
				t.Fatal("expected closure without another taxpayer")
			}
			if scalarInt(t, s.store, "SELECT count(*) FROM history_record WHERE target=$1 AND action='application_rejected' AND reason=$2", ref, reason) != 1 {
				t.Fatal("missing independent reason")
			}
			linked := scalarInt(t, s.store, `SELECT count(*) FROM duplicate_application_link l JOIN taxpayer t ON l.taxpayer=t.reference
 WHERE l.application=$1 AND l.candidate_reference=$2 AND l.reason=$3 AND l.approved_by<>l.controller`, ref, candidate, reason)
			if (linked == 1) != link {
				t.Fatalf("unexpected link count %d", linked)
			}
		})
	}
}

func TestE13eDuplicateEvidenceRequestRemainsSignedAfterResubmission(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	ref, _ := dispositionCase(t, s, false)
	const reason = "Provide original documents"
	assertStatus(t, s.request(t, tokenCheckerA, http.MethodPost, returnPath(ref), actionBody(t, 1, reason), ""), http.StatusOK)
	profile := individualWith("000000012", "Ada", "Lovelace")
	assertStatus(t, s.request(t, tokenOwner, http.MethodPost, revisePath(ref), mustJSON(t, map[string]any{"revision": 1, "profile": profile}), ""), http.StatusOK)
	rec := submitDraft(t, s, tokenOwner, ref, 2, "")
	assertStatus(t, rec, http.StatusOK)
	app := decodeApp(t, rec)
	if len(app.Clarifications) != 1 || app.Clarifications[0].Reason != reason || app.Clarifications[0].Status != ClarificationResolved || len(app.Candidates) != 0 {
		t.Fatalf("unexpected evidence response %+v", app.Clarifications)
	}
	signature, err := s.svc.duplicate.SignEvidenceRequest(ref, 1, "principal-checker-a", reason)
	if err != nil {
		t.Fatal(err)
	}
	if scalarString(t, s.store, `SELECT metadata->>'evidence_signature' FROM history_record
 WHERE target=$1 AND target_revision=1 AND action='application_returned'`, ref) != signature {
		t.Fatal("missing signed evidence request")
	}
}
