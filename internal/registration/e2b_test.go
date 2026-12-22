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
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/party"
	"github.com/mtjikuzu/civiclevy/internal/protected"
)

func changesPath(reference string) string {
	return "/api/v1/registrations/" + reference + "/changes"
}

func decodeChangeReview(t *testing.T, rec *httptest.ResponseRecorder) ChangeSetReview {
	t.Helper()
	var review ChangeSetReview
	if err := json.Unmarshal(rec.Body.Bytes(), &review); err != nil {
		t.Fatalf("decode change review %q: %v", rec.Body.String(), err)
	}
	return review
}

func changeJSON(t *testing.T, value protected.Value) string {
	t.Helper()
	data, err := json.Marshal(value)
	if err != nil {
		t.Fatalf("marshal protected change value: %v", err)
	}
	return string(data)
}

func changeByPath(t *testing.T, review ChangeSetReview, path string) FieldChange {
	t.Helper()
	for _, change := range review.Changes {
		if change.FieldPath == path {
			return change
		}
	}
	t.Fatalf("change %q not found in %+v", path, review.Changes)
	return FieldChange{}
}

func storedEvidenceFor(t *testing.T, s *testServer, changeSet, fieldPath string) []string {
	t.Helper()
	var refs []string
	err := s.store.QueryRow(t.Context(),
		`SELECT evidence_references FROM profile_field_change WHERE change_set = $1 AND field_path = $2`,
		changeSet, fieldPath,
	).Scan(&refs)
	if err != nil {
		t.Fatalf("load stored evidence for %s: %v", fieldPath, err)
	}
	return refs
}

func e2bApproveProfile(t *testing.T, s *testServer, profile map[string]any) Application {
	t.Helper()
	draft := createDraft(t, s, tokenOwner, "individual", "full", profile)
	assertStatus(t, submitDraft(t, s, tokenOwner, draft.Reference, 1, ""), http.StatusOK)
	rec := s.request(t, tokenCheckerA, http.MethodPost, approvePath(draft.Reference), reviewApproveBody(t, 1), "")
	assertStatus(t, rec, http.StatusOK)
	return decodeApp(t, rec)
}

func e2bRichProfile() map[string]any {
	profile := withAddress(individualWith("000000001", "Ada", "Lovelace"), "1 Main St")
	profile["nationality"] = "HOME"
	profile["declared_net_assets"] = "1000.00"
	profile["informal_activity"] = false
	address := profile["addresses"].([]any)[0].(map[string]any)
	address["second_line"] = "Suite 1"
	return profile
}

func setProfileAddressLine(profile map[string]any, firstLine string) {
	address := profile["addresses"].([]any)[0].(map[string]any)
	address["first_line"] = firstLine
}

func profileFromMap(t *testing.T, s *testServer, profile map[string]any) party.Profile {
	t.Helper()
	encoded, err := json.Marshal(profile)
	if err != nil {
		t.Fatalf("encode profile map: %v", err)
	}
	parsed, issues := party.ParseProfile(encoded, s.pack)
	if len(issues) > 0 {
		t.Fatalf("parse profile: %+v", issues)
	}
	return parsed
}

func TestE2bCase1OnlyChangedFieldsShownWithEvidence(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	base := e2bRichProfile()
	approved := e2bApproveProfile(t, s, base)
	assertE2bFlattenedFieldCount(t, s, base)

	proposed := e2bRichProfile()
	setProfileAddressLine(proposed, "2 Changed Road")
	proposed["contact"] = map[string]any{"email": "changed@example.test", "phone": "+12345678"}
	proposed["primary_sector"] = "4690"

	amendment := createAmendment(t, s, proposed)
	assertStatus(t, submitDraft(t, s, tokenOwner, amendment.Reference, 1, ""), http.StatusOK)

	rec := s.request(t, tokenCheckerFields, http.MethodGet, changesPath(amendment.Reference), "", "")
	assertStatus(t, rec, http.StatusOK)
	review := decodeChangeReview(t, rec)
	assertE2bReviewHeader(t, amendment.Reference, review)
	assertE2bReviewChanges(t, s, rec.Body.String(), review)
	assertE2bReviewQueries(t, s, amendment.Reference, approved.Reference, review)
}

