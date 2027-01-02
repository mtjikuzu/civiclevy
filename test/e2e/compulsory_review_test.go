package e2e

import (
	"fmt"
	"maps"
	"net/http"
	"slices"
	"testing"
)

const (
	compulsoryEvidence = "TURNOVER6000"
	compulsoryStart    = "2026-11-01"
)

// compulsoryWorld is one running application whose taxpayers prove their
// identity through a provisioned digital assertion, so each registers without
// a manual identity review and the journey can hold many of them.
type compulsoryWorld struct {
	t    *testing.T
	app  *app
	dir  string
	next int
}

func startCompulsoryWorld(t *testing.T, label string) *compulsoryWorld {
	t.Helper()
	dir := t.TempDir()
	a := startAppWithDelivery(t, newTestDatabase(t, label).url, nil, deliveryStepped,
		map[string]string{"CIVICLEVY_EID_DIR": dir})
	return &compulsoryWorld{t: t, app: a, dir: dir}
}

// identity provisions the next digital assertion and returns its handle and
// the mutable profile of a taxpayer whose turnover makes VAT compulsory.
func (w *compulsoryWorld) identity(principal string) (string, map[string]any) {
	w.t.Helper()
	w.next++
	names := [][2]string{
		{"Odette", "Varga"}, {"Bruno", "Achterberg"}, {"Fatima", "Quispe"}, {"Lars", "Mwangi"},
		{"Priya", "Kowalczyk"}, {"Tomas", "Reinholt"}, {"Yuki", "Abara"}, {"Ingrid", "Delacroix"},
	}
	name := names[(w.next-1)%len(names)]
	claims := eidClaims(fmt.Sprintf("%09d", 810000000+w.next), name[0], name[1], fmt.Sprintf("19%02d-03-%02d", 60+w.next, 10+w.next))
	claims["principal"] = principal
	handle := fmt.Sprintf("compulsory-%d", w.next)
	writeEIDAssertion(w.t, w.dir, handle, claims)
	profile := eidIndividualProfile(claims, map[string]any{
		"contact":         map[string]any{"email": fmt.Sprintf("compulsory%d@example.test", w.next)},
		"bank_reference":  fmt.Sprintf("BANKU%07d", w.next),
		"annual_turnover": "500000.00",
	})
	return handle, profile
}

// taxpayer registers and approves one taxpayer through the production routes.
func (w *compulsoryWorld) taxpayer() approvedTaxpayer {
	w.t.Helper()
	handle, profile := w.identity("principal-applicant-1")
	return filingRegisterEIDTaxpayer(w.t, w.app, testTokenApplicant1, handle, profile)
}

func compulsoryTerms() map[string]any {
	return map[string]any{
		"source": "evidenced_turnover", "evidence_reference": compulsoryEvidence, "statutory_start": compulsoryStart,
	}
}

// requestVAT asks a maker for compulsory VAT on the taxpayer and returns the
// pending registration.
func (w *compulsoryWorld) requestVAT(fx approvedTaxpayer) journeyTaxType {
	w.t.Helper()
	resp := journeyStepRequest(w.t, w.app, "request compulsory VAT", http.MethodPost,
		"/api/v1/taxpayers/"+fx.TIN+"/tax-types", testTokenMakerA, map[string]any{
			"selections": []any{map[string]any{"type": "vat"}}, "compulsory": compulsoryTerms(),
		})
	batch := journeyDecodeResponse[struct {
		Registrations []journeyTaxType `json:"registrations"`
	}](w.t, "request compulsory VAT", resp, http.StatusOK)
	if len(batch.Registrations) != 1 || batch.Registrations[0].State != "pending" {
		w.t.Fatalf("compulsory VAT request = %+v, want one pending registration", batch)
	}
	return batch.Registrations[0]
}

// activeVAT requests compulsory VAT and lets checker A activate it.
func (w *compulsoryWorld) activeVAT(fx approvedTaxpayer) journeyTaxType {
	w.t.Helper()
	pending := w.requestVAT(fx)
	resp := journeyCall(w.t, w.app, "approve compulsory VAT", http.MethodPost,
		"/api/v1/taxpayers/"+fx.TIN+"/tax-types/"+pending.Reference+"/approve", testTokenCheckerA, mustApprove(pending.Revision))
	return journeyDecodeResponse[journeyTaxType](w.t, "approve compulsory VAT", resp, http.StatusOK)
}

func (w *compulsoryWorld) registrationState(reference string) string {
	w.t.Helper()
	return readJSONString(w.t, w.app.store, `SELECT state FROM type_registration WHERE reference = $1`, reference)
}

// refuse posts an action as each token and requires the status with nothing
// changed in the stored rows the probe reads.
func (w *compulsoryWorld) refuse(step, path string, body map[string]any, probe func() string, wants map[string]int) {
	w.t.Helper()
	before := probe()
	for _, token := range slices.Sorted(maps.Keys(wants)) {
		want := wants[token]
		name := step + " as " + token
		journeyProblem(w.t, name, journeyStepRequest(w.t, w.app, name, http.MethodPost, path, token, body), want)
		if got := probe(); got != before {
			w.t.Fatalf("%s changed state from %q to %q", name, before, got)
		}
	}
}

