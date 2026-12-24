package registration

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

const frequencyPath = "/api/v1/frequency-changes"
const commissionerToken = "commissioner"

type frequencyFixture struct {
	*testServer
	reg                 TypeRegistration
	proposal, path, tin string
}

func proposeFrequency(t *testing.T, token string) frequencyFixture {
	t.Helper()
	return proposeException(t, token, "vat", "monthly", "2026-07-01")
}

func proposeException(t *testing.T, token, taxType, frequency, start string) frequencyFixture {
	t.Helper()
	return proposeExceptionOn(t, newTestServer(t), token, taxType, frequency, start)
}

func proposeExceptionOn(t *testing.T, s *testServer, token, taxType, frequency, start string) frequencyFixture {
	t.Helper()
	f := exceptionFixtureOn(t, s, taxType, "quarterly", frequency, "500000.00", start)
	rec := f.request(t, token, http.MethodPost, frequencyPath, f.proposal, "")
	assertStatus(t, rec, http.StatusOK)
	var c struct{ Reference string }
	if err := json.Unmarshal(rec.Body.Bytes(), &c); err != nil || c.Reference == "" {
		t.Fatalf("proposal %s", rec.Body)
	}
	f.path = frequencyPath + "/" + c.Reference
	return f
}

func exceptionFixture(t *testing.T, taxType, current, requested, turnover, start string) frequencyFixture {
	t.Helper()
	return exceptionFixtureOn(t, newTestServer(t), taxType, current, requested, turnover, start)
}

func exceptionFixtureOn(t *testing.T, s *testServer, taxType, current, requested, turnover, start string) frequencyFixture {
	t.Helper()
	clk := useMutableClock(t, s)
	clk.Set(time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC))
	s.pack.Taxes.VAT.Frequency = current
	app := approveBusiness(t, s, "000000918", "June", "Lake", turnover, []any{})
	reg := activateTypes(t, s, app.Taxpayer.TIN, "2026-06-01", taxType)[taxType]
	clk.Set(time.Date(2026, 6, 18, 0, 0, 0, 0, time.UTC))
	proposal := mustJSON(t, map[string]any{"registration": reg.Reference, "expected_revision": reg.Revision, "frequency": requested, "start": start})
	return frequencyFixture{s, reg, proposal, "", app.Taxpayer.TIN}
}

func (f frequencyFixture) act(t *testing.T, token, action string, revision, status int) {
	t.Helper()
	body := mustJSON(t, map[string]any{"action": action, "expected_revision": revision})
	rec := f.request(t, token, http.MethodPost, f.path+"/actions", body, "")
	assertStatus(t, rec, status)
}

func TestE10dRecommendationQueuesWithoutChangingQuarterlyVAT(t *testing.T) {
	t.Parallel()
	f := proposeFrequency(t, tokenOwner)
	f.act(t, tokenSupervisor, "recommend", 1, 200)
	rec := f.request(t, commissionerToken, http.MethodGet, frequencyPath, "", "")
	assertStatus(t, rec, 200)
	if !strings.Contains(rec.Body.String(), strings.TrimPrefix(f.path, frequencyPath+"/")) || !strings.Contains(rec.Body.String(), "commissioner_escalation") {
		t.Fatal(rec.Body)
	}
	if scalarString(t, f.store, "SELECT frequency FROM type_registration WHERE reference=$1", f.reg.Reference) != "quarterly" || scalarInt(t, f.store, "SELECT count(*) FROM filing_frequency_instruction") != 0 {
		t.Fatal("premature change")
	}
}

func TestE10dJulyApprovalSendsOneMonthlyChangePreservingOpenJune(t *testing.T) {
	t.Parallel()
	f := proposeFrequency(t, tokenMakerA)
	f.act(t, tokenSupervisor, "recommend", 1, 200)
	f.openPeriod(t, "2026-06")
	body := `{"action":"approve","expected_revision":2,"start":"2026-07-01"}`
	for range 2 {
		rec := f.request(t, commissionerToken, http.MethodPost, f.path+"/actions", body, "frequency-approval")
		assertStatus(t, rec, 200)
	}
	if scalarInt(t, f.store, "SELECT count(*) FROM filing_frequency_instruction WHERE registration=$1 AND frequency='monthly' AND effective_start='2026-07-01'", f.reg.Reference) != 1 || scalarString(t, f.store, "SELECT frequency FROM type_registration WHERE reference=$1", f.reg.Reference) != "quarterly" {
		t.Fatal("incorrect filing schedule")
	}
	if scalarString(t, f.store, "SELECT period FROM filing_schedule_projection WHERE registration=$1", f.reg.Reference) != "2026-06" {
		t.Fatal("open June changed")
	}
	for day, want := range map[string]string{"2026-06-30": "quarterly", "2026-07-01": "monthly"} {
		got := decodeTypeRegistrations(t, f.request(t, tokenOwner, http.MethodGet, laterTaxTypesPath(f.tin)+"?date="+day, "", ""))
		if len(got) != 1 || got[0].Frequency != want {
			t.Fatalf("%s schedule = %+v, want %s", day, got, want)
		}
	}
}

