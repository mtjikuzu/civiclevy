package registration

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/party"
)

// e8efOrganisation returns a full organisation profile that does not collide
// with the profiles of other organisations in the same test.
func e8efOrganisation(number, name string) map[string]any {
	profile := validOrganisation()
	profile["company_number"] = number
	profile["registered_name"] = name
	profile["trading_name"] = name
	profile["bank_reference"] = "BANKNEW" + number[len(number)-5:]
	return profile
}

// e8efAllowCompany adds one company to the simulated company register, keeping
// the companies already accepted.
func e8efAllowCompany(s *testServer, number, name string) {
	simulation := s.svc.simulations[company]
	previous := simulation.match
	simulation.match = func(fields map[string]string) bool {
		if previous != nil && previous(fields) {
			return true
		}
		return fields["company_number"] == number && fields["incorporation_country"] == "HOME" &&
			fields["registered_name"] == name && fields["incorporation_date"] == "2020-01-01"
	}
	s.svc.simulations[company] = simulation
}

// e8efApproveIndividual approves a full individual taxpayer owned by the token's
// principal, after adding the person to the simulated civil register.
func e8efApproveIndividual(t *testing.T, s *testServer, token, number, given, family string) Application {
	t.Helper()
	s.addCivilRecord(number, given+" "+family)
	return e8bApproveAs(t, s, token, e12eProfile(number, given, family))
}

func e8efApproveOrganisation(t *testing.T, s *testServer, token string, profile map[string]any) Application {
	t.Helper()
	e8efAllowCompany(s, profile["company_number"].(string), profile["registered_name"].(string))
	allowBankTokenForProof(t, s, profile["bank_reference"].(string), "COMPANY12345")
	draft := createDraft(t, s, token, "organisation", "full", profile)
	assertStatus(t, submitDraft(t, s, token, draft.Reference, 1, ""), http.StatusOK)
	rec := s.request(t, tokenCheckerA, http.MethodPost, approvePath(draft.Reference), reviewApproveBody(t, 1), "")
	assertStatus(t, rec, http.StatusOK)
	app := decodeApp(t, rec)
	if app.Taxpayer == nil {
		t.Fatalf("approved organisation has no taxpayer: %+v", app)
	}
	return app
}

// e8efRegisterRole registers a representative role of the kind and returns it.
func e8efRegisterRole(t *testing.T, s *testServer, token, tin, kind, practice string) RepresentativeAgent {
	t.Helper()
	body := map[string]any{"kind": kind}
	if practice != "" {
		e8aSeedPractice(t, s, kind, practice, true)
		body["practice_number"] = practice
	}
	rec := s.request(t, token, http.MethodPost, e8aPath(tin), mustJSON(t, body), "")
	assertStatus(t, rec, http.StatusOK)
	return e8aDecodeAgent(t, rec.Body.Bytes())
}

func e8efOfferBody(t *testing.T, agent RepresentativeAgent, from, until string) string {
	t.Helper()
	return mustJSON(t, map[string]any{
		"representative": agent.Reference,
		"actions":        []string{"read_profile"},
		"valid_from":     from,
		"valid_until":    until,
	})
}

func e8efOffer(t *testing.T, s *testServer, token, clientTIN string, agent RepresentativeAgent) RepresentativeMandate {
	t.Helper()
	rec := s.request(t, token, http.MethodPost, e8bMandatePath(clientTIN),
		e8efOfferBody(t, agent, "2026-05-01", "2026-08-01"), "")
	assertStatus(t, rec, http.StatusOK)
	return decodeMandate(t, rec.Body.Bytes())
}

func e8efMandateAction(t *testing.T, s *testServer, token, clientTIN, mandate, action string) *httptest.ResponseRecorder {
	t.Helper()
	return s.request(t, token, http.MethodPost, e8bMandatePath(clientTIN)+"/"+mandate+"/"+action, `{}`, "")
}

func e8efGetMandate(t *testing.T, s *testServer, token, clientTIN, mandate string) RepresentativeMandate {
	t.Helper()
	return decodeMandate(t, mustGetMandate(t, s, token, clientTIN, mandate))
}

