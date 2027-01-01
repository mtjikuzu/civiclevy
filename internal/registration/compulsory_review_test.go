package registration

import (
	"net/http"
	"strings"
	"testing"
)

func TestCompulsoryVerificationRequiresChecker(t *testing.T) {
	t.Parallel()
	for _, action := range []string{"documentary-review", "verification-cycles"} {
		t.Run(action, func(t *testing.T) {
			t.Parallel()
			s := newTestServer(t)
			mc := useMutableClock(t, s)
			restored := s.svc.simulations[civil]
			s.svc.simulations[civil] = simulation{fault: "unavailable"}
			app := e6aSubmittedCompulsoryApp(t, s, tokenMakerCheckerA, "000000002")
			ref := app.Reference
			hold, before, after := civilPendingHold, 1, 1
			path := documentaryPath(ref)
			body := strings.Replace(documentaryBody, "company", civil, 1)
			if action == "verification-cycles" {
				r11cRetryPassAt(t, s, mc, mc.Now().Add(testRetryDelay1))
				r11cRetryPassAt(t, s, mc, mc.Now().Add(testRetryDelay2))
				s.svc.simulations[civil] = restored
				hold, before, after = civilExhaustedHold, 3, 4
				path = verificationCyclePath(ref)
				body = mustJSON(t, r11cCycle(1, civil, "Provider restored"))
			}
			assertCheckerOnlyReview(t, s, path, body)
			read := s.request(t, tokenMakerCheckerA, http.MethodGet, "/api/v1/registrations/"+ref, "", "")
			assertStatus(t, read, http.StatusOK)
			requireTrue(t, "provider hold retained", hasHold(decodeApp(t, read), hold))
			requireEqual(t, "attempts before review", len(listProviderAttempts(t, s, ref, civil)), before)
			rec := s.request(t, tokenCheckerA, http.MethodPost, path, body, "")
			assertStatus(t, rec, http.StatusOK)
			requireEqual(t, "reviewed application", decodeApp(t, rec).State, StateSubmitted)
			requireEqual(t, "attempts after review", len(listProviderAttempts(t, s, ref, civil)), after)
		})
	}
}

func assertCheckerOnlyReview(t *testing.T, s *testServer, path, body string) {
	t.Helper()
	for _, token := range []string{tokenMakerA, tokenMakerCheckerA, tokenSupervisor} {
		rec := s.request(t, token, http.MethodPost, path, body, "")
		if rec.Code != http.StatusForbidden {
			t.Fatalf("%s on %s = %d, want 403", token, path, rec.Code)
		}
	}
	assertStatus(t, s.request(t, tokenCheckerB, http.MethodPost, path, body, ""), http.StatusNotFound)
}

func TestCompulsoryReturnAndRejectionRequireChecker(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		state string
		path  func(string) string
	}{{StateReturned, returnPath}, {StateRejected, rejectPath}} {
		t.Run(tc.state, func(t *testing.T) {
			t.Parallel()
			s := newTestServer(t)
			app := e6aSubmittedCompulsoryApp(t, s, tokenMakerCheckerA, "000000002")
			path, body := tc.path(app.Reference), actionBody(t, 1, "Evidence incomplete")
			assertCheckerOnlyReview(t, s, path, body)
			e6aAssertNoCompulsoryEffects(t, s, app)
			rec := s.request(t, tokenCheckerA, http.MethodPost, path, body, "")
			assertStatus(t, rec, http.StatusOK)
			requireEqual(t, "application decision", decodeApp(t, rec).State, tc.state)
		})
	}
}

func requestReviewVAT(t *testing.T, s *testServer, compulsory bool) (Application, TypeRegistration) {
	t.Helper()
	app := approveBusiness(t, s, "000000082", "Liam", "Lima", "500000.00", []any{})
	body := map[string]any{"selections": []any{map[string]any{"type": "vat"}}}
	if compulsory {
		body["compulsory"] = e6aCompulsory(e6aEvidence, "2026-11-01")
	}
	rec := s.request(t, tokenMakerCheckerA, http.MethodPost, laterTaxTypesPath(app.Taxpayer.TIN), mustJSON(t, body), "")
	assertStatus(t, rec, http.StatusOK)
	return app, decodeTypeBatch(t, rec).Registrations[0]
}

