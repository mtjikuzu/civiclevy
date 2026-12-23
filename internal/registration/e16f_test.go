package registration

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

const snapshotBase = "/api/v1/registrations/"

type snapshotReply struct {
	Registration   string `json:"registration_reference"`
	Date           string
	Cutoff         time.Time
	ParentRevision int `json:"parent_revision"`
	Revision       int
	DetailsVersion int `json:"details_version"`
	Details        struct{ Total int }
	Frequency      string
	Eligibility    string
	EffectiveEnd   string `json:"effective_end"`
}

func readConsumerSnapshot(t *testing.T, s *testServer, ref, query string) snapshotReply {
	t.Helper()
	rec := s.request(t, tokenService, http.MethodGet, snapshotBase+ref+"/snapshot"+query, "", "")
	assertStatus(t, rec, http.StatusOK)
	var v snapshotReply
	if err := json.Unmarshal(rec.Body.Bytes(), &v); err != nil || v.Registration != ref || strings.Contains(rec.Body.String(), "profile") || strings.Contains(rec.Body.String(), "\"tin\"") {
		t.Fatal(rec.Body)
	}
	return v
}

func compareSnapshotHistory(t *testing.T, s *testServer, tin, day, cutoff string) snapshotReply {
	t.Helper()
	query := "?date=" + day + "&recorded_at=" + cutoff
	rec := s.request(t, tokenCheckerA, http.MethodGet, dossierURL+tin+"/history"+query, "", "")
	assertStatus(t, rec, http.StatusOK)
	var history struct {
		Registrations []struct {
			Reference string
			snapshotReply
		}
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &history); err != nil || len(history.Registrations) != 1 {
		t.Fatalf("history returned %d registrations: %v", len(history.Registrations), err)
	}
	h := history.Registrations[0]
	v := readConsumerSnapshot(t, s, h.Reference, query)
	if v.Date != day || v.Cutoff.Format(time.RFC3339) != cutoff || v.ParentRevision < 1 || v.Revision < 1 {
		t.Fatalf("missing time or revisions: %+v", v)
	}
	h.Registration, h.Date, h.Cutoff = h.Reference, day, v.Cutoff
	if v != h.snapshotReply {
		t.Fatalf("snapshot %+v disagrees with history %+v", v, h)
	}
	return v
}

func TestE16fDetailApprovalAfterCutoffAgreesWithStaffHistory(t *testing.T) {
	t.Parallel()
	s, clk, tin, path := januaryPayroll(t)
	before := clk.Now()
	assertStatus(t, s.request(t, tokenOwner, http.MethodPost, path, juneChange, ""), http.StatusOK)
	clk.Set(before.Add(time.Hour))
	assertStatus(t, s.request(t, tokenCheckerA, http.MethodPost, path+"/approve", approveJune, ""), http.StatusOK)
	for i, at := range []time.Time{before, clk.Now()} {
		v := compareSnapshotHistory(t, s, tin, "2027-06-01", at.Format(time.RFC3339))
		if v.DetailsVersion != i+1 || v.Details.Total != 15+i*2 || v.Eligibility != "eligible" {
			t.Fatal(v)
		}
	}
	// Stored outcome: the approval was recorded after the earlier cutoff and both versions are stored; each
	// consumer snapshot and each staff history read is audited under its own principal.
	wantRecordedAt(t, s, "details_approved", before.Add(time.Hour))
	wantRows(t, "stored versions", scalarInt(t, s.store, `SELECT count(*) FROM type_registration_details`), 2)
	wantRows(t, "snapshot audits", scalarInt(t, s.store, `SELECT count(*) FROM audit_record WHERE action = 'protected_read' AND reason = 'registration_snapshot_v1' AND actor = 'principal-service'`), 2)
	wantRows(t, "staff history audits", scalarInt(t, s.store, `SELECT count(*) FROM audit_record WHERE action = 'protected_read' AND reason = 'taxpayer_history' AND actor = 'principal-checker-a'`), 2)
}

func TestE16fFrequencyChangeAfterCutoffAgreesWithStaffHistory(t *testing.T) {
	t.Parallel()
	f := proposeException(t, tokenMakerA, "paye", "non_regular", "2026-06-01")
	useMutableClock(t, f.testServer).Set(fixedInstant.Add(time.Hour))
	f.act(t, tokenSupervisor, "recommend", 1, 200)
	f.act(t, commissionerToken, "approve", 2, 200)
	for cutoff, want := range map[string]string{"2026-12-15T12:00:00Z": f.reg.Frequency, "2026-12-15T13:00:00Z": "non_regular"} {
		if v := compareSnapshotHistory(t, f.testServer, f.tin, "2027-01-01", cutoff); v.Frequency != want {
			t.Fatal(v)
		}
	}
	// Stored outcome: the propose, recommend and approve steps are in history with the approval recorded an
	// hour after the first cutoff, and every snapshot and history read is audited.
	for _, action := range []string{"frequency_propose", "frequency_recommend", "frequency_approve"} {
		wantRows(t, action+" history", scalarInt(t, f.store, `SELECT count(*) FROM history_record WHERE action = $1`, action), 1)
	}
	wantRecordedAt(t, f.testServer, "frequency_approve", fixedInstant.Add(time.Hour))
	wantRows(t, "snapshot audits", scalarInt(t, f.store, `SELECT count(*) FROM audit_record WHERE action = 'protected_read' AND reason = 'registration_snapshot_v1' AND actor = 'principal-service'`), 2)
	wantRows(t, "staff history audits", scalarInt(t, f.store, `SELECT count(*) FROM audit_record WHERE action = 'protected_read' AND reason = 'taxpayer_history'`), 2)
}