// e8efProblemFields decodes the field errors of a problem response.
func e8efProblemFields(t *testing.T, rec *httptest.ResponseRecorder) []party.FieldIssue {
	t.Helper()
	var problem struct {
		Errors []party.FieldIssue `json:"errors"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &problem); err != nil {
		t.Fatalf("decode problem %q: %v", rec.Body.String(), err)
	}
	return problem.Errors
}

func e8efAssertFieldError(t *testing.T, rec *httptest.ResponseRecorder, pointer, reason string) {
	t.Helper()
	assertStatus(t, rec, http.StatusUnprocessableEntity)
	for _, issue := range e8efProblemFields(t, rec) {
		if issue.Pointer == pointer && issue.Reason == reason {
			return
		}
	}
	t.Fatalf("response %s has no field error %s %s", rec.Body.String(), pointer, reason)
}

func e8efNewServer(t *testing.T) (*testServer, *mutableClock) {
	t.Helper()
	s := newTestServerWithPack(t, e8aTestPack(t))
	mc := useMutableClock(t, s)
	mc.Set(time.Date(2026, 5, 1, 9, 0, 0, 0, time.UTC))
	return s, mc
}

// TestE8eCase1OrganisationOnlyKindRefusesIndividualClient covers case 1: a public
// officer kind marked organisation-only is refused for an individual client with
// a field error, and accepted for an organisation client.
func TestE8eCase1OrganisationOnlyKindRefusesIndividualClient(t *testing.T) {
	t.Parallel()
	s, _ := e8efNewServer(t)
	client := e8efApproveIndividual(t, s, tokenOwner, "000000002", "Ada", "Lovelace")
	rep := e8efApproveIndividual(t, s, tokenOther, "000000009", "Grace", "Hopper")
	officer := e8efRegisterRole(t, s, tokenOther, rep.Taxpayer.TIN, "public_officer", "")

	rec := s.request(t, tokenOwner, http.MethodPost, e8bMandatePath(client.Taxpayer.TIN),
		e8efOfferBody(t, officer, "2026-05-01", "2026-08-01"), "")
	e8efAssertFieldError(t, rec, "/representative", "client_not_organisation")
	if got := scalarInt(t, s.store, `SELECT count(*) FROM representative_mandate`); got != 0 {
		t.Fatalf("refused offer left %d mandates", got)
	}

	company := e8efApproveOrganisation(t, s, tokenOwner, e8efOrganisation("00004321", "Acme Trading Ltd"))
	mandate := e8efOffer(t, s, tokenOwner, company.Taxpayer.TIN, officer)
	assertStatus(t, e8efMandateAction(t, s, tokenOther, company.Taxpayer.TIN, mandate.Reference, "accept"), http.StatusOK)
	if got := e8efGetMandate(t, s, tokenOwner, company.Taxpayer.TIN, mandate.Reference); got.EffectiveState != MandateStateAccepted {
		t.Fatalf("organisation client mandate = %+v", got)
	}
}

// TestE8eRepresentativeMustBeIndividualWhenKindRequiresIt covers the second kind
// flag: an individual-representative kind cannot be held by an organisation.
func TestE8eRepresentativeMustBeIndividualWhenKindRequiresIt(t *testing.T) {
	t.Parallel()
	s, _ := e8efNewServer(t)
	client := e8efApproveOrganisation(t, s, tokenOwner, e8efOrganisation("00004321", "Acme Trading Ltd"))
	repOrg := e8efApproveOrganisation(t, s, tokenOther, e8efOrganisation("00005555", "Beta Services Ltd"))
	officer := e8efRegisterRole(t, s, tokenOther, repOrg.Taxpayer.TIN, "public_officer", "")

	rec := s.request(t, tokenOwner, http.MethodPost, e8bMandatePath(client.Taxpayer.TIN),
		e8efOfferBody(t, officer, "2026-05-01", "2026-08-01"), "")
	e8efAssertFieldError(t, rec, "/representative", "representative_not_individual")

	// A kind without the flag has no such limit: an organisation may hold a bookkeeper role.
	bookkeeper := e8efRegisterRole(t, s, tokenOther, repOrg.Taxpayer.TIN, "bookkeeper", "")
	e8efOffer(t, s, tokenOwner, client.Taxpayer.TIN, bookkeeper)
}

// TestE8eKindFlagsAreRecheckedAtAcceptance proves a pack change between offer
// and acceptance is applied when the mandate would come into force.
func TestE8eKindFlagsAreRecheckedAtAcceptance(t *testing.T) {
	t.Parallel()
	s, _ := e8efNewServer(t)
	client := e8efApproveIndividual(t, s, tokenOwner, "000000002", "Ada", "Lovelace")
	rep := e8efApproveIndividual(t, s, tokenOther, "000000009", "Grace", "Hopper")
	bookkeeper := e8efRegisterRole(t, s, tokenOther, rep.Taxpayer.TIN, "bookkeeper", "")
	mandate := e8efOffer(t, s, tokenOwner, client.Taxpayer.TIN, bookkeeper)

	setKind := func(mutate func(*countrypack.MandateKind)) {
		for i := range s.pack.Mandates.Kinds {
			if s.pack.Mandates.Kinds[i].Code == "bookkeeper" {
				mutate(&s.pack.Mandates.Kinds[i])
			}
		}
	}
	setKind(func(k *countrypack.MandateKind) { k.OrganisationOnly = true })
	e8efAssertFieldError(t, e8efMandateAction(t, s, tokenOther, client.Taxpayer.TIN, mandate.Reference, "accept"),
		"/representative", "client_not_organisation")
	setKind(func(k *countrypack.MandateKind) { k.OrganisationOnly = false; k.RepresentativeIndividual = true })
	assertStatus(t, e8efMandateAction(t, s, tokenOther, client.Taxpayer.TIN, mandate.Reference, "accept"), http.StatusOK)

	// A second offer after the kind is removed from the pack cannot be accepted.
	rep2 := e8efApproveIndividual(t, s, tokenOther, "000000010", "Edsger", "Dijkstra")
	second := e8efRegisterRole(t, s, tokenOther, rep2.Taxpayer.TIN, "bookkeeper", "")
	setKind(func(k *countrypack.MandateKind) { k.MaxAcceptedPerClient = 2 })
	offered := e8efOffer(t, s, tokenOwner, client.Taxpayer.TIN, second)
	kinds := s.pack.Mandates.Kinds
	s.pack.Mandates.Kinds = nil
	assertStatus(t, e8efMandateAction(t, s, tokenOther, client.Taxpayer.TIN, offered.Reference, "accept"), http.StatusConflict)
	s.pack.Mandates.Kinds = kinds
}

// TestE8eCase2PerClientKindCapStopsSecondAcceptance covers case 2: a bookkeeper
// kind limited to one per client refuses the second acceptance and leaves the
// first mandate accepted.
func TestE8eCase2PerClientKindCapStopsSecondAcceptance(t *testing.T) {
	t.Parallel()
	s, _ := e8efNewServer(t)
	client := e8efApproveIndividual(t, s, tokenOther, "000000002", "Ada", "Lovelace")
	repOne := e8efApproveIndividual(t, s, tokenOwner, "000000009", "Grace", "Hopper")
	repTwo := e8efApproveIndividual(t, s, tokenOwner, "000000010", "Edsger", "Dijkstra")
	bookOne := e8efRegisterRole(t, s, tokenOwner, repOne.Taxpayer.TIN, "bookkeeper", "")
	bookTwo := e8efRegisterRole(t, s, tokenOwner, repTwo.Taxpayer.TIN, "bookkeeper", "")

	first := e8efOffer(t, s, tokenOther, client.Taxpayer.TIN, bookOne)
	second := e8efOffer(t, s, tokenOther, client.Taxpayer.TIN, bookTwo)
	assertStatus(t, e8efMandateAction(t, s, tokenOwner, client.Taxpayer.TIN, first.Reference, "accept"), http.StatusOK)

	rec := e8efMandateAction(t, s, tokenOwner, client.Taxpayer.TIN, second.Reference, "accept")
	assertStatus(t, rec, http.StatusConflict)
	if got := e8efGetMandate(t, s, tokenOther, client.Taxpayer.TIN, first.Reference); got.State != MandateStateAccepted {
		t.Fatalf("first mandate after refused second acceptance = %+v", got)
	}
	if got := e8efGetMandate(t, s, tokenOther, client.Taxpayer.TIN, second.Reference); got.State != MandateStateOffered {
		t.Fatalf("second mandate after refused acceptance = %+v", got)
	}

	// A new offer for the kind is refused while the cap is full.
	repThree := e8efApproveIndividual(t, s, tokenOwner, "000000011", "Barbara", "Liskov")
	bookThree := e8efRegisterRole(t, s, tokenOwner, repThree.Taxpayer.TIN, "bookkeeper", "")
	assertStatus(t, s.request(t, tokenOther, http.MethodPost, e8bMandatePath(client.Taxpayer.TIN),
		e8efOfferBody(t, bookThree, "2026-05-01", "2026-08-01"), ""), http.StatusConflict)

	// Ending the first mandate frees the slot, and the second may now accept.
	assertStatus(t, s.request(t, tokenOther, http.MethodPost,
		e8bMandatePath(client.Taxpayer.TIN)+"/"+first.Reference+"/revoke", `{"reason":"replaced"}`, ""), http.StatusOK)
	assertStatus(t, e8efMandateAction(t, s, tokenOwner, client.Taxpayer.TIN, second.Reference, "accept"), http.StatusOK)
}

// TestE8ePerClientKindCapIgnoresExpiredAndOtherKinds proves the cap counts only
// accepted mandates in force, and counts each kind separately.
func TestE8ePerClientKindCapIgnoresExpiredAndOtherKinds(t *testing.T) {
	t.Parallel()
	s, mc := e8efNewServer(t)
	client := e8efApproveIndividual(t, s, tokenOther, "000000002", "Ada", "Lovelace")
	repOne := e8efApproveIndividual(t, s, tokenOwner, "000000009", "Grace", "Hopper")
	repTwo := e8efApproveIndividual(t, s, tokenOwner, "000000010", "Edsger", "Dijkstra")
	bookOne := e8efRegisterRole(t, s, tokenOwner, repOne.Taxpayer.TIN, "bookkeeper", "")
	bookTwo := e8efRegisterRole(t, s, tokenOwner, repTwo.Taxpayer.TIN, "bookkeeper", "")
	repThree := e8efApproveIndividual(t, s, tokenOwner, "000000011", "Barbara", "Liskov")
	practitioner := e8efRegisterRole(t, s, tokenOwner, repThree.Taxpayer.TIN, "tax_practitioner", "PR-000777")

	short := s.request(t, tokenOther, http.MethodPost, e8bMandatePath(client.Taxpayer.TIN),
		e8efOfferBody(t, bookOne, "2026-05-01", "2026-05-10"), "")
	assertStatus(t, short, http.StatusOK)
	assertStatus(t, e8efMandateAction(t, s, tokenOwner, client.Taxpayer.TIN, decodeMandate(t, short.Body.Bytes()).Reference, "accept"), http.StatusOK)

	// A different kind is counted on its own.
	other := e8efOffer(t, s, tokenOther, client.Taxpayer.TIN, practitioner)
	assertStatus(t, e8efMandateAction(t, s, tokenOwner, client.Taxpayer.TIN, other.Reference, "accept"), http.StatusOK)

	// The bookkeeper slot is taken until the accepted mandate reaches its end day.
	mc.Set(time.Date(2026, 5, 9, 9, 0, 0, 0, time.UTC))
	assertStatus(t, s.request(t, tokenOther, http.MethodPost, e8bMandatePath(client.Taxpayer.TIN),
		e8efOfferBody(t, bookTwo, "2026-05-09", "2026-08-01"), ""), http.StatusConflict)
	mc.Set(time.Date(2026, 5, 10, 9, 0, 0, 0, time.UTC))
	rec := s.request(t, tokenOther, http.MethodPost, e8bMandatePath(client.Taxpayer.TIN),
		e8efOfferBody(t, bookTwo, "2026-05-10", "2026-08-01"), "")
	assertStatus(t, rec, http.StatusOK)
}

// TestE8eConcurrentAcceptancesNeverExceedTheKindCap races two acceptances for a
// kind limited to one per client: exactly one commits.
func TestE8eConcurrentAcceptancesNeverExceedTheKindCap(t *testing.T) {
	t.Parallel()
	s, _ := e8efNewServer(t)
	client := e8efApproveIndividual(t, s, tokenOther, "000000002", "Ada", "Lovelace")
	repOne := e8efApproveIndividual(t, s, tokenOwner, "000000009", "Grace", "Hopper")
	repTwo := e8efApproveIndividual(t, s, tokenOwner, "000000010", "Edsger", "Dijkstra")
	bookOne := e8efRegisterRole(t, s, tokenOwner, repOne.Taxpayer.TIN, "bookkeeper", "")
	bookTwo := e8efRegisterRole(t, s, tokenOwner, repTwo.Taxpayer.TIN, "bookkeeper", "")
	mandates := []RepresentativeMandate{
		e8efOffer(t, s, tokenOther, client.Taxpayer.TIN, bookOne),
		e8efOffer(t, s, tokenOther, client.Taxpayer.TIN, bookTwo),
	}

	owner := auth.Principal{ID: domain.PrincipalID("principal-owner"), Roles: []auth.Role{auth.RoleApplicant}}
	errs := make([]error, len(mandates))
	var wg sync.WaitGroup
	for i := range mandates {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, errs[i] = s.svc.MandateAction(t.Context(), owner, "race", client.Taxpayer.TIN, mandates[i].Reference, mandateActionAccept, MandateActionRequest{})
		}()
	}
	wg.Wait()
	accepted := scalarInt(t, s.store, `SELECT count(*) FROM representative_mandate WHERE state = 'accepted'`)
	if accepted != 1 {
		t.Fatalf("accepted mandates after race = %d, want 1 (errors %v)", accepted, errs)
	}
}
