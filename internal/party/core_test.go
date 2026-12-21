package party

import (
	"net/http"
	"strings"
	"testing"
	"time"
)

func TestIndividualDraftJourney(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	created := createIndividualDraft(t, s)
	assertIndividualDraftRow(t, s, created)
	assertIndividualDraftCounts(t, s, created)
	assertIndividualDraftRevision(t, s, created)
	assertIndividualDraftRead(t, s, created)
	assertIndividualDraftCompleteness(t, s, created)
}

func createIndividualDraft(t *testing.T, s *testServer) Draft {
	t.Helper()
	createRec := s.request(t, tokenOwner, http.MethodPost, "/api/v1/parties/drafts",
		createBody(t, "individual", "full", map[string]any{}), "")
	assertStatus(t, createRec, http.StatusCreated)
	created := decodeDraft(t, createRec)
	if created.Revision != 1 || created.State != "draft" || created.Kind != "individual" {
		t.Fatalf("created draft = %+v", created)
	}
	if created.Owner != "principal-owner" || created.Source != "self_service" {
		t.Fatalf("created ownership = owner %q source %q", created.Owner, created.Source)
	}
	if created.Profile.GivenNames != nil {
		t.Fatalf("sparse draft unexpectedly has given names %v", *created.Profile.GivenNames)
	}
	return created
}

func assertIndividualDraftRow(t *testing.T, s *testServer, created Draft) {
	t.Helper()
	var kind, purpose, state, owner, source, maker, office, packVersion string
	var revision int
	var createdAt, updatedAt time.Time
	err := s.store.QueryRow(t.Context(),
		`SELECT kind, purpose, state, owner, source, maker, office, pack_version, revision, created_at, updated_at
		 FROM party_application WHERE reference = $1`, created.Reference,
	).Scan(&kind, &purpose, &state, &owner, &source, &maker, &office, &packVersion, &revision, &createdAt, &updatedAt)
	if err != nil {
		t.Fatalf("fresh read application: %v", err)
	}
	if kind != "individual" || purpose != "full" || state != "draft" || revision != 1 {
		t.Fatalf("application row = %s/%s/%s rev %d", kind, purpose, state, revision)
	}
	if owner != "principal-owner" || source != "self_service" || maker != "principal-owner" || office != "A" {
		t.Fatalf("application ownership = owner %q source %q maker %q office %q", owner, source, maker, office)
	}
	if packVersion != "EXAMPLE-1" || !createdAt.Equal(fixedInstant) || !updatedAt.Equal(fixedInstant) {
		t.Fatalf("application edition/time = %q %v %v", packVersion, createdAt, updatedAt)
	}
}

func assertIndividualDraftCounts(t *testing.T, s *testServer, created Draft) {
	t.Helper()
	if got := scalarInt(t, s.store, `SELECT count(*) FROM party_application_version WHERE application = $1`, created.Reference); got != 1 {
		t.Fatalf("version rows = %d, want 1", got)
	}
	if got := scalarInt(t, s.store, `SELECT count(*) FROM party_application_contributor WHERE application = $1 AND principal = 'principal-owner'`, created.Reference); got != 1 {
		t.Fatalf("contributor rows = %d, want 1", got)
	}
	if got := scalarInt(t, s.store, `SELECT count(*) FROM history_record WHERE target = $1 AND action = 'draft_created'`, created.Reference); got != 1 {
		t.Fatalf("created history rows = %d, want 1", got)
	}
}

func assertIndividualDraftRevision(t *testing.T, s *testServer, created Draft) {
	t.Helper()
	reviseRec := s.request(t, tokenOwner, http.MethodPut, "/api/v1/parties/drafts/"+created.Reference,
		reviseBody(t, 1, validIndividual()), "")
	assertStatus(t, reviseRec, http.StatusOK)
	revised := decodeDraft(t, reviseRec)
	if revised.Revision != 2 {
		t.Fatalf("revised revision = %d, want 2", revised.Revision)
	}
	if revised.Profile.GivenNames == nil || *revised.Profile.GivenNames != "Ada" {
		t.Fatalf("revised given names = %v", revised.Profile.GivenNames)
	}
	if revised.Profile.AnnualTurnover == nil || revised.Profile.AnnualTurnover.String() != "100000.00" {
		t.Fatalf("revised turnover = %v, want exact 100000.00", revised.Profile.AnnualTurnover)
	}
	assertIndividualDraftStoredRevision(t, s, created)
}

