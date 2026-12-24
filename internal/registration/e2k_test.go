package registration

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"reflect"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/party"
	"github.com/mtjikuzu/civiclevy/internal/protected"
)

func e2kApprovalInstant(minute int) time.Time {
	return time.Date(2026, time.December, 15, 12, minute, 0, 0, time.UTC)
}

func e2kApproveInitial(t *testing.T, s *testServer, kind string, profile map[string]any,
	effectiveDate string) Application {
	t.Helper()
	draft := createDraft(t, s, tokenOwner, kind, "full", profile)
	assertStatus(t, submitDraft(t, s, tokenOwner, draft.Reference, 1, ""), http.StatusOK)
	rec := s.request(t, tokenCheckerA, http.MethodPost, approvePath(draft.Reference),
		e2kApproveBody(t, 1, effectiveDate), "")
	assertStatus(t, rec, http.StatusOK)
	return decodeApp(t, rec)
}

func e2kApproveBody(t *testing.T, revision int, effectiveDate string) string {
	t.Helper()
	body := map[string]any{"revision": revision}
	if effectiveDate != "" {
		body["effective_date"] = effectiveDate
	}
	return mustJSON(t, body)
}

func e2kSubmitComplete(t *testing.T, s *testServer, reference string) {
	t.Helper()
	rec := s.request(t, tokenOwner, http.MethodPost, submitPath(reference), mustJSON(t, map[string]any{
		"revision": 1, "step_up_proof": "step-up-proof-123",
		"evidence_references": []string{"EVIDENCE12345"},
	}), "")
	assertStatus(t, rec, http.StatusOK)
}

func e2kApproveAmendment(t *testing.T, s *testServer, reference, effectiveDate string) {
	t.Helper()
	body := map[string]any{"revision": 1, "evidence_references": []string{e2mReviewEvidence}}
	if effectiveDate != "" {
		body["effective_date"] = effectiveDate
	}
	rec := s.request(t, tokenCheckerA, http.MethodPost, approvePath(reference),
		mustJSON(t, body), "")
	assertStatus(t, rec, http.StatusOK)
}

func e2kProfileRevision(t *testing.T, s *testServer, partyRef string, revision int) party.Profile {
	t.Helper()
	profile, found, err := loadPartyProfile(t.Context(), s.store, partyRef, revision)
	if err != nil || !found {
		t.Fatalf("load profile revision %d for %s: found=%v err=%v", revision, partyRef, found, err)
	}
	return profile
}

// e2kHistory reads the profile in force through the taxpayer history route an
// auditor uses, for an effective day and an optional recording cutoff. A zero
// cutoff reads at the current clock instant.
func e2kHistory(t *testing.T, s *testServer, tin, day string, cutoff time.Time) TaxpayerHistory {
	t.Helper()
	rec := e2kHistoryRequest(t, s, tin, day, cutoff)
	assertStatus(t, rec, http.StatusOK)
	var got TaxpayerHistory
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatalf("decode history: %v", err)
	}
	return got
}

func e2kHistoryRequest(t *testing.T, s *testServer, tin, day string, cutoff time.Time) *httptest.ResponseRecorder {
	t.Helper()
	path := "/api/v1/taxpayers/" + tin + "/history?date=" + day
	if !cutoff.IsZero() {
		path += "&recorded_at=" + cutoff.In(time.UTC).Format(time.RFC3339Nano)
	}
	return s.request(t, tokenAuditorA, http.MethodGet, path, "", "")
}

// e2kStaffView projects a stored profile the way the history route does.
func e2kStaffView(profile party.Profile, day string) party.Profile {
	view := TaxpayerHistory{EffectiveProfile: EffectiveProfile{Profile: profile}, Date: day}
	view.projectForStaff()
	return view.Profile
}

func e2kAssertAddress(t *testing.T, profile party.Profile, want string) {
	t.Helper()
	if len(profile.Addresses) == 0 || profile.Addresses[0].FirstLine == nil ||
		*profile.Addresses[0].FirstLine != want {
		t.Fatalf("profile address = %+v, want %q", profile.Addresses, want)
	}
}

