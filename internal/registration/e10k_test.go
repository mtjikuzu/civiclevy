package registration

import (
	"encoding/json"
	"net/http"
	"testing"
	"time"
)

const expiringPath = "/api/v1/accreditations/expiring"

func expiryServer(t *testing.T) *testServer {
	t.Helper()
	s := newTestServer(t)
	useMutableClock(t, s).Set(time.Date(2026, 7, 12, 17, 0, 0, 0, time.UTC))
	e10aApproveMission(t, s)
	app := e8efApproveIndividual(t, s, tokenOther, "000000011", "Ada", "Example")
	e5aExec(t, s, `INSERT INTO accreditation_exemption
 (reference,party,taxpayer,subtype,accreditation_no,exemption_scope,valid_start,valid_end,state,created_at,updated_at)
 VALUES ('later',$1,$2,'diplomat','FA-2','income_tax','2026-05-01','2026-08-21','active',now(),now())`, app.Party, app.TaxpayerRef)
	return s
}

func expiringRows(t *testing.T, s *testServer, token, query string) []map[string]string {
	t.Helper()
	rec := s.request(t, token, http.MethodGet, expiringPath+query, "", "")
	assertStatus(t, rec, http.StatusOK)
	var rows []map[string]string
	if err := json.Unmarshal(rec.Body.Bytes(), &rows); err != nil || rows == nil {
		t.Fatalf("expected expiry list, got %s", rec.Body.String())
	}
	return rows
}

func TestE10kThirtyDaysIncludesTwentyButNotForty(t *testing.T) {
	t.Parallel()
	s := expiryServer(t)
	rows := expiringRows(t, s, tokenCheckerA, "?days=30")
	if len(rows) != 1 || rows[0]["valid_end"] != "2026-08-01" || rows[0]["exemption_scope"] != "income_tax" || rows[0]["state"] != "active" || rows[0]["party_name"] == "" {
		t.Fatalf("expiry list = %v", rows)
	}
	if rows := expiringRows(t, s, tokenMakerA, "?days=40"); len(rows) != 2 || rows[1]["reference"] != "later" {
		t.Fatalf("inclusive end = %v", rows)
	}
	// Each list call is audited as a protected read by its caller. The reads
	// changed nothing stored.
	requireRows(t, s, "list read audit rows", 2, `SELECT count(*) FROM audit_record WHERE target_kind='accreditation_expiry_list' AND action='protected_read' AND outcome='success'`)
	requireRows(t, s, "read audit by the checker", 1, `SELECT count(*) FROM audit_record WHERE target_kind='accreditation_expiry_list' AND action='protected_read' AND actor='principal-checker-a'`)
	requireRows(t, s, "read audit by the maker", 1, `SELECT count(*) FROM audit_record WHERE target_kind='accreditation_expiry_list' AND action='protected_read' AND actor='principal-maker-a'`)
	requireRows(t, s, "stored exemptions", 2, `SELECT count(*) FROM accreditation_exemption WHERE state='active' AND revision=1`)
}

func TestE10kZeroAndInvalidWindowsRefused(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	for _, q := range []string{"0", "-1", "", "invalid", "1&days=2", "999999999999999999999"} {
		rec := s.request(t, tokenMakerA, http.MethodGet, expiringPath+"?days="+q, "", "")
		assertStatus(t, rec, http.StatusUnprocessableEntity)
		assertE2fRefusalProblem(t, rec.Body.Bytes(), http.StatusUnprocessableEntity, "/days", reasonInvalidValue)
	}
	// Every refused window was audited as a refusal and none as a read.
	requireRows(t, s, "list refusal audit rows", 6, `SELECT count(*) FROM audit_record WHERE target_kind='accreditation_expiry_list' AND action='refusal' AND outcome='denied' AND reason='validation_failed' AND actor='principal-maker-a'`)
	requireRows(t, s, "list read audit rows", 0, `SELECT count(*) FROM audit_record WHERE target_kind='accreditation_expiry_list' AND action='protected_read'`)
}

func TestE10kPackLeadOfficeAndPartyOrder(t *testing.T) {
	t.Parallel()
	s := expiryServer(t)
	s.svc.pack.Scheduling.SuspensionExpiryWarningDays = 19
	if rows := expiringRows(t, s, tokenAuditorA, ""); len(rows) != 0 {
		t.Fatalf("before warning day = %v", rows)
	}
	s.svc.pack.Scheduling.SuspensionExpiryWarningDays = 20
	e5aExec(t, s, `UPDATE accreditation_exemption SET valid_end='2026-08-01',state='suspended',suspended_at=now() WHERE reference='later'`)
	e5aExec(t, s, `UPDATE party SET display_name='A Example' WHERE reference=(SELECT party FROM accreditation_exemption WHERE reference='later')`)
	rows := expiringRows(t, s, tokenAuditorA, "")
	if len(rows) != 2 || rows[0]["party_name"] != "A E." || rows[0]["state"] != "suspended" {
		t.Fatalf("name order and state = %v", rows)
	}
	if other := expiringRows(t, s, tokenCheckerB, ""); len(other) != 0 {
		t.Fatalf("cross-office results = %v", other)
	}
	assertStatus(t, s.request(t, tokenOwner, http.MethodGet, expiringPath, "", ""), http.StatusForbidden)
	// The other office's call is a normal audited read that returned nothing.
	requireRows(t, s, "other office read audit", 1, `SELECT count(*) FROM audit_record WHERE target_kind='accreditation_expiry_list' AND action='protected_read' AND actor='principal-checker-b'`)
	requireRows(t, s, "applicant refusal audit", 1, `SELECT count(*) FROM audit_record WHERE target_kind='accreditation_expiry_list' AND action='refusal' AND reason='forbidden' AND actor='principal-owner'`)
	requireRows(t, s, "applicant read audit", 0, `SELECT count(*) FROM audit_record WHERE target_kind='accreditation_expiry_list' AND action='protected_read' AND actor='principal-owner'`)
	e5aExec(t, s, `UPDATE accreditation_exemption SET valid_end='2026-07-12'`)
	if rows := expiringRows(t, s, tokenMakerA, ""); len(rows) != 0 {
		t.Fatalf("already expired = %v", rows)
	}
}

func TestE10kAuditsReadsAndRefusalsAndFailsClosed(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	expiringRows(t, s, tokenMakerA, "")
	assertStatus(t, s.request(t, tokenMakerA, http.MethodGet, expiringPath+"?days=0", "", ""), http.StatusUnprocessableEntity)
	for _, action := range []string{"protected_read", "refusal"} {
		if got := scalarInt(t, s.store, `SELECT count(*) FROM audit_record WHERE target_kind='accreditation_expiry_list'
 AND actor='principal-maker-a' AND request_id<>'' AND action=$1`, action); got != 1 {
			t.Fatalf("audit %s count = %d", action, got)
		}
	}
	renameTable(t, s, "accreditation_exemption", "hidden_exemptions")
	assertStatus(t, s.request(t, tokenCheckerA, http.MethodGet, expiringPath, "", ""), http.StatusInternalServerError)
}
