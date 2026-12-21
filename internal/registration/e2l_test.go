package registration

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/audit"
	"github.com/mtjikuzu/civiclevy/internal/auth"
)

func e2lAmendmentProposal() map[string]any {
	proposed := e2bRichProfile()
	setProfileAddressLine(proposed, "2 Context Road")
	proposed["contact"] = map[string]any{"email": "context@example.test", "phone": "+12345678"}
	proposed["primary_sector"] = "4690"
	return proposed
}

func e2lApproveWithMetadata(t *testing.T, s *testServer, reference, reason string) *httptest.ResponseRecorder {
	t.Helper()
	body := mustJSON(t, map[string]any{"revision": 1, "reason": reason, "evidence_references": []string{e2mReviewEvidence}})
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, approvePath(reference), strings.NewReader(body))
	req.RemoteAddr = ""
	req.Header.Set(auth.SyntheticPrincipalHeader, tokenCheckerA)
	req.Header.Set(auth.DeviceFingerprintHeader, "device-fp-e2l")
	rec := httptest.NewRecorder()
	s.handler.ServeHTTP(rec, req)
	return rec
}

func TestE2lApprovalThreeFieldsAudited(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	approved := e2bApproveProfile(t, s, e2bRichProfile())
	e2mForceReview(s)
	amendment := createAmendment(t, s, e2lAmendmentProposal())
	assertStatus(t, submitDraft(t, s, tokenOwner, amendment.Reference, 1, ""), http.StatusOK)

	const reason = "verified three-field change"
	assertStatus(t, e2lApproveWithMetadata(t, s, amendment.Reference, reason), http.StatusOK)

	entries := e2lRevisionAuditEntries(t, s, approved.Party)
	expected := map[string][2]string{
		"/profile/addresses/0/first_line": {`"1 Main St"`, `"2 Context Road"`},
		"/profile/contact/email":          {`"ada@example.test"`, `"context@example.test"`},
		"/profile/primary_sector":         {`"6201"`, `"4690"`},
	}
	seen := make(map[string]struct{}, len(entries))
	for _, entry := range entries {
		e2lAssertMutationEntry(t, s, entry, expected, seen, reason)
	}
}

func e2lRevisionAuditEntries(t *testing.T, s *testServer, partyRef string) []audit.MutationEntry {
	t.Helper()
	entries, err := audit.ReadMutationAudit(t.Context(), s.store, partyRef)
	if err != nil {
		t.Fatalf("read mutation audit: %v", err)
	}
	revisionEntries := make([]audit.MutationEntry, 0, 3)
	for _, entry := range entries {
		if entry.TargetRevision == 2 && entry.Action == ActionProfileIntervalRecorded {
			revisionEntries = append(revisionEntries, entry)
		}
	}
	if len(revisionEntries) != 3 {
		t.Fatalf("revision 2 mutation audit pairs = %d, want 3", len(revisionEntries))
	}
	return revisionEntries
}

func e2lAssertMutationEntry(t *testing.T, s *testServer, entry audit.MutationEntry,
	expected map[string][2]string, seen map[string]struct{}, reason string) {
	t.Helper()
	if _, duplicate := seen[entry.FieldPath]; duplicate {
		t.Fatalf("duplicate mutation audit pair for %q", entry.FieldPath)
	}
	seen[entry.FieldPath] = struct{}{}
	want, ok := expected[entry.FieldPath]
	if !ok {
		t.Fatalf("unexpected changed field %q", entry.FieldPath)
	}
	before, err := s.svc.protectedKey.Open(entry.BeforeCiphertext)
	if err != nil {
		t.Fatalf("open before %q: %v", entry.FieldPath, err)
	}
	after, err := s.svc.protectedKey.Open(entry.AfterCiphertext)
	if err != nil {
		t.Fatalf("open after %q: %v", entry.FieldPath, err)
	}
	if string(before) != want[0] || string(after) != want[1] {
		t.Fatalf("pair %q = %s/%s, want %s/%s", entry.FieldPath, before, after, want[0], want[1])
	}
	if entry.Actor != "principal-checker-a" || entry.Role != "checker" ||
		entry.Channel != audit.ChannelStaff || entry.IPAddress != "" ||
		entry.DeviceFingerprint != "device-fp-e2l" || entry.Reason != reason ||
		!entry.RecordedAt.Equal(fixedInstant) {
		t.Fatalf("pair %q context = %+v", entry.FieldPath, entry)
	}
	if entry.VersionReference == "" {
		t.Fatalf("pair %q has no version reference", entry.FieldPath)
	}
}

func TestE2lFailedApprovalRollsBack(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	approved := e2bApproveProfile(t, s, e2bRichProfile())
	e2mForceReview(s)
	amendment := createAmendment(t, s, e2lAmendmentProposal())
	assertStatus(t, submitDraft(t, s, tokenOwner, amendment.Reference, 1, ""), http.StatusOK)

	installTriggerFailure(t, s.store, "fail_e2l_profile_interval_history", ActionProfileIntervalRecorded)
	rec := s.request(t, tokenCheckerA, http.MethodPost, approvePath(amendment.Reference),
		mustJSON(t, map[string]any{"revision": 1, "reason": "forced rollback", "evidence_references": []string{e2mReviewEvidence}}), "")
	assertStatus(t, rec, http.StatusInternalServerError)

	entries, err := audit.ReadMutationAudit(t.Context(), s.store, approved.Party)
	if err != nil {
		t.Fatalf("read mutation audit: %v", err)
	}
	for _, entry := range entries {
		if entry.TargetRevision == 2 && entry.Action == ActionProfileIntervalRecorded {
			t.Fatalf("rolled back approval left mutation audit row %+v", entry)
		}
	}
	if got := scalarInt(t, s.store, `SELECT revision FROM party WHERE reference = $1`, approved.Party); got != 1 {
		t.Fatalf("party revision after failed approval = %d, want 1", got)
	}
	if got := scalarInt(t, s.store,
		`SELECT count(*) FROM history_record WHERE target = $1 AND target_revision = 2`, approved.Party); got != 0 {
		t.Fatalf("history records after failed approval = %d, want 0", got)
	}
}