// e2kAssertName checks a profile read through the route, where staff see the
// given name and the family name initials only.
func e2kAssertName(t *testing.T, profile party.Profile, given, family string) {
	t.Helper()
	if profile.GivenNames == nil || *profile.GivenNames != protected.Name(given) ||
		profile.FamilyName == nil || *profile.FamilyName != protected.Initials(family) {
		t.Fatalf("profile name = %v/%v, want the staff view of %s %s",
			profile.GivenNames, profile.FamilyName, given, family)
	}
}

func TestE2kCase1EffectiveDateReconstructionAcrossChanges(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	e2mForceReview(s)
	clk := useMutableClock(t, s)
	const number = "000000001"

	// Initial approved revision effective 2020-01-15.
	clk.Set(e2kApprovalInstant(0))
	approved := e2kApproveInitial(t, s, "individual",
		withAddress(individualWith(number, "Ada", "Lovelace"), "1 Main St"), "2020-01-15")

	// Name change 1 effective 2021-06-01.
	s.addCivilRecord(number, "Grace Hopper")
	clk.Set(e2kApprovalInstant(1))
	name1 := createAmendment(t, s, withAddress(individualWith(number, "Grace", "Hopper"), "1 Main St"))
	e2kSubmitComplete(t, s, name1.Reference)
	e2kApproveAmendment(t, s, name1.Reference, "2021-06-01")

	// Address change 1 effective 2022-06-01.
	clk.Set(e2kApprovalInstant(2))
	addr1 := createAmendment(t, s, withAddress(individualWith(number, "Grace", "Hopper"), "2 Second St"))
	assertStatus(t, submitDraft(t, s, tokenOwner, addr1.Reference, 1, ""), http.StatusOK)
	e2kApproveAmendment(t, s, addr1.Reference, "2022-06-01")

	// Name change 2 effective 2023-06-01.
	s.addCivilRecord(number, "Katherine Johnson")
	clk.Set(e2kApprovalInstant(3))
	name2 := createAmendment(t, s, withAddress(individualWith(number, "Katherine", "Johnson"), "2 Second St"))
	e2kSubmitComplete(t, s, name2.Reference)
	e2kApproveAmendment(t, s, name2.Reference, "2023-06-01")

	// Address change 2 effective 2024-03-01.
	clk.Set(e2kApprovalInstant(4))
	addr2 := createAmendment(t, s, withAddress(individualWith(number, "Katherine", "Johnson"), "4 Fourth St"))
	assertStatus(t, submitDraft(t, s, tokenOwner, addr2.Reference, 1, ""), http.StatusOK)
	e2kApproveAmendment(t, s, addr2.Reference, "2024-03-01")

	// A future-effective revision recorded before the query must not leak in.
	s.addCivilRecord(number, "Future Person")
	clk.Set(e2kApprovalInstant(5))
	future := createAmendment(t, s, withAddress(individualWith(number, "Future", "Person"), "5 Future St"))
	e2kSubmitComplete(t, s, future.Reference)
	e2kApproveAmendment(t, s, future.Reference, "2025-01-01")

	got := e2kHistory(t, s, approved.Taxpayer.TIN, "2024-06-30", time.Time{})
	if got.Revision != 5 || got.EffectiveDate != "2024-03-01" {
		t.Fatalf("reconstructed revision/effective date = %d/%s, want 5/2024-03-01",
			got.Revision, got.EffectiveDate)
	}
	e2kAssertName(t, got.Profile, "Katherine", "Johnson")
	e2kAssertAddress(t, got.Profile, "4 Fourth St")
	want := e2kStaffView(e2kProfileRevision(t, s, approved.Party, 5), "2024-06-30")
	if gotJSON, wantJSON := mustJSON(t, got.Profile), mustJSON(t, want); gotJSON != wantJSON {
		t.Fatalf("reconstructed profile mixed versions: got %s want %s", gotJSON, wantJSON)
	}
	// Each earlier boundary returns the single revision in force that day.
	for _, boundary := range []struct {
		day      string
		revision int
		address  string
	}{
		{"2020-01-15", 1, "1 Main St"}, {"2021-05-31", 1, "1 Main St"}, {"2021-06-01", 2, "1 Main St"},
		{"2022-06-01", 3, "2 Second St"}, {"2023-05-31", 3, "2 Second St"}, {"2023-06-01", 4, "2 Second St"},
		{"2024-02-29", 4, "2 Second St"}, {"2025-01-01", 6, "5 Future St"},
	} {
		at := e2kHistory(t, s, approved.Taxpayer.TIN, boundary.day, time.Time{})
		if at.Revision != boundary.revision {
			t.Fatalf("revision on %s = %d, want %d", boundary.day, at.Revision, boundary.revision)
		}
		e2kAssertAddress(t, at.Profile, boundary.address)
	}
	if got := scalarInt(t, s.store,
		`SELECT count(*) FROM profile_effective_interval WHERE party = $1`, approved.Party); got != 6 {
		t.Fatalf("indexed intervals = %d, want 6 revisions", got)
	}
}