func TestE10dCorrectionReservesRegistrationUntilOwnerWithdraws(t *testing.T) {
	t.Parallel()
	f := proposeFrequency(t, tokenOwner)
	f.act(t, tokenSupervisor, "return", 1, 200)
	rec := f.request(t, tokenMakerA, http.MethodPost, frequencyPath, f.proposal, "")
	assertStatus(t, rec, 409)
	if !strings.Contains(rec.Body.String(), reasonReservationConflict) {
		t.Fatal(rec.Body)
	}
	assertStatus(t, f.request(t, tokenOwner, http.MethodGet, f.path, "", ""), 200)
	assertStatus(t, f.request(t, tokenOther, http.MethodGet, f.path, "", ""), 404)
	f.act(t, tokenOther, "withdraw", 2, 404)
	f.act(t, tokenOwner, "withdraw", 2, 200)
	assertStatus(t, f.request(t, tokenMakerA, http.MethodPost, frequencyPath, f.proposal, ""), 200)
}

func TestE10dDualRoleRecommenderAndProposerCannotDecide(t *testing.T) {
	t.Parallel()
	f := proposeFrequency(t, tokenMakerA)
	f.act(t, tokenSupervisor, "recommend", 1, 200)
	f.act(t, "dual", "approve", 2, 403)
	f.act(t, "maker-dual", "approve", 2, 403)
	f.act(t, commissionerToken, "approve", 2, 200)
}

func TestE10dOfficeRevisionAndCorrectionChecks(t *testing.T) {
	t.Parallel()
	f := proposeFrequency(t, tokenOwner)
	assertStatus(t, f.request(t, tokenSupervisor, http.MethodGet, frequencyPath, "", ""), 200)
	assertStatus(t, f.request(t, tokenOwner, http.MethodGet, frequencyPath, "", ""), 403)
	assertStatus(t, f.request(t, tokenOwner, http.MethodGet, frequencyPath+"/unknown", "", ""), 404)
	assertStatus(t, f.request(t, tokenOther, http.MethodPost, frequencyPath, f.proposal, ""), 404)
	assertStatus(t, f.request(t, tokenCheckerA, http.MethodPost, frequencyPath, f.proposal, ""), 403)
	f.act(t, tokenSupervisorB, "recommend", 1, 404)
	f.act(t, tokenCheckerA, "recommend", 1, 403)
	f.act(t, tokenSupervisor, "recommend", 9, 409)
	f.act(t, commissionerToken, "approve", 1, 409)
	f.act(t, tokenOwner, "unknown", 1, 422)
	f.act(t, tokenSupervisor, "return", 1, 200)
	f.act(t, tokenOwner, "revise", 2, 422)
	assertStatus(t, f.request(t, tokenOwner, http.MethodPost, f.path+"/actions", `{"action":"revise","expected_revision":2,"start":"2026-10-01"}`, ""), 200)
	f.act(t, tokenSupervisor, "recommend", 3, 200)
	f.act(t, commissionerToken, "reject", 4, 200)
	f.act(t, tokenOwner, "withdraw", 5, 409)
	assertStatus(t, f.request(t, tokenOwner, http.MethodPost, frequencyPath, strings.Replace(f.proposal, "monthly", "seasonal", 1), ""), 422)
	assertStatus(t, f.request(t, tokenOwner, http.MethodPost, frequencyPath, f.proposal, ""), 200)
}

func TestE10dFilingSkipsAlreadyOpenedFutureQuarter(t *testing.T) {
	t.Parallel()
	f := proposeFrequency(t, tokenOwner)
	f.act(t, tokenSupervisor, "recommend", 1, 200)
	f.openPeriod(t, "2026-07")
	f.act(t, commissionerToken, "approve", 2, 200)
	if got := scalarString(t, f.store, "SELECT effective_start::text FROM filing_frequency_instruction"); got != "2026-10-01" {
		t.Fatalf("start = %s", got)
	}
}