func TestE16fMissingEvidenceDiffersFromClosedRegistrationAndDenialIsAudited(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	clk := useMutableClock(t, s)
	tin := approveBusiness(t, s, "000000096", "Xena", "Xray", "500000.00", []any{}).Taxpayer.TIN
	day := fixedInstant.Format(time.DateOnly)
	ref := activateTypes(t, s, tin, day, "income_tax")["income_tax"].Reference
	clk.Set(fixedInstant.Add(time.Hour))
	proposeAndApproveStatus(t, s, tin, ref, TypeStatusProposalClose, "same day cessation", map[string]any{"supporting_reference": "CEASE-SAME-DAY", "event_date": day})
	if v := readConsumerSnapshot(t, s, ref, "?recorded_at="+fixedInstant.Add(-time.Second).Format(time.RFC3339)); v.Eligibility != "missing_evidence" || v.Revision != 0 {
		t.Fatal(v)
	}
	if v := readConsumerSnapshot(t, s, ref, ""); v.Eligibility != "inactive" || v.EffectiveEnd != day || v.Revision == 0 {
		t.Fatal(v)
	}
	rec := r13aRequest(t, s, tokenOwner, http.MethodGet, snapshotBase+ref+"/snapshot", "", "snapshot-denied")
	assertStatus(t, rec, http.StatusForbidden)
	if strings.Contains(rec.Body.String(), "eligibility") || r13aEvent(t, s, "snapshot-denied").action != "refusal" {
		t.Fatal(rec.Body)
	}
	// Durable trail: the two entitled reads are audited as reads by the service principal; the unentitled
	// owner has one audited denial and no audited read, so no facts were released to them.
	wantRows(t, "service snapshot audits", scalarInt(t, s.store, `SELECT count(*) FROM audit_record WHERE action = 'protected_read' AND reason = 'registration_snapshot_v1' AND actor = 'principal-service' AND target = $1`, ref), 2)
	wantRows(t, "owner denial audits", scalarInt(t, s.store, `SELECT count(*) FROM audit_record WHERE action = 'refusal' AND outcome = 'denied' AND reason = 'forbidden' AND actor = 'principal-owner'`), 1)
	wantRows(t, "owner read audits", scalarInt(t, s.store, `SELECT count(*) FROM audit_record WHERE action = 'protected_read' AND actor = 'principal-owner'`), 0)
	wantRows(t, "denial history", scalarInt(t, s.store, `SELECT count(*) FROM history_record WHERE action = 'refusal' AND outcome = 'denied' AND reason = 'forbidden'`), 1)
}

func TestE16fUnavailableApprovedDeclarationCannotFallBack(t *testing.T) {
	t.Parallel()
	s, _, tin, path := januaryPayroll(t)
	assertStatus(t, s.request(t, tokenOwner, http.MethodPost, path, juneChange, ""), http.StatusOK)
	assertStatus(t, s.request(t, tokenCheckerA, http.MethodPost, path+"/approve", approveJune, ""), http.StatusOK)
	if _, err := s.store.Exec(t.Context(), "DELETE FROM type_registration_details WHERE version=2"); err != nil {
		t.Fatal(err)
	}
	v := compareSnapshotHistory(t, s, tin, "2027-06-01", "2027-01-01T12:00:00Z")
	if v.Eligibility != snapshotMissingEvidence || v.DetailsVersion != 0 || v.Details.Total != 0 {
		t.Fatal(v)
	}
}

func TestE16fServiceRequiresCurrentAssignment(t *testing.T) {
	t.Parallel()
	s, _, tin, _ := januaryPayroll(t)
	ref := r7dMembershipAt(t, s, tin, "2027-01-01")[0].Reference
	actor := testPrincipal(t, tokenService)
	actor.Office = "B"
	actor.Offices = []auth.Office{"B"}
	v, err := s.svc.RegistrationSnapshotV1(t.Context(), actor, "snapshot-office", ref, "", "")
	if !errors.Is(err, domain.ErrNotFound) || v != (Snapshot{}) || r13aEvent(t, s, "snapshot-office").action != "refusal" {
		t.Fatalf("out-of-scope snapshot %+v, %v", v, err)
	}
	assertStatus(t, s.request(t, tokenService, http.MethodGet, snapshotBase+"unknown/snapshot", "", ""), http.StatusNotFound)
	assertStatus(t, s.request(t, tokenService, http.MethodGet, snapshotBase+ref+"/snapshot?recorded_at=bad", "", ""), http.StatusUnprocessableEntity)
}