func TestE2kCase2RecordingCutoffHidesLaterRecordedCorrection(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	clk := useMutableClock(t, s)

	clk.Set(e2kApprovalInstant(0))
	approved := e2kApproveInitial(t, s, "organisation",
		e2gCompanyProfile("6201", "02-28", "1 Main St"), "2020-01-10")

	clk.Set(e2kApprovalInstant(10))
	amendment := e2gCompanyAmendment(t, s, e2gCompanyProfile("6201", "12-31", "1 Main St"))
	correctionRecorded := e2kApprovalInstant(20)
	clk.Set(correctionRecorded)
	e2kApproveAmendment(t, s, amendment, "2024-06-30")

	before := e2kHistory(t, s, approved.Taxpayer.TIN, "2024-06-30", correctionRecorded.Add(-time.Minute))
	if before.Revision != 1 || before.Profile.FinancialYearEnd == nil ||
		*before.Profile.FinancialYearEnd != "02-28" {
		t.Fatalf("pre-correction effective year end = revision %d value %v, want 02-28",
			before.Revision, before.Profile.FinancialYearEnd)
	}
	after := e2kHistory(t, s, approved.Taxpayer.TIN, "2024-06-30", correctionRecorded)
	if after.Revision != 2 || after.EffectiveDate != "2024-06-30" ||
		after.Profile.FinancialYearEnd == nil || *after.Profile.FinancialYearEnd != "12-31" {
		t.Fatalf("post-correction effective year end = %+v", after)
	}
}

func TestE2kCase3EffectiveDateBoundary(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	e2mForceReview(s)
	clk := useMutableClock(t, s)
	clk.Set(e2kApprovalInstant(0))
	approved := e2kApproveInitial(t, s, "individual",
		withAddress(individualWith("000000001", "Ada", "Lovelace"), "1 Main St"), "2024-01-01")

	clk.Set(e2kApprovalInstant(5))
	amendment := createAmendment(t, s,
		withAddress(individualWith("000000001", "Ada", "Lovelace"), "2 Boundary Road"))
	assertStatus(t, submitDraft(t, s, tokenOwner, amendment.Reference, 1, ""), http.StatusOK)
	e2kApproveAmendment(t, s, amendment.Reference, "2024-06-30")

	onDate := e2kHistory(t, s, approved.Taxpayer.TIN, "2024-06-30", time.Time{})
	if onDate.Revision != 2 {
		t.Fatalf("revision on 2024-06-30 = %d, want 2", onDate.Revision)
	}
	e2kAssertAddress(t, onDate.Profile, "2 Boundary Road")

	priorDate := e2kHistory(t, s, approved.Taxpayer.TIN, "2024-06-29", time.Time{})
	if priorDate.Revision != 1 || priorDate.EffectiveDate != "2024-01-01" {
		t.Fatalf("revision on 2024-06-29 = %d/%s, want 1/2024-01-01",
			priorDate.Revision, priorDate.EffectiveDate)
	}
	e2kAssertAddress(t, priorDate.Profile, "1 Main St")
}

func TestE2kCase4RecordingCutoffBoundary(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	e2mForceReview(s)
	clk := useMutableClock(t, s)

	clk.Set(e2kApprovalInstant(0))
	approved := e2kApproveInitial(t, s, "individual",
		withAddress(individualWith("000000001", "Ada", "Lovelace"), "1 Main St"), "2024-01-10")

	recordedAt := e2kApprovalInstant(10)
	clk.Set(recordedAt)
	amendment := createAmendment(t, s,
		withAddress(individualWith("000000001", "Ada", "Lovelace"), "2 Cutoff Road"))
	assertStatus(t, submitDraft(t, s, tokenOwner, amendment.Reference, 1, ""), http.StatusOK)
	e2kApproveAmendment(t, s, amendment.Reference, "2024-06-30")

	atCutoff := e2kHistory(t, s, approved.Taxpayer.TIN, "2024-06-30", recordedAt)
	if atCutoff.Revision != 2 {
		t.Fatalf("revision at exact recording cutoff = %d, want 2", atCutoff.Revision)
	}
	e2kAssertAddress(t, atCutoff.Profile, "2 Cutoff Road")

	beforeCutoff := e2kHistory(t, s, approved.Taxpayer.TIN, "2024-06-30", recordedAt.Add(-time.Microsecond))
	if beforeCutoff.Revision != 1 {
		t.Fatalf("revision before recording cutoff = %d, want 1", beforeCutoff.Revision)
	}
	e2kAssertAddress(t, beforeCutoff.Profile, "1 Main St")
}