func assertE2bFlattenedFieldCount(t *testing.T, s *testServer, base map[string]any) {
	t.Helper()
	fieldCount, err := flattenProfile(profileFromMap(t, s, base))
	if err != nil {
		t.Fatalf("flatten approved profile: %v", err)
	}
	if len(fieldCount) < 25 {
		t.Fatalf("flattened profile fields = %d, want a broad unchanged field set", len(fieldCount))
	}
}

func assertE2bReviewHeader(t *testing.T, reference string, review ChangeSetReview) {
	t.Helper()
	if review.Request != reference || review.FromRevision != 1 || review.ToRevision != 2 || review.ChangeSet == "" {
		t.Fatalf("change review header = %+v", review)
	}
}

func assertE2bReviewChanges(t *testing.T, s *testServer, body string, review ChangeSetReview) {
	t.Helper()
	expectedPaths := []string{
		"/profile/addresses/0/first_line",
		"/profile/contact/email",
		"/profile/primary_sector",
	}
	if len(review.Changes) != len(expectedPaths) {
		t.Fatalf("changes = %+v, want exactly %d", review.Changes, len(expectedPaths))
	}
	for index, path := range expectedPaths {
		assertE2bReviewChange(t, s, review, index, path)
	}
	assertE2bReviewValues(t, review)
	assertE2bNoLeakedFields(t, body, []string{"/profile/given_names", "/profile/contact/phone", "/profile/declared_net_assets"})
}

func assertE2bReviewChange(t *testing.T, s *testServer, review ChangeSetReview, index int, path string) {
	t.Helper()
	if review.Changes[index].FieldPath != path {
		t.Fatalf("change[%d] path = %q, want %q", index, review.Changes[index].FieldPath, path)
	}
	evidence := review.Changes[index].EvidenceReferences
	if !containsEvidence(evidence, "PROOF12345") {
		t.Fatalf("change %s evidence = %v, want PROOF12345", path, evidence)
	}
	if stored := storedEvidenceFor(t, s, review.ChangeSet, path); !reflect.DeepEqual(evidence, stored) {
		t.Fatalf("change %s evidence = %v, stored = %v", path, evidence, stored)
	}
}

func assertE2bReviewValues(t *testing.T, review ChangeSetReview) {
	t.Helper()
	checks := []struct {
		path, before, after string
	}{
		{"/profile/addresses/0/first_line", `"1 Main St"`, `"2 Changed Road"`},
		{"/profile/contact/email", `"ada@example.test"`, `"changed@example.test"`},
		{"/profile/primary_sector", `"6201"`, `"4690"`},
	}
	for _, check := range checks {
		change := changeByPath(t, review, check.path)
		if got := changeJSON(t, change.Before); got != check.before {
			t.Fatalf("%s before = %s, want %s", check.path, got, check.before)
		}
		if got := changeJSON(t, change.After); got != check.after {
			t.Fatalf("%s after = %s, want %s", check.path, got, check.after)
		}
	}
}

func assertE2bNoLeakedFields(t *testing.T, body string, values []string) {
	t.Helper()
	for _, value := range values {
		if strings.Contains(body, value) {
			t.Fatalf("review leaked %q: %s", value, body)
		}
	}
}

func assertE2bReviewQueries(t *testing.T, s *testServer, reference, approvedReference string, review ChangeSetReview) {
	t.Helper()
	explicit := s.request(t, tokenCheckerFields, http.MethodGet,
		changesPath(reference)+"?from_revision=1&to_revision=2", "", "")
	assertStatus(t, explicit, http.StatusOK)
	if explicitReview := decodeChangeReview(t, explicit); explicitReview.ChangeSet != review.ChangeSet ||
		len(explicitReview.Changes) != len(review.Changes) {
		t.Fatalf("explicit revision pair review = %+v, want %+v", explicitReview, review)
	}
	assertStatus(t, s.request(t, tokenCheckerFields, http.MethodGet,
		changesPath(reference)+"?from_revision=3&to_revision=4", "", ""), http.StatusNotFound)
	assertStatus(t, s.request(t, tokenCheckerFields, http.MethodGet,
		changesPath(reference)+"?from_revision=x&to_revision=2", "", ""), http.StatusUnprocessableEntity)
	assertStatus(t, s.request(t, tokenCheckerFields, http.MethodGet,
		changesPath(reference)+"?from_revision=2&to_revision=1", "", ""), http.StatusUnprocessableEntity)
	assertStatus(t, s.request(t, tokenCheckerFields, http.MethodGet,
		changesPath(approvedReference), "", ""), http.StatusNotFound)
}