func assertIndividualDraftStoredRevision(t *testing.T, s *testServer, created Draft) {
	t.Helper()
	if got := scalarInt(t, s.store, `SELECT revision FROM party_application WHERE reference = $1`, created.Reference); got != 2 {
		t.Fatalf("stored revision = %d, want 2", got)
	}
	if got := scalarInt(t, s.store, `SELECT count(*) FROM party_application_version WHERE application = $1`, created.Reference); got != 2 {
		t.Fatalf("version rows = %d, want 2", got)
	}
	if got := scalarString(t, s.store,
		`SELECT profile->>'given_names' FROM party_application_version WHERE application = $1 AND revision = 2`,
		created.Reference); got != "Ada" {
		t.Fatalf("stored revision 2 given_names = %q", got)
	}
	if got := scalarString(t, s.store,
		`SELECT profile->>'annual_turnover' FROM party_application_version WHERE application = $1 AND revision = 2`,
		created.Reference); got != "100000.00" {
		t.Fatalf("stored revision 2 annual_turnover = %q", got)
	}
	if got := scalarString(t, s.store,
		`SELECT COALESCE(profile->>'given_names', '') FROM party_application_version WHERE application = $1 AND revision = 1`,
		created.Reference); got != "" {
		t.Fatalf("stored revision 1 given_names = %q, want omitted", got)
	}
	if got := scalarInt(t, s.store,
		`SELECT count(*) FROM history_record WHERE target = $1 AND action = 'draft_revised' AND target_revision = 2`,
		created.Reference); got != 1 {
		t.Fatalf("revised history rows = %d, want 1", got)
	}
	if got := scalarInt(t, s.store,
		`SELECT count(*) FROM history_record WHERE target = $1 AND 'given_names' = ANY(changed_fields)`,
		created.Reference); got != 1 {
		t.Fatalf("changed field history rows = %d, want 1", got)
	}
}

func assertIndividualDraftRead(t *testing.T, s *testServer, created Draft) {
	t.Helper()
	getRec := s.request(t, tokenOwner, http.MethodGet, "/api/v1/parties/drafts/"+created.Reference, "", "")
	assertStatus(t, getRec, http.StatusOK)
	readBack := decodeDraft(t, getRec)
	if readBack.Revision != 2 || len(readBack.History) != 2 {
		t.Fatalf("fresh read revision/history = %d/%d, want 2/2", readBack.Revision, len(readBack.History))
	}
	if readBack.History[0].Action != "draft_created" || readBack.History[1].Action != "draft_revised" {
		t.Fatalf("history actions = %q, %q", readBack.History[0].Action, readBack.History[1].Action)
	}
	if readBack.History[1].TargetRevision != 2 || readBack.History[1].Channel != "self_service" {
		t.Fatalf("revised history entry = %+v", readBack.History[1])
	}
	if got := scalarInt(t, s.store,
		`SELECT count(*) FROM audit_record WHERE action = 'protected_read' AND target = $1 AND actor = 'principal-owner' AND office = 'A' AND reason = 'party_draft_read'`,
		created.Reference); got != 1 {
		t.Fatalf("protected read audit rows = %d, want 1", got)
	}
}

func assertIndividualDraftCompleteness(t *testing.T, s *testServer, created Draft) {
	t.Helper()
	completenessRec := s.request(t, tokenOwner, http.MethodGet,
		"/api/v1/parties/drafts/"+created.Reference+"/completeness", "", "")
	assertStatus(t, completenessRec, http.StatusOK)
	completeness := decodeCompleteness(t, completenessRec)
	if !completeness.Complete || len(completeness.Missing) != 0 || len(completeness.Invalid) != 0 {
		t.Fatalf("completeness = %+v, want complete", completeness)
	}
	if completeness.IdentityIssued {
		t.Fatal("completeness issued an identity in R3")
	}
	if got := scalarInt(t, s.store,
		`SELECT count(*) FROM audit_record WHERE action = 'protected_read' AND reason = 'party_completeness' AND target = $1`,
		created.Reference); got != 1 {
		t.Fatalf("completeness audit rows = %d, want 1", got)
	}
}

