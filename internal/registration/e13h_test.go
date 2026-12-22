package registration

import (
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/mtjikuzu/civiclevy/internal/external"
	"github.com/mtjikuzu/civiclevy/internal/party"
)

const eidDrafts = "/api/v1/parties/drafts"

func eidServer(t *testing.T) *testServer {
	t.Helper()
	s := newTestServer(t)
	const record = `{"verified":true,"principal":"principal-owner","subject":"private-subject","given_names":"Ada","family_name":"Lovelace","birth_date":"1990-01-01","gender":"female","citizenship":"HOME","vital_status":"alive","document_kind":"card","issuing_country":"HOME","document_number":"000000001","evidence_token":"PROOF12345"}`
	s.partySvc.SetEID(external.LocalEID{Files: fstest.MapFS{
		"verified.json":   {Data: []byte(record)},
		"unverified.json": {Data: []byte(strings.Replace(record, "true", "false", 1))},
	}})
	return s
}

func eidBody(t *testing.T, assertion string, p map[string]any) string {
	t.Helper()
	return mustJSON(t, map[string]any{"kind": "individual", "purpose": "full", "eid_assertion": assertion, "profile": p})
}

func openEID(t *testing.T, s *testServer) party.Draft {
	t.Helper()
	rec := s.request(t, tokenOwner, http.MethodPost, eidDrafts, eidBody(t, "verified", map[string]any{}), "")
	assertStatus(t, rec, http.StatusCreated)
	var d party.Draft
	if err := json.Unmarshal(rec.Body.Bytes(), &d); err != nil {
		t.Fatal(err)
	}
	return d
}

func TestE13hVerifiedResidentLocksClaimsAndWaivesManualReview(t *testing.T) {
	t.Parallel()
	s := eidServer(t)
	d := openEID(t, s)
	for _, field := range []string{"given_names", "family_name", "birth_date", "gender", "nationality", "vital_status"} {
		if !slices.Contains(d.Schema.ReadOnlyFields, "/profile/"+field) {
			t.Errorf("unlocked %s", field)
		}
	}
	p := d.Profile
	if *p.GivenNames != "Ada" || *p.FamilyName != "Lovelace" || *p.BirthDate != "1990-01-01" || *p.Gender != "female" || *p.Nationality != "HOME" || *p.VitalStatus != "alive" || !d.Schema.IdentityReviewWaived || slices.Contains(d.Schema.RequiredFields, "/profile/evidence/reference") {
		t.Fatal(d)
	}
	body := mustJSON(t, map[string]any{"revision": 1, "profile": validIndividual()})
	rec := s.request(t, tokenOwner, http.MethodPut, eidDrafts+"/"+d.Reference, body, "")
	assertStatus(t, rec, http.StatusOK)
	snapshot := scalarString(t, s.store, `SELECT profile::text FROM party_application_version WHERE application=$1 AND revision=2`, d.Reference)
	if strings.Contains(snapshot, "private-subject") || !strings.Contains(snapshot, "eid_hash") || strings.Contains(rec.Body.String(), "eid_hash") {
		t.Fatal("incorrect binding storage")
	}
	rec = submitDraft(t, s, tokenOwner, d.Reference, 2, "")
	assertStatus(t, rec, http.StatusOK)
	assertVerification(t, s, decodeApp(t, rec), StateSubmitted, inapplicable, inapplicable, passed)
	if scalarInt(t, s.store, "SELECT count(*) FROM identity_record WHERE application=$1", d.Reference) != 1 {
		t.Fatal("missing identity reservation")
	}
}

func TestE13hChangedBirthDateOrUnverifiedAssertionCannotUseShortcut(t *testing.T) {
	t.Parallel()
	s := eidServer(t)
	p := validIndividual()
	p["birth_date"] = "1991-01-01"
	for _, tc := range []struct {
		actor, assertion string
		profile          map[string]any
	}{
		{tokenOwner, "unverified", validIndividual()}, {tokenOther, "verified", validIndividual()}, {tokenOwner, "verified", p},
	} {
		rec := s.request(t, tc.actor, http.MethodPost, eidDrafts, eidBody(t, tc.assertion, tc.profile), "")
		assertStatus(t, rec, http.StatusUnprocessableEntity)
	}
	d := openEID(t, s)
	body := mustJSON(t, map[string]any{"revision": 1, "profile": p})
	assertStatus(t, s.request(t, tokenOwner, http.MethodPut, eidDrafts+"/"+d.Reference, body, ""), http.StatusUnprocessableEntity)
	assertStatus(t, s.request(t, tokenOwner, http.MethodPost, revisePath(d.Reference), body, ""), http.StatusUnprocessableEntity)
}
