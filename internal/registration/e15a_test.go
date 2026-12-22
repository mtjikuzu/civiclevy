package registration

import (
	"encoding/json"
	"net/http"
	"os"
	"strings"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
)

const (
	secondaryLookup = "/api/v1/taxpayers/secondary-lookup"
	passportLink    = `{"kind":"passport","value":"ab-123456","state":"active","reason":"document inspected"}`
)

func secondaryPath(tin string) string { return "/api/v1/taxpayers/" + tin + "/secondary-identifiers" }

func secondaryChange(t *testing.T, s *testServer, tin, body string) {
	t.Helper()
	path := secondaryPath(tin)
	rec := s.request(t, tokenMakerA, http.MethodPost, path, body, "")
	assertStatus(t, rec, http.StatusOK)
	var req struct{ Reference string }
	if err := json.Unmarshal(rec.Body.Bytes(), &req); err != nil {
		t.Fatal(err)
	}
	assertStatus(t, s.request(t, tokenCheckerA, http.MethodPost, path+"/"+req.Reference+"/approve", `{"revision":1}`, ""), http.StatusOK)
}

func TestE15aRevokedPassportCannotBeReissued(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	a := e12eApprove(t, s, tokenOwner, e12eProfile("000000002", "Ada", "Lovelace")).Taxpayer.TIN
	b := e12eApprove(t, s, tokenOther, e12eProfile("000000009", "Grace", "Hopper")).Taxpayer.TIN
	secondaryChange(t, s, a, passportLink)
	secondaryChange(t, s, a, `{"kind":"passport","value":"AB 123456","state":"revoked","reason":"reported lost"}`)
	assertStatus(t, s.request(t, tokenMakerA, http.MethodPost, secondaryPath(b), passportLink, ""), http.StatusConflict)
	rec := s.request(t, tokenCheckerA, http.MethodGet, secondaryPath(a), "", "")
	assertStatus(t, rec, http.StatusOK)
	if !strings.Contains(rec.Body.String(), `"state":"revoked"`) || !strings.Contains(rec.Body.String(), "AB123456") {
		t.Fatal(rec.Body.String())
	}
}

func TestE15aVATActivationRetryIssuesOneReference(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	app := e12eApprove(t, s, tokenOwner, e12eProfile("000000002", "Ada", "Lovelace"))
	verifiedProof(t, s, app.Reference, turnoverProof)
	tin := app.Taxpayer.TIN
	vat := activateTypes(t, s, tin, fixedInstant.Format(isoDateLayout), "vat")["vat"]
	assertStatus(t, s.request(t, tokenCheckerA, http.MethodPost, typeActionPath(tin, vat.Reference, "activate"), "", ""), http.StatusOK)
	rec := s.request(t, tokenCheckerA, http.MethodGet, secondaryPath(tin), "", "")
	assertStatus(t, rec, http.StatusOK)
	if strings.Count(rec.Body.String(), `"kind":"vat_account"`) != 1 || !strings.Contains(rec.Body.String(), `"state":"active"`) {
		t.Fatal(rec.Body.String())
	}
}

func TestE15aGroupedAndRawTINFindSameParty(t *testing.T) {
	t.Parallel()
	data, err := os.ReadFile("../countrypack/packs/republic-of-example.json")
	if err != nil {
		t.Fatal(err)
	}
	var raw map[string]any
	if err := json.Unmarshal(data, &raw); err != nil {
		t.Fatal(err)
	}
	raw["tin"] = map[string]any{"serialDigits": 7, "minSerial": 1234567, "maxSerial": 9999999, "algorithm": "mod11", "weights": []int{3, 1, 1, 1, 1, 1, 1}, "displayPattern": "####-###-#"}
	pack, err := countrypack.Load([]byte(mustJSON(t, raw)), clock.NewFixedClock(fixedInstant))
	if err != nil {
		t.Fatal(err)
	}
	s := newTestServerWithPack(t, pack)
	app := e12eApprove(t, s, tokenOwner, e12eProfile("000000002", "Ada", "Lovelace"))
	if app.Taxpayer.TIN != "12345678" {
		t.Fatal(app.Taxpayer.TIN)
	}
	for _, tin := range []string{"12345678", "1234-567-8"} {
		rec := s.request(t, tokenMakerA, http.MethodGet, "/api/v1/taxpayers/"+tin, "", "")
		assertStatus(t, rec, http.StatusOK)
		if !strings.Contains(rec.Body.String(), `"display_tin":"1234-567-8"`) || !strings.Contains(rec.Body.String(), app.TaxpayerRef) {
			t.Fatal("missing grouped TIN or wrong taxpayer")
		}
	}
}