func TestOrganisationAliasAndLeadingZeros(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	created := createDraft(t, s, tokenOwner, "organisation", "full", validOrganisation())
	if created.Profile.RegisteredName == nil || *created.Profile.RegisteredName != "Example Holdings Ltd" {
		t.Fatalf("registered name = %v", created.Profile.RegisteredName)
	}
	if created.Profile.TradingName == nil || *created.Profile.TradingName != "Exco" {
		t.Fatalf("trading name = %v", created.Profile.TradingName)
	}
	if created.Profile.CompanyNumber == nil || *created.Profile.CompanyNumber != "00001234" {
		t.Fatalf("company number = %v, want 00001234", created.Profile.CompanyNumber)
	}

	reopen := s.request(t, tokenOwner, http.MethodGet, "/api/v1/parties/drafts/"+created.Reference, "", "")
	assertStatus(t, reopen, http.StatusOK)
	reopened := decodeDraft(t, reopen)
	if *reopened.Profile.RegisteredName != "Example Holdings Ltd" || *reopened.Profile.TradingName != "Exco" {
		t.Fatalf("reopened names not distinct: %+v", reopened.Profile)
	}
	if *reopened.Profile.CompanyNumber != "00001234" {
		t.Fatalf("reopened company number = %q", *reopened.Profile.CompanyNumber)
	}
	if got := scalarString(t, s.store,
		`SELECT profile->>'company_number' FROM party_application_version WHERE application = $1 AND revision = 1`,
		created.Reference); got != "00001234" {
		t.Fatalf("stored company number = %q, want leading zeros", got)
	}
	if got := scalarInt(t, s.store,
		`SELECT count(*) FROM party_application_version
		 WHERE application = $1 AND profile->>'registered_name' = 'Example Holdings Ltd' AND profile->>'trading_name' = 'Exco'`,
		created.Reference); got != 1 {
		t.Fatalf("stored distinct names rows = %d, want 1", got)
	}

	updatedProfile := validOrganisation()
	updatedProfile["trading_name"] = "Exco Trading"
	reviseRec := s.request(t, tokenOwner, http.MethodPut, "/api/v1/parties/drafts/"+created.Reference,
		reviseBody(t, 1, updatedProfile), "")
	assertStatus(t, reviseRec, http.StatusOK)
	if decodeDraft(t, reviseRec).Revision != 2 {
		t.Fatal("organisation revision did not advance to 2")
	}
	if got := scalarString(t, s.store,
		`SELECT profile->>'registered_name' FROM party_application_version WHERE application = $1 AND revision = 2`,
		created.Reference); got != "Example Holdings Ltd" {
		t.Fatalf("revision 2 registered name = %q", got)
	}
	if got := scalarString(t, s.store,
		`SELECT profile->>'trading_name' FROM party_application_version WHERE application = $1 AND revision = 2`,
		created.Reference); got != "Exco Trading" {
		t.Fatalf("revision 2 trading name = %q", got)
	}
	if got := scalarString(t, s.store,
		`SELECT profile->>'company_number' FROM party_application_version WHERE application = $1 AND revision = 2`,
		created.Reference); got != "00001234" {
		t.Fatalf("revision 2 company number = %q, want leading zeros", got)
	}
}

func TestPositiveRefundRequiresBankReferenceAtCompleteness(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	profile := validOrganisation()
	profile["expected_refund"] = "50000.00"
	created := createDraft(t, s, tokenOwner, "organisation", "full", profile)

	rec := s.request(t, tokenOwner, http.MethodGet,
		"/api/v1/parties/drafts/"+created.Reference+"/completeness", "", "")
	assertStatus(t, rec, http.StatusOK)
	result := decodeCompleteness(t, rec)
	if result.Complete {
		t.Fatal("positive refund without bank reference reported complete")
	}
	if issue, ok := findFieldIssue(result.Missing, "/profile/bank_reference"); !ok || issue.Reason != "missing" {
		t.Fatalf("missing issue for bank reference = %+v, all=%+v", issue, result.Missing)
	}
	if result.IdentityIssued {
		t.Fatal("identity issued for incomplete draft")
	}
	if got := scalarInt(t, s.store,
		`SELECT count(*) FROM party_application_version WHERE application = $1 AND profile ? 'bank_reference'`,
		created.Reference); got != 0 {
		t.Fatalf("bank reference unexpectedly stored = %d", got)
	}

	profile["bank_reference"] = "BANKREF12345"
	reviseRec := s.request(t, tokenOwner, http.MethodPut, "/api/v1/parties/drafts/"+created.Reference,
		reviseBody(t, 1, profile), "")
	assertStatus(t, reviseRec, http.StatusOK)
	completeRec := s.request(t, tokenOwner, http.MethodGet,
		"/api/v1/parties/drafts/"+created.Reference+"/completeness", "", "")
	result = decodeCompleteness(t, completeRec)
	if !result.Complete {
		t.Fatalf("completeness with bank reference = %+v", result)
	}
	if got := scalarString(t, s.store,
		`SELECT profile->>'bank_reference' FROM party_application_version WHERE application = $1 AND revision = 2`,
		created.Reference); got != "BANKREF12345" {
		t.Fatalf("stored bank reference = %q", got)
	}
}