type e2kFact struct {
	effective     string
	recorded      time.Time
	before, after []byte
}

func e2kStoredFact(t *testing.T, s *testServer, partyRef string, revision int,
	fieldPath string) e2kFact {
	t.Helper()
	var effective string
	var recorded time.Time
	var before, after []byte
	err := s.store.QueryRow(t.Context(),
		`SELECT to_char(effective_date, 'YYYY-MM-DD'), recorded_at, before_ciphertext, after_ciphertext
		 FROM profile_effective_change
		 WHERE party = $1 AND revision = $2 AND field_path = $3`,
		partyRef, revision, fieldPath).Scan(&effective, &recorded, &before, &after)
	if err != nil {
		t.Fatalf("load stored fact %d %s: %v", revision, fieldPath, err)
	}
	return e2kFact{effective: effective, recorded: recorded.UTC(), before: before, after: after}
}

func TestE2kCase5AppendOnlyCorrections(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	clk := useMutableClock(t, s)

	clk.Set(e2kApprovalInstant(0))
	approved := e2kApproveInitial(t, s, "organisation",
		e2gCompanyProfile("6201", "02-28", "1 Main St"), "2020-01-10")
	fieldPath := "/profile/financial_year_end"
	original := e2kStoredFact(
		t, s, approved.Party, 1, fieldPath)
	origIntervalCount := scalarInt(t, s.store,
		`SELECT count(*) FROM profile_effective_change WHERE party = $1`, approved.Party)

	clk.Set(e2kApprovalInstant(10))
	amendment := e2gCompanyAmendment(t, s, e2gCompanyProfile("6201", "12-31", "1 Main St"))
	correctionRecorded := e2kApprovalInstant(15)
	clk.Set(correctionRecorded)
	e2kApproveAmendment(t, s, amendment, "2019-06-01")

	e2kAssertOriginalFactUnchanged(t, s, approved.Party, fieldPath, original)
	e2kAssertCorrectionRowsGrew(t, s, approved.Party, fieldPath, origIntervalCount)
	e2kAssertCorrectionSupersedes(t, s, approved.Taxpayer.TIN, correctionRecorded)
	e2kAssertFactsImmutable(t, s, approved.Party)
}

func e2kAssertOriginalFactUnchanged(t *testing.T, s *testServer, partyRef, fieldPath string, original e2kFact) {
	t.Helper()
	got := e2kStoredFact(t, s, partyRef, 1, fieldPath)
	if got.effective != original.effective || !got.recorded.Equal(original.recorded) ||
		!bytes.Equal(got.before, original.before) || !bytes.Equal(got.after, original.after) {
		t.Fatalf("earlier fact was rewritten: effective %s/%s recorded %v/%v",
			got.effective, original.effective, got.recorded, original.recorded)
	}
}

