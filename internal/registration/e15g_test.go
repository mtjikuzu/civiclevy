package registration

import (
	"net/http"
	"strings"
	"testing"
	"time"
)

const (
	juneChange  = `{"version":1,"effective_start":"2027-06-01","details":{"permanent":10,"temporary":7,"total":17,"pay_day":31}}`
	approveJune = `{"version":2}`
)

func januaryPayroll(t *testing.T) (*testServer, *mutableClock, string, string) {
	t.Helper()
	s := newTestServer(t)
	clk := useMutableClock(t, s)
	tin := approveBusiness(t, s, "000000983", "Jo", "Lane", "500000.00", []any{}).Taxpayer.TIN
	clk.Set(time.Date(2027, time.January, 1, 12, 0, 0, 0, time.UTC))
	choice := map[string]any{"type": "paye", "details": map[string]any{"permanent": 10, "temporary": 5, "total": 15, "pay_day": 31}}
	batch := createLaterTypeBatch(t, s, tokenOwner, tin, choice)
	ref := batch.Registrations[0].Reference
	rec := s.request(t, tokenCheckerA, http.MethodPost, typeActionPath(tin, ref, "approve"), approveBody(t, 1), "")
	assertStatus(t, rec, http.StatusOK)
	if reg := decodeTypeRegistration(t, rec); reg.EffectiveStart != "2027-01-01" || reg.State != TypeRegistrationStateActive {
		t.Fatal(rec.Body)
	}
	return s, clk, tin, typeActionPath(tin, ref, "details")
}

func assertPayrollTotal(t *testing.T, regs []TypeRegistration, want int) {
	t.Helper()
	for _, reg := range regs {
		if reg.Type == "paye" && reg.Details != nil && reg.Details.Total != nil && *reg.Details.Total == want {
			return
		}
	}
	t.Fatalf("expected payroll total %d in %+v", want, regs)
}

func TestE15gApprovedJuneHeadcountPreservesJanuaryThroughMay(t *testing.T) {
	t.Parallel()
	s, clk, tin, path := januaryPayroll(t)
	for range 2 {
		rec := s.request(t, tokenOwner, http.MethodPost, path, juneChange, "propose-headcount")
		assertStatus(t, rec, http.StatusOK)
		if !strings.Contains(rec.Body.String(), `"pending":true`) || !strings.Contains(rec.Body.String(), `"version":2`) {
			t.Fatal(rec.Body)
		}
	}
	assertPayrollTotal(t, r7dMembershipAt(t, s, tin, "2027-06-01"), 15)
	assertStatus(t, s.request(t, tokenCheckerA, http.MethodPost, path+"/approve", approveJune, ""), http.StatusOK)
	may := r7dMembershipAt(t, s, tin, "2027-05-31")
	assertPayrollTotal(t, may, 15)
	for _, reg := range may {
		if reg.Type == "paye" && (reg.DetailsVersion != 1 || reg.DetailsStart != "2027-01-01" || reg.DetailsEnd != "2027-05-31") {
			t.Fatalf("January interval = %+v", reg)
		}
	}
	assertPayrollTotal(t, r7dMembershipAt(t, s, tin, "2027-06-01"), 17)
	current := func() []TypeRegistration {
		return decodeTypeRegistrations(t, s.request(t, tokenOwner, http.MethodGet, laterTaxTypesPath(tin), "", ""))
	}
	assertPayrollTotal(t, current(), 15)
	clk.Set(time.Date(2027, time.June, 1, 0, 0, 0, 0, time.UTC))
	assertPayrollTotal(t, current(), 17)
	// Stored outcome: two dated versions, January closed on 31 May and June open from 1 June, approved by
	// the checker and not its maker; the doubly sent proposal made one version and one history row.
	wantRows(t, "stored versions", scalarInt(t, s.store, `SELECT count(*) FROM type_registration_details`), 2)
	wantRows(t, "closed January version", scalarInt(t, s.store, `SELECT count(*) FROM type_registration_details WHERE version = 1 AND effective_end = '2027-05-31'`), 1)
	wantRows(t, "open June version", scalarInt(t, s.store, `SELECT count(*) FROM type_registration_details WHERE version = 2 AND effective_start = '2027-06-01' AND effective_end IS NULL AND maker = 'principal-owner' AND approved_by = 'principal-checker-a'`), 1)
	wantRows(t, "proposal history", scalarInt(t, s.store, `SELECT count(*) FROM history_record WHERE action = 'details_proposed'`), 1)
	wantRows(t, "approval history", scalarInt(t, s.store, `SELECT count(*) FROM history_record WHERE action = 'details_approved'`), 1)
}