func TestProtectedAccessRefusesIdentityAndOffice(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	body := createBody(t, "individual", "full", validIndividual())

	noIdentity := s.request(t, "", http.MethodPost, "/api/v1/parties/drafts", body, "")
	assertStatus(t, noIdentity, http.StatusUnauthorized)
	if ct := noIdentity.Header().Get("Content-Type"); ct != "application/problem+json" {
		t.Fatalf("unauthenticated Content-Type = %q", ct)
	}
	unknown := s.request(t, "unknown-token", http.MethodPost, "/api/v1/parties/drafts", body, "")
	assertStatus(t, unknown, http.StatusUnauthorized)
	unassigned := s.request(t, tokenMakerUnassigned, http.MethodPost, "/api/v1/parties/drafts", body, "")
	assertStatus(t, unassigned, http.StatusForbidden)
	if problem := decodeProblem(t, unassigned); problem.Detail != "principal has no assigned active office" {
		t.Fatalf("unassigned office problem = %+v", problem)
	}
	badOffice := s.request(t, tokenMakerBadOffice, http.MethodPost, "/api/v1/parties/drafts", body, "")
	assertStatus(t, badOffice, http.StatusForbidden)
	if got := scalarInt(t, s.store, `SELECT count(*) FROM party_application`); got != 0 {
		t.Fatalf("refused requests created %d applications", got)
	}
	if got := scalarInt(t, s.store,
		`SELECT count(*) FROM audit_record WHERE action = 'refusal' AND actor = 'principal-maker-bad-office' AND office = 'Z' AND target = 'new-party-draft' AND reason = 'forbidden'`); got != 1 {
		t.Fatalf("bad office refusal audit rows = %d, want 1", got)
	}

	missing := s.request(t, tokenOwner, http.MethodGet, "/api/v1/parties/drafts/draft-absent", "", "")
	assertStatus(t, missing, http.StatusNotFound)
	if got := scalarInt(t, s.store,
		`SELECT count(*) FROM audit_record WHERE action = 'refusal' AND actor = 'principal-owner' AND target = 'party-draft' AND reason = 'not_found'`); got != 1 {
		t.Fatalf("not found refusal audit rows = %d, want 1", got)
	}
}

func TestOwnershipOfficeDutiesAndAudit(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	created := createDraft(t, s, tokenOwner, "individual", "full", validIndividual())
	if created.Office != "A" {
		t.Fatalf("routed office = %q, want A", created.Office)
	}
	path := "/api/v1/parties/drafts/" + created.Reference

	assertStatus(t, s.request(t, tokenOther, http.MethodGet, path, "", ""), http.StatusNotFound)
	assertStatus(t, s.request(t, tokenOther, http.MethodGet, path+"/completeness", "", ""), http.StatusNotFound)
	assertStatus(t, s.request(t, tokenOther, http.MethodPut, path, reviseBody(t, 1, validIndividual()), ""), http.StatusNotFound)
	assertStatus(t, s.request(t, tokenMakerB, http.MethodGet, path, "", ""), http.StatusNotFound)
	assertStatus(t, s.request(t, tokenMakerB, http.MethodPut, path, reviseBody(t, 1, validIndividual()), ""), http.StatusNotFound)

	assertStatus(t, s.request(t, tokenCheckerA, http.MethodGet, path, "", ""), http.StatusOK)
	assertStatus(t, s.request(t, tokenAuditorA, http.MethodGet, path, "", ""), http.StatusOK)
	assertStatus(t, s.request(t, tokenCheckerA, http.MethodPut, path, reviseBody(t, 1, validIndividual()), ""), http.StatusForbidden)
	assertStatus(t, s.request(t, tokenAuditorA, http.MethodPut, path, reviseBody(t, 1, validIndividual()), ""), http.StatusForbidden)

	updated := validIndividual()
	updated["given_names"] = "Grace"
	reviseRec := s.request(t, tokenOwner, http.MethodPut, path, reviseBody(t, 1, updated), "")
	assertStatus(t, reviseRec, http.StatusOK)
	if decodeDraft(t, reviseRec).Revision != 2 {
		t.Fatal("owner revise did not advance revision")
	}

	if got := scalarInt(t, s.store, `SELECT count(*) FROM audit_record WHERE action = 'refusal'`); got != 7 {
		t.Fatalf("refusal audit rows = %d, want 7", got)
	}
	if got := scalarInt(t, s.store,
		`SELECT count(*) FROM audit_record WHERE action = 'protected_read' AND target = $1 AND office = 'A' AND reason = 'party_draft_read' AND actor IN ('principal-checker-a', 'principal-auditor-a')`,
		created.Reference); got != 2 {
		t.Fatalf("staff protected read audit rows = %d, want 2", got)
	}

	assisted := createDraft(t, s, tokenMakerA, "individual", "full", map[string]any{})
	if assisted.Owner != "" || assisted.Source != "assisted" || assisted.Office != "A" || assisted.Maker != "principal-maker-a" {
		t.Fatalf("assisted draft = %+v", assisted)
	}
	assistedPath := "/api/v1/parties/drafts/" + assisted.Reference
	assertStatus(t, s.request(t, tokenOwner, http.MethodGet, assistedPath, "", ""), http.StatusNotFound)
	assertStatus(t, s.request(t, tokenMakerA, http.MethodGet, assistedPath, "", ""), http.StatusOK)
	assertStatus(t, s.request(t, tokenMakerB, http.MethodGet, assistedPath, "", ""), http.StatusNotFound)
	if got := scalarString(t, s.store,
		`SELECT source FROM party_application WHERE reference = $1`, assisted.Reference); got != "assisted" {
		t.Fatalf("stored assisted source = %q", got)
	}
	if got := scalarInt(t, s.store,
		`SELECT count(*) FROM party_application_contributor WHERE application = $1 AND principal = 'principal-maker-a'`,
		assisted.Reference); got != 1 {
		t.Fatalf("assisted contributor rows = %d, want 1", got)
	}
}