func TestE10dFilingSkipsAlreadyOpenedQuarterThroughAugust(t *testing.T) {
	t.Parallel()
	f := proposeFrequency(t, tokenOwner)
	f.act(t, tokenSupervisor, "recommend", 1, 200)
	f.openPeriod(t, "2026-08")
	f.act(t, commissionerToken, "approve", 2, 200)
	if got := scalarString(t, f.store, "SELECT effective_start::text FROM filing_frequency_instruction"); got != "2026-10-01" {
		t.Fatalf("effective start = %s, want 2026-10-01", got)
	}
}

type failingOpenedPeriods struct{ err error }

func (f failingOpenedPeriods) OpenedThrough(context.Context, pgx.Tx, string) (time.Time, error) {
	return time.Time{}, f.err
}

func TestE10dOpenedPeriodsPortRequired(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	err := s.store.WithTx(t.Context(), func(ctx context.Context, tx pgx.Tx) error {
		return applyFrequency(ctx, tx, nil, &frequencyChange{Registration: "typereg-unopened"}, "2026-07-01", fixedInstant)
	})
	if err == nil || !strings.Contains(err.Error(), "opened-periods port unavailable") {
		t.Fatalf("applyFrequency without port error = %v", err)
	}
}

func TestE10dOpenedPeriodsErrorRefusesApprovalWithoutWriting(t *testing.T) {
	t.Parallel()
	boom := errors.New("filing projection unavailable")
	f := proposeExceptionOn(t, newTestServerWith(t, WithOpenedPeriodsPort(failingOpenedPeriods{err: boom})),
		tokenMakerA, "vat", "monthly", "2026-07-01")
	f.act(t, tokenSupervisor, "recommend", 1, 200)
	ref := strings.TrimPrefix(f.path, frequencyPath+"/")
	snapshot := func() string {
		return scalarString(t, f.store, `SELECT
		 (SELECT state||':'||revision::text||':'||COALESCE(decided_by,'')||':'||proposed_start::text
		  FROM vat_frequency_change WHERE reference=$1)||'|'||
		 (SELECT frequency FROM type_registration WHERE reference=$2)||'|'||
		 (SELECT count(*) FROM filing_frequency_instruction)::text||'|'||
		 (SELECT count(*) FROM history_record)::text||'|'||
		 (SELECT count(*) FROM domain_events_outbox)::text`, ref, f.reg.Reference)
	}
	before := snapshot()
	rec := f.request(t, commissionerToken, http.MethodPost, f.path+"/actions",
		`{"action":"approve","expected_revision":2,"start":"2026-07-01"}`, "")
	assertStatus(t, rec, http.StatusInternalServerError)
	if after := snapshot(); after != before {
		t.Fatalf("state after refused approval = %q, want unchanged %q", after, before)
	}
	requireRows(t, f.testServer, "escalated case after refusal", 1,
		`SELECT count(*) FROM vat_frequency_change WHERE reference=$1 AND state='commissioner_escalation' AND revision=2 AND decided_by IS NULL`, ref)
	requireRows(t, f.testServer, "no Filing instruction after refusal", 0,
		`SELECT count(*) FROM filing_frequency_instruction WHERE registration=$1`, f.reg.Reference)
}

func TestE10dInvalidMethodsAndBodies(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	assertStatus(t, s.request(t, tokenOwner, http.MethodDelete, frequencyPath, "", ""), 405)
	assertStatus(t, s.request(t, tokenOwner, http.MethodPost, frequencyPath+"/unknown", "", ""), 405)
	assertStatus(t, s.request(t, tokenOwner, http.MethodGet, frequencyPath+"/unknown/actions", "", ""), 405)
	assertStatus(t, s.request(t, tokenOwner, http.MethodPost, frequencyPath, "{", ""), 400)
	assertStatus(t, s.request(t, tokenOwner, http.MethodPost, frequencyPath+"/unknown/actions", "{}", ""), 404)
}

func (f frequencyFixture) openPeriod(t *testing.T, month string) {
	t.Helper()
	_, err := f.store.Exec(t.Context(), `INSERT INTO filing_schedule_projection
 (tax_type,period,period_start,effective_date,registration,event_id,payload,applied_at)
 VALUES ($4,$2,$3,$3,$1,'early-open','{}','2026-06-18')`, f.reg.Reference, month, month+"-01", f.reg.Type)
	if err != nil {
		t.Fatal(err)
	}
}