const (
	passportSearch    = `{"kind":"passport","value":"a-b 123456"}`
	secondaryRevision = `{"revision":1}`
)

func proposeIdentifier(t *testing.T, s *testServer, tin, actor string) string {
	t.Helper()
	rec := s.request(t, actor, http.MethodPost, secondaryPath(tin), passportLink, "")
	assertStatus(t, rec, http.StatusOK)
	var c secondaryChangeRecord
	if err := json.Unmarshal(rec.Body.Bytes(), &c); err != nil || c.Decision != secondaryPending || c.Value != "AB123456" {
		t.Fatalf("pending proposal: %s", rec.Body.String())
	}
	return secondaryPath(tin) + "/" + c.Reference
}

func TestE15aIndependentReviewAndOfficeScope(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	tin := e12eApprove(t, s, tokenOwner, e12eProfile("000000002", "Ada", "Lovelace")).Taxpayer.TIN
	path := secondaryPath(tin)
	assertStatus(t, s.request(t, tokenOwner, http.MethodPost, path, passportLink, ""), http.StatusForbidden)
	assertStatus(t, s.request(t, tokenMakerB, http.MethodPost, path, passportLink, ""), http.StatusNotFound)
	proposal := proposeIdentifier(t, s, tin, tokenMakerCheckerA)
	queue := s.request(t, tokenCheckerA, http.MethodGet, path, "", "")
	assertStatus(t, queue, http.StatusOK)
	if !strings.Contains(queue.Body.String(), "document inspected") {
		t.Fatal("checker cannot inspect pending reason")
	}
	approve := proposal + "/approve"
	assertStatus(t, s.request(t, tokenMakerCheckerA, http.MethodPost, approve, secondaryRevision, ""), http.StatusForbidden)
	assertStatus(t, s.request(t, tokenCheckerA, http.MethodPost, approve, `{"revision":2}`, ""), http.StatusConflict)
	assertStatus(t, s.request(t, tokenCheckerA, http.MethodPost, secondaryLookup, passportSearch, ""), http.StatusNotFound)
	assertStatus(t, s.request(t, tokenCheckerA, http.MethodPost, approve, secondaryRevision, "approve-once"), http.StatusOK)
	assertStatus(t, s.request(t, tokenCheckerA, http.MethodPost, approve, secondaryRevision, "approve-once"), http.StatusOK)
	rec := s.request(t, tokenMakerA, http.MethodPost, secondaryLookup, passportSearch, "")
	assertStatus(t, rec, http.StatusOK)
	if !strings.Contains(rec.Body.String(), tin) || strings.Contains(rec.Body.String(), "AB123456") {
		t.Fatal(rec.Body.String())
	}
	assertStatus(t, s.request(t, tokenMakerB, http.MethodPost, secondaryLookup, passportSearch, ""), http.StatusNotFound)
	assertStatus(t, s.request(t, tokenOwner, http.MethodPost, secondaryLookup, passportSearch, ""), http.StatusForbidden)
	assertStatus(t, s.request(t, tokenOwner, http.MethodGet, path, "", ""), http.StatusForbidden)
	assertStatus(t, s.request(t, tokenMakerB, http.MethodGet, path, "", ""), http.StatusNotFound)
	secondaryChange(t, s, tin, strings.Replace(passportLink, "active", "historical", 1))
	assertStatus(t, s.request(t, tokenMakerA, http.MethodPost, path, passportLink, ""), http.StatusConflict)
	secondaryChange(t, s, tin, strings.Replace(passportLink, "123456", "123457", 1))
	assertStatus(t, s.request(t, tokenCheckerA, http.MethodPost, secondaryLookup, passportSearch, ""), http.StatusNotFound)
}

func TestE15aCompetingProposalsRecheckOnApproval(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	a := e12eApprove(t, s, tokenOwner, e12eProfile("000000002", "Ada", "Lovelace")).Taxpayer.TIN
	b := e12eApprove(t, s, tokenOther, e12eProfile("000000009", "Grace", "Hopper")).Taxpayer.TIN
	pending := proposeIdentifier(t, s, b, tokenMakerA)
	secondaryChange(t, s, a, passportLink)
	assertStatus(t, s.request(t, tokenCheckerA, http.MethodPost, pending+"/approve", secondaryRevision, ""), http.StatusConflict)
	assertStatus(t, s.request(t, tokenCheckerA, http.MethodPost, pending+"/reject", secondaryRevision, ""), http.StatusOK)
	assertStatus(t, s.request(t, tokenCheckerA, http.MethodPost, pending+"/approve", secondaryRevision, ""), http.StatusNotFound)
}