func TestPhysicalAddressRoutesHomeSouthToB(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	profile := validIndividual()
	profile["addresses"] = []any{
		map[string]any{
			"use":         "postal",
			"first_line":  "PO Box 1",
			"locality":    "Town",
			"region":      "NORTH",
			"postal_code": "12345",
			"country":     "HOME",
		},
		map[string]any{
			"use":         "physical",
			"first_line":  "1 South St",
			"locality":    "Town",
			"region":      "SOUTH",
			"postal_code": "54321",
			"country":     "HOME",
		},
	}
	created := createDraft(t, s, tokenOwner, "individual", "full", profile)
	if created.Office != "B" {
		t.Fatalf("SOUTH routed office = %q, want B", created.Office)
	}
	if got := scalarString(t, s.store, `SELECT office FROM party_application WHERE reference = $1`, created.Reference); got != "B" {
		t.Fatalf("stored office = %q, want B", got)
	}
	path := "/api/v1/parties/drafts/" + created.Reference
	assertStatus(t, s.request(t, tokenMakerA, http.MethodGet, path, "", ""), http.StatusNotFound)
	assertStatus(t, s.request(t, tokenMakerB, http.MethodGet, path, "", ""), http.StatusOK)
}

func TestWriteRetryReceipts(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	body := createBody(t, "individual", "full", validIndividual())

	first := s.request(t, tokenOwner, http.MethodPost, "/api/v1/parties/drafts", body, "create-key")
	assertStatus(t, first, http.StatusCreated)
	ref := decodeDraft(t, first).Reference
	replay := s.request(t, tokenOwner, http.MethodPost, "/api/v1/parties/drafts", body, "create-key")
	assertStatus(t, replay, http.StatusCreated)
	if replay.Body.String() != first.Body.String() {
		t.Fatalf("create replay body = %q, want %q", replay.Body.String(), first.Body.String())
	}
	if got := scalarInt(t, s.store, `SELECT count(*) FROM party_application`); got != 1 {
		t.Fatalf("applications after replay = %d, want 1", got)
	}
	if got := scalarInt(t, s.store, `SELECT count(*) FROM history_record WHERE target = $1`, ref); got != 1 {
		t.Fatalf("history rows after replay = %d, want 1", got)
	}

	changedBody := createBody(t, "individual", "full", map[string]any{"given_names": "Grace"})
	conflict := s.request(t, tokenOwner, http.MethodPost, "/api/v1/parties/drafts", changedBody, "create-key")
	assertStatus(t, conflict, http.StatusConflict)
	if got := scalarInt(t, s.store, `SELECT count(*) FROM party_application`); got != 1 {
		t.Fatalf("applications after key conflict = %d, want 1", got)
	}

	path := "/api/v1/parties/drafts/" + ref
	updated := validIndividual()
	updated["given_names"] = "Grace"
	reviseBodyText := reviseBody(t, 1, updated)
	reviseRec := s.request(t, tokenOwner, http.MethodPut, path, reviseBodyText, "revise-key")
	assertStatus(t, reviseRec, http.StatusOK)
	if decodeDraft(t, reviseRec).Revision != 2 {
		t.Fatal("revise did not produce revision 2")
	}
	reviseReplay := s.request(t, tokenOwner, http.MethodPut, path, reviseBodyText, "revise-key")
	assertStatus(t, reviseReplay, http.StatusOK)
	if reviseReplay.Body.String() != reviseRec.Body.String() {
		t.Fatalf("revise replay body = %q, want %q", reviseReplay.Body.String(), reviseRec.Body.String())
	}
	if got := scalarInt(t, s.store, `SELECT count(*) FROM party_application_version WHERE application = $1`, ref); got != 2 {
		t.Fatalf("version rows after revise replay = %d, want 2", got)
	}
	changedRevise := reviseBody(t, 1, validIndividual())
	reviseConflict := s.request(t, tokenOwner, http.MethodPut, path, changedRevise, "revise-key")
	assertStatus(t, reviseConflict, http.StatusConflict)
	if got := scalarString(t, s.store, `SELECT state FROM idempotency_record WHERE principal = 'principal-owner' AND key = 'create-key'`); got != "completed" {
		t.Fatalf("create receipt state = %q, want completed", got)
	}
}