func TestE2bCase2HistoricalDifferencesSurviveLaterRevisions(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	approved := approveIndividual(t, s)
	e2aAdvanceRevisionToFour(t, s)

	fifth := createAmendment(t, s, withAddress(individualWith("000000001", "Ada", "Lovelace"), "5 Approval Road"))
	assertStatus(t, submitDraft(t, s, tokenOwner, fifth.Reference, 1, ""), http.StatusOK)
	assertStatus(t, s.request(t, tokenCheckerA, http.MethodPost, approvePath(fifth.Reference), reviewApproveBody(t, 1), ""), http.StatusOK)
	e2bAssertRevisionFiveChangeSet(t, s, approved.Party, fifth.Reference)
}

func e2bAssertRevisionFiveChangeSet(t *testing.T, s *testServer, partyRef, amendmentRef string) {
	t.Helper()
	if got := scalarInt(t, s.store, `SELECT revision FROM party WHERE reference = $1`, partyRef); got != 5 {
		t.Fatalf("party revision after fifth amendment = %d, want 5", got)
	}
	changeSetRef := scalarString(t, s.store,
		`SELECT basis_reference FROM history_record
		 WHERE target = $1 AND target_revision = 5 AND action = $2
		 ORDER BY id DESC LIMIT 1`, partyRef, ActionProfileAmended)
	if changeSetRef == "" {
		t.Fatal("revision 5 profile history has no change set link")
	}
	beforeRows, err := loadStoredFieldChanges(t.Context(), s.store, changeSetRef)
	if err != nil {
		t.Fatalf("load revision 5 stored rows: %v", err)
	}
	beforeReview := decodeChangeReview(t, s.request(t, tokenAuditorFields, http.MethodGet,
		changesPath(amendmentRef), "", ""))
	if beforeReview.ChangeSet != changeSetRef || beforeReview.FromRevision != 4 || beforeReview.ToRevision != 5 {
		t.Fatalf("revision 5 review = %+v", beforeReview)
	}
	addressPath := "/profile/addresses/0/first_line"
	addressChange := changeByPath(t, beforeReview, addressPath)
	if got := changeJSON(t, addressChange.Before); got != `"4 Advance Road"` {
		t.Fatalf("revision 5 before = %s, want 4 Advance Road", got)
	}
	if got := changeJSON(t, addressChange.After); got != `"5 Approval Road"` {
		t.Fatalf("revision 5 after = %s, want 5 Approval Road", got)
	}
	beforeState := e2bHistorySnapshot{changeSetRef: changeSetRef, rows: beforeRows}
	e2bAssertLaterRevisionKeepsHistoryState(t, s, partyRef, amendmentRef, beforeState, beforeReview)
}

type e2bHistorySnapshot struct {
	changeSetRef string
	rows         []storedFieldChange
}