func TestCompulsoryTypeSupervisorMayOnlyApprove(t *testing.T) {
	t.Parallel()
	for _, alias := range []string{"taxpayer", "registration"} {
		for _, action := range []string{"approve", "reject"} {
			t.Run(alias+"/"+action, func(t *testing.T) {
				t.Parallel()
				s := newTestServer(t)
				app, reg := requestReviewVAT(t, s, true)
				path := typeActionPath(app.Taxpayer.TIN, reg.Reference, action)
				if alias == "registration" {
					path = "/api/v1/type-registrations/" + reg.Reference + "/" + action
				}
				body := actionBody(t, reg.Revision, "Evidence reviewed")
				token, state := tokenSupervisor, TypeRegistrationStateActive
				if action == "reject" {
					assertCheckerOnlyReview(t, s, path, body)
					token, state = tokenCheckerA, TypeRegistrationStateRejected
				} else {
					assertStatus(t, s.request(t, tokenMakerCheckerA, http.MethodPost, path, body, ""), http.StatusForbidden)
					assertStatus(t, s.request(t, tokenSupervisorB, http.MethodPost, path, body, ""), http.StatusNotFound)
				}
				rec := s.request(t, token, http.MethodPost, path, body, "")
				assertStatus(t, rec, http.StatusOK)
				requireEqual(t, "type decision", decodeTypeRegistration(t, rec).State, state)
			})
		}
	}
}

func TestTypeStatusRequiresCheckerOnEveryRoute(t *testing.T) {
	t.Parallel()
	for _, origin := range []string{"ordinary", "compulsory"} {
		for _, route := range []string{"taxpayer", "registration", "request"} {
			for _, action := range []string{"approve", "reject"} {
				t.Run(origin+"/"+route+"/"+action, func(t *testing.T) {
					t.Parallel()
					checkStatusReview(t, origin == "compulsory", route, action)
				})
			}
		}
	}
}

func checkStatusReview(t *testing.T, compulsory bool, route, action string) {
	t.Helper()
	s := newTestServerWith(t, WithOpenCasesPort(NewLocalOpenCasesAdapter()), WithSuspensionFilingPort(newSuspensionFilingAdapter()))
	app, reg := requestReviewVAT(t, s, compulsory)
	tin := app.Taxpayer.TIN
	rec := s.request(t, tokenCheckerA, http.MethodPost, typeActionPath(tin, reg.Reference, "approve"), approveBody(t, reg.Revision), "")
	assertStatus(t, rec, http.StatusOK)
	seedZeroBalances(t, s, reg.Reference)
	proposal := e3bProposeSuspension(t, &e3bFixture{s: s, app: app}, reg, "Study leave", e3cLeaveTerms(SuspensionReasonStudyLeave, e3cDay(20)))
	assertStatus(t, proposal, http.StatusOK)
	req := decodeTypeStatusRequest(t, proposal)
	path := typeStatusDecisionPath(tin, reg.Reference, req.Reference, action)
	switch route {
	case "registration":
		path = "/api/v1/type-registrations/" + reg.Reference + "/status-requests/" + req.Reference + "/" + action
	case "request":
		path = "/api/v1/type-status-requests/" + req.Reference + "/" + action
	}
	body := actionBody(t, req.TargetRevision, "Reviewed leave request")
	assertCheckerOnlyReview(t, s, path, body)
	decision := func() string {
		return scalarString(t, s.store, `SELECT decision_state FROM type_registration_status_request WHERE reference = $1`, req.Reference)
	}
	requireEqual(t, "undecided request", decision(), TypeStatusRequestPending)
	requireEqual(t, "no clearance", scalarInt(t, s.store, `SELECT count(*) FROM suspension_case`), int64(0))
	assertStatus(t, s.request(t, tokenCheckerA2, http.MethodPost, path, body, ""), http.StatusOK)
	want := TypeStatusRequestRejected
	if action == "approve" {
		want = TypeStatusRequestApproved
	}
	requireEqual(t, "decision", decision(), want)
}