func TestStaleRevisionConflictsAndLeavesState(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	created := createDraft(t, s, tokenOwner, "individual", "full", validIndividual())
	path := "/api/v1/parties/drafts/" + created.Reference

	stale := s.request(t, tokenOwner, http.MethodPut, path, reviseBody(t, 2, validIndividual()), "")
	assertStatus(t, stale, http.StatusConflict)
	if got := scalarInt(t, s.store, `SELECT revision FROM party_application WHERE reference = $1`, created.Reference); got != 1 {
		t.Fatalf("revision after stale write = %d, want 1", got)
	}
	if got := scalarInt(t, s.store, `SELECT count(*) FROM party_application_version WHERE application = $1`, created.Reference); got != 1 {
		t.Fatalf("version rows after stale write = %d, want 1", got)
	}
	if got := scalarInt(t, s.store,
		`SELECT count(*) FROM audit_record WHERE action = 'refusal' AND actor = 'principal-owner' AND target = $1 AND reason = 'stale_revision'`,
		created.Reference); got != 1 {
		t.Fatalf("stale refusal audit rows = %d, want 1", got)
	}

	firstUpdate := validIndividual()
	firstUpdate["given_names"] = "Grace"
	okRec := s.request(t, tokenOwner, http.MethodPut, path, reviseBody(t, 1, firstUpdate), "")
	assertStatus(t, okRec, http.StatusOK)

	secondUpdate := validIndividual()
	secondUpdate["given_names"] = "Katherine"
	staleAgain := s.request(t, tokenOwner, http.MethodPut, path, reviseBody(t, 1, secondUpdate), "")
	assertStatus(t, staleAgain, http.StatusConflict)
	if got := scalarInt(t, s.store, `SELECT revision FROM party_application WHERE reference = $1`, created.Reference); got != 2 {
		t.Fatalf("revision after second stale write = %d, want 2", got)
	}
	if got := scalarString(t, s.store,
		`SELECT profile->>'given_names' FROM party_application_version WHERE application = $1 AND revision = 2`,
		created.Reference); got != "Grace" {
		t.Fatalf("stored revision 2 given_names = %q, want Grace", got)
	}
	if got := scalarInt(t, s.store, `SELECT count(*) FROM history_record WHERE target = $1`, created.Reference); got != 2 {
		t.Fatalf("history rows after conflicts = %d, want 2", got)
	}
}

func TestFailedHistoryWriteRollsBackCreate(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	installHistoryFailure(t, s)

	rec := s.request(t, tokenOwner, http.MethodPost, "/api/v1/parties/drafts",
		createBody(t, "individual", "full", validIndividual()), "")
	assertStatus(t, rec, http.StatusInternalServerError)
	if got := decodeProblem(t, rec); got.Detail != "internal server error" {
		t.Fatalf("failure problem detail = %q", got.Detail)
	}
	if got := scalarInt(t, s.store, `SELECT count(*) FROM party_application`); got != 0 {
		t.Fatalf("applications after failed history = %d, want 0", got)
	}
	if got := scalarInt(t, s.store, `SELECT count(*) FROM party_application_version`); got != 0 {
		t.Fatalf("versions after failed history = %d, want 0", got)
	}
	if got := scalarInt(t, s.store, `SELECT count(*) FROM party_application_contributor`); got != 0 {
		t.Fatalf("contributors after failed history = %d, want 0", got)
	}
	if got := scalarInt(t, s.store, `SELECT count(*) FROM history_record`); got != 0 {
		t.Fatalf("history rows after failed history = %d, want 0", got)
	}
}