func e2kAssertCorrectionRowsGrew(t *testing.T, s *testServer, partyRef, fieldPath string, origIntervalCount int64) {
	t.Helper()
	var origIntervalEffective string
	var origIntervalRecorded time.Time
	if err := s.store.QueryRow(t.Context(),
		`SELECT to_char(effective_date, 'YYYY-MM-DD'), recorded_at FROM profile_effective_interval
		 WHERE party = $1 AND revision = 1`, partyRef,
	).Scan(&origIntervalEffective, &origIntervalRecorded); err != nil {
		t.Fatalf("reload revision 1 interval: %v", err)
	}
	if origIntervalEffective != "2020-01-10" || !origIntervalRecorded.UTC().Equal(e2kApprovalInstant(0)) {
		t.Fatalf("revision 1 interval rewritten: %s %v", origIntervalEffective, origIntervalRecorded)
	}
	if got := scalarInt(t, s.store,
		`SELECT count(*) FROM profile_effective_interval WHERE party = $1`, partyRef); got != 2 {
		t.Fatalf("interval rows after correction = %d, want 2", got)
	}
	if got := scalarInt(t, s.store,
		`SELECT count(*) FROM profile_effective_change WHERE party = $1 AND revision = 2 AND field_path = $2`,
		partyRef, fieldPath); got != 1 {
		t.Fatalf("correction change rows = %d, want 1", got)
	}
	if got := scalarInt(t, s.store,
		`SELECT count(*) FROM profile_effective_change WHERE party = $1`, partyRef); got <= origIntervalCount {
		t.Fatalf("change rows did not grow: before %d after %d", origIntervalCount, got)
	}
}

func e2kAssertCorrectionSupersedes(t *testing.T, s *testServer, tin string, correctionRecorded time.Time) {
	t.Helper()
	// The later-recorded backdated correction supersedes the earlier fact.
	latest := e2kHistory(t, s, tin, "2024-06-30", time.Time{})
	if latest.Revision != 2 || latest.Profile.FinancialYearEnd == nil ||
		*latest.Profile.FinancialYearEnd != "12-31" {
		t.Fatalf("superseding correction not effective: %+v", latest)
	}
	pre := e2kHistory(t, s, tin, "2024-06-30", correctionRecorded.Add(-time.Minute))
	if pre.Revision != 1 || pre.Profile.FinancialYearEnd == nil ||
		*pre.Profile.FinancialYearEnd != "02-28" {
		t.Fatalf("pre-correction knowledge = %+v", pre)
	}
}

func e2kAssertFactsImmutable(t *testing.T, s *testServer, partyRef string) {
	t.Helper()
	sqlStatements := []string{
		`UPDATE profile_effective_interval SET effective_date = '2000-01-01' WHERE party = '` + partyRef + `'`,
		`DELETE FROM profile_effective_interval WHERE party = '` + partyRef + `'`,
		`UPDATE profile_effective_change SET recorded_at = now() WHERE party = '` + partyRef + `'`,
		`DELETE FROM profile_effective_change WHERE party = '` + partyRef + `'`,
	}
	for _, statement := range sqlStatements {
		if _, err := s.store.Exec(t.Context(), statement); err == nil {
			t.Fatalf("immutability statement succeeded: %s", statement)
		}
	}
}

func e2kAttributeProfile(given, family, firstLine, bank, yearEnd, sector string) map[string]any {
	profile := withAddress(individualWith("000000001", given, family), firstLine)
	profile["bank_reference"] = bank
	profile["financial_year_end"] = yearEnd
	profile["primary_sector"] = sector
	return profile
}

func e2kFactByRevisionPath(t *testing.T, facts []ProfileFieldFact, revision int,
	fieldPath string) ProfileFieldFact {
	t.Helper()
	for _, fact := range facts {
		if fact.Revision == revision && fact.FieldPath == fieldPath {
			return fact
		}
	}
	t.Fatalf("fact revision %d path %s not found in %+v", revision, fieldPath, facts)
	return ProfileFieldFact{}
}

func TestE2kCase6AllAttributesCovered(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	clk := useMutableClock(t, s)
	clk.Set(e2kApprovalInstant(0))

	base := e2kAttributeProfile("Ada", "Lovelace", "1 Main St", "BANKREF12345", "02-28", "6201")
	approved := e2kApproveInitial(t, s, "individual", base, "2024-01-10")

	allowNewBankToken(t, s)
	s.addCivilRecord("000000001", "Katherine Johnson")
	recordedAt := e2kApprovalInstant(10)
	clk.Set(recordedAt)
	proposed := e2kAttributeProfile("Katherine", "Johnson", "2 Secret Road",
		e2eNewBankToken, "12-31", "4690")
	amendment := createAmendment(t, s, proposed)
	submit := s.request(t, tokenOwner, http.MethodPost, submitPath(amendment.Reference),
		mustJSON(t, map[string]any{
			"revision": 1, "step_up_proof": "step-up-proof-123",
			"evidence_references": []string{"BANKPROOF12345"},
		}), "")
	assertStatus(t, submit, http.StatusOK)
	e2kApproveAmendment(t, s, amendment.Reference, "2024-06-30")

	facts := profileChangeFacts(t, s, approved.Party, "2024-06-30", time.Time{})
	expected := map[string]string{
		"/profile/given_names":            `"Katherine"`,
		"/profile/family_name":            `"Johnson"`,
		"/profile/addresses/0/first_line": `"2 Secret Road"`,
		"/profile/bank_reference":         `"BANKNEW00009"`,
		"/profile/financial_year_end":     `"12-31"`,
		"/profile/primary_sector":         `"4690"`,
	}
	e2kAssertProfileChangeFacts(t, facts, expected, recordedAt)
	e2kAssertReconstructedAllAttributes(t, s, approved.Taxpayer.TIN)
	e2kAssertProfileIntervalAudit(t, s, approved.Party, amendment.Reference, expected)
	e2kAssertChangeCiphertext(t, s, approved.Party)
}

