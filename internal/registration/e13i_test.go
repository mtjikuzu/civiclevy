package registration

import (
	"net/http"
	"testing"
	"testing/fstest"
)

const deathPath = "/api/v1/civil-death-notifications"
const deathBody = `{"notification":"death701"}`

func civilServer(t *testing.T, subject string) *testServer {
	t.Helper()
	s := eidServer(t)
	record := mustJSON(t, map[string]any{"authenticated": true, "subject": subject, "confirmation": e4eConfirmedDeathAdapter().result.Confirmation})
	WithCivilDeaths(fstest.MapFS{"death701.json": {Data: []byte(record)}, "invalid.json": {Data: []byte(`{"authenticated":false}`)}})(s.svc)
	rec := s.request(t, tokenOwner, http.MethodPost, eidDrafts, eidBody(t, "verified", validIndividual()), "")
	assertStatus(t, rec, http.StatusCreated)
	ref := decodeApp(t, rec).Reference
	assertStatus(t, submitDraft(t, s, tokenOwner, ref, 1, ""), http.StatusOK)
	assertStatus(t, s.request(t, tokenCheckerA, http.MethodPost, approvePath(ref), reviewApproveBody(t, 1), ""), http.StatusOK)
	return s
}

func TestE13iMatchedDeathTwiceLinksExecutorAndStopsPenaltiesOnce(t *testing.T) {
	t.Parallel()
	s := civilServer(t, "private-subject")
	for _, key := range []string{"delivery-one", "delivery-two"} {
		rec := s.request(t, tokenMakerA, http.MethodPost, deathPath, deathBody, key)
		assertStatus(t, rec, http.StatusOK)
	}
	if scalarInt(t, s.store, `SELECT count(*) FROM taxpayer_status_request`) != 1 || scalarInt(t, s.store, `SELECT count(*) FROM non_filer_penalty_stop`) != 1 {
		t.Fatal("expected one closure and one stop")
	}
	ref := scalarString(t, s.store, `SELECT r.reference FROM taxpayer_status_request r JOIN civil_estate e ON e.case_reference=r.reference JOIN non_filer_penalty_stop n ON n.case_reference=r.reference JOIN taxpayer t ON t.reference=r.taxpayer WHERE r.proposed_state='deceased' AND r.decision_state='pending' AND t.status='active' AND r.event_date='2026-05-04'`)
	e4eAssertExecutorLinked(t, s, ref)
	s.svc.civilDeaths = nil
	e4eRepeatDeathVerification(t, s, scalarString(t, s.store, `SELECT tin FROM taxpayer`), ref, "2026-05-04")
}

func TestE13iUnmatchedDeathLeavesTaxpayerAndConsumerUnchanged(t *testing.T) {
	t.Parallel()
	s := civilServer(t, "another-subject")
	assertStatus(t, s.request(t, tokenMakerA, http.MethodPost, deathPath, deathBody, ""), http.StatusOK)
	assertNoDeath(t, s)
}

func assertNoDeath(t *testing.T, s *testServer) {
	t.Helper()
	if scalarInt(t, s.store, `SELECT count(*) FROM taxpayer WHERE status='active'`) != 1 || scalarInt(t, s.store, `SELECT count(*) FROM taxpayer_status_request`) != 0 || scalarInt(t, s.store, `SELECT count(*) FROM non_filer_penalty_stop`) != 0 || scalarInt(t, s.store, `SELECT count(*) FROM civil_estate`) != 0 {
		t.Fatal("unexpected death effects")
	}
}

func TestE13iRequiresTrustedSourceAndScopedMaker(t *testing.T) {
	t.Parallel()
	s := civilServer(t, "private-subject")
	for _, tc := range []struct {
		token, body string
		status      int
	}{
		{tokenOwner, deathBody, http.StatusForbidden},
		{tokenMakerB, deathBody, http.StatusOK},
		{tokenMakerA, `{"notification":"invalid"}`, http.StatusUnprocessableEntity},
		{tokenMakerA, `{"notification":"../death701"}`, http.StatusUnprocessableEntity},
		{tokenMakerA, `{"notification":"missing"}`, http.StatusUnprocessableEntity},
	} {
		assertStatus(t, s.request(t, tc.token, http.MethodPost, deathPath, tc.body, ""), tc.status)
	}
	s.svc.pack.Identity.EIDReference = "disabled"
	assertStatus(t, s.request(t, tokenMakerA, http.MethodPost, deathPath, deathBody, ""), http.StatusUnprocessableEntity)
	assertNoDeath(t, s)
}

func TestE13iConsumerFailureRollsBackEstateAndClosure(t *testing.T) {
	t.Parallel()
	s := civilServer(t, "private-subject")
	if _, err := s.store.Exec(t.Context(), `ALTER TABLE non_filer_penalty_stop ADD CONSTRAINT unavailable CHECK (false)`); err != nil {
		t.Fatal(err)
	}
	assertStatus(t, s.request(t, tokenMakerA, http.MethodPost, deathPath, deathBody, ""), http.StatusInternalServerError)
	assertNoDeath(t, s)
	if _, err := s.store.Exec(t.Context(), `ALTER TABLE non_filer_penalty_stop DROP CONSTRAINT unavailable`); err != nil {
		t.Fatal(err)
	}
	assertStatus(t, s.request(t, tokenMakerA, http.MethodPost, deathPath, deathBody, ""), http.StatusOK)
}