func TestFailedHistoryWriteRollsBackRevise(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	created := createDraft(t, s, tokenOwner, "individual", "full", validIndividual())
	installHistoryFailure(t, s)

	updated := validIndividual()
	updated["given_names"] = "Grace"
	rec := s.request(t, tokenOwner, http.MethodPut, "/api/v1/parties/drafts/"+created.Reference,
		reviseBody(t, 1, updated), "")
	assertStatus(t, rec, http.StatusInternalServerError)
	if got := scalarInt(t, s.store, `SELECT revision FROM party_application WHERE reference = $1`, created.Reference); got != 1 {
		t.Fatalf("revision after failed history = %d, want 1", got)
	}
	if got := scalarInt(t, s.store, `SELECT count(*) FROM party_application_version WHERE application = $1`, created.Reference); got != 1 {
		t.Fatalf("version rows after failed history = %d, want 1", got)
	}
	if got := scalarString(t, s.store,
		`SELECT profile->>'given_names' FROM party_application_version WHERE application = $1 AND revision = 1`,
		created.Reference); got != "Ada" {
		t.Fatalf("stored revision 1 given_names = %q, want Ada", got)
	}
	if got := scalarInt(t, s.store, `SELECT count(*) FROM history_record WHERE target = $1`, created.Reference); got != 1 {
		t.Fatalf("history rows after failed history = %d, want 1", got)
	}
}

func installHistoryFailure(t *testing.T, s *testServer) {
	t.Helper()
	ctx := t.Context()
	if _, err := s.store.Exec(ctx,
		`CREATE FUNCTION fail_history_insert() RETURNS trigger LANGUAGE plpgsql AS $$
		 BEGIN RAISE EXCEPTION 'forced history failure'; END; $$`); err != nil {
		t.Fatalf("create failure function: %v", err)
	}
	if _, err := s.store.Exec(ctx,
		`CREATE TRIGGER fail_history_insert BEFORE INSERT ON history_record
		 FOR EACH ROW EXECUTE FUNCTION fail_history_insert()`); err != nil {
		t.Fatalf("create failure trigger: %v", err)
	}
}

func TestLightPathCompleteness(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	profile := validIndividual()
	delete(profile, "annual_turnover")
	delete(profile, "employee_count")
	delete(profile, "expected_refund")
	created := createDraft(t, s, tokenOwner, "individual", "light", profile)

	rec := s.request(t, tokenOwner, http.MethodGet,
		"/api/v1/parties/drafts/"+created.Reference+"/completeness", "", "")
	assertStatus(t, rec, http.StatusOK)
	result := decodeCompleteness(t, rec)
	if !result.Complete {
		t.Fatalf("light completeness = %+v", result)
	}
	if got := scalarInt(t, s.store,
		`SELECT CASE WHEN profile ? 'annual_turnover' OR profile ? 'employee_count' OR profile ? 'expected_refund' THEN 1 ELSE 0 END
		 FROM party_application_version WHERE application = $1 AND revision = 1`,
		created.Reference); got != 0 {
		t.Fatalf("light path stored domestic financial fields = %d", got)
	}
}

func TestNonResidentPassportAndAwayAddress(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	profile := validIndividual()
	profile["residence_status"] = "non_resident"
	profile["residence_country"] = "AWAY"
	profile["identity"] = map[string]any{
		"document_kind":   "passport",
		"issuing_country": "AWAY",
		"document_number": "ab-123456",
		"document_expiry": "2028-01-01",
	}
	profile["addresses"] = []any{
		map[string]any{
			"use":         "physical",
			"first_line":  "1 Away Rd",
			"locality":    "Elsewhere",
			"postal_code": "AB12",
			"country":     "AWAY",
		},
	}
	created := createDraft(t, s, tokenOwner, "individual", "full", profile)
	if created.Profile.Identity == nil || *created.Profile.Identity.DocumentNumber != "AB123456" {
		t.Fatalf("normalized passport = %+v", created.Profile.Identity)
	}
	rec := s.request(t, tokenOwner, http.MethodGet,
		"/api/v1/parties/drafts/"+created.Reference+"/completeness", "", "")
	result := decodeCompleteness(t, rec)
	if !result.Complete {
		t.Fatalf("non-resident completeness = %+v", result)
	}
	if got := scalarString(t, s.store,
		`SELECT profile->'identity'->>'document_number' FROM party_application_version WHERE application = $1 AND revision = 1`,
		created.Reference); got != "AB123456" {
		t.Fatalf("stored passport number = %q", got)
	}
}