func TestE15aRejectsInvalidRequests(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	tin := e12eApprove(t, s, tokenOwner, e12eProfile("000000002", "Ada", "Lovelace")).Taxpayer.TIN
	path := secondaryPath(tin)
	for _, body := range []string{
		strings.Replace(passportLink, "document inspected", " ", 1),
		strings.Replace(passportLink, "active", "invalid", 1),
		strings.Replace(passportLink, "ab-", "!", 1),
		strings.Replace(passportLink, "passport", "unknown", 1),
		`{"kind":"vat_account","value":"000000003","state":"active","reason":"manual"}`,
	} {
		assertStatus(t, s.request(t, tokenMakerA, http.MethodPost, path, body, ""), http.StatusUnprocessableEntity)
	}
	assertStatus(t, s.request(t, tokenMakerA, http.MethodPost, secondaryLookup, "{}", ""), http.StatusUnprocessableEntity)
	assertStatus(t, s.request(t, tokenMakerA, http.MethodPost, path, "{", ""), http.StatusBadRequest)
	assertStatus(t, s.request(t, tokenMakerA, http.MethodPut, path, "", ""), http.StatusMethodNotAllowed)
	assertStatus(t, s.request(t, tokenCheckerA, http.MethodPost, path+"/unknown/approve", "{", ""), http.StatusBadRequest)
	assertStatus(t, s.request(t, tokenMakerA, http.MethodPost, secondaryLookup, "{", ""), http.StatusBadRequest)
}

func TestE15aCustomsHistorySharesPermanentReservation(t *testing.T) {
	t.Parallel()
	s := newTestServerWithPack(t, e12eSeparatePack(t))
	tin := e12eApprove(t, s, tokenOwner, e12eProfile("000000002", "Ada", "Lovelace")).Taxpayer.TIN
	const body = `{"customs_code":"ab-123456"}`
	assertStatus(t, s.request(t, tokenMakerA, http.MethodPost, e12eLinkPath(tin), body, ""), http.StatusOK)
	secondaryChange(t, s, tin, passportLink)
	secondaryChange(t, s, tin, `{"kind":"customs","value":"AB123456","state":"revoked","reason":"withdrawn"}`)
	assertStatus(t, s.request(t, tokenMakerA, http.MethodPost, e12eLinkPath(tin), body, ""), http.StatusConflict)
	assertStatus(t, s.request(t, tokenMakerA, http.MethodPost, e12eLinkPath(tin), `{"customs_code":"CC123456"}`, ""), http.StatusConflict)
	secondaryChange(t, s, tin, `{"kind":"customs","value":"CC123456","state":"active","reason":"replacement"}`)
	assertStatus(t, s.request(t, tokenMakerA, http.MethodPost, secondaryLookup, passportSearch, ""), http.StatusOK)
}

func TestE15aDecisionFailureRollsBackIdentifierAndHistory(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	tin := e12eApprove(t, s, tokenOwner, e12eProfile("000000002", "Ada", "Lovelace")).Taxpayer.TIN
	path := secondaryPath(tin)
	failInsert := failRelation(t, s, "fail_secondary_insert", "secondary_change", "INSERT")
	assertStatus(t, s.request(t, tokenMakerA, http.MethodPost, path, passportLink, ""), http.StatusInternalServerError)
	failInsert()
	proposal := proposeIdentifier(t, s, tin, tokenMakerA)
	failDecision := failRelation(t, s, "fail_secondary_decision", "secondary_change", "UPDATE")
	assertStatus(t, s.request(t, tokenCheckerA, http.MethodPost, proposal+"/approve", secondaryRevision, ""), http.StatusInternalServerError)
	failDecision()
	if scalarInt(t, s.store, `SELECT count(*) FROM secondary_identifier`) != 0 || scalarInt(t, s.store, `SELECT count(*) FROM history_record WHERE action='identifier_active'`) != 0 {
		t.Fatal("identifier or history survived a failed decision")
	}
	assertStatus(t, s.request(t, tokenCheckerA, http.MethodPost, proposal+"/approve", secondaryRevision, ""), http.StatusOK)
	failAudit := failRelation(t, s, "fail_secondary_read", "audit_record", "INSERT")
	defer failAudit()
	assertStatus(t, s.request(t, tokenCheckerA, http.MethodGet, path, "", ""), http.StatusInternalServerError)
}