func e2kAssertProfileChangeFacts(t *testing.T, facts []ProfileFieldFact,
	expected map[string]string, recordedAt time.Time) {
	t.Helper()
	for path, wantAfter := range expected {
		fact := e2kFactByRevisionPath(t, facts, 2, path)
		if fact.EffectiveDate != "2024-06-30" ||
			!fact.RecordedAt.Equal(recordedAt) {
			t.Fatalf("%s fact timing = %s/%v", path, fact.EffectiveDate, fact.RecordedAt)
		}
		if got := changeJSON(t, fact.After); got != wantAfter {
			t.Fatalf("%s after = %s, want %s", path, got, wantAfter)
		}
	}
}

func e2kAssertReconstructedAllAttributes(t *testing.T, s *testServer, tin string) {
	t.Helper()
	reconstructed := e2kHistory(t, s, tin, "2024-06-30", time.Time{})
	e2kAssertName(t, reconstructed.Profile, "Katherine", "Johnson")
	e2kAssertAddress(t, reconstructed.Profile, "2 Secret Road")
	if reconstructed.Profile.BankReference == nil || *reconstructed.Profile.BankReference != protected.LastFour(e2eNewBankToken) ||
		reconstructed.Profile.FinancialYearEnd == nil || *reconstructed.Profile.FinancialYearEnd != "12-31" ||
		reconstructed.Profile.PrimarySector == nil || *reconstructed.Profile.PrimarySector != "4690" {
		t.Fatalf("reconstructed all attributes = %+v", reconstructed.Profile)
	}
}

func e2kAssertProfileIntervalAudit(t *testing.T, s *testServer, partyRef, application string,
	expected map[string]string) {
	t.Helper()
	expectedPaths := make([]string, 0, len(expected))
	for path := range expected {
		expectedPaths = append(expectedPaths, path)
	}
	sort.Strings(expectedPaths)
	var rowJSON string
	var metadataJSON string
	var changedFields []string
	if err := s.store.QueryRow(t.Context(),
		`SELECT row_to_json(h)::text, h.metadata::text, h.changed_fields
		 FROM history_record h
		 WHERE h.target = $1 AND h.action = $2 AND h.target_revision = 2
		 ORDER BY h.id DESC LIMIT 1`,
		partyRef, ActionProfileIntervalRecorded,
	).Scan(&rowJSON, &metadataJSON, &changedFields); err != nil {
		t.Fatalf("load profile interval audit entry: %v", err)
	}
	if !reflect.DeepEqual(changedFields, expectedPaths) {
		t.Fatalf("audit changed fields = %v, want %v", changedFields, expectedPaths)
	}
	var metadata map[string]any
	if err := json.Unmarshal([]byte(metadataJSON), &metadata); err != nil {
		t.Fatalf("decode audit metadata: %v", err)
	}
	if metadata["effective_date"] != "2024-06-30" || metadata["revision"] != float64(2) ||
		metadata["application"] != application || metadata["recorded_at"] == nil {
		t.Fatalf("audit metadata = %+v", metadata)
	}
	for _, secret := range []string{"Katherine", "Johnson", "2 Secret Road", "BANKNEW00009", "12-31"} {
		if strings.Contains(rowJSON, secret) {
			t.Fatalf("audit entry leaked protected value %q: %s", secret, rowJSON)
		}
	}
}