// TestCompulsoryTypeRegistrationSupervisorMayOnlyApprove proves through the
// production build that a supervisor may approve a compulsory VAT request but
// cannot reject it, on both route forms, and that a maker and a supervisor of
// another office are refused.
func TestCompulsoryTypeRegistrationSupervisorMayOnlyApprove(t *testing.T) {
	t.Parallel()
	w := startCompulsoryWorld(t, "compulsorytype")
	for _, form := range []struct {
		name string
		path func(tin, reference, action string) string
	}{
		{"taxpayer route", func(tin, reference, action string) string {
			return "/api/v1/taxpayers/" + tin + "/tax-types/" + reference + "/" + action
		}},
		{"registration route", func(_, reference, action string) string {
			return "/api/v1/type-registrations/" + reference + "/" + action
		}},
	} {
		fx := w.taxpayer()
		reg := w.requestVAT(fx)
		probe := func() string { return w.registrationState(reg.Reference) }
		reject := map[string]any{"revision": reg.Revision, "reason": "Evidence requires correction"}
		w.refuse(form.name+" reject", form.path(fx.TIN, reg.Reference, "reject"), reject, probe,
			map[string]int{testTokenMakerA: http.StatusForbidden, testTokenSupervisorB: http.StatusNotFound, "supervisor-a": http.StatusForbidden})
		approve := map[string]any{"revision": reg.Revision, "reason": "Evidence reviewed"}
		w.refuse(form.name+" approve", form.path(fx.TIN, reg.Reference, "approve"), approve, probe,
			map[string]int{testTokenMakerA: http.StatusForbidden, testTokenSupervisorB: http.StatusNotFound})
		resp := journeyStepRequest(t, w.app, form.name+" supervisor approval", http.MethodPost,
			form.path(fx.TIN, reg.Reference, "approve"), "supervisor-a", approve)
		approved := journeyDecodeResponse[journeyTaxType](t, form.name+" supervisor approval", resp, http.StatusOK)
		if approved.State != "active" || w.registrationState(reg.Reference) != "active" {
			t.Fatalf("%s supervisor approval = %+v, want active", form.name, approved)
		}
	}

	fx := w.taxpayer()
	reg := w.requestVAT(fx)
	resp := journeyStepRequest(t, w.app, "checker rejection", http.MethodPost,
		"/api/v1/type-registrations/"+reg.Reference+"/reject", testTokenCheckerA,
		map[string]any{"revision": reg.Revision, "reason": "Evidence requires correction"})
	journeyStatus(t, "checker rejection", resp, http.StatusOK)
	if got := w.registrationState(reg.Reference); got != "rejected" {
		t.Fatalf("checker rejection left the registration %q, want rejected", got)
	}
	w.app.finishDelivery(t)
}

// TestCompulsoryApplicationSupervisorMayOnlyApprove proves the same rule for
// the registration application: the supervisor may approve a compulsory
// application, the return and reject decisions stay with the checker. Each
// decision runs on its own database because the example individual may hold
// only one open application.
func TestCompulsoryApplicationSupervisorMayOnlyApprove(t *testing.T) {
	t.Parallel()
	for _, action := range []string{"return", "reject", "approve"} {
		t.Run(action, func(t *testing.T) {
			t.Parallel()
			w := startCompulsoryWorld(t, "compulsoryapplication"+action)
			draft := w.compulsoryDraft()
			app := journeyDecodeResponse[applicationResponse](t, "submit "+action, journeyStepRequest(t, w.app,
				"submit "+action, http.MethodPost, "/api/v1/registrations/"+draft.Reference+"/submit", testTokenMakerA,
				map[string]any{"revision": draft.Revision}), http.StatusOK)
			if app.State != "submitted" {
				t.Fatalf("compulsory application = %+v, want submitted", app)
			}
			body := map[string]any{"revision": app.Revision}
			wants := map[string]int{testTokenMakerA: http.StatusForbidden, testTokenSupervisorB: http.StatusNotFound}
			decider, want := "supervisor-a", "completed"
			if action != "approve" {
				body["reason"] = "Insufficient supporting evidence"
				wants[testTokenSupervisorB], wants["supervisor-a"] = http.StatusForbidden, http.StatusForbidden
				decider, want = testTokenCheckerA, map[string]string{"return": "returned", "reject": "rejected"}[action]
			}
			path := "/api/v1/registrations/" + draft.Reference + "/" + action
			w.refuse(action, path, body, func() string {
				return readJSONString(t, w.app.store, `SELECT state FROM party_application WHERE reference = $1`, draft.Reference)
			}, wants)
			done := journeyDecodeResponse[applicationResponse](t, decider+" "+action, journeyStepRequest(t, w.app,
				decider+" "+action, http.MethodPost, path, decider, body), http.StatusOK)
			if done.State != want {
				t.Fatalf("%s %s = %+v, want %s", decider, action, done, want)
			}
			if action == "approve" && done.Taxpayer == nil {
				t.Fatalf("supervisor approval = %+v, want a registered taxpayer", done)
			}
			w.app.finishDelivery(t)
		})
	}
}