func TestProtocolAndStoreErrors(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)

	collectionGet := s.request(t, tokenOwner, http.MethodGet, "/api/v1/parties/drafts", "", "")
	assertStatus(t, collectionGet, http.StatusMethodNotAllowed)
	if allow := collectionGet.Header().Get("Allow"); allow != http.MethodPost {
		t.Fatalf("collection Allow = %q", allow)
	}
	draftDelete := s.request(t, tokenOwner, http.MethodDelete, "/api/v1/parties/drafts/draft-x", "", "")
	assertStatus(t, draftDelete, http.StatusMethodNotAllowed)
	if allow := draftDelete.Header().Get("Allow"); !strings.Contains(allow, http.MethodPut) {
		t.Fatalf("draft Allow = %q", allow)
	}
	completenessPost := s.request(t, tokenOwner, http.MethodPost, "/api/v1/parties/drafts/draft-x/completeness", "", "")
	assertStatus(t, completenessPost, http.StatusMethodNotAllowed)
	notFound := s.request(t, tokenOwner, http.MethodGet, "/api/v1/parties/nope", "", "")
	assertStatus(t, notFound, http.StatusNotFound)
	assertStatus(t, s.request(t, tokenOwner, http.MethodGet, "/api/v1/parties/drafts/draft-missing/completeness", "", ""), http.StatusNotFound)
	assertStatus(t, s.request(t, tokenOwner, http.MethodPut, "/api/v1/parties/drafts/draft-missing", reviseBody(t, 1, validIndividual()), ""), http.StatusNotFound)

	badJSON := s.request(t, tokenOwner, http.MethodPost, "/api/v1/parties/drafts", "{", "")
	assertStatus(t, badJSON, http.StatusBadRequest)
	if got := decodeProblem(t, badJSON); got.Detail != "invalid request body" {
		t.Fatalf("bad JSON problem = %+v", got)
	}
	unknownField := mustJSON(t, map[string]any{
		"kind": "individual", "purpose": "full", "profile": map[string]any{}, "extra": 1,
	})
	unknownRec := s.request(t, tokenOwner, http.MethodPost, "/api/v1/parties/drafts", unknownField, "")
	assertStatus(t, unknownRec, http.StatusBadRequest)
	oversized := s.request(t, tokenOwner, http.MethodPost, "/api/v1/parties/drafts",
		mustJSON(t, strings.Repeat("a", 1<<20+1)), "")
	assertStatus(t, oversized, http.StatusRequestEntityTooLarge)

	// Direct handler calls without an authenticated principal cover the
	// defence-in-depth 401 branches.
	body := createBody(t, "individual", "full", validIndividual())
	assertStatus(t, sendRequest(t, s.partyHandler, "", http.MethodPost, "/api/v1/parties/drafts", body, ""), http.StatusUnauthorized)
	assertStatus(t, sendRequest(t, s.partyHandler, "", http.MethodGet, "/api/v1/parties/drafts/draft-x", "", ""), http.StatusUnauthorized)
	assertStatus(t, sendRequest(t, s.partyHandler, "", http.MethodPut, "/api/v1/parties/drafts/draft-x", reviseBody(t, 1, validIndividual()), ""), http.StatusUnauthorized)
	assertStatus(t, sendRequest(t, s.partyHandler, "", http.MethodGet, "/api/v1/parties/drafts/draft-x/completeness", "", ""), http.StatusUnauthorized)

	created := createDraft(t, s, tokenOwner, "individual", "full", validIndividual())
	malformedPut := s.request(t, tokenOwner, http.MethodPut, "/api/v1/parties/drafts/"+created.Reference, "{", "")
	assertStatus(t, malformedPut, http.StatusBadRequest)
	if _, err := s.store.Exec(t.Context(),
		`UPDATE party_application_version SET profile = '"broken"'::jsonb WHERE application = $1`,
		created.Reference); err != nil {
		t.Fatalf("corrupt stored profile: %v", err)
	}
	brokenRead := s.request(t, tokenOwner, http.MethodGet, "/api/v1/parties/drafts/"+created.Reference, "", "")
	assertStatus(t, brokenRead, http.StatusInternalServerError)
	brokenCompleteness := s.request(t, tokenOwner, http.MethodGet, "/api/v1/parties/drafts/"+created.Reference+"/completeness", "", "")
	assertStatus(t, brokenCompleteness, http.StatusInternalServerError)
	brokenRevise := s.request(t, tokenOwner, http.MethodPut, "/api/v1/parties/drafts/"+created.Reference, reviseBody(t, 1, validIndividual()), "")
	assertStatus(t, brokenRevise, http.StatusInternalServerError)

	s.store.Close()
	closedCreate := s.request(t, tokenOwner, http.MethodPost, "/api/v1/parties/drafts",
		createBody(t, "individual", "full", validIndividual()), "")
	assertStatus(t, closedCreate, http.StatusInternalServerError)
	closedGet := s.request(t, tokenOwner, http.MethodGet, "/api/v1/parties/drafts/draft-x", "", "")
	assertStatus(t, closedGet, http.StatusInternalServerError)
	closedComplete := s.request(t, tokenOwner, http.MethodGet, "/api/v1/parties/drafts/draft-x/completeness", "", "")
	assertStatus(t, closedComplete, http.StatusInternalServerError)
	closedInvalid := s.request(t, tokenOwner, http.MethodPost, "/api/v1/parties/drafts",
		createBody(t, "individual", "full", map[string]any{"birth_date": "2030-01-01"}), "")
	assertStatus(t, closedInvalid, http.StatusInternalServerError)
}