func e2kAssertChangeCiphertext(t *testing.T, s *testServer, partyRef string) {
	t.Helper()
	fact := e2kStoredFact(t, s, partyRef, 2, "/profile/bank_reference")
	if bytes.Contains(fact.before, []byte("BANKREF12345")) ||
		bytes.Contains(fact.after, []byte("BANKNEW00009")) {
		t.Fatal("stored profile change ciphertext contains plaintext bank values")
	}
}

func TestE2kCase7IdempotentRecording(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	e2mForceReview(s)
	clk := useMutableClock(t, s)
	clk.Set(e2kApprovalInstant(0))
	approved := e2kApproveInitial(t, s, "individual",
		withAddress(individualWith("000000001", "Ada", "Lovelace"), "1 Main St"), "2024-01-10")
	clk.Set(e2kApprovalInstant(5))
	amendment := createAmendment(t, s,
		withAddress(individualWith("000000001", "Ada", "Lovelace"), "2 Idempotent Road"))
	assertStatus(t, submitDraft(t, s, tokenOwner, amendment.Reference, 1, ""), http.StatusOK)
	e2kApproveAmendment(t, s, amendment.Reference, "2024-06-30")

	intervals := scalarInt(t, s.store,
		`SELECT count(*) FROM profile_effective_interval WHERE party = $1`, approved.Party)
	changes := scalarInt(t, s.store,
		`SELECT count(*) FROM profile_effective_change WHERE party = $1`, approved.Party)
	history := scalarInt(t, s.store,
		`SELECT count(*) FROM history_record WHERE target = $1 AND action = $2`,
		approved.Party, ActionProfileIntervalRecorded)
	before := e2kHistory(t, s, approved.Taxpayer.TIN, "2024-06-30", time.Time{})

	for attempt := 0; attempt < 2; attempt++ {
		err := s.store.WithTx(t.Context(), func(ctx context.Context, tx pgx.Tx) error {
			return s.svc.recordProfileEffectiveRevision(ctx, tx, profileIntervalRecordInput{
				Party: approved.Party, Revision: 2, Application: amendment.Reference,
				EffectiveDate: "2024-06-30", RecordedAt: clk.Now(),
				Actor: domain.PrincipalID("principal-checker-a"), Office: "A", RequestID: "e2k-idem",
			})
		})
		if err != nil {
			t.Fatalf("replay recording attempt %d: %v", attempt, err)
		}
	}
	if got := scalarInt(t, s.store,
		`SELECT count(*) FROM profile_effective_interval WHERE party = $1`, approved.Party); got != intervals {
		t.Fatalf("interval rows after replay = %d, want %d", got, intervals)
	}
	if got := scalarInt(t, s.store,
		`SELECT count(*) FROM profile_effective_change WHERE party = $1`, approved.Party); got != changes {
		t.Fatalf("change rows after replay = %d, want %d", got, changes)
	}
	if got := scalarInt(t, s.store,
		`SELECT count(*) FROM history_record WHERE target = $1 AND action = $2`,
		approved.Party, ActionProfileIntervalRecorded); got != history {
		t.Fatalf("audit rows after replay = %d, want %d", got, history)
	}
	after := e2kHistory(t, s, approved.Taxpayer.TIN, "2024-06-30", time.Time{})
	if !reflect.DeepEqual(before, after) {
		t.Fatalf("reconstruction changed after replay: %+v -> %+v", before, after)
	}
}

func TestE2kValidationErrorsAndMissingKnowledge(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	e2mForceReview(s)
	clk := useMutableClock(t, s)
	clk.Set(e2kApprovalInstant(0))
	approved := e2kApproveInitial(t, s, "individual",
		withAddress(individualWith("000000001", "Ada", "Lovelace"), "1 Main St"), "2024-01-10")

	amendment := createAmendment(t, s,
		withAddress(individualWith("000000001", "Ada", "Lovelace"), "2 Invalid Date Road"))
	assertStatus(t, submitDraft(t, s, tokenOwner, amendment.Reference, 1, ""), http.StatusOK)
	bad := s.request(t, tokenCheckerA, http.MethodPost, approvePath(amendment.Reference),
		e2kApproveBody(t, 1, "2024-13-40"), "")
	assertStatus(t, bad, http.StatusUnprocessableEntity)
	problem := decodeProblem(t, bad)
	foundIssue := false
	for _, issue := range problem.Errors {
		if issue.Pointer == "/effective_date" {
			foundIssue = true
		}
	}
	if !foundIssue {
		t.Fatalf("invalid effective date errors = %+v, want /effective_date", problem.Errors)
	}
	if got := scalarInt(t, s.store,
		`SELECT count(*) FROM profile_effective_interval WHERE party = $1`, approved.Party); got != 1 {
		t.Fatalf("interval rows after invalid effective date = %d, want 1", got)
	}

	e2kAssertEffectiveProfileErrors(t, s, approved.Taxpayer.TIN)
	e2kAssertInvalidIntervalInputs(t, s, approved.Party)
	e2kAssertProfileFactRedaction(t, approved.Party)
}