func e2bAssertLaterRevisionKeepsHistoryState(t *testing.T, s *testServer, partyRef, amendmentRef string,
	before e2bHistorySnapshot, beforeReview ChangeSetReview) {
	t.Helper()
	sixth := createAmendment(t, s, withAddress(individualWith("000000001", "Ada", "Lovelace"), "6 Later Road"))
	assertStatus(t, submitDraft(t, s, tokenOwner, sixth.Reference, 1, ""), http.StatusOK)
	assertStatus(t, s.request(t, tokenCheckerA, http.MethodPost, approvePath(sixth.Reference), reviewApproveBody(t, 1), ""), http.StatusOK)
	if got := scalarInt(t, s.store, `SELECT revision FROM party WHERE reference = $1`, partyRef); got != 6 {
		t.Fatalf("party revision after sixth amendment = %d, want 6", got)
	}
	if got := scalarString(t, s.store,
		`SELECT basis_reference FROM history_record
		 WHERE target = $1 AND target_revision = 6 AND action = $2
		 ORDER BY id DESC LIMIT 1`, partyRef, ActionProfileAmended); got == "" || got == before.changeSetRef {
		t.Fatalf("revision 6 change set link = %q, want a distinct reference", got)
	}

	afterReview := decodeChangeReview(t, s.request(t, tokenAuditorFields, http.MethodGet,
		changesPath(amendmentRef), "", ""))
	if afterReview.ChangeSet != beforeReview.ChangeSet || len(afterReview.Changes) != len(beforeReview.Changes) {
		t.Fatalf("revision 5 review after revision 6 = %+v, want %+v", afterReview, beforeReview)
	}
	afterAddress := changeByPath(t, afterReview, "/profile/addresses/0/first_line")
	if got := changeJSON(t, afterAddress.Before); got != `"4 Advance Road"` {
		t.Fatalf("revision 5 before after revision 6 = %s", got)
	}
	if got := changeJSON(t, afterAddress.After); got != `"5 Approval Road"` {
		t.Fatalf("revision 5 after after revision 6 = %s", got)
	}
	afterRows, err := loadStoredFieldChanges(t.Context(), s.store, before.changeSetRef)
	if err != nil {
		t.Fatalf("load revision 5 stored rows after revision 6: %v", err)
	}
	if !reflect.DeepEqual(before.rows, afterRows) {
		t.Fatalf("revision 5 stored rows changed after revision 6")
	}
	if got := scalarInt(t, s.store,
		`SELECT count(*) FROM history_record
		 WHERE target = $1 AND target_revision = 5 AND action = $2 AND basis_reference = $3`,
		partyRef, ActionProfileAmended, before.changeSetRef); got != 1 {
		t.Fatalf("revision 5 history link rows = %d, want 1", got)
	}
}

func TestE2bRoundTripEmptyTransitionsAndCiphertext(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	base := e2bRichProfile()
	delete(base, "declared_net_assets")
	e2bApproveProfile(t, s, base)

	proposed := e2bRichProfile()
	delete(proposed["addresses"].([]any)[0].(map[string]any), "second_line")
	proposed["declared_net_assets"] = "750.00"
	amendment := createAmendment(t, s, proposed)
	assertStatus(t, submitDraft(t, s, tokenOwner, amendment.Reference, 1, ""), http.StatusOK)
	review := decodeChangeReview(t, s.request(t, tokenCheckerFields, http.MethodGet,
		changesPath(amendment.Reference), "", ""))
	secondLine := changeByPath(t, review, "/profile/addresses/0/second_line")
	if got := changeJSON(t, secondLine.Before); got != `"Suite 1"` {
		t.Fatalf("second_line before = %s, want Suite 1", got)
	}
	if got := changeJSON(t, secondLine.After); got != "null" {
		t.Fatalf("second_line after = %s, want null", got)
	}
	assets := changeByPath(t, review, "/profile/declared_net_assets")
	if got := changeJSON(t, assets.Before); got != "null" {
		t.Fatalf("declared_net_assets before = %s, want null", got)
	}
	if got := changeJSON(t, assets.After); got != `"750.00"` {
		t.Fatalf("declared_net_assets after = %s, want 750.00", got)
	}
	if strings.Contains(string(review.Changes[0].Before.String()), "Suite") {
		t.Fatal("formatted protected change leaked a value")
	}
	var beforeCipher, afterCipher []byte
	if err := s.store.QueryRow(t.Context(),
		`SELECT before_ciphertext, after_ciphertext FROM profile_field_change
		 WHERE change_set = $1 AND field_path = $2`,
		review.ChangeSet, "/profile/addresses/0/second_line").Scan(&beforeCipher, &afterCipher); err != nil {
		t.Fatalf("load ciphertext: %v", err)
	}
	if bytes.Contains(beforeCipher, []byte("Suite 1")) || bytes.Contains(afterCipher, []byte("Suite 1")) {
		t.Fatal("stored change ciphertext contains plaintext")
	}

}