// compulsoryDraft creates a registration draft that carries the compulsory VAT
// declaration, as an assisting maker does, for the provisioned example
// individual, and returns it.
func (w *compulsoryWorld) compulsoryDraft() draftResponse {
	w.t.Helper()
	profile := validIndividualProfile()
	profile["annual_turnover"] = "600000.00"
	created := journeyStepRequest(w.t, w.app, "create compulsory draft", http.MethodPost, "/api/v1/parties/drafts",
		testTokenMakerA, map[string]any{
			"kind": "individual", "purpose": "full", "profile": profile,
			"selections": []any{map[string]any{"type": "vat"}}, "compulsory": compulsoryTerms(),
		})
	return journeyDecodeResponse[draftResponse](w.t, "create compulsory draft", created, http.StatusCreated)
}

// TestTypeStatusDecisionsNeedAnIndependentChecker proves through the
// production build that a supervisor who is not the independent checker cannot
// approve or reject a suspension request on any of the three decision routes,
// for an ordinary and for a compulsory VAT registration alike, and that the
// independent checker still can.
func TestTypeStatusDecisionsNeedAnIndependentChecker(t *testing.T) {
	t.Parallel()
	for _, origin := range []string{"ordinary", "compulsory"} {
		t.Run(origin, func(t *testing.T) {
			t.Parallel()
			checkTypeStatusDecisions(t, origin)
		})
	}
}

func checkTypeStatusDecisions(t *testing.T, origin string) {
	t.Helper()
	w := startCompulsoryWorld(t, "typestatus"+origin)
	routes := []struct {
		name string
		path func(tin, registration, request, action string) string
	}{
		{"taxpayer route", func(tin, registration, request, action string) string {
			return "/api/v1/taxpayers/" + tin + "/tax-types/" + registration + "/status-requests/" + request + "/" + action
		}},
		{"registration route", func(_, registration, request, action string) string {
			return "/api/v1/type-registrations/" + registration + "/status-requests/" + request + "/" + action
		}},
		{"request route", func(_, _, request, action string) string {
			return "/api/v1/type-status-requests/" + request + "/" + action
		}},
	}
	for n, route := range routes {
		name := origin + " " + route.name
		fx := w.taxpayer()
		var vat journeyTaxType
		if origin == "compulsory" {
			vat = w.activeVAT(fx)
		} else {
			vat = journeyTaxType{Reference: activateVAT(t, w.app, fx, "", "").Reference}
			vat.Revision = 1
		}
		w.app.syncFiling(t)
		proposal := journeyDecodeResponse[journeyTypeStatusRequest](t, name+" proposal", journeyStepRequest(t, w.app,
			name+" proposal", http.MethodPost,
			"/api/v1/taxpayers/"+fx.TIN+"/tax-types/"+vat.Reference+"/status-requests", testTokenApplicant1,
			map[string]any{
				"revision": vat.Revision, "proposed_state": "suspended", "reason": "Study leave",
				"reason_code": "study_leave", "event_date": "2026-12-15", "end_date": "2027-01-04",
			}), http.StatusOK)
		probe := func() string {
			return readJSONString(t, w.app.store, `SELECT decision_state || '/' ||
					(SELECT count(*) FROM suspension_case WHERE registration = $2)
					FROM type_registration_status_request WHERE reference = $1`, proposal.Reference, vat.Reference)
		}
		wants := map[string]int{
			testTokenMakerA: http.StatusForbidden, testTokenCheckerB: http.StatusNotFound,
			testTokenSupervisorB: http.StatusForbidden, "supervisor-a": http.StatusForbidden,
		}
		body := map[string]any{"revision": proposal.TargetRevision, "reason": "Reviewed leave request"}
		for _, action := range []string{"approve", "reject"} {
			w.refuse(name+" "+action, route.path(fx.TIN, vat.Reference, proposal.Reference, action), body, probe, wants)
		}
		if got := probe(); got != "pending/0" {
			t.Fatalf("%s left the request %q, want pending/0", name, got)
		}
		action, want := "approve", "approved/1"
		if n%2 == 1 {
			action, want = "reject", "rejected/0"
		}
		step := name + " independent " + action
		journeyStatus(t, step, journeyStepRequest(t, w.app, step, http.MethodPost,
			route.path(fx.TIN, vat.Reference, proposal.Reference, action), "checker-a2", body), http.StatusOK)
		if got := probe(); got != want {
			t.Fatalf("%s left the request %q, want %s", step, got, want)
		}
	}
	w.app.finishDelivery(t)
}