// e2kOtherTIN returns a well-formed TIN that no taxpayer holds, found by
// varying the final digits of an issued one until the checksum passes.
func e2kOtherTIN(s *testServer, issued string) string {
	prefix := issued[:len(issued)-2]
	for n := range 100 {
		candidate := fmt.Sprintf("%s%02d", prefix, n)
		if candidate != issued && s.svc.pack.TINRule().ValidTIN(candidate) {
			return candidate
		}
	}
	return issued
}

func e2kAssertEffectiveProfileErrors(t *testing.T, s *testServer, tin string) {
	t.Helper()
	for _, tc := range []struct {
		name, tin, day string
		status         int
	}{
		{"invalid date", tin, "not-a-date", http.StatusUnprocessableEntity},
		{"before the first effective date", tin, "2020-01-01", http.StatusNotFound},
		{"unknown taxpayer", e2kOtherTIN(s, tin), "2024-01-10", http.StatusNotFound},
	} {
		rec := e2kHistoryRequest(t, s, tc.tin, tc.day, time.Time{})
		if rec.Code != tc.status {
			t.Fatalf("history %s status = %d, want %d: %s", tc.name, rec.Code, tc.status, rec.Body.String())
		}
	}
}

func e2kAssertInvalidIntervalInputs(t *testing.T, s *testServer, partyRef string) {
	t.Helper()
	err := s.store.WithTx(t.Context(), func(ctx context.Context, tx pgx.Tx) error {
		if err := s.svc.recordProfileEffectiveRevision(ctx, tx, profileIntervalRecordInput{}); err == nil {
			t.Fatal("empty interval input = nil, want error")
		}
		if err := s.svc.recordProfileEffectiveRevision(ctx, tx, profileIntervalRecordInput{
			Party: partyRef, Revision: 1,
		}); err == nil {
			t.Fatal("interval input without recorded time = nil, want error")
		}
		if err := s.svc.recordProfileEffectiveRevision(ctx, tx, profileIntervalRecordInput{
			Party: partyRef, Revision: 1, RecordedAt: fixedInstant, EffectiveDate: "bad",
		}); err == nil {
			t.Fatal("interval input with invalid effective date = nil, want error")
		}
		return s.svc.recordProfileEffectiveRevision(ctx, tx, profileIntervalRecordInput{
			Party: "party-deleted", Revision: 1, RecordedAt: fixedInstant, EffectiveDate: "2024-01-10",
		})
	})
	if err == nil {
		t.Fatal("interval input for missing party = nil, want error")
	}
}

func e2kAssertProfileFactRedaction(t *testing.T, partyRef string) {
	t.Helper()
	const secret = "secret-fact-value-55555"
	fact := ProfileFieldFact{
		Party: partyRef, Revision: 2, FieldPath: "/profile/bank_reference",
		EffectiveDate: "2024-06-30", RecordedAt: fixedInstant,
		Before: protected.NewValue([]byte(`"` + secret + `"`)),
		After:  protected.NewValue([]byte(`"` + secret + `"`)),
	}
	var log bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&log, nil))
	logger.InfoContext(t.Context(), "profile fact", slog.Any("fact", fact))
	for _, output := range []string{
		fmt.Sprintf("%v", fact), fmt.Sprintf("%+v", fact), fmt.Sprintf("%q", fact),
		fmt.Sprintf("%#v", fact), log.String(),
	} {
		if strings.Contains(output, secret) {
			t.Fatalf("formatted profile fact leaked %q: %q", secret, output)
		}
		if !strings.Contains(output, "REDACTED") {
			t.Fatalf("formatted profile fact %q is missing redaction", output)
		}
	}
}