func TestE2bHistoricalZeroChangeProposalReturnsEmptyList(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	approveIndividual(t, s)
	unchanged := withAddress(individualWith("000000001", "Ada", "Lovelace"), "1 Main St")
	zero := createAmendment(t, s, unchanged)
	// Recreate a change set stored before empty submissions were refused.
	if err := s.store.WithTx(t.Context(), func(ctx context.Context, tx pgx.Tx) error {
		app, _, err := loadApplication(ctx, tx, zero.Reference, false)
		if err != nil {
			return err
		}
		_, err = s.svc.captureProfileChangeSet(ctx, tx, app, fixedInstant)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	zeroRec := s.request(t, tokenCheckerFields, http.MethodGet, changesPath(zero.Reference), "", "")
	assertStatus(t, zeroRec, http.StatusOK)
	zeroReview := decodeChangeReview(t, zeroRec)
	if zeroReview.Changes == nil || len(zeroReview.Changes) != 0 {
		t.Fatalf("zero-change review = %+v, want empty changes list", zeroReview)
	}
	if !strings.Contains(zeroRec.Body.String(), `"changes":[]`) {
		t.Fatalf("zero-change body = %s, want empty changes array", zeroRec.Body.String())
	}
	if got := scalarInt(t, s.store,
		`SELECT count(*) FROM profile_change_set WHERE application = $1`, zero.Reference); got != 1 {
		t.Fatalf("zero-change parent sets = %d, want 1", got)
	}
	if got := scalarInt(t, s.store,
		`SELECT count(*) FROM profile_field_change WHERE change_set = $1`, zeroReview.ChangeSet); got != 0 {
		t.Fatalf("zero-change diff rows = %d, want 0", got)
	}
}

func TestE2bIdempotencyUniquenessAndImmutability(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	approved := approveIndividual(t, s)
	amendment := createAmendment(t, s, withAddress(individualWith("000000001", "Ada", "Lovelace"), "2 Immutable Road"))
	assertStatus(t, submitDraft(t, s, tokenOwner, amendment.Reference, 1, ""), http.StatusOK)
	changeSetRef := scalarString(t, s.store,
		`SELECT reference FROM profile_change_set WHERE application = $1`, amendment.Reference)
	if changeSetRef == "" {
		t.Fatal("submission captured no change set")
	}
	rowsBefore, err := loadStoredFieldChanges(t.Context(), s.store, changeSetRef)
	if err != nil {
		t.Fatalf("load captured rows: %v", err)
	}

	e2bAssertIdempotentChangeSetCapture(t, s, amendment.Reference, changeSetRef, rowsBefore)
	e2bAssertDuplicateChangeRowsRejected(t, s, amendment.Reference, approved.Party, changeSetRef, rowsBefore[0].FieldPath)
	e2bAssertChangeSetRowsImmutable(t, s, changeSetRef, rowsBefore)
}

func e2bAssertIdempotentChangeSetCapture(t *testing.T, s *testServer, amendmentRef, changeSetRef string, rowsBefore []storedFieldChange) {
	t.Helper()
	for attempt := 0; attempt < 2; attempt++ {
		err := s.store.WithTx(t.Context(), func(ctx context.Context, tx pgx.Tx) error {
			app, found, err := loadApplication(ctx, tx, amendmentRef, false)
			if err != nil || !found {
				return fmt.Errorf("load amendment: found=%v err=%w", found, err)
			}
			reference, err := s.svc.captureProfileChangeSet(ctx, tx, app, fixedInstant)
			if err != nil {
				return err
			}
			if reference != changeSetRef {
				return fmt.Errorf("capture reference = %q, want %q", reference, changeSetRef)
			}
			return nil
		})
		if err != nil {
			t.Fatalf("idempotent capture %d: %v", attempt, err)
		}
	}
	if got := scalarInt(t, s.store,
		`SELECT count(*) FROM profile_change_set WHERE application = $1`, amendmentRef); got != 1 {
		t.Fatalf("change sets for repeated proposal = %d, want 1", got)
	}
	rowsAfter, err := loadStoredFieldChanges(t.Context(), s.store, changeSetRef)
	if err != nil {
		t.Fatalf("reload captured rows: %v", err)
	}
	if !reflect.DeepEqual(rowsBefore, rowsAfter) {
		t.Fatal("repeated capture altered the first captured set")
	}
}

func e2bAssertDuplicateChangeRowsRejected(t *testing.T, s *testServer, amendmentRef, partyRef, changeSetRef, firstPath string) {
	t.Helper()
	if _, err := s.store.Exec(t.Context(),
		`INSERT INTO profile_field_change
		 (change_set, field_path, before_ciphertext, after_ciphertext, evidence_references)
		 VALUES ($1, $2, '\\x00', '\\x00', '{}')`, changeSetRef, firstPath); err == nil {
		t.Fatal("duplicate field change insert = nil, want primary-key error")
	}
	if _, err := s.store.Exec(t.Context(),
		`INSERT INTO profile_change_set
		 (reference, application, application_revision, party, from_revision, to_revision, captured_at)
		 VALUES ('changeset-duplicate', $1, 1, $2, 1, 2, now())`,
		amendmentRef, partyRef); err == nil {
		t.Fatal("duplicate change set insert = nil, want unique error")
	}
}

func e2bAssertChangeSetRowsImmutable(t *testing.T, s *testServer, changeSetRef string, rowsBefore []storedFieldChange) {
	t.Helper()
	for _, statement := range []string{
		`UPDATE profile_field_change SET before_ciphertext = '\\x00' WHERE change_set = '` + changeSetRef + `'`,
		`DELETE FROM profile_field_change WHERE change_set = '` + changeSetRef + `'`,
		`UPDATE profile_change_set SET captured_at = now() WHERE reference = '` + changeSetRef + `'`,
		`DELETE FROM profile_change_set WHERE reference = '` + changeSetRef + `'`,
	} {
		if _, err := s.store.Exec(t.Context(), statement); err == nil {
			t.Fatalf("immutability statement succeeded: %s", statement)
		}
	}
	rowsUnchanged, err := loadStoredFieldChanges(t.Context(), s.store, changeSetRef)
	if err != nil {
		t.Fatalf("reload after immutable attempts: %v", err)
	}
	if !reflect.DeepEqual(rowsBefore, rowsUnchanged) {
		t.Fatal("immutable records changed after rejected writes")
	}
}

func TestE2bScopeFilteringEvidenceVisibilityAndNotFoundParity(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	approveIndividual(t, s)
	proposed := withAddress(individualWith("000000001", "Ada", "Lovelace"), "2 Scoped Road")
	proposed["contact"] = map[string]any{"email": "scoped@example.test", "phone": "+12345678"}
	proposed["bank_reference"] = "BANK00000002"
	amendment := createAmendment(t, s, proposed)
	assertStatus(t, submitDraft(t, s, tokenOwner, amendment.Reference, 1, ""), http.StatusOK)

	changeSetRef := scalarString(t, s.store,
		`SELECT reference FROM profile_change_set WHERE application = $1`, amendment.Reference)
	bankBasis := scalarString(t, s.store,
		`SELECT basis_reference FROM verification_check
		 WHERE application = $1 AND provider = 'bank'
		 ORDER BY id DESC LIMIT 1`, amendment.Reference)
	assertE2bBankEvidence(t, s, changeSetRef, bankBasis)
	assertE2bFullScope(t, s, amendment.Reference, changeSetRef)
	assertE2bPartialScope(t, s, amendment.Reference, bankBasis)
	assertE2bOutOfScope(t, s, amendment.Reference)
	assertE2bNotFoundParity(t, s, amendment.Reference)
}

func assertE2bBankEvidence(t *testing.T, s *testServer, changeSetRef, bankBasis string) {
	t.Helper()
	if bankBasis == "" {
		t.Fatal("bank verification check recorded no basis reference")
	}
	if got := storedEvidenceFor(t, s, changeSetRef, bankReferencePath); !containsEvidence(got, bankBasis) {
		t.Fatalf("bank change evidence = %v, want %q", got, bankBasis)
	}
}

func assertE2bFullScope(t *testing.T, s *testServer, reference, changeSetRef string) {
	t.Helper()
	full := decodeChangeReview(t, s.request(t, tokenCheckerFields, http.MethodGet,
		changesPath(reference), "", ""))
	if len(full.Changes) != 3 {
		t.Fatalf("full-scope changes = %+v, want 3", full.Changes)
	}
	for _, change := range full.Changes {
		stored := storedEvidenceFor(t, s, changeSetRef, change.FieldPath)
		if !reflect.DeepEqual(change.EvidenceReferences, stored) {
			t.Fatalf("change %s evidence = %v, stored = %v",
				change.FieldPath, change.EvidenceReferences, stored)
		}
	}
}

func assertE2bPartialScope(t *testing.T, s *testServer, reference, bankBasis string) {
	t.Helper()
	partialRec := s.request(t, tokenCheckerContact, http.MethodGet, changesPath(reference), "", "")
	assertStatus(t, partialRec, http.StatusOK)
	partial := decodeChangeReview(t, partialRec)
	if len(partial.Changes) != 1 || partial.Changes[0].FieldPath != "/profile/contact/email" {
		t.Fatalf("partial-scope changes = %+v, want only contact email", partial.Changes)
	}
	if got := changeJSON(t, partial.Changes[0].After); got != `"scoped@example.test"` {
		t.Fatalf("partial-scope after = %s", got)
	}
	if len(partial.Changes[0].EvidenceReferences) == 0 {
		t.Fatal("partial-scope change carries no evidence references")
	}
	forbidden := []string{bankBasis, "2 Scoped Road", "BANK00000002", "/profile/addresses/0/first_line", bankReferencePath}
	assertE2bNoLeakedFields(t, partialRec.Body.String(), forbidden)
}

func assertE2bOutOfScope(t *testing.T, s *testServer, reference string) {
	t.Helper()
	outOfScopeRec := s.request(t, tokenCheckerIdentity, http.MethodGet, changesPath(reference), "", "")
	assertStatus(t, outOfScopeRec, http.StatusOK)
	outOfScope := decodeChangeReview(t, outOfScopeRec)
	if len(outOfScope.Changes) != 0 {
		t.Fatalf("out-of-scope changes = %+v, want none", outOfScope.Changes)
	}
	assertE2bNoLeakedFields(t, outOfScopeRec.Body.String(),
		[]string{"scoped@example.test", "2 Scoped Road", "BANK00000002"})
}

func assertE2bNotFoundParity(t *testing.T, s *testServer, reference string) {
	t.Helper()
	noScopeMissing := s.request(t, tokenCheckerNoScope, http.MethodGet, changesPath(reference), "", "")
	noScopeUnknown := s.request(t, tokenCheckerNoScope, http.MethodGet, changesPath("draft-unknown-proposal"), "", "")
	assertNotFoundParity(t, noScopeMissing, noScopeUnknown, reference)
	assertNotFoundParity(t, s.request(t, tokenCheckerBFields, http.MethodGet, changesPath(reference), "", ""),
		noScopeUnknown, reference)
	assertNotFoundParity(t, s.request(t, tokenMakerA, http.MethodGet, changesPath(reference), "", ""),
		noScopeUnknown, reference)
	if got := scalarInt(t, s.store,
		`SELECT count(*) FROM audit_record WHERE action = 'protected_read' AND purpose = 'read_changes'
		 AND target = $1 AND actor = 'principal-checker-contact'`, reference); got != 1 {
		t.Fatalf("scoped change read audit rows = %d, want 1", got)
	}
}

func containsEvidence(refs []string, want string) bool {
	for _, ref := range refs {
		if ref == want {
			return true
		}
	}
	return false
}

func assertNotFoundParity(t *testing.T, got, unknown *httptest.ResponseRecorder, proposal string) {
	t.Helper()
	assertStatus(t, got, http.StatusNotFound)
	assertStatus(t, unknown, http.StatusNotFound)
	gotProblem := decodeProblem(t, got)
	unknownProblem := decodeProblem(t, unknown)
	if gotProblem.Status != unknownProblem.Status ||
		gotProblem.Title != unknownProblem.Title ||
		gotProblem.Detail != unknownProblem.Detail ||
		len(gotProblem.Errors) != 0 || len(unknownProblem.Errors) != 0 {
		t.Fatalf("not-found problem = %+v, unknown proposal = %+v", gotProblem, unknownProblem)
	}
	body := got.Body.String()
	for _, value := range []string{proposal, "2 Scoped Road", "scoped@example.test", "BANK00000002"} {
		if strings.Contains(body, value) {
			t.Fatalf("not-found response leaked %q: %s", value, body)
		}
	}
}

func TestE2bProtectedValueHygiene(t *testing.T) {
	t.Parallel()
	const (
		beforeSecret = "secret-before-value-98765"
		afterSecret  = "secret-after-value-12345"
	)
	change := FieldChange{
		FieldPath:          "/profile/contact/email",
		Before:             protected.NewValue([]byte(`"` + beforeSecret + `"`)),
		After:              protected.NewValue([]byte(`"` + afterSecret + `"`)),
		EvidenceReferences: []string{"PROOF12345"},
	}
	review := ChangeSetReview{
		Request:      "draft-example",
		ChangeSet:    "changeset-example",
		FromRevision: 4,
		ToRevision:   5,
		Changes:      []FieldChange{change},
	}
	var log bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&log, nil))
	logger.InfoContext(t.Context(), "change review",
		slog.Any("change", change), slog.Any("review", review))
	outputs := []string{
		fmt.Sprintf("%v", change),
		fmt.Sprintf("%+v", change),
		fmt.Sprintf("%q", change),
		fmt.Sprintf("%#v", change),
		fmt.Sprintf("%v", review),
		fmt.Sprintf("%+v", review),
		fmt.Sprintf("%q", review),
		fmt.Sprintf("%#v", review),
		log.String(),
	}
	for _, output := range outputs {
		for _, secret := range []string{beforeSecret, afterSecret} {
			if strings.Contains(output, secret) {
				t.Fatalf("formatted change output leaked %q: %q", secret, output)
			}
		}
		if !strings.Contains(output, "REDACTED") {
			t.Fatalf("formatted change output %q is missing redaction", output)
		}
	}
}