func TestE15gMakerCannotApproveOrEditClosedVersion(t *testing.T) {
	t.Parallel()
	s, _, tin, path := januaryPayroll(t)
	assertStatus(t, s.request(t, tokenMakerCheckerA, http.MethodPost, path, juneChange, ""), http.StatusOK)
	assertStatus(t, s.request(t, tokenMakerCheckerA, http.MethodPost, path+"/approve", approveJune, ""), http.StatusForbidden)
	assertPayrollTotal(t, r7dMembershipAt(t, s, tin, "2027-06-01"), 15)
	assertStatus(t, s.request(t, tokenCheckerA, http.MethodPost, path+"/approve", approveJune, ""), http.StatusOK)
	assertStatus(t, s.request(t, tokenOwner, http.MethodPost, path, `{"version":1,"effective_start":"2027-07-01","details":{"permanent":1,"temporary":0,"total":1,"pay_day":2}}`, ""), http.StatusConflict)
	// Both refusals are audited with actor and reason, and neither changed storage: still two versions,
	// the January one closed, one proposal and one approval in history, approved by someone else than the maker.
	refusal := func(actor, reason string) int64 {
		return scalarInt(t, s.store, `SELECT count(*) FROM audit_record WHERE action = 'refusal' AND outcome = 'failed' AND actor = $1 AND reason = $2`, actor, reason)
	}
	wantRows(t, "self-approval refusal audit", refusal("principal-maker-checker-a", "forbidden"), 1)
	wantRows(t, "closed version edit refusal audit", refusal("principal-owner", "conflict"), 1)
	wantRows(t, "stored versions", scalarInt(t, s.store, `SELECT count(*) FROM type_registration_details`), 2)
	wantRows(t, "closed January version", scalarInt(t, s.store, `SELECT count(*) FROM type_registration_details WHERE version = 1 AND effective_end = '2027-05-31'`), 1)
	wantRows(t, "independent approval", scalarInt(t, s.store, `SELECT count(*) FROM type_registration_details WHERE version = 2 AND approved_by = 'principal-checker-a' AND approved_by <> maker`), 1)
	wantRows(t, "proposal history", scalarInt(t, s.store, `SELECT count(*) FROM history_record WHERE action = 'details_proposed'`), 1)
	wantRows(t, "approval history", scalarInt(t, s.store, `SELECT count(*) FROM history_record WHERE action = 'details_approved'`), 1)
}

func TestE15gValidatesReplacementAndPreventsFilingBypass(t *testing.T) {
	t.Parallel()
	s, clk, tin, path := januaryPayroll(t)
	post := func(token, url, body string, status int) string {
		t.Helper()
		rec := s.request(t, token, http.MethodPost, url, body, "")
		assertStatus(t, rec, status)
		return rec.Body.String()
	}
	post(tokenCheckerA, path, juneChange, http.StatusForbidden)
	post(tokenOwner, path, strings.Replace(juneChange, "2027-06-01", "2027-01-01", 1), http.StatusUnprocessableEntity)
	post(tokenOwner, path, `{"version":1,"effective_start":"2027-06-01"}`, http.StatusUnprocessableEntity)
	post(tokenOwner, path, strings.Replace(juneChange, `"details":`, `"frequency":"quarterly","details":`, 1), http.StatusBadRequest)
	invalid := strings.Replace(juneChange, `"total":17`, `"total":14`, 1)
	if body := post(tokenOwner, path, invalid, http.StatusUnprocessableEntity); !strings.Contains(body, "/details/total") {
		t.Fatal(body)
	}
	post(tokenOwner, path, juneChange, http.StatusOK)
	post(tokenOwner, path, juneChange, http.StatusConflict)
	post(tokenMakerA, path+"/approve", approveJune, http.StatusForbidden)
	post(tokenCheckerA, path+"/approve", `{"version":3}`, http.StatusConflict)
	post(tokenCheckerA, path+"/approve", approveJune, http.StatusOK)
	post(tokenCheckerA, path+"/approve", approveJune, http.StatusConflict)
	july := `{"version":2,"effective_start":"2027-07-01","details":{"permanent":2,"temporary":0,"total":2,"pay_day":2}}`
	post(tokenOwner, path, july, http.StatusConflict)
	clk.Set(time.Date(2027, time.June, 2, 0, 0, 0, 0, time.UTC))
	post(tokenOwner, path, july, http.StatusOK)
	post(tokenCheckerA, path+"/approve", `{"version":3}`, http.StatusOK)
	assertPayrollTotal(t, r7dMembershipAt(t, s, tin, "2027-06-30"), 17)
	assertPayrollTotal(t, r7dMembershipAt(t, s, tin, "2027-07-01"), 2)
}