func TestE2bApprovalLinkageDoesNotDisturbEarlierLink(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	approved := approveIndividual(t, s)
	e2mForceReview(s)

	first := createAmendment(t, s, withAddress(individualWith("000000001", "Ada", "Lovelace"), "2 First Link Road"))
	assertStatus(t, submitDraft(t, s, tokenOwner, first.Reference, 1, ""), http.StatusOK)
	assertStatus(t, s.request(t, tokenCheckerA, http.MethodPost, approvePath(first.Reference), reviewApproveBody(t, 1), ""), http.StatusOK)
	firstChangeSet := scalarString(t, s.store,
		`SELECT reference FROM profile_change_set WHERE application = $1`, first.Reference)
	firstHistory := scalarString(t, s.store,
		`SELECT basis_reference FROM history_record
		 WHERE target = $1 AND target_revision = 2 AND action = $2 ORDER BY id DESC LIMIT 1`,
		approved.Party, ActionProfileAmended)
	if firstHistory == "" || firstHistory != firstChangeSet {
		t.Fatalf("revision 2 history link = %q, change set = %q", firstHistory, firstChangeSet)
	}

	second := createAmendment(t, s, withAddress(individualWith("000000001", "Ada", "Lovelace"), "3 Second Link Road"))
	assertStatus(t, submitDraft(t, s, tokenOwner, second.Reference, 1, ""), http.StatusOK)
	assertStatus(t, s.request(t, tokenCheckerA, http.MethodPost, approvePath(second.Reference), reviewApproveBody(t, 1), ""), http.StatusOK)
	secondChangeSet := scalarString(t, s.store,
		`SELECT reference FROM profile_change_set WHERE application = $1`, second.Reference)
	secondHistory := scalarString(t, s.store,
		`SELECT basis_reference FROM history_record
		 WHERE target = $1 AND target_revision = 3 AND action = $2 ORDER BY id DESC LIMIT 1`,
		approved.Party, ActionProfileAmended)
	if secondHistory == "" || secondHistory != secondChangeSet || secondHistory == firstHistory {
		t.Fatalf("revision 3 history link = %q, first = %q, change set = %q",
			secondHistory, firstHistory, secondChangeSet)
	}
	if got := scalarInt(t, s.store,
		`SELECT count(*) FROM history_record WHERE target = $1 AND target_revision = 2
		 AND action = $2 AND basis_reference = $3`,
		approved.Party, ActionProfileAmended, firstChangeSet); got != 1 {
		t.Fatalf("revision 2 history link rows = %d, want 1", got)
	}
	read := s.request(t, tokenAuditorFields, http.MethodGet, changesPath(first.Reference), "", "")
	assertStatus(t, read, http.StatusOK)
	if review := decodeChangeReview(t, read); review.ChangeSet != firstChangeSet || len(review.Changes) == 0 {
		t.Fatalf("first revision review after second approval = %+v", review)
	}
}
